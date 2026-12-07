package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

const sampleLiteLLMCatalog = `{
	"gpt-6": {"litellm_provider": "openai", "mode": "chat"},
	"dall-e-3": {"litellm_provider": "openai", "mode": "image_generation"},
	"gemini-3-pro-image": {"litellm_provider": "gemini", "mode": "image_generation"},
	"gpt-image-1": {"litellm_provider": "openai", "mode": "image_generation", "supported_endpoints": ["/v1/images/generations", "/v1/images/edits"]},
	"gpt-image-1-mini": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-1.5": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2.5-flare": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2.5-flare-2026-09-08": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2.5-sunburst": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2.6-flare": {"litellm_provider": "openai", "mode": "image_generation"},
	"gpt-image-2.6-sunburst": {"litellm_provider": "openai", "mode": "image_generation"}
}`

func TestParseLiteLLMImageModels(t *testing.T) {
	noDated, err := ParseLiteLLMImageModels([]byte(sampleLiteLLMCatalog), false, "remote")
	if err != nil {
		t.Fatalf("ParseLiteLLMImageModels failed: %v", err)
	}
	gotIDs := make(map[string]bool, len(noDated))
	for _, m := range noDated {
		gotIDs[m.ID] = true
		if m.Dated {
			t.Fatalf("expected dated model %q to be excluded", m.ID)
		}
	}
	for _, want := range []string{"gpt-image-2.6-sunburst", "gpt-image-2.6-flare", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare", "gpt-image-2", "gpt-image-1.5", "gpt-image-1", "gpt-image-1-mini"} {
		if !gotIDs[want] {
			t.Fatalf("missing expected model %q in %v", want, gotIDs)
		}
	}
	for _, excluded := range []string{"gpt-6", "dall-e-3", "gemini-3-pro-image", "gpt-image-2.5-flare-2026-09-08"} {
		if gotIDs[excluded] {
			t.Fatalf("unexpected model %q included", excluded)
		}
	}

	withDated, err := ParseLiteLLMImageModels([]byte(sampleLiteLLMCatalog), true, "remote")
	if err != nil {
		t.Fatalf("ParseLiteLLMImageModels(includeDated=true) failed: %v", err)
	}
	foundDated := false
	for _, m := range withDated {
		if m.ID == "gpt-image-2.5-flare-2026-09-08" && m.Dated {
			foundDated = true
		}
	}
	if !foundDated {
		t.Fatal("expected dated snapshot gpt-image-2.5-flare-2026-09-08 when includeDated=true")
	}
}

func TestModelRegistryDiskCacheAndBuiltinFallback(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{ModelCatalog: config.ModelCatalogSettings{RemoteURL: "", HashURL: ""}}
	reg := NewModelRegistry(nil, cfg, dir)

	// No cache -> builtin fallback
	state := reg.State(false)
	if state.Source != "builtin" || len(state.Models) < 7 {
		t.Fatalf("expected builtin fallback, got %+v", state)
	}

	// Write cache manually -> reload from disk cache
	if err := os.WriteFile(filepath.Join(dir, "model_catalog.json"), []byte(sampleLiteLLMCatalog), 0600); err != nil {
		t.Fatal(err)
	}
	reg2 := NewModelRegistry(nil, cfg, dir)
	state2 := reg2.State(false)
	if state2.Source != "cache" || len(state2.Models) != 8 {
		t.Fatalf("expected cache load with 8 models, got source=%s len=%d", state2.Source, len(state2.Models))
	}
}

func TestModelRegistryRemoteSyncHashDedupe(t *testing.T) {
	sum := sha256.Sum256([]byte(sampleLiteLLMCatalog))
	hashHex := hex.EncodeToString(sum[:])

	var jsonDownloads atomic.Int32
	var hashRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prices.sha256":
			hashRequests.Add(1)
			_, _ = w.Write([]byte(hashHex + "  model_prices_and_context_window.json\n"))
		case "/prices.json":
			jsonDownloads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(sampleLiteLLMCatalog))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		ModelCatalog: config.ModelCatalogSettings{
			RemoteURL:           srv.URL + "/prices.json",
			HashURL:             srv.URL + "/prices.sha256",
			SyncIntervalMinutes: 60,
			StrictAllowlist:     true,
		},
	}
	reg := NewModelRegistry(NewProxyService(cfg), cfg, t.TempDir())

	state1 := reg.Sync(context.Background(), false)
	if strings.Contains(state1.LastError, "access permissions") || strings.Contains(state1.LastError, "connectex") {
		t.Skipf("sandbox blocks loopback HTTP: %s", state1.LastError)
	}
	if state1.Source != "remote" || state1.LastError != "" || jsonDownloads.Load() != 1 {
		t.Fatalf("first sync unexpected: %+v downloads=%d", state1, jsonDownloads.Load())
	}

	// Second non-forced sync with identical hash should skip JSON download
	state2 := reg.Sync(context.Background(), false)
	if state2.Source != "remote" || jsonDownloads.Load() != 1 || hashRequests.Load() < 2 {
		t.Fatalf("second sync should reuse cached JSON via hash: downloads=%d hashReqs=%d", jsonDownloads.Load(), hashRequests.Load())
	}

	// Forced sync re-downloads JSON
	_ = reg.Sync(context.Background(), true)
	if jsonDownloads.Load() != 2 {
		t.Fatalf("forced sync should re-download JSON, got downloads=%d", jsonDownloads.Load())
	}
}
