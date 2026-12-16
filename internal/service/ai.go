package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/disintegration/imaging"
)

type AIService struct {
	accounts         *AccountService
	catalog          *CatalogService
	images           *ImageService
	logs             *LogService
	proxy            *ProxyService
	config           *config.Config
	upscaler         *UpscaleService
	filter           *ContentFilter
	cacheMu          sync.Mutex
	cache            map[string]cachedProtocol
	activeImageSlots atomic.Int64
}

type TextOptions struct {
	AccountType        string
	ForceSwitchAccount bool
	ExcludeAccount     string
}
type cachedProtocol struct {
	Value     json.RawMessage
	ExpiresAt time.Time
}

type ImageRequest struct {
	Prompt         string
	Model          string
	Count          int
	Size           string
	Quality        string
	Resolution     string
	ClientTaskID   string
	OwnerID        string
	IsEdit         bool
	ResponseFormat string
	OutputFormat   string
	Background     string
	BaseURL        string
	Stream         bool
	HistoryID      *int64
	TurnID         *int64
	OnProgress     func(string)
	Images         [][]byte
	ImageNames     []string
	ImageMIMEs     []string
	Masks          [][]byte
	MaskNames      []string
	MaskMIMEs      []string
}
type ImageResult struct {
	B64           string
	URL           string
	Rel           string
	RevisedPrompt string
	Width         int
	Height        int
	Engine        string
}
type ImageError struct {
	Err            error
	Status         int
	Type           string
	Code           string
	Param          any
	ConversationID string
	AccountEmail   string
}

func (e *ImageError) Error() string { return e.Err.Error() }

func NewAIService(accounts *AccountService, catalog *CatalogService, images *ImageService, logs *LogService, proxy *ProxyService, config *config.Config) *AIService {
	return &AIService{accounts: accounts, catalog: catalog, images: images, logs: logs, proxy: proxy, config: config, upscaler: NewUpscaleService(config, proxy), filter: NewContentFilter(config, proxy), cache: map[string]cachedProtocol{}}
}

func (s *AIService) SetUpscaler(u *UpscaleService)    { s.upscaler = u }
func (s *AIService) SetContentFilter(f *ContentFilter) { s.filter = f }
func (s *AIService) Filter() *ContentFilter           { return s.filter }

func (s *AIService) ValidateImageAccess(identity Identity, model string) error {
	spec, ok := ParseImageModelSpec(s.config.ImageModelName, model, "")
	if !ok {
		return nil
	}
	if identity.Role == "admin" {
		return nil
	}
	if spec.RequirePremium && identity.Tier == "free" {
		return fmt.Errorf("%w（%s 需要高级用户等级）", ErrTierForbidden, model)
	}
	if spec.RequireCodex && len(identity.Routes) > 0 && !slices.Contains(identity.Routes, "codex") {
		return fmt.Errorf("%w（%s 需要 Codex 线路权限）", ErrTierForbidden, model)
	}
	return nil
}

func (s *AIService) Text(ctx context.Context, modelName string, messages []map[string]any, effort string, search bool, delta func(string) error, callLog *CallLog) (string, error) {
	return s.TextWithOptions(ctx, modelName, messages, effort, search, TextOptions{}, delta, callLog)
}

