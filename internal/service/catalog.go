package service

import (
	"context"
	"slices"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/config"
)

type CatalogService struct {
	accounts *AccountService
	proxy    *ProxyService
	config   *config.Config
	registry *ModelRegistry
}

func NewCatalogService(accounts *AccountService, proxy *ProxyService, cfg *config.Config) *CatalogService {
	return &CatalogService{
		accounts: accounts,
		proxy:    proxy,
		config:   cfg,
		registry: NewModelRegistry(proxy, cfg, "data"),
	}
}

func (s *CatalogService) SetRegistryCacheDir(dir string) {
	if s.registry != nil {
		s.registry.SetCacheDir(dir)
	}
}

func (s *CatalogService) StartScheduler(ctx context.Context) {
	if s.registry != nil {
		s.registry.StartScheduler(ctx)
	}
}

func (s *CatalogService) Sync(ctx context.Context, force bool) ModelRegistryState {
	return s.registry.Sync(ctx, force)
}

// GlobalEnabledModels returns the globally exposed clean OpenAI image models.
func (s *CatalogService) GlobalEnabledModels(ctx context.Context, refresh bool) []DiscoveredImageModel {
	mc := s.config.ModelCatalogSnapshot()
	var state ModelRegistryState
	if refresh {
		state = s.registry.Sync(ctx, true)
	} else {
		state = s.registry.State(mc.IncludeDated)
	}

	byID := make(map[string]DiscoveredImageModel, len(state.Models))
	for _, m := range state.Models {
		byID[strings.ToLower(m.ID)] = m
	}

	var enabledIDs []string
	if mc.Configured {
		enabledIDs = mc.EnabledModels
	} else {
		enabledIDs = DefaultEnabledImageModels()
	}

	defaultsByID := map[string]ImageModelSpec{}
	for _, spec := range DefaultImageModels() {
		defaultsByID[spec.ModelID] = spec
	}

	seen := make(map[string]bool, len(enabledIDs))
	result := make([]DiscoveredImageModel, 0, len(enabledIDs))
	for _, rawID := range enabledIDs {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if item, ok := byID[id]; ok {
			result = append(result, item)
			continue
		}
		result = append(result, buildDiscoveredImageModel(id, state.Source, []string{"/v1/images/generations", "/v1/images/edits"}, defaultsByID))
	}
	return result
}

// ListForIdentity returns the exposed standard image models visible to the caller's identity/group.
func (s *CatalogService) ListForIdentity(ctx context.Context, id Identity, refresh bool) ([]DiscoveredImageModel, error) {
	global := s.GlobalEnabledModels(ctx, refresh)
	if id.Role == "admin" || len(id.AllowedModels) == 0 {
		return global, nil
	}
	allowed := make(map[string]bool, len(id.AllowedModels))
	for _, m := range id.AllowedModels {
		if trimmed := strings.ToLower(strings.TrimSpace(m)); trimmed != "" {
			allowed[trimmed] = true
		}
	}
	filtered := make([]DiscoveredImageModel, 0, len(global))
	for _, item := range global {
		if allowed[strings.ToLower(item.ID)] {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

// List returns the globally exposed image model IDs.
func (s *CatalogService) List(ctx context.Context, refresh bool) ([]string, error) {
	items := s.GlobalEnabledModels(ctx, refresh)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids, nil
}

// IsModelAllowed checks whether the caller is allowed to invoke requestedModel under global strict allowlist & group rules.
func (s *CatalogService) IsModelAllowed(ctx context.Context, id Identity, requestedModel string) bool {
	trimmed := strings.TrimSpace(requestedModel)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return true
	}
	spec, ok := ParseImageModelSpec(s.config.ImageModelName, trimmed, "")
	if !ok {
		return false
	}
	canonical := strings.ToLower(strings.TrimSpace(spec.BaseModel))
	if canonical == "" {
		canonical = strings.ToLower(trimmed)
	}

	// Group-level model restriction always applies when non-empty.
	if id.Role != "admin" && len(id.AllowedModels) > 0 {
		matched := false
		for _, m := range id.AllowedModels {
			if strings.EqualFold(strings.TrimSpace(m), canonical) || strings.EqualFold(strings.TrimSpace(m), trimmed) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	mc := s.config.ModelCatalogSnapshot()
	if !mc.StrictAllowlist {
		return true
	}
	enabled := s.GlobalEnabledModels(ctx, false)
	for _, item := range enabled {
		if strings.EqualFold(item.ID, canonical) || strings.EqualFold(item.ID, trimmed) {
			return true
		}
	}
	return false
}

// AdminCatalog returns the open-source sync state, discovered image models, and currently enabled model IDs for the settings UI.
func (s *CatalogService) AdminCatalog(ctx context.Context, refresh bool) map[string]any {
	mc := s.config.ModelCatalogSnapshot()
	var state ModelRegistryState
	if refresh {
		state = s.registry.Sync(ctx, true)
	} else {
		state = s.registry.State(mc.IncludeDated)
	}

	enabledList := mc.EnabledModels
	if !mc.Configured {
		enabledList = DefaultEnabledImageModels()
	}
	enabledSet := make(map[string]bool, len(enabledList))
	for _, id := range enabledList {
		enabledSet[strings.ToLower(strings.TrimSpace(id))] = true
	}

	// Include any custom enabled models not in discovered list so admins can always inspect/toggle them.
	discovered := make([]DiscoveredImageModel, 0, len(state.Models)+len(enabledList))
	seen := make(map[string]bool, len(state.Models))
	for _, m := range state.Models {
		discovered = append(discovered, m)
		seen[strings.ToLower(m.ID)] = true
	}
	defaultsByID := map[string]ImageModelSpec{}
	for _, spec := range DefaultImageModels() {
		defaultsByID[spec.ModelID] = spec
	}
	for _, id := range enabledList {
		lower := strings.ToLower(strings.TrimSpace(id))
		if lower != "" && !seen[lower] {
			discovered = append(discovered, buildDiscoveredImageModel(lower, "custom", nil, defaultsByID))
			seen[lower] = true
		}
	}

	items := make([]map[string]any, 0, len(discovered))
	for _, m := range discovered {
		items = append(items, map[string]any{
			"id":                  m.ID,
			"display_name":        m.DisplayName,
			"created":             m.Created,
			"requires_codex":      m.RequiresCodex,
			"uses_codex_direct":   m.UsesCodexDirect,
			"supported_endpoints": m.SupportedEndpoints,
			"dated":               m.Dated,
			"source":              m.Source,
			"enabled":             enabledSet[strings.ToLower(m.ID)],
		})
	}

	exposed := make([]string, 0, len(enabledList))
	for _, m := range discovered {
		if enabledSet[strings.ToLower(m.ID)] && !slices.Contains(exposed, m.ID) {
			exposed = append(exposed, m.ID)
		}
	}

	return map[string]any{
		"source":         state.Source,
		"hash":           state.Hash,
		"last_synced_at": state.LastSyncedAt,
		"last_error":     state.LastError,
		"configured":     mc.Configured,
		"strict":         mc.StrictAllowlist,
		"include_dated":  mc.IncludeDated,
		"enabled_models": exposed,
		"models":         items,
	}
}

// AccountTypesForModel returns nil so text chat continues scheduling across active accounts
// without depending on scraping web /backend-api/models.
func (s *CatalogService) AccountTypesForModel(ctx context.Context, model string) (map[string]bool, error) {
	return nil, nil
}
