package service

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func newTestRepoAndConfig(t *testing.T) (*repository.Repository, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	dbURL := "sqlite:///" + filepath.Join(dir, "test.db")
	repo, err := repository.Open(dbURL)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	cfg := &config.Config{
		APIKey:         "admin-secret",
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
		Security: config.SecuritySettings{
			SensitiveWords: []string{"forbidden_word"},
		},
	}
	return repo, cfg
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestAuthQuotaBucketsAndRefund(t *testing.T) {
	repo, cfg := newTestRepoAndConfig(t)
	auth := NewAuthService(repo, cfg.APIKey)
	ctx := context.Background()

	// Daily > Monthly must be rejected by hierarchy validation.
	_, err := auth.CreateFull(ctx, CreateKeyInput{
		Name: "invalid",
		Quota: QuotaInput{
			ImageDailyUnlimited:   boolPtr(false),
			ImageDailyQuota:       intPtr(20),
			ImageMonthlyUnlimited: boolPtr(false),
			ImageMonthlyQuota:     intPtr(10),
		},
	})
	if err == nil {
		t.Fatalf("expected hierarchy validation error when daily > monthly")
	}

	// Create valid bounded user key: daily=2, monthly=5, total=10.
	created, err := auth.CreateFull(ctx, CreateKeyInput{
		Name: "alice",
		Tier: "premium",
		Quota: QuotaInput{
			ImageDailyUnlimited:   boolPtr(false),
			ImageDailyQuota:       intPtr(2),
			ImageMonthlyUnlimited: boolPtr(false),
			ImageMonthlyQuota:     intPtr(5),
			ImageTotalUnlimited:   boolPtr(false),
			ImageTotalQuota:       intPtr(10),
		},
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	id, err := auth.Authenticate(ctx, "Bearer "+created.Key, false)
	if err != nil {
		t.Fatalf("identify: %v", err)
	}
	if id.Tier != "premium" {
		t.Fatalf("expected premium tier, got %q", id.Tier)
	}

	// Pre-deduct twice succeeds; third fails with ErrQuotaExceeded.
	if err := auth.ConsumeQuota(ctx, id, "image", 1); err != nil {
		t.Fatalf("first consume failed: %v", err)
	}
	if err := auth.ConsumeQuota(ctx, id, "image", 1); err != nil {
		t.Fatalf("second consume failed: %v", err)
	}
	if err := auth.ConsumeQuota(ctx, id, "image", 1); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded on 3rd consume, got %v", err)
	}

	// Refund 1 restores room for 1 more image.
	auth.RefundQuota(ctx, id, "image", 1)
	if err := auth.ConsumeQuota(ctx, id, "image", 1); err != nil {
		t.Fatalf("consume after refund failed: %v", err)
	}

	me, err := auth.Me(ctx, id)
	if err != nil {
		t.Fatalf("me failed: %v", err)
	}
	if me["can_use_high_resolution"] != true {
		t.Fatalf("expected premium user can_use_high_resolution=true")
	}
}

func TestCDKBatchCreateRedeemAndDelete(t *testing.T) {
	repo, cfg := newTestRepoAndConfig(t)
	auth := NewAuthService(repo, cfg.APIKey)
	cdks := NewCDKService(repo, auth)
	ctx := context.Background()

	// Create 2 single-use CDKs + 1 marketing multi-use custom CDK.
	singles, err := cdks.BatchCreate(ctx, BatchCreateCDKInput{
		Count:     2,
		UsageType: "single",
		Tier:      "premium",
		QuotaConfig: map[string]any{
			"image_daily_unlimited": false,
			"image_daily_quota":     5,
		},
	})
	if err != nil || len(singles) != 2 {
		t.Fatalf("batch create single: %v (len=%d)", err, len(singles))
	}

	multi, err := cdks.BatchCreate(ctx, BatchCreateCDKInput{
		UsageType:  "multiple",
		MaxUses:    2,
		CustomCode: "VIP2026",
		Tier:       "free",
	})
	if err != nil || len(multi) != 1 || multi[0].Code != "VIP2026" {
		t.Fatalf("create marketing cdk: %v", err)
	}

	// Redeem single CDK -> provisions a working user API key.
	res, err := cdks.Redeem(ctx, singles[0].Code, "bob")
	if err != nil {
		t.Fatalf("redeem single: %v", err)
	}
	keyStr, _ := res["key"].(string)
	if keyStr == "" {
		t.Fatalf("expected redeemed key string")
	}
	id, err := auth.Authenticate(ctx, "Bearer "+keyStr, false)
	if err != nil || id.Name != "bob" || id.Tier != "premium" {
		t.Fatalf("redeemed key identify mismatch: id=%+v err=%v", id, err)
	}

	// Re-redeeming single-use CDK must fail.
	if _, err := cdks.Redeem(ctx, singles[0].Code, "charlie"); err == nil {
		t.Fatalf("expected error re-redeeming used single CDK")
	}

	// Deleting used CDK without force must fail; with force succeeds.
	if err := cdks.Delete(ctx, singles[0].ID, false); err == nil {
		t.Fatalf("expected error deleting used CDK without force")
	}
	if err := cdks.Delete(ctx, singles[0].ID, true); err != nil {
		t.Fatalf("force delete used CDK failed: %v", err)
	}

	stats, err := cdks.Stats(ctx)
	if err != nil {
		t.Fatalf("stats failed: %v", err)
	}
	if stats["total"] != 2 || stats["active"] != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestGalleryPublishEditBlankAndModeration(t *testing.T) {
	repo, cfg := newTestRepoAndConfig(t)
	dir := t.TempDir()
	images := NewImageService(repo, cfg)
	images.root = filepath.Join(dir, "images")
	filter := NewContentFilter(cfg, nil)
	gallery := NewGalleryService(repo, images, filter, cfg)
	ctx := context.Background()

	// Create two distinct minimal valid PNG images so they get distinct content hashes.
	makePNG := func(c color.RGBA) []byte {
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		img.Set(0, 0, c)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode png: %v", err)
		}
		return buf.Bytes()
	}
	png1 := makePNG(color.RGBA{R: 200, G: 100, B: 50, A: 255})
	png2 := makePNG(color.RGBA{R: 50, G: 100, B: 200, A: 255})

	owner := Identity{ID: "u1", Name: "Alice", Role: "user"}
	admin := Identity{ID: "admin", Name: "Admin", Role: "admin"}

	// Save text-to-image & image-to-image files.
	saved1, err := images.SaveWithMeta(ctx, png1, "http://localhost", ImageSaveMeta{
		OwnerID: owner.ID, Prompt: "sunset over mountains", Model: "gpt-image-2.6", Resolution: "1k",
	})
	if err != nil {
		t.Fatalf("save rel1: %v", err)
	}
	saved2, err := images.SaveWithMeta(ctx, png2, "http://localhost", ImageSaveMeta{
		OwnerID: owner.ID, Prompt: "secret relative edit instruction", IsEdit: true, Model: "gpt-image-2.6",
	})
	if err != nil {
		t.Fatalf("save rel2: %v", err)
	}

	// Sensitive word prompt override is blocked.
	if _, err := gallery.Publish(ctx, owner, saved1.Rel, "contains FORBIDDEN_WORD here", "http://localhost"); !errors.Is(err, ErrContentBlocked) {
		t.Fatalf("expected ErrContentBlocked, got %v", err)
	}

	// Normal publish preserves prompt.
	pub1, err := gallery.Publish(ctx, owner, saved1.Rel, "", "http://localhost")
	if err != nil {
		t.Fatalf("publish rel1: %v", err)
	}
	if pub1["prompt"] != "sunset over mountains" {
		t.Fatalf("expected prompt preserved, got %v", pub1["prompt"])
	}

	// Image-to-image publish blanks prompt.
	pub2, err := gallery.Publish(ctx, owner, saved2.Rel, "should be blanked", "http://localhost")
	if err != nil {
		t.Fatalf("publish rel2: %v", err)
	}
	if pub2["prompt"] != "" {
		t.Fatalf("expected edit prompt blanked, got %q", pub2["prompt"])
	}

	// Admin hides pub1 -> normal user feed returns only pub2.
	if err := gallery.SetStatus(ctx, pub1["id"].(string), "hidden"); err != nil {
		t.Fatalf("hide pub1: %v", err)
	}
	feed, err := gallery.Feed(ctx, owner, "http://localhost", true, "", 10)
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	items := feed["items"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != pub2["id"] {
		t.Fatalf("expected 1 visible item for user, got %+v", items)
	}
	adminFeed, err := gallery.Feed(ctx, admin, "http://localhost", true, "", 10)
	if err != nil {
		t.Fatalf("admin feed: %v", err)
	}
	if len(adminFeed["items"].([]map[string]any)) != 2 {
		t.Fatalf("expected 2 items for admin with includeHidden=true")
	}
}

func TestContentFilterSensitiveWords(t *testing.T) {
	_, cfg := newTestRepoAndConfig(t)
	filter := NewContentFilter(cfg, nil)
	ctx := context.Background()

	if err := filter.Check(ctx, "a clean prompt"); err != nil {
		t.Fatalf("clean prompt should pass, got %v", err)
	}
	if err := filter.Check(ctx, "hello FORBIDDEN_WORD world"); !errors.Is(err, ErrContentBlocked) {
		t.Fatalf("expected ErrContentBlocked, got %v", err)
	}
}

func TestBackupEncryptDecryptRoundTrip(t *testing.T) {
	plain := []byte("chatgpt2api backup archive payload 1234567890")
	enc, err := encryptBackup(plain, "strong-passphrase")
	if err != nil {
		t.Fatalf("encryptBackup: %v", err)
	}
	if bytes.Equal(plain, enc) {
		t.Fatalf("ciphertext should differ from plaintext")
	}
	dec, err := decryptBackup(enc, "strong-passphrase")
	if err != nil {
		t.Fatalf("decryptBackup: %v", err)
	}
	if !bytes.Equal(plain, dec) {
		t.Fatalf("round-trip mismatch")
	}
	if _, err := decryptBackup(enc, "wrong-passphrase"); err == nil {
		t.Fatalf("expected error decrypting with wrong passphrase")
	}
}

func TestImageModelSpecStrictNoDowngrade(t *testing.T) {
	base := "gpt-image-2.6"

	native2k, ok := ParseImageModelSpec(base, "gpt-image-2.6-2k", "")
	if !ok || native2k.Mode != "native" || native2k.Resolution != "2k" || native2k.AllowDowngrade || !native2k.RequirePremium || !native2k.RequireCodex {
		t.Fatalf("unexpected native 2k spec: ok=%v spec=%+v", ok, native2k)
	}

	native4k, ok := ParseImageModelSpec(base, "gpt-image-2.6-4k", "")
	if !ok || native4k.Mode != "native" || native4k.Resolution != "4k" || native4k.AllowDowngrade || !native4k.RequirePremium || !native4k.RequireCodex {
		t.Fatalf("unexpected native 4k spec: ok=%v spec=%+v", ok, native4k)
	}

	up2k, ok := ParseImageModelSpec(base, "gpt-image-2.6-2k-upscale", "")
	if !ok || up2k.Mode != "upscale" || up2k.Resolution != "2k" || up2k.AllowDowngrade {
		t.Fatalf("unexpected upscale 2k spec: ok=%v spec=%+v", ok, up2k)
	}

	up4k, ok := ParseImageModelSpec(base, "gpt-image-2.6-4k-upscale", "")
	if !ok || up4k.Mode != "upscale" || up4k.Resolution != "4k" || up4k.AllowDowngrade {
		t.Fatalf("unexpected upscale 4k spec: ok=%v spec=%+v", ok, up4k)
	}

	std, ok := ParseImageModelSpec(base, "gpt-image-2.6", "")
	if !ok || std.Mode != "standard" || std.Resolution != "1k" {
		t.Fatalf("unexpected standard spec: ok=%v spec=%+v", ok, std)
	}
}
