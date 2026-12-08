package service

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestResolveGroupImageSpec(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		size         string
		groupMode    string
		wantMode     string
		wantRes      string
		wantUpstream string
	}{
		{"native group keeps standard", "gpt-image-2.6-sunburst", "1024x1024", "native", "standard", "1k", "gpt-image-2.6-sunburst"},
		{"upscale_2k forces 2k upscale", "gpt-image-2.6-sunburst", "1024x1024", "upscale_2k", "upscale", "2k", "gpt-image-2.6-sunburst"},
		{"upscale_4k forces 4k upscale", "gpt-image-2.5-flare", "1024x1024", "upscale_4k", "upscale", "4k", "gpt-image-2.5-flare"},
		{"upscale_auto 1k stays native", "gpt-image-2.6-sunburst", "1024x1024", "upscale_auto", "standard", "1k", "gpt-image-2.6-sunburst"},
		{"upscale_auto 1.5k stays native", "gpt-image-2.6-sunburst", "1536x1024", "upscale_auto", "standard", "1k", "gpt-image-2.6-sunburst"},
		{"upscale_auto 2k triggers 2k upscale", "gpt-image-2.6-sunburst", "2048x2048", "upscale_auto", "upscale", "2k", "gpt-image-2.6-sunburst"},
		{"upscale_auto 4k triggers 4k upscale", "gpt-image-2.6-sunburst", "3840x2160", "upscale_auto", "upscale", "4k", "gpt-image-2.6-sunburst"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, ok := ResolveGroupImageSpec("gpt-image-2.6-sunburst", tc.model, "", tc.size, tc.groupMode)
			if !ok {
				t.Fatalf("expected ok for %s", tc.model)
			}
			if spec.Mode != tc.wantMode || spec.Resolution != tc.wantRes || spec.UpstreamModel != tc.wantUpstream {
				t.Fatalf("got %+v, want mode=%s res=%s upstream=%s", spec, tc.wantMode, tc.wantRes, tc.wantUpstream)
			}
		})
	}
}

