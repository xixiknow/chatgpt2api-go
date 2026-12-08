package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

const (
	authServiceMaxLineBytes  = 64 * 1024
	authServiceMaxStreamSize = 1024 * 1024
	authServiceIdleTimeout   = 60 * time.Second
)

var base32SecretRe = regexp.MustCompile(`^[A-Z2-7]{16,128}$`)

// AuthServiceError represents a structured error returned by codex-auth-service or local protocol validation.
type AuthServiceError struct {
	Code       string
	Stage      string
	Retryable  bool
	StatusCode int
	RetryAfter time.Duration
	Detail     string
}

func (e *AuthServiceError) Error() string {
	msg := AuthErrorMessage(e.Code)
	if e.Detail != "" && e.Detail != msg {
		return msg + "：" + e.Detail
	}
	if e.Stage != "" {
		return fmt.Sprintf("%s（阶段：%s）", msg, AuthStageLabel(e.Stage))
	}
	return msg
}

func AuthErrorCode(err error) string {
	var ae *AuthServiceError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func IsImmediatePauseError(code string) bool {
	switch code {
	case "password_rejected",
		"mfa_secret_required",
		"mfa_failed",
		"workspace_not_found",
		"auth_material_unavailable",
		"interaction_required",
		"unsupported_auth_state",
		"invalid_totp",
		"proxy_required",
		"unauthorized",
		"identity_mismatch":
		return true
	default:
		return false
	}
}

func AuthErrorMessage(code string) string {
	switch code {
	case "password_rejected":
		return "账号密码错误"
	case "mfa_secret_required":
		return "账号已开启 2FA，请提供 TOTP 密钥"
	case "mfa_failed", "invalid_totp":
		return "2FA 验证码校验失败，请检查密钥"
	case "edge_challenge":
		return "出口代理触发 Cloudflare 质询，请更换代理后重试"
	case "interaction_required":
		return "账号需要邮箱验证码/手机号/Passkey 等人工交互"
	case "proxy_unreachable":
		return "代理连接或握手失败"
	case "proxy_required":
		return "未分配可用代理且未开启直连"
	case "capacity_exceeded":
		return "认证服务并发已满，请稍后重试"
	case "engine_not_ready":
		return "认证服务执行引擎未就绪"
	case "unauthorized":
		return "认证服务 Service Token 无效"
	case "workspace_not_found":
		return "指定工作区不存在"
	case "identity_mismatch":
		return "返回账号身份与请求邮箱或工作区不匹配"
	case "session_incomplete":
		return "上游会话响应缺少有效 accessToken 或邮箱"
	case "oauth_authorization_error":
		return "上游 OAuth 授权返回错误"
	case "state_mismatch":
		return "OAuth 回调 state 校验失败"
	case "callback_invalid":
		return "OAuth 回调地址不合法"
	case "exchange_rejected":
		return "OpenAI 拒绝授权码换票"
	case "exchange_outcome_unknown":
		return "换票请求结果不确定，请新建会话重试"
	case "credential_incomplete":
		return "换票响应缺少完整 Token"
	case "token_verification_failed":
		return "ID Token 签名或声明校验失败"
	case "auth_material_unavailable":
		return "认证服务上游材料暂不可用"
	case "auth_worker_failed":
		return "认证服务工作线程异常退出"
	case "expired", "auth_session_expiring":
		return "认证会话已超时"
	case "canceled":
		return "任务已取消"
	case "configuration_invalid":
		return "认证服务地址或密钥未配置正确"
	case "upstream_timeout":
		return "等待认证服务响应超时"
	case "upstream_network_error":
		return "无法连接到认证服务"
	case "stream_invalid":
		return "认证服务流式响应格式异常"
	default:
		if code == "" {
			return "认证失败"
		}
		return "认证失败（" + code + "）"
	}
}

func AuthStageLabel(stage string) string {
	switch stage {
	case "queued":
		return "排队中"
	case "initializing_session":
		return "初始化会话"
	case "authorizing":
		return "发起授权"
	case "identifying":
		return "提交邮箱"
	case "verifying_password":
		return "验证密码"
	case "issuing_mfa":
		return "生成验证码"
	case "verifying_mfa":
		return "校验 2FA"
	case "selecting_workspace":
		return "选择工作区"
	case "capturing_callback":
		return "捕获回调"
	case "fetching_session":
		return "拉取会话"
	case "exchanging_token":
		return "本地换票"
	case "verifying_identity":
		return "验签核对"
	case "saving":
		return "写入号池"
	default:
		return stage
	}
}

// NormalizeMFASecret cleans whitespace, padding '=', and otpauth:// URIs, returning nil when empty.
func NormalizeMFASecret(raw string) (*string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "otpauth://") {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return nil, &AuthServiceError{Code: "invalid_totp", Detail: "无法解析 otpauth:// 链接"}
		}
		trimmed = parsed.Query().Get("secret")
	}
	cleaned := strings.ToUpper(strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '-' || r == '=' {
			return -1
		}
		return r
	}, trimmed))
	if !base32SecretRe.MatchString(cleaned) {
		return nil, &AuthServiceError{Code: "invalid_totp", Detail: "2FA 密钥必须为 16–128 位 Base32（A-Z, 2-7）"}
	}
	return &cleaned, nil
}

