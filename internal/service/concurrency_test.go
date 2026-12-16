package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func makeTestJWT(email string, plan string, exp time.Time) string {
	payload, _ := json.Marshal(map[string]any{
		"client_id": codexClientID,
		"exp":       float64(exp.Unix()),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  plan,
			"chatgpt_account_id": "acc-" + email,
		},
		"https://api.openai.com/profile": map[string]any{
			"email": email,
		},
	})
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func makeTinyPNG(t *testing.T, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: seed, G: seed + 17, B: seed + 53, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// TestHighConcurrency1000ImagePipeline exercises 1000 simultaneous requests across the full local
// auth -> quota -> callLog -> account slot acquire -> image save -> release -> log flush pipeline.
func TestHighConcurrency1000ImagePipeline(t *testing.T) {
	dir := t.TempDir()
	repo, err := repository.Open("sqlite:///" + filepath.Join(dir, "conc1000.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	cfg := &config.Config{
		APIKey:         "admin-secret",
		ImageModelName: "gpt-image-2.6-sunburst",
		Image: config.ImageSettings{
			AccountConcurrency:  3,
			AccountRetries:      2,
			MaxConcurrency:      1000,
			PreflightQuotaCheck: false,
			Storage:             config.ImageStorage{Mode: "local"},
		},
	}

	proxy := NewProxyService(cfg)
	logs := NewLogService(repo)
	t.Cleanup(logs.Close)
	auth := NewAuthService(repo, cfg.APIKey)
	t.Cleanup(auth.Close)
	accounts := NewAccountService(repo, proxy)
	images := NewImageService(repo, cfg)
	images.root = filepath.Join(dir, "images")

	ctx := context.Background()

	// Seed 400 Codex accounts (400 * 3 = 1200 concurrent slots).
	exp := time.Now().Add(48 * time.Hour)
	seedAccounts := make([]repository.Account, 0, 400)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	for i := 0; i < 400; i++ {
		email := fmt.Sprintf("user%03d@example.com", i)
		e := email
		seedAccounts = append(seedAccounts, repository.Account{
			AccessToken: makeTestJWT(email, "plus", exp),
			Email:       &e,
			AccountID:   fmt.Sprintf("acc-%03d", i),
			Type:        "plus",
			IsCodex:     true,
			Status:      "正常",
			Quota:       10,
			Remaining:   10,
			CreatedAt:   nowStr,
		})
	}
	if _, _, err := repo.SaveAccounts(ctx, seedAccounts); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}

	// Create 10 bounded user API keys, each with daily quota 100 (total 1000).
	const keyCount = 10
	const perKeyQuota = 100
	const totalRequests = keyCount * perKeyQuota
	userKeys := make([]string, 0, keyCount)
	for i := 0; i < keyCount; i++ {
		created, err := auth.CreateFull(ctx, CreateKeyInput{
			Name:  fmt.Sprintf("load-user-%02d", i),
			Tier:  "premium",
			Plan:  []string{"plus"},
			Route: []string{"codex"},
			Quota: QuotaInput{
				ImageDailyUnlimited: boolPtr(false),
				ImageDailyQuota:     intPtr(perKeyQuota),
			},
		})
		if err != nil {
			t.Fatalf("create key %d: %v", i, err)
		}
		userKeys = append(userKeys, created.Key)
	}

	samplePNG := makeTinyPNG(t, 42)
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64
	var firstErrMu sync.Mutex
	var firstErr error
	var usedMu sync.Mutex
	usedEmails := map[string]int{}

	started := time.Now()
	for i := 0; i < totalRequests; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate

			key := userKeys[idx%keyCount]
			ident, err := auth.Authenticate(ctx, "Bearer "+key, true)
			if err != nil {
				errCount.Add(1)
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("auth %d: %w", idx, err)
				}
				firstErrMu.Unlock()
				return
			}
			if err := auth.ConsumeQuota(ctx, ident, "image", 1); err != nil {
				errCount.Add(1)
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("consume %d: %w", idx, err)
				}
				firstErrMu.Unlock()
				return
			}
			callLog := logs.NewCallLog(ident, "/v1/images/generations", "gpt-image-2.6-sunburst", "文生图", "prompt", time.Now())
			acc, err := accounts.ImageAccount(ctx, []string{"codex"}, []string{"plus"})
			if err != nil {
				errCount.Add(1)
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("acquire %d: %w", idx, err)
				}
				firstErrMu.Unlock()
				return
			}
			email := *acc.Email
			callLog.Add("已选择上游账号", map[string]any{"account_email": email})
			callLog.Add("请求 Codex 图片生成", map[string]any{"position": 0})

			// Simulate upstream image generation overlap so slots are genuinely held concurrently.
			time.Sleep(15 * time.Millisecond)

			callLog.Add("Codex 图片生成完成", map[string]any{"position": 0})
			if _, err := images.SaveWithMeta(ctx, samplePNG, "http://localhost", ImageSaveMeta{
				OwnerID: ident.ID, Prompt: "prompt", Model: "gpt-image-2.6-sunburst", Resolution: "1k",
			}); err != nil {
				accounts.ReleaseImageAccountByEmail(ctx, email, false)
				errCount.Add(1)
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("save image %d: %w", idx, err)
				}
				firstErrMu.Unlock()
				return
			}
			accounts.ReleaseImageAccountByEmail(ctx, email, true)
			callLog.Save("调用完成", "success", map[string]any{"account_email": email})

			usedMu.Lock()
			usedEmails[email]++
			usedMu.Unlock()
		}(i)
	}

	close(startGate)
	wg.Wait()
	elapsed := time.Since(started)

	if errCount.Load() > 0 {
		t.Fatalf("1000-concurrency pipeline had %d errors; first error: %v", errCount.Load(), firstErr)
	}
	t.Logf("1000 concurrent image pipeline requests succeeded in %s using %d distinct accounts", elapsed, len(usedEmails))

	// Must spread across > 300 accounts (proving the old Limit(100) bottleneck is gone).
	if len(usedEmails) < 300 {
		t.Fatalf("expected load spread across >=300 accounts, got only %d", len(usedEmails))
	}

	// Verify exact inflight cleanup and quota deduction.
	summary, err := accounts.Summary(ctx)
	if err != nil {
		t.Fatalf("account summary: %v", err)
	}
	if summary["inflight"] != 0 {
		t.Fatalf("expected 0 inflight after completion, got %d", summary["inflight"])
	}

	// Every key should now be exhausted at exactly 100/100.
	for i, key := range userKeys {
		ident, err := auth.Authenticate(ctx, "Bearer "+key, false)
		if err != nil {
			t.Fatalf("re-auth key %d: %v", i, err)
		}
		if err := auth.ConsumeQuota(ctx, ident, "image", 1); !errors.Is(err, ErrQuotaExceeded) {
			t.Fatalf("expected ErrQuotaExceeded for key %d after 100 uses, got %v", i, err)
		}
	}

	// Flush async logs and touches and verify all 1000 logs persisted.
	logs.Flush()
	auth.FlushTouches()
	_, totalLogs, err := logs.List(ctx, "", "", 1, 10)
	if err != nil {
		t.Fatalf("list logs: %v", err)
	}
	if totalLogs != totalRequests {
		t.Fatalf("expected %d persisted logs, got %d", totalRequests, totalLogs)
	}
}