func (s *AIService) TextWithOptions(ctx context.Context, modelName string, messages []map[string]any, effort string, search bool, opts TextOptions, delta func(string) error, callLog *CallLog) (string, error) {
	if modelName == "" {
		modelName = s.config.DefaultModel
	}
	callLog.Update(map[string]any{"model": modelName})
	if s.filter != nil {
		if err := s.filter.Check(ctx, extractMessagesText(messages)); err != nil {
			callLog.Save("内容审核拦截", "failed", map[string]any{"error": err.Error()})
			return "", err
		}
	}
	backendModel := modelName
	if search {
		backendModel = s.config.DefaultModel
	}
	output := strings.Builder{}
	var err error
	accountTypes := map[string]bool(nil)
	if backendModel != "auto" {
		accountTypes, err = s.catalog.AccountTypesForModel(ctx, backendModel)
		if err != nil {
			return "", err
		}
	}
	if plans := callLog.identity.Plans; len(plans) > 0 {
		allowed := map[string]bool{}
		for _, plan := range plans {
			allowed[plan] = accountTypes == nil || accountTypes[plan]
		}
		accountTypes = allowed
	}
	if reqType := strings.ToLower(strings.TrimSpace(opts.AccountType)); reqType != "" && reqType != "auto" {
		if accountTypes == nil || accountTypes[reqType] {
			accountTypes = map[string]bool{reqType: true}
		} else {
			return "", fmt.Errorf("当前密钥或模型不支持 %s 等级账号", reqType)
		}
	}
	attempted, conversationID, email := map[string]bool{}, "", ""
	if opts.ForceSwitchAccount && opts.ExcludeAccount != "" {
		attempted[opts.ExcludeAccount] = true
	}
	for {
		token, tokenErr := s.accounts.TextTokenForModel(ctx, attempted, accountTypes, backendModel)
		if tokenErr != nil {
			err = tokenErr
			break
		}
		attempted[token] = true
		account, accountErr := s.accounts.Account(ctx, token)
		if accountErr != nil {
			err = accountErr
			break
		}
		email = ""
		if account.Email != nil {
			email = *account.Email
		}
		callLog.Update(map[string]any{"account_email": email})
		callLog.Add("已选择上游账号", map[string]any{"account_email": email})
		client := chatgpt.NewOpenAIBackendAPI(token, s.proxy.ResolveAccountProxy(account.ProxyID, account.Proxy), s.proxy, s.config).WithAccountID(account.AccountID)
		emitted := false
		callLog.Add("开始准备上游请求", map[string]any{"model": backendModel, "thinking_effort": effort, "search": search})
		raw, clean := "", ""
		conversationID, err = client.StartConversation(ctx, messages, backendModel, effort, nil, search, func(value string) error {
			emitted = true
			if search {
				raw += value
				next := protocol.CleanSearchText(raw)
				if !strings.HasPrefix(next, clean) {
					return nil
				}
				value = strings.TrimPrefix(next, clean)
				clean = next
				if value == "" {
					return nil
				}
			}
			output.WriteString(value)
			if delta != nil {
				return delta(value)
			}
			return nil
		})
		if err == nil {
			s.accounts.MarkTextUsed(ctx, token)
			if s.config.Account.RemoveConversation && conversationID != "" {
				client.DeleteConversation(context.Background(), conversationID)
			}
			break
		}
		s.accounts.RecordTextError(ctx, token, err)
		callLog.Add("上游调用失败", map[string]any{"error": err.Error(), "response_started": emitted})
		if emitted || !invalidTokenError(err) {
			break
		}
		refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true)
		if refreshErr == nil && refreshed != "" && refreshed != token && !attempted[refreshed] {
			continue
		}
		s.accounts.RemoveInvalid(ctx, token)
	}
	if err == nil {
		callLog.Update(map[string]any{"conversation_id": conversationID})
		callLog.Add("上游 SSE 已完成", map[string]any{"conversation_id": conversationID, "output_chars": output.Len()})
	}
	if err != nil {
		callLog.Save("调用失败", "failed", map[string]any{"error": err.Error(), "account_email": email, "conversation_id": conversationID})
	} else {
		callLog.Save("调用完成", "success", map[string]any{"account_email": email, "conversation_id": conversationID})
	}
	return output.String(), err
}

func (s *AIService) PrepareMessages(messages []map[string]any) []map[string]any {
	if s.config.SystemPrompt != "" {
		messages = append([]map[string]any{{"role": "system", "content": s.config.SystemPrompt}}, messages...)
	}
	if !s.config.Cache.NormalizeMessages {
		return messages
	}
	result := make([]map[string]any, 0, len(messages))
	previous := ""
	for _, message := range messages {
		if s.config.Cache.DropAssistantHistory && message["role"] == "assistant" {
			continue
		}
		data, _ := json.Marshal(message)
		signature := string(data)
		if s.config.Cache.DropAdjacentDuplicates && signature == previous {
			continue
		}
		result = append(result, message)
		previous = signature
	}
	return result
}

