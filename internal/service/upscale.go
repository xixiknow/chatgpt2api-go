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
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/disintegration/imaging"
)

type UpscaleService struct {
	config        *config.Config
	proxy         *ProxyService
	httpClient    *http.Client
	builtinMu     sync.Mutex
	builtinActive int
	builtinNotify chan struct{}
}

type UpscaleResult struct {
	Data         []byte
	EngineUsed   string
	InputWidth   int
	InputHeight  int
	OutputWidth  int
	OutputHeight int
	DurationMS   int64
}

func NewUpscaleService(cfg *config.Config, proxy *ProxyService) *UpscaleService {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 512
	transport.MaxIdleConnsPerHost = 256
	transport.IdleConnTimeout = 90 * time.Second
	transport.ForceAttemptHTTP2 = true
	return &UpscaleService{
		config:        cfg,
		proxy:         proxy,
		httpClient:    &http.Client{Transport: transport},
		builtinNotify: make(chan struct{}),
	}
}

func (s *UpscaleService) builtinMaxConcurrency() int {
	if s.config != nil && s.config.Image.Upscale.MaxConcurrency > 0 {
		return s.config.Image.Upscale.MaxConcurrency
	}
	return max(2, runtime.NumCPU())
}

func (s *UpscaleService) acquireBuiltinSlot(ctx context.Context) (func(), error) {
	for {
		s.builtinMu.Lock()
		limit := s.builtinMaxConcurrency()
		if s.builtinActive < limit {
			s.builtinActive++
			s.builtinMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					s.builtinMu.Lock()
					if s.builtinActive > 0 {
						s.builtinActive--
					}
					close(s.builtinNotify)
					s.builtinNotify = make(chan struct{})
					s.builtinMu.Unlock()
				})
			}, nil
		}
		waitCh := s.builtinNotify
		s.builtinMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCh:
		}
	}
}

