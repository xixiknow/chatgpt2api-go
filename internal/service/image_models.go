package service

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ImageModelSpec describes how an image model ID maps to upstream generation and optional super-resolution.
//
// Supported image models include:
//   - Standard OpenAI / Codex GPT Image family (aligned with sub2api-terra):
//     gpt-image-1, gpt-image-1.5, gpt-image-2,
//     gpt-image-2.5-flare, gpt-image-2.5-sunburst,
//     gpt-image-2.6-flare, gpt-image-2.6-sunburst
//   - Canonical resolution/upscale variants derived from configured base (e.g. "gpt-image-2.6"):
//     "<base>", "<base>-2k", "<base>-4k", "<base>-2k-upscale", "<base>-4k-upscale"
//
// Optional plan/route prefixes are also accepted: "codex-<id>", "plus-<id>", "team-<id>", "pro-<id>".
type ImageModelSpec struct {
	ModelID        string
	BaseModel      string
	UpstreamModel  string // concrete upstream image model ID when explicitly requested (e.g. "gpt-image-2.6-sunburst")
	DisplayName    string
	Created        int64
	Mode           string // "standard" | "native" | "upscale"
	Resolution     string // "1k" | "2k" | "4k"
	RequireCodex   bool
	PinnedPlan     string // "" | "plus" | "team" | "pro"
	AllowDowngrade bool
	RequirePremium bool
}

// IsGPTImageGenerationModel identifies the GPT native image-generation model family (aligned with sub2api-terra).
func IsGPTImageGenerationModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gpt-image-")
}

// DefaultImageModels returns the built-in OpenAI/Codex GPT Image models aligned with sub2api-terra.
func DefaultImageModels() []ImageModelSpec {
	return []ImageModelSpec{
		{ModelID: "gpt-image-1", BaseModel: "gpt-image-1", UpstreamModel: "gpt-image-1", DisplayName: "GPT Image 1", Created: 1733875200, Mode: "standard", Resolution: "1k", AllowDowngrade: true},
		{ModelID: "gpt-image-1.5", BaseModel: "gpt-image-1.5", UpstreamModel: "gpt-image-1.5", DisplayName: "GPT Image 1.5", Created: 1735689600, Mode: "standard", Resolution: "1k", AllowDowngrade: true},
		{ModelID: "gpt-image-2", BaseModel: "gpt-image-2", UpstreamModel: "gpt-image-2", DisplayName: "GPT Image 2", Created: 1738368000, Mode: "standard", Resolution: "1k", AllowDowngrade: true},
		{ModelID: "gpt-image-2.5-flare", BaseModel: "gpt-image-2.5-flare", UpstreamModel: "gpt-image-2.5-flare", DisplayName: "GPT Image 2.5 Flare", Created: 1788825600, Mode: "standard", Resolution: "1k", RequireCodex: true, AllowDowngrade: false},
		{ModelID: "gpt-image-2.5-sunburst", BaseModel: "gpt-image-2.5-sunburst", UpstreamModel: "gpt-image-2.5-sunburst", DisplayName: "GPT Image 2.5 Sunburst", Created: 1788825600, Mode: "standard", Resolution: "1k", RequireCodex: true, AllowDowngrade: false},
		{ModelID: "gpt-image-2.6-flare", BaseModel: "gpt-image-2.6-flare", UpstreamModel: "gpt-image-2.6-flare", DisplayName: "GPT Image 2.6 Flare", Created: 1793750400, Mode: "standard", Resolution: "1k", RequireCodex: true, AllowDowngrade: false},
		{ModelID: "gpt-image-2.6-sunburst", BaseModel: "gpt-image-2.6-sunburst", UpstreamModel: "gpt-image-2.6-sunburst", DisplayName: "GPT Image 2.6 Sunburst", Created: 1793750400, Mode: "standard", Resolution: "1k", RequireCodex: true, AllowDowngrade: false},
	}
}

func defaultImageModelByID(id string) (ImageModelSpec, bool) {
	lower := strings.ToLower(strings.TrimSpace(id))
	for _, spec := range DefaultImageModels() {
		if spec.ModelID == lower {
			return spec, true
		}
	}
	return ImageModelSpec{}, false
}

// DefaultEnabledImageModels returns the initial globally exposed image models before the admin saves custom selections.
func DefaultEnabledImageModels() []string {
	return []string{
		"gpt-image-2.6-sunburst",
		"gpt-image-2.6-flare",
		"gpt-image-2.5-sunburst",
		"gpt-image-2.5-flare",
		"gpt-image-2",
	}
}

// IsValidGroupImageMode checks whether a key group's image_mode is supported.
func IsValidGroupImageMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "native", "upscale_auto", "upscale_2k", "upscale_4k":
		return true
	default:
		return false
	}
}

func NormalizeGroupImageMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "upscale_auto", "upscale_2k", "upscale_4k":
		return strings.ToLower(strings.TrimSpace(mode))
	default:
		return "native"
	}
}

// ImageModelIDs returns the built-in canonical image model specs.
func ImageModelIDs(base string) []ImageModelSpec {
	return DefaultImageModels()
}