// ProtocolCacheKey 按接口协议分区缓存：/v1/chat/completions 与 /v1/responses
// 归一化后的 messages 可能完全相同，key 里必须带协议，否则会互相命中对方的响应格式。
func (s *AIService) ProtocolCacheKey(protocol string, body map[string]any, messages []map[string]any, stream bool) string {
	keys := []string{"frequency_penalty", "max_completion_tokens", "max_tokens", "metadata", "model", "presence_penalty", "reasoning_effort", "response_format", "seed", "stop", "stream_options", "temperature", "thinking_effort", "tool_choice", "tools", "top_p", "user", "reasoning"}
	payload := map[string]any{"protocol": protocol, "messages": messages, "stream": stream}
	for _, key := range keys {
		if value, ok := body[key]; ok {
			payload[key] = value
		}
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *AIService) CachedProtocol(key string, stream bool, target any) bool {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return false
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	item, ok := s.cache[key]
	if !ok || time.Now().After(item.ExpiresAt) {
		delete(s.cache, key)
		return false
	}
	return json.Unmarshal(item.Value, target) == nil
}

func (s *AIService) StoreProtocol(key string, stream bool, value any) {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	now := time.Now()
	for current, item := range s.cache {
		if now.After(item.ExpiresAt) {
			delete(s.cache, current)
		}
	}
	for len(s.cache) >= max(1, s.config.Cache.MaxEntries) {
		oldest := ""
		for current, item := range s.cache {
			if oldest == "" || item.ExpiresAt.Before(s.cache[oldest].ExpiresAt) {
				oldest = current
			}
		}
		delete(s.cache, oldest)
	}
	s.cache[key] = cachedProtocol{Value: data, ExpiresAt: now.Add(time.Duration(s.config.Cache.TTLSeconds) * time.Second)}
}

// generateImage 选一个账号生成一张图；retryable 表示换号重试可能成功（内容违规和没有可用额度不会重试）。
// 原生 2K/4K（spec.Mode == "native"）严格走 Codex 高分辨率通道，失败绝不静默降级为 1K 或超分。
// 超分 2K/4K（spec.Mode == "upscale"）先正常出图，再经由可插拔超分引擎升至目标 2K/4K 像素。
func (s *AIService) generateImage(ctx context.Context, request ImageRequest, spec ImageModelSpec, callLog *CallLog, index int) (ImageResult, bool, error) {
	routes := callLog.identity.Routes
	plans := callLog.identity.Plans
	if callLog.identity.Role == "admin" && len(routes) <= 1 {
		routes = []string{"web", "codex"}
	}
	if spec.RequireCodex {
		if callLog.identity.Role != "admin" && !slices.Contains(callLog.identity.Routes, "codex") {
			return ImageResult{}, false, &ImageError{Err: fmt.Errorf("%w（%s 需要 Codex 线路权限）", ErrTierForbidden, spec.ModelID), Status: http.StatusForbidden, Type: "invalid_request_error", Code: "tier_forbidden"}
		}
		routes = []string{"codex"}
		if spec.PinnedPlan != "" {
			if len(plans) > 0 && !slices.Contains(plans, spec.PinnedPlan) {
				return ImageResult{}, false, &ImageError{Err: fmt.Errorf("%w（无权使用 %s 等级号池）", ErrTierForbidden, spec.PinnedPlan), Status: http.StatusForbidden, Type: "invalid_request_error", Code: "tier_forbidden"}
			}
			plans = []string{spec.PinnedPlan}
		}
	} else if spec.PinnedPlan != "" {
		plans = []string{spec.PinnedPlan}
	}

	if request.OnProgress != nil {
		request.OnProgress("selecting_account")
	}
	var account repository.Account
	var err error
	if spec.RequireCodex && spec.Mode == "native" && spec.PinnedPlan == "" && len(plans) == 0 {
		// 先按 Pro -> Plus -> Team 优先级尝试付费 Codex 账号，再兜底全部 Codex 账号
		for _, preferred := range [][]string{{"pro"}, {"plus"}, {"team"}, nil} {
			account, err = s.accounts.ImageAccount(ctx, []string{"codex"}, preferred)
			if err == nil {
				break
			}
		}
	} else {
		account, err = s.accounts.ImageAccount(ctx, routes, plans)
	}
	if err != nil {
		if spec.Mode == "native" {
			return ImageResult{}, false, &ImageError{
				Err:    fmt.Errorf("原生 %s 生图失败（无可用 Codex 高分账号，不降级）: %v", strings.ToUpper(spec.Resolution), err),
				Status: http.StatusTooManyRequests, Type: "insufficient_quota", Code: "high_resolution_generation_failed",
			}
		}
		return ImageResult{}, false, newImageError(err)
	}
	token := account.AccessToken
	email := ""
	if account.Email != nil {
		email = *account.Email
	}
	success := false
	defer func() {
		if email != "" {
			s.accounts.ReleaseImageAccountByEmail(context.Background(), email, success)
		} else {
			s.accounts.ReleaseImageToken(context.Background(), token, success)
		}
	}()
	codex := spec.RequireCodex || (account.IsCodex && slices.Contains(routes, "codex"))
	if spec.Mode == "native" && !account.IsCodex {
		return ImageResult{}, false, &ImageError{
			Err:    fmt.Errorf("原生 %s 仅支持 Codex 账号，拒绝降级为 1K", strings.ToUpper(spec.Resolution)),
			Status: http.StatusBadGateway, Type: "server_error", Code: "high_resolution_generation_failed",
		}
	}
	callLog.Update(map[string]any{"account_email": email})
	callLog.Add("已选择上游账号", map[string]any{"account_email": email, "position": index, "mode": spec.Mode, "resolution": spec.Resolution, "codex": codex})
	if request.OnProgress != nil {
		request.OnProgress("generating")
	}
	var data []byte
	conversationID := ""
	if codex {
		encoded := make([]string, 0, len(request.Images))
		for _, image := range request.Images {
			encoded = append(encoded, base64.StdEncoding.EncodeToString(image))
		}
		codexImageModel := defaultString(spec.UpstreamModel, s.config.Image.CodexImageModel)
		targetSize := defaultString(request.Size, "2048x2048")
		if spec.Mode == "native" {
			targetSize = CodexSizeForRequest(spec, request.Size)
		} else if spec.Mode == "upscale" {
			targetSize = CodexSizeForRequest(ImageModelSpec{Resolution: "1k"}, request.Size)
		} else if chatgpt.UsesCodexDirectImages(codexImageModel) {
			if strings.TrimSpace(request.Size) == "" {
				targetSize = ""
			} else {
				targetSize = CodexSizeForRequest(spec, request.Size)
			}
		}
		callLog.Add("请求 Codex 图片生成", map[string]any{"position": index, "model": codexImageModel, "size": targetSize, "resolution": spec.Resolution, "mode": spec.Mode})
		data, err = chatgpt.NewCodexAPI(token, chatgpt.CodexBaseURL, s.proxy.ResolveAccountProxy(account.ProxyID, account.Proxy), s.proxy).WithAccountID(account.AccountID).StartImageGen(
			ctx, request.Prompt, s.config.Image.CodexModel, codexImageModel, encoded, targetSize, defaultString(request.Quality, "auto"),
			chatgpt.CodexImageOptions{OutputFormat: request.OutputFormat, Background: request.Background},
		)
		if err == nil {
			callLog.Add("Codex 图片生成完成", map[string]any{"position": index})
		}
	} else {
		client := chatgpt.NewOpenAIBackendAPI(token, s.proxy.ResolveAccountProxy(account.ProxyID, account.Proxy), s.proxy, s.config).WithAccountID(account.AccountID)
		callLog.Add("请求上游对话", map[string]any{"position": index, "model": s.config.DefaultModel})
		content := []any{map[string]any{"type": "text", "text": imagePrompt(request.Prompt, request.Size, request.Quality)}}
		for imageIndex, image := range request.Images {
			content = append(content, map[string]any{"type": "image", "data": image, "name": imageValue(request.ImageNames, imageIndex, "image.png"), "mime": imageValue(request.ImageMIMEs, imageIndex, "image/png")})
		}
		message := map[string]any{"role": "user", "content": content}
		if settings := imageGenerationSettings(request.Size); settings != nil {
			message["image_generation_settings"] = settings
		}
		policyText := strings.Builder{}
		conversationID, err = client.StartConversation(ctx, []map[string]any{message}, s.config.DefaultModel, "", []string{"picture_v2"}, false, func(value string) error {
			policyText.WriteString(value)
			return nil
		})
		if err == nil && policyText.Len() > 0 {
			// 生成图片后助手也会附带说明文字，只有会话里没有图片时才视为拒绝
			var ids []string
			if ids, err = client.ImageIDs(ctx, conversationID); err == nil && len(ids) == 0 {
				err = &ImageError{Err: errors.New(policyText.String()), Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
			}
		}
		if err == nil {
			callLog.Update(map[string]any{"conversation_id": conversationID})
			callLog.Add("上游对话已结束", map[string]any{"conversation_id": conversationID, "position": index})
			if request.OnProgress != nil {
				request.OnProgress("polling")
			}
			callLog.Add("开始轮询上游图片", map[string]any{"conversation_id": conversationID, "position": index})
			var ids []string
			ids, err = client.PollImages(ctx, conversationID)
			if err == nil {
				if request.OnProgress != nil {
					request.OnProgress("downloading")
				}
				callLog.Add("获取到上游图片", map[string]any{"conversation_id": conversationID, "image_ids": ids, "position": index})
				data, err = client.Download(ctx, conversationID, ids[0])
			}
		}
	}
	if err != nil {
		if resetAt, ok := chatgpt.RateLimitResetAt(err); ok {
			s.accounts.RecordRateLimit(ctx, token, resetAt, err.Error())
		} else if invalidTokenError(err) {
			if refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true); refreshErr != nil || refreshed == "" || refreshed == token {
				s.accounts.RemoveInvalid(ctx, token)
			}
		}
		imageErr := newImageError(err)
		if spec.Mode == "native" && imageErr.Code != "content_policy_violation" {
			imageErr.Code = "high_resolution_generation_failed"
			imageErr.Err = fmt.Errorf("原生 %s 生成失败（严格不降级）: %v", strings.ToUpper(spec.Resolution), imageErr.Err)
		}
		imageErr.ConversationID, imageErr.AccountEmail = conversationID, email
		return ImageResult{}, imageRetryable(imageErr), imageErr
	}

	engineUsed := ""
	tags := []string{}
	resolutionTag := spec.Resolution
	if spec.Mode == "native" {
		resolutionTag = spec.Resolution + "-native"
	} else if spec.Mode == "upscale" {
		resolutionTag = spec.Resolution + "-upscale"
		if s.upscaler == nil {
			return ImageResult{}, false, &ImageError{Err: errors.New("超分引擎未初始化"), Status: 500, Type: "server_error", Code: "upscale_error"}
		}
		if request.OnProgress != nil {
			request.OnProgress("upscaling")
		}
		callLog.Add("开始图片超分", map[string]any{"position": index, "target": spec.Resolution})
		upRes, upErr := s.upscaler.Upscale(ctx, data, spec.Resolution, request.Size)
		if upErr != nil {
			imageErr := &ImageError{Err: fmt.Errorf("图片超分失败: %w", upErr), Status: http.StatusBadGateway, Type: "server_error", Code: "upscale_failed", ConversationID: conversationID, AccountEmail: email}
			return ImageResult{}, false, imageErr
		}
		data = upRes.Data
		engineUsed = upRes.EngineUsed
		tags = append(tags, "超分"+strings.ToUpper(spec.Resolution))
		callLog.Add("图片超分完成", map[string]any{
			"position": index, "engine": upRes.EngineUsed, "duration_ms": upRes.DurationMS,
			"input": fmt.Sprintf("%dx%d", upRes.InputWidth, upRes.InputHeight),
			"output": fmt.Sprintf("%dx%d", upRes.OutputWidth, upRes.OutputHeight),
		})
	}

	if request.OnProgress != nil {
		request.OnProgress("saving")
	}
	ownerID := request.OwnerID
	if ownerID == "" && callLog != nil {
		ownerID = callLog.identity.ID
	}
	stored, err := s.images.SaveWithMeta(ctx, data, request.BaseURL, ImageSaveMeta{
		OwnerID:    ownerID,
		Prompt:     request.Prompt,
		IsEdit:     request.IsEdit || len(request.Images) > 0,
		Model:      spec.ModelID,
		Resolution: resolutionTag,
		Tags:       tags,
	})
	if err != nil {
		imageErr := newImageError(err)
		imageErr.ConversationID, imageErr.AccountEmail = conversationID, email
		return ImageResult{}, true, imageErr
	}
	w, h := 0, 0
	if stored.Width != nil {
		w = *stored.Width
	}
	if stored.Height != nil {
		h = *stored.Height
	}
	b64 := ""
	if request.ResponseFormat != "url" {
		b64 = base64.StdEncoding.EncodeToString(data)
	}
	result := ImageResult{B64: b64, URL: stored.URL, Rel: stored.Rel, RevisedPrompt: request.Prompt, Width: w, Height: h, Engine: engineUsed}
	callLog.Add("图片已保存", map[string]any{"position": index, "url": stored.URL, "width": w, "height": h, "resolution": resolutionTag})
	success = true
	return result, false, nil
}

func (s *AIService) ActiveImageSlots() int64 { return s.activeImageSlots.Load() }

func (s *AIService) tryAcquireImageConcurrency(count int) (func(), error) {
	if s.config == nil || s.config.Image.MaxConcurrency <= 0 {
		s.activeImageSlots.Add(int64(count))
		return func() { s.activeImageSlots.Add(-int64(count)) }, nil
	}
	limit := int64(s.config.Image.MaxConcurrency)
	delta := int64(max(1, count))
	for {
		cur := s.activeImageSlots.Load()
		if cur+delta > limit {
			return nil, &ImageError{
				Err:    fmt.Errorf("当前生图并发已达上限 (%d)，请稍后重试", limit),
				Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "concurrency_limit_exceeded",
			}
		}
		if s.activeImageSlots.CompareAndSwap(cur, cur+delta) {
			return func() { s.activeImageSlots.Add(-delta) }, nil
		}
	}
}

func (s *AIService) Images(ctx context.Context, request ImageRequest, callLog *CallLog) ([]ImageResult, error) {
	var ident Identity
	if callLog != nil {
		ident = callLog.identity
	}
	if request.Model == "" || request.Model == "auto" {
		if s.catalog != nil {
			if items, err := s.catalog.ListForIdentity(ctx, ident, false); err == nil && len(items) > 0 {
				request.Model = items[0].ID
			}
		}
		if request.Model == "" || request.Model == "auto" {
			request.Model = s.config.ImageModelName
		}
	}
	spec, ok := s.resolveImageSpec(request.Model, request.Resolution, request.Size, ident.ImageMode)
	if !ok {
		err := newImageError(fmt.Errorf("unsupported image model, supported models: %s", s.supportedImageModelList()))
		callLog.Save("调用失败", "failed", map[string]any{"error": err.Error()})
		return nil, err
	}
	if s.catalog != nil && !s.catalog.IsModelAllowed(ctx, ident, request.Model) {
		imageErr := &ImageError{
			Err:    fmt.Errorf("模型 %q 未开放，请在「设置 → 模型配置」或分组设置中启用", request.Model),
			Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "model_not_enabled",
		}
		callLog.Save("模型未开放", "failed", map[string]any{"error": imageErr.Error()})
		return nil, imageErr
	}
	if callLog != nil {
		if err := s.ValidateImageAccess(callLog.identity, spec.ModelID); err != nil {
			imageErr := &ImageError{Err: err, Status: http.StatusForbidden, Type: "invalid_request_error", Code: "tier_forbidden"}
			callLog.Save("权限校验失败", "failed", map[string]any{"error": err.Error()})
			return nil, imageErr
		}
	}
	if s.filter != nil {
		if err := s.filter.Check(ctx, request.Prompt); err != nil {
			imageErr := &ImageError{Err: err, Status: http.StatusBadRequest, Type: "invalid_request_error", Code: "content_policy_violation"}
			callLog.Save("内容审核拦截", "failed", map[string]any{"error": err.Error()})
			return nil, imageErr
		}
	}
	if request.Count < 1 || request.Count > 4 {
		err := errors.New("n must be between 1 and 4")
		callLog.Save("调用失败", "failed", map[string]any{"error": err.Error()})
		return nil, err
	}
	releaseConcurrency, concErr := s.tryAcquireImageConcurrency(request.Count)
	if concErr != nil {
		callLog.Save("触发并发保护", "failed", map[string]any{"error": concErr.Error()})
		return nil, concErr
	}
	defer releaseConcurrency()
	if s.config.BaseURL != "" {
		request.BaseURL = s.config.BaseURL
	}
	request.Images = applyMasks(request.Images, request.Masks)
	results := make([]ImageResult, request.Count)
	errs := make(chan error, request.Count)
	var wait sync.WaitGroup
	for index := range request.Count {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			for attempt := 0; ; attempt++ {
				result, retryable, err := s.generateImage(ctx, request, spec, callLog, index)
				if err == nil {
					results[index] = result
					return
				}
				if !retryable || attempt >= s.config.Image.AccountRetries || ctx.Err() != nil {
					errs <- err
					return
				}
				callLog.Add("更换账号重试", map[string]any{"position": index, "attempt": attempt + 1, "error": err.Error()})
			}
		}(index)
	}
	wait.Wait()
	close(errs)
	if err := <-errs; err != nil {
		detail := map[string]any{"error": err.Error()}
		var imageErr *ImageError
		if errors.As(err, &imageErr) {
			detail["account_email"], detail["conversation_id"] = imageErr.AccountEmail, imageErr.ConversationID
		}
		callLog.Save("调用失败", "failed", detail)
		return nil, err
	}
	urls := make([]string, 0, len(results))
	for _, result := range results {
		urls = append(urls, result.URL)
	}
	callLog.Save("调用完成", "success", map[string]any{"urls": urls, "resolution": spec.Resolution, "mode": spec.Mode})
	return results, nil
}