type AuthServiceClient struct {
	httpClient  *http.Client
	idleTimeout time.Duration
}

func NewAuthServiceClient() *AuthServiceClient {
	return &AuthServiceClient{
		httpClient:  NewDirectHTTPClient(0), // per-request context controls overall deadline
		idleTimeout: authServiceIdleTimeout,
	}
}

func (c *AuthServiceClient) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.httpClient = client
	}
}

type AuthServiceHealth struct {
	OK        bool   `json:"ok"`
	Healthy   bool   `json:"healthy"`
	Ready     bool   `json:"ready"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

func (c *AuthServiceClient) HealthCheck(ctx context.Context, cfg config.AuthServiceSettings) AuthServiceHealth {
	started := time.Now()
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return AuthServiceHealth{OK: false, Error: "请先配置认证服务地址"}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	getStatus := func(path string) (int, error) {
		req, err := http.NewRequestWithContext(checkCtx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			return 0, err
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, nil
	}

	hStatus, err := getStatus("/healthz")
	if err != nil {
		return AuthServiceHealth{OK: false, LatencyMS: time.Since(started).Milliseconds(), Error: "无法连接认证服务：" + err.Error()}
	}
	healthy := hStatus == http.StatusOK

	rStatus, err := getStatus("/readyz")
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return AuthServiceHealth{OK: false, Healthy: healthy, LatencyMS: latency, Error: "就绪检查失败：" + err.Error()}
	}
	ready := rStatus == http.StatusOK
	if !healthy || !ready {
		return AuthServiceHealth{
			OK:        false,
			Healthy:   healthy,
			Ready:     ready,
			LatencyMS: latency,
			Error:     fmt.Sprintf("服务状态异常（healthz=%d, readyz=%d）", hStatus, rStatus),
		}
	}
	return AuthServiceHealth{OK: true, Healthy: true, Ready: true, LatencyMS: latency}
}

func (c *AuthServiceClient) CancelTask(ctx context.Context, cfg config.AuthServiceSettings, taskID string) error {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" || strings.TrimSpace(taskID) == "" {
		return nil
	}
	cancelCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cancelCtx, http.MethodDelete, baseURL+"/v2/tasks/"+url.PathEscape(strings.ToLower(strings.TrimSpace(taskID))), nil)
	if err != nil {
		return err
	}
	if cfg.ServiceToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.ServiceToken)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

type WebSessionRequest struct {
	TaskID    string
	Email     string
	Password  string
	MFASecret *string
	Proxy     ProxySpec
	ExpiresAt time.Time
}

type WebSessionOutcome struct {
	AccessToken string
	Expires     string
	AccountID   string
	UserID      string
	PlanType    string
}

func (c *AuthServiceClient) FetchWebSession(ctx context.Context, cfg config.AuthServiceSettings, in WebSessionRequest, onProgress func(stage string)) (WebSessionOutcome, error) {
	taskID := strings.ToLower(strings.TrimSpace(in.TaskID))
	payload := map[string]any{
		"protocol_version": 2,
		"task_id":          taskID,
		"email":            strings.ToLower(strings.TrimSpace(in.Email)),
		"password":         in.Password, // Never trim passwords
		"mfa_secret":       in.MFASecret,
		"proxy":            in.Proxy.PayloadValue(),
		"expires_at":       in.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	rawResult, err := c.consumeNDJSON(ctx, cfg, "/v2/session", taskID, in.ExpiresAt, payload, onProgress)
	if err != nil {
		return WebSessionOutcome{}, err
	}
	var res struct {
		Status      string `json:"status"`
		AccessToken string `json:"access_token"`
		Expires     string `json:"expires"`
		AccountID   string `json:"account_id"`
		UserID      string `json:"user_id"`
		PlanType    string `json:"plan_type"`
		Error       *struct {
			Code      string `json:"code"`
			Stage     string `json:"stage"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rawResult, &res); err != nil {
		return WebSessionOutcome{}, &AuthServiceError{Code: "stream_invalid"}
	}
	if res.Status != "session_ready" {
		if res.Error != nil && res.Error.Code != "" {
			return WebSessionOutcome{}, &AuthServiceError{
				Code:      res.Error.Code,
				Stage:     res.Error.Stage,
				Retryable: res.Error.Retryable,
			}
		}
		return WebSessionOutcome{}, &AuthServiceError{Code: "stream_invalid"}
	}
	if strings.TrimSpace(res.AccessToken) == "" || strings.TrimSpace(res.Expires) == "" {
		return WebSessionOutcome{}, &AuthServiceError{Code: "session_incomplete"}
	}
	return WebSessionOutcome{
		AccessToken: res.AccessToken,
		Expires:     res.Expires,
		AccountID:   res.AccountID,
		UserID:      res.UserID,
		PlanType:    res.PlanType,
	}, nil
}

