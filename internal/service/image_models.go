package service

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ImageModelSpec describes how an image model ID maps to upstream generation and optional super-resolution.
//
// Canonical model IDs derived from base (e.g. "gpt-image-2.6"):
//   - "<base>"               : standard 1K generation (Web or Codex)
//   - "<base>-2k"            : native 2K via Codex high-res route (STRICT: never silently downgrades to 1K)
//   - "<base>-4k"            : native 4K via Codex high-res route (STRICT: never silently downgrades to 1K)
//   - "<base>-2k-upscale"    : standard 1K generation followed by configured Super-Resolution engine to 2K
//   - "<base>-4k-upscale"    : standard 1K generation followed by configured Super-Resolution engine to 4K
//
// Optional plan/route prefixes are also accepted: "codex-<id>", "plus-<id>", "team-<id>", "pro-<id>".
type ImageModelSpec struct {
	ModelID         string
	BaseModel       string
	Mode            string // "standard" | "native" | "upscale"
	Resolution      string // "1k" | "2k" | "4k"
	RequireCodex    bool
	PinnedPlan      string // "" | "plus" | "team" | "pro"
	AllowDowngrade  bool
	RequirePremium  bool
}

// ImageModelIDs returns the canonical image model IDs exposed in /v1/models.
func ImageModelIDs(base string) []ImageModelSpec {
	if base == "" {
		base = "gpt-image-2.6"
	}
	return []ImageModelSpec{
		{ModelID: base, BaseModel: base, Mode: "standard", Resolution: "1k", AllowDowngrade: true},
		{ModelID: base + "-2k", BaseModel: base, Mode: "native", Resolution: "2k", RequireCodex: true, AllowDowngrade: false, RequirePremium: true},
		{ModelID: base + "-4k", BaseModel: base, Mode: "native", Resolution: "4k", RequireCodex: true, AllowDowngrade: false, RequirePremium: true},
		{ModelID: base + "-2k-upscale", BaseModel: base, Mode: "upscale", Resolution: "2k", AllowDowngrade: false},
		{ModelID: base + "-4k-upscale", BaseModel: base, Mode: "upscale", Resolution: "4k", AllowDowngrade: false},
	}
}

// ParseImageModelSpec resolves a requested model ID (and optional resolution hint) into an ImageModelSpec.
func ParseImageModelSpec(base string, model string, resolutionHint string) (ImageModelSpec, bool) {
	if base == "" {
		base = "gpt-image-2.6"
	}
	raw := strings.TrimSpace(model)
	if raw == "" || strings.EqualFold(raw, "auto") {
		raw = base
	}
	lower := strings.ToLower(raw)
	baseLower := strings.ToLower(base)

	spec := ImageModelSpec{
		ModelID:        raw,
		BaseModel:      base,
		Mode:           "standard",
		Resolution:     "1k",
		AllowDowngrade: true,
	}

	rest := lower
	for _, prefix := range []struct {
		p     string
		plan  string
		codex bool
	}{
		{"plus-codex-", "plus", true},
		{"team-codex-", "team", true},
		{"pro-codex-", "pro", true},
		{"codex-", "", true},
		{"plus-", "plus", false},
		{"team-", "team", false},
		{"pro-", "pro", false},
	} {
		if strings.HasPrefix(rest, prefix.p) {
			rest = strings.TrimPrefix(rest, prefix.p)
			if prefix.plan != "" {
				spec.PinnedPlan = prefix.plan
			}
			if prefix.codex {
				spec.RequireCodex = true
			}
			break
		}
	}

	if !strings.HasPrefix(rest, baseLower) {
		return ImageModelSpec{}, false
	}
	suffix := strings.TrimPrefix(rest, baseLower)
	switch suffix {
	case "", "-1k":
		// Check optional resolution parameter only when base model was chosen
		switch strings.ToLower(strings.TrimSpace(resolutionHint)) {
		case "2k":
			spec.Mode = "native"
			spec.Resolution = "2k"
			spec.RequireCodex = true
			spec.AllowDowngrade = false
			spec.RequirePremium = true
		case "4k":
			spec.Mode = "native"
			spec.Resolution = "4k"
			spec.RequireCodex = true
			spec.AllowDowngrade = false
			spec.RequirePremium = true
		case "2k-upscale", "2k_upscale", "upscale-2k":
			spec.Mode = "upscale"
			spec.Resolution = "2k"
			spec.AllowDowngrade = false
		case "4k-upscale", "4k_upscale", "upscale-4k":
			spec.Mode = "upscale"
			spec.Resolution = "4k"
			spec.AllowDowngrade = false
		}
	case "-2k", "-native-2k", "-2k-native":
		spec.Mode = "native"
		spec.Resolution = "2k"
		spec.RequireCodex = true
		spec.AllowDowngrade = false
		spec.RequirePremium = true
	case "-4k", "-native-4k", "-4k-native":
		spec.Mode = "native"
		spec.Resolution = "4k"
		spec.RequireCodex = true
		spec.AllowDowngrade = false
		spec.RequirePremium = true
	case "-2k-upscale", "-upscale-2k", "-2k-sr", "-sr-2k":
		spec.Mode = "upscale"
		spec.Resolution = "2k"
		spec.AllowDowngrade = false
	case "-4k-upscale", "-upscale-4k", "-4k-sr", "-sr-4k":
		spec.Mode = "upscale"
		spec.Resolution = "4k"
		spec.AllowDowngrade = false
	default:
		return ImageModelSpec{}, false
	}

	if spec.RequireCodex {
		spec.AllowDowngrade = false
	}
	return spec, true
}