func (s *AIService) resolveImageSpec(model string, resolutionHint string, size string, groupImageMode string) (ImageModelSpec, bool) {
	if spec, ok := ResolveGroupImageSpec(s.config.ImageModelName, model, resolutionHint, size, groupImageMode); ok {
		return spec, true
	}
	trimmed := strings.TrimSpace(model)
	if trimmed == "" || s.catalog == nil || !s.catalog.IsConfiguredImageModel(trimmed) {
		return ImageModelSpec{}, false
	}
	lower := strings.ToLower(trimmed)
	displayName := ""
	if cm, ok := s.catalog.LookupCustomModel(lower); ok {
		displayName = strings.TrimSpace(cm.DisplayName)
	}
	spec := ImageModelSpec{
		ModelID:        trimmed,
		BaseModel:      lower,
		UpstreamModel:  trimmed,
		DisplayName:    displayName,
		Mode:           "standard",
		Resolution:     "1k",
		AllowDowngrade: true,
	}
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
	return ApplyGroupImageMode(spec, resolutionHint, size, groupImageMode), true
}

func (s *AIService) IsImageModel(model string) bool {
	if _, ok := ParseImageModelSpec(s.config.ImageModelName, model, ""); ok {
		return true
	}
	return s.catalog != nil && s.catalog.IsConfiguredImageModel(model)
}

