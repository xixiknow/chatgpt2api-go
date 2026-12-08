package service

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
)

func TestParseImageModelSpec(t *testing.T) {
	cases := []struct {
		model        string
		wantOK       bool
		wantMode     string
		wantRes      string
		wantCodex    bool
		wantPlan     string
		wantUpstream string
	}{
		{"gpt-image-2.6", true, "standard", "1k", false, "", ""},
		{"gpt-image-2.6-2k", true, "native", "2k", true, "", ""},
		{"gpt-image-2.6-4k", true, "native", "4k", true, "", ""},
		{"gpt-image-2.6-2k-upscale", true, "upscale", "2k", false, "", ""},
		{"gpt-image-2.6-4k-upscale", true, "upscale", "4k", false, "", ""},
		{"pro-gpt-image-2.6-4k", true, "native", "4k", true, "pro", ""},
		{"plus-codex-gpt-image-2.6", true, "standard", "1k", true, "plus", ""},
		{"gpt-image-1", true, "standard", "1k", false, "", "gpt-image-1"},
		{"gpt-image-1.5", true, "standard", "1k", false, "", "gpt-image-1.5"},
		{"gpt-image-2", true, "standard", "1k", false, "", "gpt-image-2"},
		{"gpt-image-2.5-flare", true, "standard", "1k", false, "", "gpt-image-2.5-flare"},
		{"gpt-image-2.5-sunburst", true, "standard", "1k", false, "", "gpt-image-2.5-sunburst"},
		{"gpt-image-2.6-flare", true, "standard", "1k", false, "", "gpt-image-2.6-flare"},
		{"gpt-image-2.6-sunburst", true, "standard", "1k", false, "", "gpt-image-2.6-sunburst"},
		{"gpt-image-2.6-sunburst-2k", true, "native", "2k", true, "", "gpt-image-2.6-sunburst"},
		{"gpt-image-2.5-flare-4k-upscale", true, "upscale", "4k", false, "", "gpt-image-2.5-flare"},
		{"gpt-4o", false, "", "", false, "", ""},
	}
	for _, tc := range cases {
		spec, ok := ParseImageModelSpec("gpt-image-2.6", tc.model, "")
		if ok != tc.wantOK {
			t.Fatalf("model=%s: ok=%v want=%v", tc.model, ok, tc.wantOK)
		}
		if !ok {
			continue
		}
		if spec.Mode != tc.wantMode || spec.Resolution != tc.wantRes || spec.RequireCodex != tc.wantCodex || spec.PinnedPlan != tc.wantPlan || spec.UpstreamModel != tc.wantUpstream {
			t.Fatalf("model=%s: got %+v", tc.model, spec)
		}
		if spec.Mode == "native" && spec.AllowDowngrade {
			t.Fatalf("model=%s: native high-res must never allow downgrade", tc.model)
		}
	}
}

func TestUpscaleBuiltin2KAnd4K(t *testing.T) {
	cfg := &config.Config{
		Image: config.ImageSettings{
			Upscale: config.UpscaleSettings{
				Engine:         "builtin",
				BuiltinSharpen: 0.65,
			},
		},
	}
	svc := NewUpscaleService(cfg, nil)
	src := image.NewNRGBA(image.Rect(0, 0, 128, 72)) // 16:9
	for y := 0; y < 72; y++ {
		for x := 0; x < 128; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 2), G: uint8(y * 3), B: 128, A: 255})
		}
	}
	buf := bytes.NewBuffer(nil)
	if err := png.Encode(buf, src); err != nil {
		t.Fatal(err)
	}
	res2k, err := svc.Upscale(context.Background(), buf.Bytes(), "2k", "16:9")
	if err != nil {
		t.Fatalf("2k upscale failed: %v", err)
	}
	if res2k.OutputWidth != 2560 || res2k.OutputHeight != 1440 || res2k.EngineUsed != "builtin" {
		t.Fatalf("unexpected 2k output: %+v", res2k)
	}
	res4k, err := svc.Upscale(context.Background(), buf.Bytes(), "4k", "16:9")
	if err != nil {
		t.Fatalf("4k upscale failed: %v", err)
	}
	if res4k.OutputWidth != 3840 || res4k.OutputHeight != 2160 {
		t.Fatalf("unexpected 4k output: %+v", res4k)
	}
}