type CodexAuthRequest struct {
	TaskID            string
	Email             string
	Password          string
	MFASecret         *string
	AuthURL           string
	Proxy             ProxySpec
	WorkspacePolicy   string
	ExpectedAccountID string
	ExpiresAt         time.Time
}

type SelectedWorkspace struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

type CodexAuthOutcome struct {
	CallbackURL       string
	SelectedWorkspace *SelectedWorkspace
	SelectionReason   string
	CandidateCount    int
}

func (c *AuthServiceClient) AuthenticateCodex(ctx context.Context, cfg config.AuthServiceSettings, in CodexAuthRequest, onProgress func(stage string)) (CodexAuthOutcome, error) {
	taskID := strings.ToLower(strings.TrimSpace(in.TaskID))
	policy := in.WorkspacePolicy
	if policy == "" {
		policy = "auto"
	}
	payload := map[string]any{
		"protocol_version": 2,
		"task_id":          taskID,
		"email":            strings.ToLower(strings.TrimSpace(in.Email)),
		"password":         in.Password, // Never trim passwords
		"mfa_secret":       in.MFASecret,
		"auth_url":         in.AuthURL,
		"proxy":            in.Proxy.PayloadValue(),
		"workspace_policy": policy,
		"expires_at":       in.ExpiresAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	if strings.TrimSpace(in.ExpectedAccountID) != "" {
		payload["expected_account_id"] = strings.TrimSpace(in.ExpectedAccountID)
	}
	rawResult, err := c.consumeNDJSON(ctx, cfg, "/v2/authenticate", taskID, in.ExpiresAt, payload, onProgress)
	if err != nil {
		return CodexAuthOutcome{}, err
	}
	var res struct {
		Status            string             `json:"status"`
		CallbackURL       string             `json:"callback_url"`
		SelectedWorkspace *SelectedWorkspace `json:"selected_workspace"`
		SelectionReason   string             `json:"selection_reason"`
		CandidateCount    int                `json:"candidate_count"`
		Error             *struct {
			Code      string `json:"code"`
			Stage     string `json:"stage"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rawResult, &res); err != nil {
		return CodexAuthOutcome{}, &AuthServiceError{Code: "stream_invalid"}
	}
	if res.Status != "callback_ready" {
		if res.Error != nil && res.Error.Code != "" {
			return CodexAuthOutcome{}, &AuthServiceError{
				Code:      res.Error.Code,
				Stage:     res.Error.Stage,
				Retryable: res.Error.Retryable,
			}
		}
		return CodexAuthOutcome{}, &AuthServiceError{Code: "stream_invalid"}
	}
	if strings.TrimSpace(res.CallbackURL) == "" {
		return CodexAuthOutcome{}, &AuthServiceError{Code: "callback_invalid"}
	}
	return CodexAuthOutcome{
		CallbackURL:       res.CallbackURL,
		SelectedWorkspace: res.SelectedWorkspace,
		SelectionReason:   res.SelectionReason,
		CandidateCount:    res.CandidateCount,
	}, nil
}

func (c *AuthServiceClient) consumeNDJSON(
	ctx context.Context,
	cfg config.AuthServiceSettings,
	path string,
	taskID string,
	expiresAt time.Time,
	payload map[string]any,
	onProgress func(stage string),
) (json.RawMessage, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" || strings.TrimSpace(cfg.ServiceToken) == "" {
		return nil, &AuthServiceError{Code: "configuration_invalid"}
	}
	budget := time.Until(expiresAt)
	if budget <= 0 {
		return nil, &AuthServiceError{Code: "expired"}
	}
	reqCtx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, &AuthServiceError{Code: "invalid_request", Detail: err.Error()}
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, &AuthServiceError{Code: "configuration_invalid", Detail: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+cfg.ServiceToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson")

	// Idle timer aborts hung streams if no heartbeat/progress arrives within idleTimeout
	idleDur := c.idleTimeout
	if idleDur <= 0 {
		idleDur = authServiceIdleTimeout
	}
	idleTriggered := false
	idleTimer := time.AfterFunc(idleDur, func() {
		idleTriggered = true
		cancel()
	})
	defer idleTimer.Stop()

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			go c.CancelTask(context.Background(), cfg, taskID)
			return nil, &AuthServiceError{Code: "canceled"}
		}
		if idleTriggered {
			go c.CancelTask(context.Background(), cfg, taskID)
			return nil, &AuthServiceError{Code: "upstream_timeout"}
		}
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			go c.CancelTask(context.Background(), cfg, taskID)
			return nil, &AuthServiceError{Code: "expired"}
		}
		return nil, &AuthServiceError{Code: "upstream_network_error", Retryable: true, Detail: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		code := "upstream_rejected"
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable
		var errBody struct {
			Error struct {
				Code      string `json:"code"`
				Retryable bool   `json:"retryable"`
			} `json:"error"`
		}
		if json.Unmarshal(rawErr, &errBody) == nil && errBody.Error.Code != "" {
			code = errBody.Error.Code
			retryable = errBody.Error.Retryable || retryable
		} else if resp.StatusCode == http.StatusUnauthorized {
			code = "unauthorized"
		} else if resp.StatusCode == http.StatusTooManyRequests {
			code = "capacity_exceeded"
		} else if resp.StatusCode == http.StatusServiceUnavailable {
			code = "engine_not_ready"
		}
		retryAfter := parseRetryAfterHeader(resp.Header.Get("Retry-After"))
		return nil, &AuthServiceError{
			Code:       code,
			StatusCode: resp.StatusCode,
			Retryable:  retryable,
			RetryAfter: retryAfter,
		}
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(ct, "application/x-ndjson") {
		return nil, &AuthServiceError{Code: "stream_invalid"}
	}

	reader := bufio.NewReaderSize(io.LimitReader(resp.Body, authServiceMaxStreamSize+1), 16*1024)
	seq := 0
	accepted := false
	totalBytes := 0
	var outcome json.RawMessage

	for {
		idleTimer.Reset(idleDur)
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			totalBytes += len(line)
			if totalBytes > authServiceMaxStreamSize || len(line) > authServiceMaxLineBytes {
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(trimmed) == 0 {
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
			var event struct {
				Type    string          `json:"type"`
				TaskID  string          `json:"task_id"`
				Seq     int             `json:"seq"`
				Stage   string          `json:"stage"`
				Payload json.RawMessage `json:"payload"`
			}
			if uErr := json.Unmarshal(trimmed, &event); uErr != nil {
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
			seq++
			if outcome != nil || event.TaskID != taskID || event.Seq != seq {
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
			if !accepted && event.Type != "accepted" {
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
			switch event.Type {
			case "accepted":
				if accepted {
					return nil, &AuthServiceError{Code: "stream_invalid"}
				}
				accepted = true
				if onProgress != nil && event.Stage != "" {
					onProgress(event.Stage)
				}
			case "progress", "heartbeat":
				if onProgress != nil && event.Stage != "" {
					onProgress(event.Stage)
				}
			case "result":
				outcome = event.Payload
			default:
				return nil, &AuthServiceError{Code: "stream_invalid"}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			if ctx.Err() != nil {
				go c.CancelTask(context.Background(), cfg, taskID)
				return nil, &AuthServiceError{Code: "canceled"}
			}
			if idleTriggered {
				go c.CancelTask(context.Background(), cfg, taskID)
				return nil, &AuthServiceError{Code: "upstream_timeout"}
			}
			if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
				go c.CancelTask(context.Background(), cfg, taskID)
				return nil, &AuthServiceError{Code: "expired"}
			}
			return nil, &AuthServiceError{Code: "upstream_network_error", Retryable: true, Detail: err.Error()}
		}
	}
	if outcome == nil {
		return nil, &AuthServiceError{Code: "stream_invalid"}
	}
	return outcome, nil
}

func parseRetryAfterHeader(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}