// ResolveGroupImageSpec parses the requested image model and applies the bound key group's image_mode.
// Group image_mode controls whether standard requests use native output or super-resolution without
// encoding upscale flags into model names.
func ResolveGroupImageSpec(base string, model string, resolutionHint string, size string, groupImageMode string) (ImageModelSpec, bool) {
	spec, ok := ParseImageModelSpec(base, model, resolutionHint)
	if !ok {
		return ImageModelSpec{}, false
	}
	// If the caller already explicitly requested upscale/native via suffix or resolutionHint, keep it.
	if spec.Mode != "standard" {
		return spec, true
	}
	switch NormalizeGroupImageMode(groupImageMode) {
	case "upscale_2k":
		spec.Mode = "upscale"
		spec.Resolution = "2k"
		spec.AllowDowngrade = false
	case "upscale_4k":
		spec.Mode = "upscale"
		spec.Resolution = "4k"
		spec.AllowDowngrade = false
	case "upscale_auto":
		switch inferRequestedResolutionTier(size, resolutionHint) {
		case "4k":
			spec.Mode = "upscale"
			spec.Resolution = "4k"
			spec.AllowDowngrade = false
		case "2k":
			spec.Mode = "upscale"
			spec.Resolution = "2k"
			spec.AllowDowngrade = false
		}
	}
	return spec, true
}

func inferRequestedResolutionTier(size string, resolutionHint string) string {
	hint := strings.ToLower(strings.TrimSpace(resolutionHint))
	if strings.Contains(hint, "4k") {
		return "4k"
	}
	if strings.Contains(hint, "2k") {
		return "2k"
	}
	s := strings.ToLower(strings.TrimSpace(size))
	switch s {
	case "4k":
		return "4k"
	case "2k":
		return "2k"
	}
	if parts := strings.Split(s, "x"); len(parts) == 2 {
		w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 == nil && err2 == nil && w > 0 && h > 0 {
			maxEdge := w
			if h > maxEdge {
				maxEdge = h
			}
			if maxEdge > 2048 {
				return "4k"
			}
			if maxEdge > 1536 {
				return "2k"
			}
		}
	}
	return "1k"
}

func requiresCodexDirectModel(core string) bool {
	return strings.Contains(core, "-flare") || strings.Contains(core, "-sunburst")
}

// ParseImageModelSpec resolves a requested model ID (and optional resolution hint) into an ImageModelSpec.
func ParseImageModelSpec(base string, model string, resolutionHint string) (ImageModelSpec, bool) {
	if base == "" {
		base = "gpt-image-2.6-sunburst"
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

	// Extract optional resolution/upscale suffix from the end so both "<base>-2k"
	// and "<gpt-image-variant>-2k" (e.g. "gpt-image-2.6-sunburst-2k") work cleanly.
	suffixMatched := false
	for _, s := range []struct {
		tail           string
		mode           string
		resolution     string
		requireCodex   bool
		allowDowngrade bool
		requirePremium bool
	}{
		{"-2k-upscale", "upscale", "2k", false, false, false},
		{"-upscale-2k", "upscale", "2k", false, false, false},
		{"-2k-sr", "upscale", "2k", false, false, false},
		{"-sr-2k", "upscale", "2k", false, false, false},
		{"-4k-upscale", "upscale", "4k", false, false, false},
		{"-upscale-4k", "upscale", "4k", false, false, false},
		{"-4k-sr", "upscale", "4k", false, false, false},
		{"-sr-4k", "upscale", "4k", false, false, false},
		{"-native-2k", "native", "2k", true, false, true},
		{"-2k-native", "native", "2k", true, false, true},
		{"-native-4k", "native", "4k", true, false, true},
		{"-4k-native", "native", "4k", true, false, true},
		{"-2k", "native", "2k", true, false, true},
		{"-4k", "native", "4k", true, false, true},
		{"-1k", "standard", "1k", false, true, false},
	} {
		if strings.HasSuffix(rest, s.tail) {
			candidate := strings.TrimSuffix(rest, s.tail)
			if candidate == baseLower || IsGPTImageGenerationModel(candidate) {
				rest = candidate
				spec.Mode = s.mode
				spec.Resolution = s.resolution
				if s.requireCodex {
					spec.RequireCodex = true
				}
				if !s.allowDowngrade {
					spec.AllowDowngrade = false
				}
				if s.requirePremium {
					spec.RequirePremium = true
				}
				suffixMatched = true
				break
			}
		}
	}

	if rest == baseLower {
		spec.BaseModel = base
		if meta, ok := defaultImageModelByID(rest); ok {
			spec.UpstreamModel = meta.UpstreamModel
			spec.DisplayName = meta.DisplayName
			spec.Created = meta.Created
			if meta.RequireCodex {
				spec.RequireCodex = true
			}
		}
	} else if IsGPTImageGenerationModel(rest) {
		spec.BaseModel = rest
		spec.UpstreamModel = rest
		if meta, ok := defaultImageModelByID(rest); ok {
			spec.DisplayName = meta.DisplayName
			spec.Created = meta.Created
			if meta.RequireCodex {
				spec.RequireCodex = true
			}
		} else if requiresCodexDirectModel(rest) {
			spec.RequireCodex = true
		}
	} else {
		return ImageModelSpec{}, false
	}

	if !suffixMatched {
		// Check optional resolution parameter only when no resolution suffix was specified in model ID.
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
