package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	http "github.com/bogdanfinn/fhttp"
)

const maxModelRegistryBodyBytes = 16 << 20

var datedModelSuffixPattern = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)

// DiscoveredImageModel describes an OpenAI image model discovered from the open-source catalog or fallback.
type DiscoveredImageModel struct {
	ID                 string   `json:"id"`
	DisplayName        string   `json:"display_name"`
	Created            int64    `json:"created"`
	RequiresCodex      bool     `json:"requires_codex"`
	UsesCodexDirect    bool     `json:"uses_codex_direct"`
	SupportedEndpoints []string `json:"supported_endpoints,omitempty"`
	Dated              bool     `json:"dated"`
	Source             string   `json:"source"` // remote | cache | builtin
}

type ModelRegistryState struct {
	Source       string                 `json:"source"`
	Hash         string                 `json:"hash"`
	LastSyncedAt string                 `json:"last_synced_at"`
	LastError    string                 `json:"last_error"`
	Models       []DiscoveredImageModel `json:"models"`
}

// ModelRegistry syncs OpenAI image models from a LiteLLM-compatible open-source JSON repository
// (aligned with sub2api-terra's PricingService: remote JSON + .sha256 check + local cache + builtin fallback).
type ModelRegistry struct {
	proxy    *ProxyService
	config   *config.Config
	cacheDir string

	mu           sync.RWMutex
	rawData      []byte
	source       string
	hash         string
	lastSyncedAt string
	lastError    string
	loadedCache  bool
}

func NewModelRegistry(proxy *ProxyService, cfg *config.Config, cacheDir string) *ModelRegistry {
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = "data"
	}
	return &ModelRegistry{
		proxy:    proxy,
		config:   cfg,
		cacheDir: cacheDir,
		source:   "builtin",
	}
}

func (r *ModelRegistry) SetCacheDir(dir string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.TrimSpace(dir) != "" {
		r.cacheDir = dir
		r.loadedCache = false
		r.rawData = nil
		r.hash = ""
	}
}

func (r *ModelRegistry) cacheJSONPath() string {
	return filepath.Join(r.cacheDir, "model_catalog.json")
}

func (r *ModelRegistry) cacheHashPath() string {
	return filepath.Join(r.cacheDir, "model_catalog.sha256")
}

// StartScheduler triggers an initial background sync and periodically checks the remote .sha256 for updates.
func (r *ModelRegistry) StartScheduler(ctx context.Context) {
	if r == nil {
		return
	}
	go func() {
		// Initial best-effort sync on startup (non-blocking for HTTP boot).
		initCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		r.Sync(initCtx, false)
		cancel()

		for {
			interval := time.Duration(r.config.ModelCatalogSnapshot().SyncIntervalMinutes) * time.Minute
			if interval <= 0 {
				interval = 60 * time.Minute
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				if r.config.ModelCatalogSnapshot().SyncIntervalMinutes <= 0 {
					continue
				}
				syncCtx, syncCancel := context.WithTimeout(ctx, 30*time.Second)
				r.Sync(syncCtx, false)
				syncCancel()
			}
		}
	}()
}

// ensureLoaded loads local disk cache into memory once if present.
func (r *ModelRegistry) ensureLoaded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loadedCache {
		return
	}
	r.loadedCache = true
	data, err := os.ReadFile(r.cacheJSONPath())
	if err != nil || len(data) == 0 {
		return
	}
	if models, parseErr := ParseLiteLLMImageModels(data, true, "cache"); parseErr == nil && len(models) > 0 {
		r.rawData = data
		r.source = "cache"
		if h, err := os.ReadFile(r.cacheHashPath()); err == nil {
			r.hash = parseSHA256Text(string(h))
		}
		if r.hash == "" {
			sum := sha256.Sum256(data)
			r.hash = hex.EncodeToString(sum[:])
		}
	}
}