// Upscale enlarges PNG/JPEG/WEBP image bytes to target resolution ("2k" or "4k")
// using the configured engine ("auto" | "http" | "cli" | "builtin").
func (s *UpscaleService) Upscale(ctx context.Context, data []byte, target string, sizeHint string) (UpscaleResult, error) {
	started := time.Now()
	target = strings.ToLower(strings.TrimSpace(target))
	if target != "2k" && target != "4k" {
		return UpscaleResult{}, fmt.Errorf("不支持的超分目标清晰度: %s（仅支持 2k 或 4k）", target)
	}
	srcImg, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
	if err != nil {
		return UpscaleResult{}, fmt.Errorf("无法解析待超分图片: %w", err)
	}
	srcBounds := srcImg.Bounds()
	srcW, srcH := srcBounds.Dx(), srcBounds.Dy()
	dstW, dstH := TargetDimensions(target, sizeHint, srcW, srcH)

	// Already at or above target dimensions — return clean PNG without needless enlargement.
	if srcW >= dstW && srcH >= dstH {
		buf := bytes.NewBuffer(nil)
		if err := png.Encode(buf, srcImg); err != nil {
			return UpscaleResult{}, err
		}
		return UpscaleResult{
			Data: buf.Bytes(), EngineUsed: "passthrough",
			InputWidth: srcW, InputHeight: srcH, OutputWidth: srcW, OutputHeight: srcH,
			DurationMS: time.Since(started).Milliseconds(),
		}, nil
	}

	cfg := s.config.Image.Upscale
	engine := strings.ToLower(strings.TrimSpace(cfg.Engine))
	if engine == "" {
		engine = "auto"
	}
	scale := 2
	if float64(dstW)/float64(max(1, srcW)) > 2.2 || float64(dstH)/float64(max(1, srcH)) > 2.2 {
		scale = 4
	}

	tryHTTP := func() ([]byte, error) {
		return s.upscaleHTTP(ctx, data, cfg, scale, dstW, dstH)
	}
	tryCLI := func() ([]byte, error) {
		return s.upscaleCLI(ctx, data, cfg, scale)
	}
	runBuiltin := func() (UpscaleResult, error) {
		release, err := s.acquireBuiltinSlot(ctx)
		if err != nil {
			return UpscaleResult{}, err
		}
		defer release()
		out, err := s.upscaleBuiltin(srcImg, dstW, dstH, cfg.BuiltinSharpen)
		if err != nil {
			return UpscaleResult{}, err
		}
		return UpscaleResult{
			Data: out, EngineUsed: "builtin",
			InputWidth: srcW, InputHeight: srcH, OutputWidth: dstW, OutputHeight: dstH,
			DurationMS: time.Since(started).Milliseconds(),
		}, nil
	}

	finalizeAI := func(aiBytes []byte, used string) (UpscaleResult, error) {
		aiImg, err := imaging.Decode(bytes.NewReader(aiBytes), imaging.AutoOrientation(true))
		if err != nil {
			return UpscaleResult{}, fmt.Errorf("AI 超分返回图片解析失败: %w", err)
		}
		b := aiImg.Bounds()
		if b.Dx() != dstW || b.Dy() != dstH {
			aiImg = imaging.Resize(aiImg, dstW, dstH, imaging.Lanczos)
		}
		buf := bytes.NewBuffer(nil)
		encoder := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := encoder.Encode(buf, aiImg); err != nil {
			return UpscaleResult{}, err
		}
		return UpscaleResult{
			Data: buf.Bytes(), EngineUsed: used,
			InputWidth: srcW, InputHeight: srcH, OutputWidth: dstW, OutputHeight: dstH,
			DurationMS: time.Since(started).Milliseconds(),
		}, nil
	}

	switch engine {
	case "http":
		aiBytes, err := tryHTTP()
		if err == nil {
			return finalizeAI(aiBytes, "http")
		}
		if cfg.FallbackBuiltin {
			return runBuiltin()
		}
		return UpscaleResult{}, fmt.Errorf("外部 HTTP 超分失败: %w", err)

	case "cli":
		aiBytes, err := tryCLI()
		if err == nil {
			return finalizeAI(aiBytes, "cli")
		}
		if cfg.FallbackBuiltin {
			return runBuiltin()
		}
		return UpscaleResult{}, fmt.Errorf("本地 CLI 超分失败: %w", err)

	case "builtin":
		return runBuiltin()

	default: // "auto": prefer HTTP -> CLI -> builtin
		if strings.TrimSpace(cfg.HTTPURL) != "" {
			if aiBytes, err := tryHTTP(); err == nil {
				return finalizeAI(aiBytes, "http")
			} else if !cfg.FallbackBuiltin {
				return UpscaleResult{}, fmt.Errorf("外部 HTTP 超分失败: %w", err)
			}
		}
		if strings.TrimSpace(cfg.CLIPath) != "" {
			if aiBytes, err := tryCLI(); err == nil {
				return finalizeAI(aiBytes, "cli")
			} else if !cfg.FallbackBuiltin {
				return UpscaleResult{}, fmt.Errorf("本地 CLI 超分失败: %w", err)
			}
		}
		return runBuiltin()
	}
}

// Test runs the configured upscaler on a synthetic 64x64 test image to verify connectivity/availability.
func (s *UpscaleService) Test(ctx context.Context) map[string]any {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 4), G: uint8(y * 4), B: 180, A: 255})
		}
	}
	buf := bytes.NewBuffer(nil)
	_ = png.Encode(buf, img)
	res, err := s.Upscale(ctx, buf.Bytes(), "2k", "1:1")
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	return map[string]any{
		"ok":          true,
		"engine":      res.EngineUsed,
		"latency_ms":  res.DurationMS,
		"input_size":  fmt.Sprintf("%dx%d", res.InputWidth, res.InputHeight),
		"output_size": fmt.Sprintf("%dx%d", res.OutputWidth, res.OutputHeight),
	}
}