func TestKeyGroupsAuthAndCatalogFiltering(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	auth := NewAuthService(repo, "admin-secret")
	cfg := &config.Config{
		ImageModelName: "gpt-image-2.6-sunburst",
		ModelCatalog: config.ModelCatalogSettings{
			RemoteURL:       "",
			StrictAllowlist: true,
		},
	}
	catalog := NewCatalogService(nil, nil, cfg)
	catalog.SetRegistryCacheDir(t.TempDir())

	// Default exposed list excludes legacy gpt-image-2.6 and gpt-image-1-mini
	defaults, err := catalog.List(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defaultSet := map[string]bool{}
	for _, id := range defaults {
		defaultSet[id] = true
	}
	for _, want := range []string{"gpt-image-2.6-sunburst", "gpt-image-2.6-flare", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare", "gpt-image-2"} {
		if !defaultSet[want] {
			t.Fatalf("expected default exposed model %q, got %v", want, defaults)
		}
	}
	for _, unwanted := range []string{"gpt-image-2.6", "gpt-image-1-mini", "gpt-image-2.6-2k", "gpt-image-2.6-2k-upscale"} {
		if defaultSet[unwanted] {
			t.Fatalf("unexpected default exposed model %q", unwanted)
		}
	}

	// Create 2K upscale group restricted to 2.6-sunburst & 2.6-flare
	group, err := auth.CreateGroup(ctx, KeyGroupInput{
		Name:        "超分2K组",
		Description: "sub2api-terra 2K 通道",
		ImageMode:   "upscale_2k",
		Models:      []string{"gpt-image-2.6-sunburst", "gpt-image-2.6-flare"},
		Plan:        []string{"plus", "pro"},
		Route:       []string{"codex"},
	})
	if err != nil {
		t.Fatalf("CreateGroup failed: %v", err)
	}

	key, err := auth.CreateFull(ctx, CreateKeyInput{
		Name:    "sub2api-2k",
		Key:     "sk-group-2k",
		GroupID: group.ID,
	})
	if err != nil {
		t.Fatalf("CreateFull failed: %v", err)
	}

	ident, err := auth.Authenticate(ctx, "Bearer "+key.Key, false)
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if ident.GroupID != group.ID || ident.GroupName != "超分2K组" || ident.ImageMode != "upscale_2k" {
		t.Fatalf("unexpected group identity: %+v", ident)
	}
	if len(ident.Routes) != 1 || ident.Routes[0] != "codex" {
		t.Fatalf("expected group route override [codex], got %v", ident.Routes)
	}

	// /v1/models for this key returns only the group's 2 allowed models
	visible, err := catalog.ListForIdentity(ctx, ident, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible) != 2 {
		t.Fatalf("expected 2 group-scoped models, got %+v", visible)
	}
	if !catalog.IsModelAllowed(ctx, ident, "gpt-image-2.6-sunburst") {
		t.Fatal("expected gpt-image-2.6-sunburst allowed")
	}
	if catalog.IsModelAllowed(ctx, ident, "gpt-image-2") {
		t.Fatal("expected gpt-image-2 disallowed for restricted group")
	}
	if catalog.IsModelAllowed(ctx, ident, "gpt-image-1") {
		t.Fatal("expected unenabled gpt-image-1 disallowed under strict allowlist")
	}

	// Disabling group blocks key auth
	disabled := false
	if _, err := auth.UpdateGroup(ctx, group.ID, KeyGroupInput{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Authenticate(ctx, "Bearer "+key.Key, false); err == nil {
		t.Fatal("expected disabled group to reject key authentication")
	}

	// Deleting group unbinds keys cleanly
	if err := auth.DeleteGroup(ctx, group.ID); err != nil {
		t.Fatal(err)
	}
	identAfter, err := auth.Authenticate(ctx, "Bearer "+key.Key, false)
	if err != nil {
		t.Fatalf("expected unbound key to authenticate after group deletion, got %v", err)
	}
	if identAfter.GroupID != "" || identAfter.ImageMode != "native" {
		t.Fatalf("expected unbound native identity, got %+v", identAfter)
	}
}

func TestCustomImageModelsAndRouteNeutrality(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{
		ImageModelName: "gpt-image-2.6-sunburst",
		ModelCatalog: config.ModelCatalogSettings{
			Configured:      true,
			StrictAllowlist: true,
			EnabledModels:   []string{"gpt-image-2.6-sunburst", "my-custom-draw"},
			CustomModels: []config.CustomImageModel{
				{ID: "my-custom-draw", DisplayName: "我的自定义画图"},
				{ID: "disabled-custom-model", DisplayName: "未开放模型"},
			},
		},
	}
	catalog := NewCatalogService(nil, nil, cfg)
	catalog.SetRegistryCacheDir(t.TempDir())
	ai := NewAIService(nil, catalog, nil, nil, nil, cfg)

	// 1. Standard models must not force Codex route at model layer.
	webOnlyUser := Identity{Role: "user", Tier: "standard", Routes: []string{"web"}}
	for _, modelID := range []string{"gpt-image-2.6-sunburst", "gpt-image-2.6-flare", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare"} {
		if err := ai.ValidateImageAccess(webOnlyUser, modelID); err != nil {
			t.Fatalf("expected web-only user to access %s without model-level route lock, got %v", modelID, err)
		}
	}

	// 2. AdminCatalog includes custom models with display name and without route capability fields.
	adminView := catalog.AdminCatalog(ctx, false)
	modelsRaw, ok := adminView["models"].([]map[string]any)
	if !ok {
		t.Fatalf("unexpected models type in AdminCatalog: %T", adminView["models"])
	}
	foundCustom := false
	for _, m := range modelsRaw {
		if _, has := m["requires_codex"]; has {
			t.Fatalf("unexpected requires_codex field in AdminCatalog item: %+v", m)
		}
		if _, has := m["uses_codex_direct"]; has {
			t.Fatalf("unexpected uses_codex_direct field in AdminCatalog item: %+v", m)
		}
		if m["id"] == "my-custom-draw" {
			foundCustom = true
			if m["display_name"] != "我的自定义画图" || m["source"] != "custom" || m["enabled"] != true {
				t.Fatalf("unexpected custom model metadata: %+v", m)
			}
		}
	}
	if !foundCustom {
		t.Fatal("expected my-custom-draw in AdminCatalog")
	}

	// 3. GlobalEnabledModels exposes custom model with custom display name.
	exposed := catalog.GlobalEnabledModels(ctx, false)
	foundExposed := false
	for _, m := range exposed {
		if m.ID == "my-custom-draw" && m.DisplayName == "我的自定义画图" && m.Source == "custom" {
			foundExposed = true
		}
	}
	if !foundExposed {
		t.Fatalf("expected my-custom-draw in GlobalEnabledModels, got %+v", exposed)
	}

	// 4. Custom model works in IsImageModel, IsModelAllowed, and resolveImageSpec (with group upscale).
	if !ai.IsImageModel("my-custom-draw") {
		t.Fatal("expected IsImageModel(my-custom-draw) == true")
	}
	if !catalog.IsModelAllowed(ctx, webOnlyUser, "my-custom-draw") {
		t.Fatal("expected enabled custom model my-custom-draw allowed")
	}
	if catalog.IsModelAllowed(ctx, webOnlyUser, "disabled-custom-model") {
		t.Fatal("expected unenabled custom model disabled-custom-model blocked under strict allowlist")
	}
	spec, ok := ai.resolveImageSpec("my-custom-draw", "", "1024x1024", "upscale_2k")
	if !ok || spec.UpstreamModel != "my-custom-draw" || spec.Mode != "upscale" || spec.Resolution != "2k" || spec.RequireCodex {
		t.Fatalf("unexpected resolved spec for custom model: ok=%v spec=%+v", ok, spec)
	}
}