// Sync refreshes models from the configured remote repository (checking .sha256 first unless forced).
// Falls back to local cache or builtin models on network or parse errors.
func (r *ModelRegistry) Sync(ctx context.Context, force bool) ModelRegistryState {
	r.ensureLoaded()
	mc := r.config.ModelCatalogSnapshot()
	remoteURL := strings.TrimSpace(mc.RemoteURL)
	hashURL := strings.TrimSpace(mc.HashURL)

	if remoteURL == "" {
		r.mu.Lock()
		r.lastError = ""
		r.mu.Unlock()
		return r.State(mc.IncludeDated)
	}

	r.mu.RLock()
	localHash := r.hash
	hasLocal := len(r.rawData) > 0
	r.mu.RUnlock()

	remoteHash := ""
	if hashURL != "" {
		if body, err := r.fetchURL(ctx, hashURL); err == nil {
			remoteHash = parseSHA256Text(string(body))
			if !force && remoteHash != "" && localHash != "" && remoteHash == localHash && hasLocal {
				r.mu.Lock()
				r.source = "remote"
				r.lastSyncedAt = time.Now().UTC().Format(time.RFC3339)
				r.lastError = ""
				r.mu.Unlock()
				return r.State(mc.IncludeDated)
			}
		}
	}

	body, err := r.fetchURL(ctx, remoteURL)
	if err != nil {
		r.mu.Lock()
		r.lastError = err.Error()
		r.mu.Unlock()
		return r.State(mc.IncludeDated)
	}

	models, err := ParseLiteLLMImageModels(body, true, "remote")
	if err != nil || len(models) == 0 {
		if err == nil {
			err = errors.New("远程模型库未包含任何 OpenAI gpt-image-* 模型")
		}
		r.mu.Lock()
		r.lastError = err.Error()
		r.mu.Unlock()
		return r.State(mc.IncludeDated)
	}

	sum := sha256.Sum256(body)
	actualHash := hex.EncodeToString(sum[:])
	if remoteHash != "" {
		actualHash = remoteHash
	}

	_ = os.MkdirAll(r.cacheDir, 0755)
	_ = writeFileAtomic(r.cacheJSONPath(), body)
	_ = writeFileAtomic(r.cacheHashPath(), []byte(actualHash+"\n"))

	r.mu.Lock()
	r.rawData = body
	r.source = "remote"
	r.hash = actualHash
	r.lastSyncedAt = time.Now().UTC().Format(time.RFC3339)
	r.lastError = ""
	r.loadedCache = true
	r.mu.Unlock()

	return r.State(mc.IncludeDated)
}

func (r *ModelRegistry) State(includeDated bool) ModelRegistryState {
	r.ensureLoaded()
	r.mu.RLock()
	raw := r.rawData
	source := r.source
	hash := r.hash
	lastSyncedAt := r.lastSyncedAt
	lastError := r.lastError
	r.mu.RUnlock()

	var models []DiscoveredImageModel
	if len(raw) > 0 {
		parsed, err := ParseLiteLLMImageModels(raw, includeDated, source)
		if err == nil && len(parsed) > 0 {
			models = parsed
		}
	}
	if len(models) == 0 {
		source = "builtin"
		models = BuiltinDiscoveredImageModels()
	}
	return ModelRegistryState{
		Source:       source,
		Hash:         hash,
		LastSyncedAt: lastSyncedAt,
		LastError:    lastError,
		Models:       models,
	}
}

func (r *ModelRegistry) fetchURL(ctx context.Context, target string) ([]byte, error) {
	if r.proxy == nil {
		return nil, errors.New("proxy service is not configured")
	}
	client, err := r.proxy.TLSClient("", false, 20)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", "chatgpt2api-model-sync/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxModelRegistryBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxModelRegistryBodyBytes {
		return nil, errors.New("remote model catalog exceeds 16MB limit")
	}
	return data, nil
}