// TestImageSlotWakeupOnRelease verifies waiters wake immediately upon slot release instead of sleeping 1s.
func TestImageSlotWakeupOnRelease(t *testing.T) {
	repo, cfg := newTestRepoAndConfig(t)
	cfg.Image.AccountConcurrency = 1
	cfg.Image.PreflightQuotaCheck = false
	accounts := NewAccountService(repo, NewProxyService(cfg))
	ctx := context.Background()

	email := "slot@example.com"
	exp := time.Now().Add(48 * time.Hour)
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{
		AccessToken: makeTestJWT(email, "plus", exp),
		Email:       &email,
		AccountID:   "acc-slot",
		Type:        "plus",
		IsCodex:     true,
		Status:      "正常",
		Quota:       5,
		Remaining:   5,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}}); err != nil {
		t.Fatalf("save account: %v", err)
	}

	first, err := accounts.ImageAccount(ctx, []string{"codex"}, nil)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	go func() {
		time.Sleep(80 * time.Millisecond)
		accounts.ReleaseImageAccountByEmail(ctx, *first.Email, true)
	}()

	waitStarted := time.Now()
	second, err := accounts.ImageAccount(ctx, []string{"codex"}, nil)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	elapsed := time.Since(waitStarted)
	accounts.ReleaseImageAccountByEmail(ctx, *second.Email, true)

	if elapsed > 400*time.Millisecond {
		t.Fatalf("expected fast slot wake-up (<400ms), waited %s", elapsed)
	}
}

func TestGlobalImageConcurrencyLimit(t *testing.T) {
	cfg := &config.Config{Image: config.ImageSettings{MaxConcurrency: 2}}
	ai := &AIService{config: cfg}

	rel1, err := ai.tryAcquireImageConcurrency(1)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	rel2, err := ai.tryAcquireImageConcurrency(1)
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	_, err = ai.tryAcquireImageConcurrency(1)
	var imgErr *ImageError
	if !errors.As(err, &imgErr) || imgErr.Status != http.StatusTooManyRequests || imgErr.Code != "concurrency_limit_exceeded" {
		t.Fatalf("expected 429 concurrency_limit_exceeded, got %v", err)
	}
	rel1()
	rel3, err := ai.tryAcquireImageConcurrency(1)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	rel2()
	rel3()
	if ai.ActiveImageSlots() != 0 {
		t.Fatalf("expected 0 active slots, got %d", ai.ActiveImageSlots())
	}
}

func TestUpscaleBuiltinBoundedConcurrency(t *testing.T) {
	cfg := &config.Config{
		Image: config.ImageSettings{
			Upscale: config.UpscaleSettings{
				Engine:          "builtin",
				FallbackBuiltin: true,
				BuiltinSharpen:  0.5,
				MaxConcurrency:  2,
			},
		},
	}
	svc := NewUpscaleService(cfg, nil)
	src := makeTinyPNG(t, 9)

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.Upscale(context.Background(), src, "2k", "1:1")
			if err != nil {
				errs <- err
				return
			}
			if res.OutputWidth != 2048 || res.OutputHeight != 2048 || len(res.Data) == 0 {
				errs <- fmt.Errorf("unexpected upscale output: %dx%d (%d bytes)", res.OutputWidth, res.OutputHeight, len(res.Data))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent upscale failed: %v", err)
	}
}
