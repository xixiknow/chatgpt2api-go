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
		ImageModelName: "gpt-image-2.6",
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
	upscaleService := service.NewUpscaleService(cfg, proxyService)
	imageService := service.NewImageService(repo, cfg)
	imageService.SetUpscaler(upscaleService)
	filter := service.NewContentFilter(cfg, proxyService)
	galleryService := service.NewGalleryService(repo, imageService, filter, cfg)
	cdkService := service.NewCDKService(repo, authService)
	registerService := service.NewRegisterService(repo, accountService, proxyService, logService)

	systemHandler := NewSystemHandler(cfg, proxyService)
	systemHandler.SetUpscaler(upscaleService)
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

	// 2. /v1/models exposes all 5 canonical image models (1K, native 2K/4K, upscale 2K/4K)
	code, modelsResp := doJSON(http.MethodGet, "/v1/models", "smoke-admin", nil)
	if code != 200 {
		t.Fatalf("/v1/models failed: %d %+v", code, modelsResp)
	}
	wantModels := map[string]bool{
		"gpt-image-2.6":            false,
		"gpt-image-2.6-2k":         false,
		"gpt-image-2.6-4k":         false,
		"gpt-image-2.6-2k-upscale": false,
		"gpt-image-2.6-4k-upscale": false,
	}
	for _, raw := range modelsResp["data"].([]any) {
		m := raw.(map[string]any)
		id, _ := m["id"].(string)
		if _, ok := wantModels[id]; ok {
			wantModels[id] = true
		}
	}
	for id, found := range wantModels {
		if !found {
			t.Fatalf("missing image model %q in /v1/models", id)
		}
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