// ParseLiteLLMImageModels filters an open-source LiteLLM model_prices_and_context_window.json
// down to OpenAI gpt-image-* generation models.
func ParseLiteLLMImageModels(raw []byte, includeDated bool, source string) ([]DiscoveredImageModel, error) {
	var catalog map[string]struct {
		LiteLLMProvider    string   `json:"litellm_provider"`
		Mode               string   `json:"mode"`
		SupportedEndpoints []string `json:"supported_endpoints"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return nil, err
	}
	if source == "" {
		source = "remote"
	}
	defaultsByID := map[string]ImageModelSpec{}
	for _, spec := range DefaultImageModels() {
		defaultsByID[spec.ModelID] = spec
	}
	result := make([]DiscoveredImageModel, 0, 16)
	for id, entry := range catalog {
		trimmed := strings.TrimSpace(id)
		lower := strings.ToLower(trimmed)
		if !strings.EqualFold(strings.TrimSpace(entry.LiteLLMProvider), "openai") {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(entry.Mode), "image_generation") {
			continue
		}
		if !IsGPTImageGenerationModel(lower) || strings.Contains(lower, "*") {
			continue
		}
		dated := datedModelSuffixPattern.MatchString(lower)
		if dated && !includeDated {
			continue
		}
		item := buildDiscoveredImageModel(lower, source, entry.SupportedEndpoints, defaultsByID)
		item.Dated = dated
		result = append(result, item)
	}
	sortDiscoveredImageModels(result)
	return result, nil
}

func BuiltinDiscoveredImageModels() []DiscoveredImageModel {
	defaults := DefaultImageModels()
	defaultsByID := make(map[string]ImageModelSpec, len(defaults))
	result := make([]DiscoveredImageModel, 0, len(defaults))
	for _, spec := range defaults {
		defaultsByID[spec.ModelID] = spec
		result = append(result, buildDiscoveredImageModel(spec.ModelID, "builtin", []string{"/v1/images/generations", "/v1/images/edits"}, defaultsByID))
	}
	sortDiscoveredImageModels(result)
	return result
}

func buildDiscoveredImageModel(id string, source string, endpoints []string, defaultsByID map[string]ImageModelSpec) DiscoveredImageModel {
	lower := strings.ToLower(strings.TrimSpace(id))
	meta, hasDefault := defaultsByID[lower]
	displayName := ""
	var created int64
	if hasDefault {
		displayName = meta.DisplayName
		created = meta.Created
	}
	if displayName == "" {
		displayName = formatImageModelDisplayName(lower)
	}
	reqCodex := requiresCodexDirectModel(lower) || chatgpt.RequiresCodexDirectImages(lower)
	if hasDefault && meta.RequireCodex {
		reqCodex = true
	}
	return DiscoveredImageModel{
		ID:                 lower,
		DisplayName:        displayName,
		Created:            created,
		RequiresCodex:      reqCodex,
		UsesCodexDirect:    chatgpt.UsesCodexDirectImages(lower),
		SupportedEndpoints: endpoints,
		Dated:              datedModelSuffixPattern.MatchString(lower),
		Source:             source,
	}
}

func formatImageModelDisplayName(id string) string {
	parts := strings.Split(strings.TrimSpace(id), "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		switch strings.ToLower(p) {
		case "gpt":
			out = append(out, "GPT")
		default:
			out = append(out, strings.ToUpper(p[:1])+p[1:])
		}
	}
	return strings.Join(out, " ")
}

func sortDiscoveredImageModels(items []DiscoveredImageModel) {
	// Put newest flagship versions (2.6 -> 2.5 -> 2 -> 1.5 -> 1) first, then alphabetical.
	rank := func(id string) int {
		switch {
		case strings.HasPrefix(id, "gpt-image-2.6"):
			return 10
		case strings.HasPrefix(id, "gpt-image-2.5"):
			return 20
		case id == "gpt-image-2" || strings.HasPrefix(id, "gpt-image-2-"):
			return 30
		case strings.HasPrefix(id, "gpt-image-1.5"):
			return 40
		case id == "gpt-image-1" || strings.HasPrefix(id, "gpt-image-1-"):
			return 50
		default:
			return 5
		}
	}
	sort.Slice(items, func(i, j int) bool {
		ri, rj := rank(items[i].ID), rank(items[j].ID)
		if ri != rj {
			return ri < rj
		}
		return items[i].ID < items[j].ID
	})
}

func parseSHA256Text(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(fields[0])
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, 0600)
	}
	return nil
}