func (s *AIService) supportedImageModelList() string {
	if s.catalog != nil {
		if ids, err := s.catalog.List(context.Background(), false); err == nil && len(ids) > 0 {
			return strings.Join(ids, ", ")
		}
	}
	specs := ImageModelIDs(s.config.ImageModelName)
	names := make([]string, 0, len(specs))
	for _, sp := range specs {
		names = append(names, sp.ModelID)
	}
	return strings.Join(names, ", ")
}

func extractMessagesText(messages []map[string]any) string {
	var parts []string
	for _, msg := range messages {
		if msg["role"] == "system" {
			continue
		}
		switch content := msg["content"].(type) {
		case string:
			parts = append(parts, content)
		case []any:
			for _, p := range content {
				if m, ok := p.(map[string]any); ok {
					if t, ok := m["text"].(string); ok {
						parts = append(parts, t)
					}
				}
			}
		}
	}
	return strings.Join(parts, "\n")
}

func newImageError(err error) *ImageError {
	var imageErr *ImageError
	if errors.As(err, &imageErr) {
		return imageErr
	}
	// 上游 prepare 接口对会话准备参数返回 400/422 时与账号无关，换号重试没有意义。
	var upstreamErr *chatgpt.UpstreamHTTPError
	if errors.As(err, &upstreamErr) && upstreamErr.Context == "/backend-api/f/conversation/prepare" && (upstreamErr.StatusCode == http.StatusBadRequest || upstreamErr.StatusCode == http.StatusUnprocessableEntity) {
		return &ImageError{Err: err, Status: http.StatusUnprocessableEntity, Type: "invalid_request_error", Code: "upstream_prepare_rejected"}
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "图片额度") || strings.Contains(message, "no available") && strings.Contains(message, "image quota") {
		return &ImageError{Err: errors.New("no available image quota"), Status: 429, Type: "insufficient_quota", Code: "insufficient_quota"}
	}
	if strings.Contains(message, "content policy") || strings.Contains(message, "content_policy") || strings.Contains(message, "safety policy") {
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
	}
	return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "upstream_error"}
}