func (s *UpscaleService) upscaleHTTP(ctx context.Context, data []byte, cfg config.UpscaleSettings, scale int, dstW int, dstH int) ([]byte, error) {
	endpoint := strings.TrimSpace(cfg.HTTPURL)
	if endpoint == "" {
		return nil, errors.New("未配置外部 HTTP 超分地址")
	}
	timeout := time.Duration(max(10, cfg.TimeoutSeconds)) * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body := bytes.NewBuffer(nil)
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("image", "input.png")
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	_ = writer.WriteField("scale", strconv.Itoa(scale))
	_ = writer.WriteField("target_width", strconv.Itoa(dstW))
	_ = writer.WriteField("target_height", strconv.Itoa(dstH))
	if strings.TrimSpace(cfg.HTTPModel) != "" {
		_ = writer.WriteField("model", strings.TrimSpace(cfg.HTTPModel))
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if cfg.HTTPAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.HTTPAPIKey)
	}
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "image/") {
		return raw, nil
	}
	// JSON response support: { "b64_json": "...", "image": "...", "data": [{"b64_json": "..."}] }
	var payload map[string]any
	if json.Unmarshal(raw, &payload) == nil {
		for _, key := range []string{"b64_json", "image", "result"} {
			if value, ok := payload[key].(string); ok && value != "" {
				return decodeBase64Image(value)
			}
		}
		if list, ok := payload["data"].([]any); ok && len(list) > 0 {
			if first, ok := list[0].(map[string]any); ok {
				for _, key := range []string{"b64_json", "image"} {
					if value, ok := first[key].(string); ok && value != "" {
						return decodeBase64Image(value)
					}
				}
			}
		}
	}
	// Fallback: check if raw bytes are actually an image despite missing content-type
	if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
		return raw, nil
	}
	return nil, errors.New("外部超分接口未返回有效的图片数据")
}

func (s *UpscaleService) upscaleCLI(ctx context.Context, data []byte, cfg config.UpscaleSettings, scale int) ([]byte, error) {
	bin := strings.TrimSpace(cfg.CLIPath)
	if bin == "" {
		return nil, errors.New("未配置本地超分 CLI 路径")
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("找不到超分可执行文件 %q: %w", bin, err)
	}
	tmpDir, err := os.MkdirTemp("", "chatgpt2api-upscale-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in.png")
	outPath := filepath.Join(tmpDir, "out.png")
	if err := os.WriteFile(inPath, data, 0600); err != nil {
		return nil, err
	}
	args := []string{"-i", inPath, "-o", outPath, "-s", strconv.Itoa(scale), "-f", "png"}
	if model := strings.TrimSpace(cfg.CLIModel); model != "" {
		args = append(args, "-n", model)
	}
	if extra := strings.Fields(cfg.CLIArgs); len(extra) > 0 {
		args = append(args, extra...)
	}
	timeout := time.Duration(max(15, cfg.TimeoutSeconds)) * time.Second
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, resolved, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(output))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return nil, fmt.Errorf("CLI 执行失败: %v (%s)", err, msg)
	}
	result, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("读取超分输出失败: %w", err)
	}
	return result, nil
}

// upscaleBuiltin performs multi-stage Lanczos3 resampling plus gentle adaptive unsharp masking.
func (s *UpscaleService) upscaleBuiltin(src image.Image, dstW int, dstH int, sharpenStrength float64) ([]byte, error) {
	b := src.Bounds()
	cur := src
	// Progressive 2x stepping avoids Lanczos ringing when enlarging >2.5x (e.g. 1K -> 4K).
	for float64(dstW)/float64(max(1, cur.Bounds().Dx())) > 2.2 {
		midW := cur.Bounds().Dx() * 2
		midH := cur.Bounds().Dy() * 2
		cur = imaging.Resize(cur, midW, midH, imaging.Lanczos)
	}
	if cur.Bounds().Dx() != dstW || cur.Bounds().Dy() != dstH {
		cur = imaging.Resize(cur, dstW, dstH, imaging.Lanczos)
	}
	strength := sharpenStrength
	if strength < 0 {
		strength = 0
	}
	if strength > 2.0 {
		strength = 2.0
	}
	if strength > 0 && (dstW > b.Dx() || dstH > b.Dy()) {
		sigma := math.Max(0.45, math.Min(1.2, 0.5+strength*0.45))
		cur = imaging.Sharpen(cur, sigma)
	}
	buf := bytes.NewBuffer(nil)
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(buf, cur); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeBase64Image(raw string) ([]byte, error) {
	if idx := strings.Index(raw, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(raw[:idx]), "data:") {
		raw = raw[idx+1:]
	}
	return base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
}