// TargetDimensions computes exact target width x height for a resolution tier ("1k", "2k", "4k")
// preserving the requested size / aspect ratio.
func TargetDimensions(resolution string, size string, sourceWidth int, sourceHeight int) (int, int) {
	aspect := canonicalAspectRatio(size, sourceWidth, sourceHeight)
	res := strings.ToLower(strings.TrimSpace(resolution))
	switch res {
	case "4k":
		switch aspect {
		case "16:9":
			return 3840, 2160
		case "9:16":
			return 2160, 3840
		case "4:3":
			return 3840, 2880
		case "3:4":
			return 2880, 3840
		case "3:2":
			return 3840, 2560
		case "2:3":
			return 2560, 3840
		default:
			return 4096, 4096
		}
	case "2k":
		switch aspect {
		case "16:9":
			return 2560, 1440
		case "9:16":
			return 1440, 2560
		case "4:3":
			return 2048, 1536
		case "3:4":
			return 1536, 2048
		case "3:2":
			return 2048, 1366
		case "2:3":
			return 1366, 2048
		default:
			return 2048, 2048
		}
	default:
		switch aspect {
		case "16:9":
			return 1536, 864
		case "9:16":
			return 864, 1536
		case "4:3":
			return 1344, 1008
		case "3:4":
			return 1008, 1344
		case "3:2":
			return 1536, 1024
		case "2:3":
			return 1024, 1536
		default:
			return 1024, 1024
		}
	}
}

func CodexSizeForRequest(spec ImageModelSpec, size string) string {
	w, h := TargetDimensions(spec.Resolution, size, 0, 0)
	return fmt.Sprintf("%dx%d", w, h)
}

func canonicalAspectRatio(size string, sourceW int, sourceH int) string {
	s := strings.ToLower(strings.TrimSpace(size))
	switch s {
	case "1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3":
		return s
	}
	w, h := sourceW, sourceH
	if parts := strings.Split(s, "x"); len(parts) == 2 {
		if pw, err1 := strconv.Atoi(strings.TrimSpace(parts[0])); err1 == nil && pw > 0 {
			if ph, err2 := strconv.Atoi(strings.TrimSpace(parts[1])); err2 == nil && ph > 0 {
				w, h = pw, ph
			}
		}
	}
	if w <= 0 || h <= 0 {
		return "1:1"
	}
	ratio := float64(w) / float64(h)
	options := []struct {
		label string
		value float64
	}{
		{"1:1", 1},
		{"4:3", 4.0 / 3},
		{"3:4", 3.0 / 4},
		{"3:2", 3.0 / 2},
		{"2:3", 2.0 / 3},
		{"16:9", 16.0 / 9},
		{"9:16", 9.0 / 16},
	}
	best, bestDiff := "1:1", math.MaxFloat64
	for _, option := range options {
		diff := math.Abs(math.Log(ratio / option.value))
		if diff < bestDiff {
			best, bestDiff = option.label, diff
		}
	}
	return best
}