// imageRetryable 判断换账号重试是否有意义：内容违规、权限不足、超分失败和上游准备参数被拒绝都与账号无关。
func imageRetryable(err *ImageError) bool {
	return err.Code != "content_policy_violation" && err.Code != "upstream_prepare_rejected" && err.Code != "tier_forbidden" && err.Code != "upscale_failed"
}

func imageValue(values []string, index int, fallback string) string {
	if index < len(values) && values[index] != "" {
		return values[index]
	}
	return fallback
}

func applyMasks(images [][]byte, masks [][]byte) [][]byte {
	if len(masks) == 0 {
		return images
	}
	result := make([][]byte, 0, len(images))
	for index, data := range images {
		source, err := imaging.Decode(bytes.NewReader(data))
		if err != nil {
			result = append(result, data)
			continue
		}
		maskData := masks[min(index, len(masks)-1)]
		mask, err := imaging.Decode(bytes.NewReader(maskData))
		if err != nil {
			result = append(result, data)
			continue
		}
		bounds := source.Bounds()
		resized := imaging.Resize(mask, bounds.Dx(), bounds.Dy(), imaging.Lanczos)
		alpha := image.NewAlpha(bounds)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				alpha.SetAlpha(x, y, color.Alpha{A: color.GrayModel.Convert(resized.At(x, y)).(color.Gray).Y})
			}
		}
		output := image.NewNRGBA(bounds)
		draw.DrawMask(output, bounds, source, bounds.Min, alpha, bounds.Min, draw.Src)
		buffer := bytes.NewBuffer(nil)
		if png.Encode(buffer, output) == nil {
			result = append(result, buffer.Bytes())
		} else {
			result = append(result, data)
		}
	}
	return result
}

