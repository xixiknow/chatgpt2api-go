package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestNewEndpointsSmoke(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	repo, err := repository.Open("sqlite:///" + filepath.Join(dir, "smoke.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer repo.Close()

	cfg := &config.Config{
		APIKey:         "smoke-admin",
		Version:        "1.0.0-test",
		ImageModelName: "gpt-image-2.6-sunburst",
		ModelCatalog: config.ModelCatalogSettings{
			RemoteURL:       "",
			HashURL:         "",
			StrictAllowlist: true,
		},
		Image: config.ImageSettings{
			RetentionDays:            30,
			CleanupProtectGallery:    true,
			CleanupProtectUserImages: true,
			Upscale: config.UpscaleSettings{
				Engine:          "builtin",
				FallbackBuiltin: true,
				BuiltinSharpen:  0.5,
			},
		},
	}

	proxyService := service.NewProxyService(cfg)
	logService := service.NewLogService(repo)
	authService := service.NewAuthService(repo, cfg.APIKey)
	accountService := service.NewAccountService(repo, proxyService)
	catalogService := service.NewCatalogService(accountService, proxyService, cfg)
	catalogService.SetRegistryCacheDir(t.TempDir())
	upscaleService := service.NewUpscaleService(cfg, proxyService)
	imageService := service.NewImageService(repo, cfg)
	imageService.SetUpscaler(upscaleService)
	filter := service.NewContentFilter(cfg, proxyService)
	aiService := service.NewAIService(accountService, catalogService, imageService, logService, proxyService, cfg)
	aiService.SetUpscaler(upscaleService)
	aiService.SetContentFilter(filter)
	galleryService := service.NewGalleryService(repo, imageService, filter, cfg)
	cdkService := service.NewCDKService(repo, authService)
	registerService := service.NewRegisterService(repo, accountService, proxyService, logService)

	systemHandler := NewSystemHandler(cfg, proxyService)
	systemHandler.SetUpscaler(upscaleService)
	systemHandler.SetCatalog(catalogService)
	aiHandler := NewAIHandler(aiService, logService)
	aiHandler.SetAuth(authService)
	authHandler := NewAuthHandler(authService, cfg.Version)
	cdkHandler := NewCDKHandler(cdkService)
	galleryHandler := NewGalleryHandler(galleryService)
	registerHandler := NewRegisterHandler(registerService, authService)

	engine := gin.New()
	systemHandler.RegisterVersion(engine)
	cdkHandler.RegisterPublic(engine)
	identity := Identity(authService)
	api := engine.Group("/api", identity)
	authHandler.RegisterUserRoutes(api)
	galleryHandler.RegisterUserRoutes(api)

	admin := engine.Group("/api", identity, Admin)
	authHandler.RegisterRoutes(admin)
	systemHandler.RegisterRoutes(admin)
	cdkHandler.RegisterRoutes(admin)
	galleryHandler.RegisterAdminRoutes(admin)
	registerHandler.RegisterRoutes(admin)

	v1 := engine.Group("/v1", identity)
	NewCatalogHandler(catalogService, cfg).RegisterRoutes(v1)
	aiHandler.RegisterRoutes(v1)

	doJSON := func(method, path, bearer string, body any) (int, map[string]any) {
		t.Helper()
		var r *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		} else {
			r = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, r)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	// 1. /version
	code, ver := doJSON(http.MethodGet, "/version", "", nil)
	if code != 200 || ver["version"] != "1.0.0-test" {
		t.Fatalf("/version failed: %d %+v", code, ver)
	}

	// 2. /v1/models exposes only clean enabled standard image models (no legacy gpt-image-2.6 or text models)
	code, modelsResp := doJSON(http.MethodGet, "/v1/models", "smoke-admin", nil)
	if code != 200 {
		t.Fatalf("/v1/models failed: %d %+v", code, modelsResp)
	}
	wantModels := map[string]bool{
		"gpt-image-2":            false,
		"gpt-image-2.5-flare":    false,
		"gpt-image-2.5-sunburst": false,
		"gpt-image-2.6-flare":    false,
		"gpt-image-2.6-sunburst": false,
	}
	dataList := modelsResp["data"].([]any)
	if len(dataList) != len(wantModels) {
		t.Fatalf("expected %d default image models, got %d: %+v", len(wantModels), len(dataList), dataList)
	}
	for _, raw := range dataList {
		m := raw.(map[string]any)
		id, _ := m["id"].(string)
		if m["type"] != "image" {
			t.Fatalf("expected only image models in /v1/models, got non-image %q: %+v", id, m)
		}
		if _, ok := wantModels[id]; !ok {
			t.Fatalf("unexpected model %q in default /v1/models", id)
		}
		wantModels[id] = true
	}
	for id, found := range wantModels {
		if !found {
			t.Fatalf("missing image model %q in /v1/models", id)
		}
	}

	// 2b. /api/models/catalog + group binding + strict allowlist rejection
	code, catalogResp := doJSON(http.MethodGet, "/api/models/catalog", "smoke-admin", nil)
	if code != 200 || len(catalogResp["models"].([]any)) < 7 {
		t.Fatalf("/api/models/catalog failed: %d %+v", code, catalogResp)
	}
	code, groupResp := doJSON(http.MethodPost, "/api/auth/groups", "smoke-admin", map[string]any{
		"name":       "超分2K组",
		"image_mode": "upscale_2k",
		"models":     []string{"gpt-image-2.6-sunburst"},
	})
	if code != 200 {
		t.Fatalf("create group failed: %d %+v", code, groupResp)
	}
	groupID := groupResp["item"].(map[string]any)["id"].(string)
	code, createdKey := doJSON(http.MethodPost, "/api/auth/users", "smoke-admin", map[string]any{
		"name":     "sub2api-2k",
		"key":      "smoke-group-2k-key",
		"group_id": groupID,
		"plan":     []string{"plus"},
		"route":    []string{"codex"},
	})
	if code != 200 {
		t.Fatalf("create grouped key failed: %d %+v", code, createdKey)
	}
	code, groupModels := doJSON(http.MethodGet, "/v1/models", "smoke-group-2k-key", nil)
	if code != 200 || len(groupModels["data"].([]any)) != 1 {
		t.Fatalf("expected 1 model for grouped key, got %d %+v", code, groupModels)
	}
	// Requesting an unenabled model returns 400 model_not_enabled
	code, blockedResp := doJSON(http.MethodPost, "/v1/images/generations", "smoke-group-2k-key", map[string]any{
		"model":  "gpt-image-1",
		"prompt": "a red apple",
	})
	errObj, _ := blockedResp["error"].(map[string]any)
	if code != 400 || errObj["code"] != "model_not_enabled" {
		t.Fatalf("expected 400 model_not_enabled, got %d %+v", code, blockedResp)
	}

	// 3. /api/upscale/test runs real 2K built-in upscaling
	code, upRes := doJSON(http.MethodPost, "/api/upscale/test", "smoke-admin", map[string]any{"target": "2k"})
	resultObj, _ := upRes["result"].(map[string]any)
	if code != 200 || resultObj["ok"] != true || resultObj["engine"] != "builtin" || resultObj["output_size"] != "2048x2048" {
		t.Fatalf("/api/upscale/test failed: %d %+v", code, upRes)
	}

	// 4. CDK batch-create -> public redeem -> /api/auth/me as redeemed user
	code, created := doJSON(http.MethodPost, "/api/cdk/batch-create", "smoke-admin", map[string]any{
		"count":        1,
		"usage_type":   "single",
		"account_tier": "premium",
		"quota_config": map[string]any{
			"image_daily_unlimited": false,
			"image_daily_quota":     3,
		},
	})
	if code != 200 {
		t.Fatalf("/api/cdk/batch-create failed: %d %+v", code, created)
	}
	cdkCode := created["items"].([]any)[0].(map[string]any)["code"].(string)

	code, redeemed := doJSON(http.MethodPost, "/api/cdk/redeem", "", map[string]any{"code": cdkCode, "user_name": "tester"})
	if code != 200 || redeemed["key"] == "" {
		t.Fatalf("/api/cdk/redeem failed: %d %+v", code, redeemed)
	}
	userKey := redeemed["key"].(string)

	code, me := doJSON(http.MethodGet, "/api/auth/me", userKey, nil)
	if code != 200 || me["account_tier"] != "premium" || me["can_use_high_resolution"] != true {
		t.Fatalf("/api/auth/me failed: %d %+v", code, me)
	}
	quotas := me["quotas"].(map[string]any)
	imgDaily := quotas["image_daily"].(map[string]any)
	if imgDaily["unlimited"] != false || int(imgDaily["quota"].(float64)) != 3 {
		t.Fatalf("expected redeemed bounded daily quota=3, got %+v", imgDaily)
	}

	// 5. /api/gallery/feed & /api/register
	code, gal := doJSON(http.MethodGet, "/api/gallery/feed", userKey, nil)
	if code != 200 || gal["items"] == nil {
		t.Fatalf("/api/gallery/feed failed: %d %+v", code, gal)
	}
	code, reg := doJSON(http.MethodGet, "/api/register", "smoke-admin", nil)
	if code != 200 || reg["running"] != false {
		t.Fatalf("/api/register failed: %d %+v", code, reg)
	}
}