// imagePrompt 现在只把质量提示写进正文；尺寸改由 message.metadata.image_generation_settings
// 的 aspect_ratio 表达，避免把 "2048x2048" 这类客户端参数直接塞给模型。
func imagePrompt(prompt string, size string, quality string) string {
	hints := []string{}
	if quality != "" && quality != "auto" {
		hints = append(hints, "输出图片质量为 "+quality+"。")
	}
	if len(hints) == 0 {
		return prompt
	}
	return prompt + "\n\n" + strings.Join(hints, "")
}

// imageGenerationSettings 把尺寸换算成网页端支持的宽高比枚举。
func imageGenerationSettings(size string) map[string]any {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return nil
	}
	width, widthErr := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, heightErr := strconv.Atoi(strings.TrimSpace(parts[1]))
	if widthErr != nil || heightErr != nil || width <= 0 || height <= 0 {
		return nil
	}
	ratio := float64(width) / float64(height)
	options := []struct {
		label string
		value float64
	}{{"1:1", 1}, {"4:3", 4.0 / 3}, {"3:4", 3.0 / 4}, {"16:9", 16.0 / 9}, {"9:16", 9.0 / 16}}
	best, bestDiff := "", math.MaxFloat64
	for _, option := range options {
		diff := math.Abs(math.Log(ratio / option.value))
		if diff < bestDiff {
			best, bestDiff = option.label, diff
		}
	}
	return map[string]any{"aspect_ratio": best, "image_count": 1}
}
func defaultString(value string, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
func NewID(prefix string) string {
	return prefix + strings.ReplaceAll(fmt.Sprint(time.Now().UnixNano()), "-", "")
}
