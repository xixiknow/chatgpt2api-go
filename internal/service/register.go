package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

const (
	regAuthBase     = "https://auth.openai.com"
	regPlatformBase = "https://platform.openai.com"
	regClientID     = "app_2SKx67EdpoN0G6j64rFvigXD"
	regRedirectURI  = "https://platform.openai.com/auth/callback"
	regAudience     = "https://api.openai.com/v1"
	regAuth0Client  = "eyJuYW1lIjoiYXV0aDAtc3BhLWpzIiwidmVyc2lvbiI6IjEuMjEuMCJ9"
	regUserAgent    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)

var errRegAccountDeleted = errors.New("account deleted or banned (403)")

type RegisterConfig struct {
	Mode            string     `json:"mode"`             // "total" | "quota" | "available"
	Total           int        `json:"total"`            // target total count in "total" mode
	Threads         int        `json:"threads"`          // concurrent workers
	Proxy           string     `json:"proxy"`            // outbound proxy override
	TargetQuota     int        `json:"target_quota"`     // target remaining quota in "quota" mode
	TargetAvailable int        `json:"target_available"` // target active accounts in "available" mode
	CheckInterval   int        `json:"check_interval"`   // seconds between pool checks
	FixedPassword   string     `json:"fixed_password"`   // optional fixed password
	Mail            MailConfig `json:"mail"`
}

type RegisterLogEntry struct {
	Time  string `json:"time"`
	Text  string `json:"text"`
	Color string `json:"color"` // "" | "green" | "red" | "yellow"
}

type RegisterService struct {
	repo     *repository.Repository
	accounts *AccountService
	proxy    *ProxyService
	logs     *LogService

	mu            sync.Mutex
	cfg           RegisterConfig
	running       bool
	repairing     bool
	cancel        context.CancelFunc
	startedAt     time.Time
	success       int
	fail          int
	completed     int
	activeWorkers int
	console       []RegisterLogEntry
	seq           int
}

func NewRegisterService(repo *repository.Repository, accounts *AccountService, proxy *ProxyService, logs *LogService) *RegisterService {
	s := &RegisterService{
		repo:     repo,
		accounts: accounts,
		proxy:    proxy,
		logs:     logs,
		cfg: RegisterConfig{
			Mode:            "total",
			Total:           10,
			Threads:         2,
			TargetQuota:     50,
			TargetAvailable: 10,
			CheckInterval:   30,
			Mail: MailConfig{
				RequestTimeout: 30,
				WaitTimeout:    60,
				WaitInterval:   3,
				Providers:      []MailProviderEntry{},
			},
		},
		console: []RegisterLogEntry{},
	}
	s.loadConfig()
	return s
}

func (s *RegisterService) configPath() string {
	return filepath.Join("data", "register.json")
}

func (s *RegisterService) loadConfig() {
	data, err := os.ReadFile(s.configPath())
	if err == nil {
		_ = json.Unmarshal(data, &s.cfg)
	}
	if s.cfg.Mode == "" {
		s.cfg.Mode = "total"
	}
	if s.cfg.Threads <= 0 {
		s.cfg.Threads = 2
	}
	if s.cfg.Total <= 0 {
		s.cfg.Total = 10
	}
	if s.cfg.CheckInterval <= 0 {
		s.cfg.CheckInterval = 30
	}
	if s.cfg.Mail.Providers == nil {
		s.cfg.Mail.Providers = []MailProviderEntry{}
	}
}

func (s *RegisterService) SaveConfig(next RegisterConfig) (RegisterConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || s.repairing {
		return s.cfg, errors.New("运行中无法修改配置，请先停止任务")
	}
	if next.Mode == "" {
		next.Mode = "total"
	}
	next.Threads = min(max(next.Threads, 1), 16)
	next.Total = max(next.Total, 1)
	next.CheckInterval = max(next.CheckInterval, 5)
	if next.Mail.RequestTimeout <= 0 {
		next.Mail.RequestTimeout = 30
	}
	if next.Mail.WaitTimeout <= 0 {
		next.Mail.WaitTimeout = 60
	}
	if next.Mail.WaitInterval <= 0 {
		next.Mail.WaitInterval = 3
	}
	if next.Mail.Providers == nil {
		next.Mail.Providers = []MailProviderEntry{}
	}
	s.cfg = next
	_ = os.MkdirAll("data", 0755)
	data, _ := json.MarshalIndent(s.cfg, "", "  ")
	if err := os.WriteFile(s.configPath(), data, 0600); err != nil {
		return s.cfg, err
	}
	return s.cfg, nil
}

func (s *RegisterService) Snapshot(ctx context.Context) map[string]any {
	summary, _ := s.accounts.Summary(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	elapsed := 0.0
	if !s.startedAt.IsZero() && (s.running || s.repairing) {
		elapsed = time.Since(s.startedAt).Seconds()
	}
	avg := 0.0
	if s.success > 0 && elapsed > 0 {
		avg = elapsed / float64(s.success)
	}
	rate := 0.0
	if s.completed > 0 {
		rate = float64(s.success) * 100 / float64(s.completed)
	}
	logsCopy := make([]RegisterLogEntry, len(s.console))
	copy(logsCopy, s.console)
	return map[string]any{
		"config":            s.cfg,
		"running":           s.running,
		"repairing":         s.repairing,
		"success":           s.success,
		"fail":              s.fail,
		"completed":         s.completed,
		"active_workers":    s.activeWorkers,
		"elapsed_seconds":   elapsed,
		"avg_seconds":       avg,
		"success_rate":      rate,
		"current_quota":     summary["quota"],
		"current_available": summary["active"],
		"abnormal_count":    summary["abnormal"],
		"logs":              logsCopy,
		"seq":               s.seq,
	}
}

func (s *RegisterService) appendLog(text string, color string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.console = append(s.console, RegisterLogEntry{
		Time:  time.Now().Format("15:04:05"),
		Text:  text,
		Color: color,
	})
	if len(s.console) > 300 {
		s.console = s.console[len(s.console)-300:]
	}
	s.seq++
}

func (s *RegisterService) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || s.repairing {
		return
	}
	s.success, s.fail, s.completed = 0, 0, 0
	s.startedAt = time.Time{}
	s.console = []RegisterLogEntry{}
	s.seq++
}

func (s *RegisterService) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		s.appendLog("收到停止信号，正在等待当前进行中的任务收尾...", "yellow")
		cancel()
	}
}

func (s *RegisterService) Start() error {
	s.mu.Lock()
	if s.running || s.repairing {
		s.mu.Unlock()
		return errors.New("已有注册或修复任务正在运行")
	}
	if _, _, err := selectMailEntry(s.cfg.Mail, "", "", ""); err != nil {
		s.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.running = true
	s.cancel = cancel
	s.startedAt = time.Now()
	s.seq++
	cfg := s.cfg
	s.mu.Unlock()

	s.appendLog(fmt.Sprintf("启动自动注册流水线（模式=%s，并发=%d）", cfg.Mode, cfg.Threads), "green")
	go s.runPipeline(ctx, cfg)
	return nil
}

func (s *RegisterService) RepairAbnormal() error {
	s.mu.Lock()
	if s.running || s.repairing {
		s.mu.Unlock()
		return errors.New("已有注册或修复任务正在运行")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.repairing = true
	s.cancel = cancel
	s.startedAt = time.Now()
	s.seq++
	cfg := s.cfg
	s.mu.Unlock()

	s.appendLog("开始扫描并修复异常账号...", "yellow")
	go s.runRepair(ctx, cfg)
	return nil
}

func (s *RegisterService) runPipeline(ctx context.Context, cfg RegisterConfig) {
	defer func() {
		s.mu.Lock()
		s.running = false
		s.cancel = nil
		s.activeWorkers = 0
		s.seq++
		s.mu.Unlock()
		s.appendLog("自动注册流水线已结束", "yellow")
	}()

	taskIdx := 0
	runBatch := func(count int) {
		var wg sync.WaitGroup
		sem := make(chan struct{}, max(1, cfg.Threads))
		for range count {
			if ctx.Err() != nil {
				break
			}
			taskIdx++
			idx := taskIdx
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				s.mu.Lock()
				s.activeWorkers++
				s.seq++
				s.mu.Unlock()
				defer func() {
					s.mu.Lock()
					s.activeWorkers--
					s.seq++
					s.mu.Unlock()
				}()
				s.registerOne(ctx, cfg, idx)
			}()
		}
		wg.Wait()
	}

	switch cfg.Mode {
	case "quota", "available":
		for ctx.Err() == nil {
			summary, err := s.accounts.Summary(ctx)
			if err != nil {
				s.appendLog("查询号池统计失败: "+err.Error(), "red")
			} else {
				need := 0
				if cfg.Mode == "quota" {
					cur := int(summary["quota"])
					if cur < cfg.TargetQuota {
						need = max(1, min(cfg.Threads, (cfg.TargetQuota-cur+2)/3))
						s.appendLog(fmt.Sprintf("当前剩余额度 %d < 目标 %d，启动 %d 个补池任务", cur, cfg.TargetQuota, need), "yellow")
					}
				} else {
					cur := int(summary["active"])
					if cur < cfg.TargetAvailable {
						need = min(cfg.Threads, cfg.TargetAvailable-cur)
						s.appendLog(fmt.Sprintf("当前可用账号 %d < 目标 %d，启动 %d 个补池任务", cur, cfg.TargetAvailable, need), "yellow")
					}
				}
				if need > 0 {
					runBatch(need)
					continue
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(max(5, cfg.CheckInterval)) * time.Second):
			}
		}
	default:
		runBatch(max(1, cfg.Total))
	}
}

func (s *RegisterService) registerOne(ctx context.Context, cfg RegisterConfig, idx int) {
	started := time.Now()
	logStep := func(msg string, color string) {
		s.appendLog(fmt.Sprintf("[任务%d] %s", idx, msg), color)
	}
	logStep("开始创建临时邮箱", "")
	mailbox, err := CreateTempMailbox(ctx, cfg.Mail)
	if err != nil {
		s.recordAttempt(false)
		logStep("创建邮箱失败: "+err.Error(), "red")
		return
	}
	password := strings.TrimSpace(cfg.FixedPassword)
	if password == "" {
		password = generateRandomPassword(16)
	}
	logStep(fmt.Sprintf("邮箱就绪: %s", mailbox.Address), "")

	reg := newPlatformRegistrar(cfg.Proxy, s.proxy)
	tokens, err := reg.register(ctx, cfg.Mail, &mailbox, password, logStep)
	if err != nil {
		s.recordAttempt(false)
		logStep(fmt.Sprintf("注册失败 (%.1fs): %v", time.Since(started).Seconds(), err), "red")
		return
	}
	mbBytes, _ := json.Marshal(mailbox)
	acc := repository.Account{
		AccessToken:  tokens["access_token"],
		RefreshToken: tokens["refresh_token"],
		IDToken:      tokens["id_token"],
		Password:     password,
		MailboxJSON:  string(mbBytes),
	}
	if _, _, _, _, err := s.accounts.Add(ctx, []repository.Account{acc}); err != nil {
		s.recordAttempt(false)
		logStep("入库失败: "+err.Error(), "red")
		return
	}
	s.recordAttempt(true)
	logStep(fmt.Sprintf("%s 注册成功并已入池 (%.1fs)", mailbox.Address, time.Since(started).Seconds()), "green")
	if s.logs != nil {
		s.logs.AccountEvent("自动注册账号成功", "success", map[string]any{"email": mailbox.Address})
	}
}

func (s *RegisterService) runRepair(ctx context.Context, cfg RegisterConfig) {
	defer func() {
		s.mu.Lock()
		s.repairing = false
		s.cancel = nil
		s.activeWorkers = 0
		s.seq++
		s.mu.Unlock()
		s.appendLog("异常账号修复任务已结束", "yellow")
	}()
	items, _, _, err := s.accounts.List(ctx, 1, 500, "", "", "异常")
	if err != nil {
		s.appendLog("读取异常账号列表失败: "+err.Error(), "red")
		return
	}
	if len(items) == 0 {
		s.appendLog("当前号池中没有异常账号", "green")
		return
	}
	s.appendLog(fmt.Sprintf("共发现 %d 个异常账号，开始逐个修复", len(items)), "yellow")
	for i, acc := range items {
		if ctx.Err() != nil {
			return
		}
		email := ""
		if acc.Email != nil {
			email = *acc.Email
		}
		logStep := func(msg string, color string) {
			s.appendLog(fmt.Sprintf("[修复 %d/%d %s] %s", i+1, len(items), email, msg), color)
		}
		if acc.RefreshToken != "" {
			logStep("尝试通过 RefreshToken 刷新凭证", "")
			if newTok, err := s.accounts.RefreshToken(ctx, acc.AccessToken, true); err == nil && newTok != "" && newTok != acc.AccessToken {
				if _, err := s.accounts.RefreshQuota(ctx, newTok); err == nil {
					s.recordAttempt(true)
					logStep("通过 RefreshToken 恢复成功", "green")
					continue
				}
			}
		}
		password := strings.TrimSpace(acc.Password)
		if password == "" {
			password = strings.TrimSpace(cfg.FixedPassword)
		}
		if password == "" {
			s.recordAttempt(false)
			logStep("缺少保存密码且未设置固定密码，跳过重登", "yellow")
			continue
		}
		var mb Mailbox
		if acc.MailboxJSON != "" {
			_ = json.Unmarshal([]byte(acc.MailboxJSON), &mb)
		}
		if mb.Address == "" {
			mb.Address = email
		}
		reg := newPlatformRegistrar(cfg.Proxy, s.proxy)
		tokens, err := reg.reauthenticate(ctx, cfg.Mail, email, password, &mb, logStep)
		if errors.Is(err, errRegAccountDeleted) {
			s.recordAttempt(false)
			logStep("账号已被封禁/删除 (403)，自动移除并清理临时邮箱", "red")
			_, _ = s.accounts.Delete(ctx, []string{acc.AccessToken})
			_ = DeleteTempMailbox(ctx, cfg.Mail, mb)
			continue
		}
		if err != nil {
			s.recordAttempt(false)
			logStep("重登修复失败: "+err.Error(), "red")
			continue
		}
		mbBytes, _ := json.Marshal(mb)
		updated := repository.Account{
			AccessToken:  tokens["access_token"],
			RefreshToken: firstNonEmpty(tokens["refresh_token"], acc.RefreshToken),
			IDToken:      firstNonEmpty(tokens["id_token"], acc.IDToken),
			Password:     password,
			MailboxJSON:  string(mbBytes),
		}
		if _, _, _, _, err := s.accounts.Add(ctx, []repository.Account{updated}); err != nil {
			s.recordAttempt(false)
			logStep("更新恢复后账号失败: "+err.Error(), "red")
			continue
		}
		s.recordAttempt(true)
		logStep("账号已重登恢复正常", "green")
	}
}

func (s *RegisterService) recordAttempt(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed++
	if ok {
		s.success++
	} else {
		s.fail++
	}
	s.seq++
}

type platformRegistrar struct {
	client       *http.Client
	deviceID     string
	codeVerifier string
}

func newPlatformRegistrar(proxyURL string, proxySvc *ProxyService) *platformRegistrar {
	jar, _ := cookiejar.New(nil)
	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	if proxyURL == "" && proxySvc != nil && proxySvc.config != nil {
		proxyURL = proxySvc.config.Proxy
	}
	if strings.TrimSpace(proxyURL) != "" {
		if parsed, err := url.Parse(strings.TrimSpace(proxyURL)); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &platformRegistrar{
		client:   &http.Client{Timeout: 60 * time.Second, Jar: jar, Transport: transport},
		deviceID: uuid.NewString(),
	}
}

func (r *platformRegistrar) register(ctx context.Context, mailCfg MailConfig, mailbox *Mailbox, password string, logStep func(string, string)) (map[string]string, error) {
	email := mailbox.Address
	if err := r.authorize(ctx, email, logStep); err != nil {
		return nil, err
	}
	logStep("提交邮箱与密码注册", "")
	sentinel, err := r.buildSentinel(ctx, "username_password_create")
	if err != nil {
		return nil, err
	}
	status, data, err := r.postJSON(ctx, regAuthBase+"/api/accounts/user/register", regAuthBase+"/create-account/password", sentinel, map[string]any{"username": email, "password": password})
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("user_register HTTP %d: %v %v", status, err, data)
	}
	logStep("请求发送注册验证码", "")
	if err := r.sendOTP(ctx, regAuthBase+"/create-account/password"); err != nil {
		return nil, err
	}
	logStep("等待接收注册验证码...", "")
	code, err := WaitForOTPCode(ctx, mailCfg, mailbox)
	if err != nil {
		return nil, err
	}
	logStep("收到验证码: "+code+"，开始校验", "")
	if status, data, err := r.validateOTP(ctx, code); err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("validate_otp HTTP %d: %v %v", status, err, data)
	}
	logStep("创建账号资料", "")
	sentinel, err = r.buildSentinel(ctx, "oauth_create_account")
	if err != nil {
		return nil, err
	}
	status, data, err = r.postJSON(ctx, regAuthBase+"/api/accounts/create_account", regAuthBase+"/about-you", sentinel, map[string]any{
		"name": randomFullName(), "birthdate": randomBirthdate(),
	})
	if err != nil || (status != http.StatusOK && status != http.StatusFound) {
		return nil, fmt.Errorf("create_account HTTP %d: %v %v", status, err, data)
	}
	continueURL := strField(data, "continue_url")
	if continueURL == "" {
		continueURL = regAuthBase + "/sign-in-with-chatgpt/codex/consent"
	}
	logStep("换取 OAuth Token", "")
	return r.exchangeTokens(ctx, continueURL)
}

func (r *platformRegistrar) reauthenticate(ctx context.Context, mailCfg MailConfig, email string, password string, mailbox *Mailbox, logStep func(string, string)) (map[string]string, error) {
	if err := r.authorize(ctx, email, logStep); err != nil {
		return nil, err
	}
	logStep("校验账号密码", "")
	sentinel, _ := r.buildSentinel(ctx, "username_password_login")
	status, data, err := r.postJSON(ctx, regAuthBase+"/api/accounts/password/verify", regAuthBase+"/login/password", sentinel, map[string]any{"password": password})
	if status == http.StatusForbidden {
		return nil, errRegAccountDeleted
	}
	if err != nil || (status != http.StatusOK && status != http.StatusFound) {
		return nil, fmt.Errorf("password_verify HTTP %d: %v", status, err)
	}
	page, _ := data["page"].(map[string]any)
	if strField(page, "type") == "email_otp_verification" {
		logStep("需要邮箱二次验证，发送登录验证码", "")
		if err := r.sendOTP(ctx, regAuthBase+"/email-verification"); err != nil {
			return nil, err
		}
		code, err := WaitForOTPCode(ctx, mailCfg, mailbox)
		if err != nil {
			return nil, err
		}
		logStep("收到登录验证码: "+code, "")
		st, _, err := r.validateOTP(ctx, code)
		if st == http.StatusForbidden {
			return nil, errRegAccountDeleted
		}
		if err != nil || st != http.StatusOK {
			return nil, fmt.Errorf("login_otp HTTP %d: %v", st, err)
		}
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://chatgpt.com/api/auth/session", nil)
	req.Header.Set("User-Agent", regUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var session map[string]any
	_ = json.Unmarshal(body, &session)
	tok := strField(session, "accessToken")
	if tok == "" {
		return nil, fmt.Errorf("session 未返回 accessToken (HTTP %d)", resp.StatusCode)
	}
	return map[string]string{"access_token": tok}, nil
}

func (r *platformRegistrar) authorize(ctx context.Context, email string, logStep func(string, string)) error {
	logStep("发起 Platform OAuth 授权", "")
	u, _ := url.Parse(regAuthBase)
	r.client.Jar.SetCookies(u, []*http.Cookie{{Name: "oai-did", Value: r.deviceID, Path: "/"}})
	rawVerifier := make([]byte, 64)
	_, _ = rand.Read(rawVerifier)
	r.codeVerifier = base64.RawURLEncoding.EncodeToString(rawVerifier)
	sum := sha256.Sum256([]byte(r.codeVerifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	params := url.Values{
		"issuer":                {regAuthBase},
		"client_id":             {regClientID},
		"audience":              {regAudience},
		"redirect_uri":          {regRedirectURI},
		"device_id":             {r.deviceID},
		"screen_hint":           {"login_or_signup"},
		"max_age":               {"0"},
		"login_hint":            {email},
		"scope":                 {"openid profile email offline_access"},
		"response_type":         {"code"},
		"response_mode":         {"query"},
		"state":                 {randomAlphaNum(32)},
		"nonce":                 {randomAlphaNum(32)},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"auth0Client":           {regAuth0Client},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, regAuthBase+"/api/accounts/authorize?"+params.Encode(), nil)
	req.Header.Set("User-Agent", regUserAgent)
	req.Header.Set("Referer", regPlatformBase+"/")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("authorize HTTP %d", resp.StatusCode)
	}
	return nil
}

func (r *platformRegistrar) sendOTP(ctx context.Context, referer string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, regAuthBase+"/api/accounts/email-otp/send", nil)
	req.Header.Set("User-Agent", regUserAgent)
	req.Header.Set("Referer", referer)
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusFound {
		return fmt.Errorf("send_otp HTTP %d", resp.StatusCode)
	}
	return nil
}

func (r *platformRegistrar) validateOTP(ctx context.Context, code string) (int, map[string]any, error) {
	status, data, err := r.postJSON(ctx, regAuthBase+"/api/accounts/email-otp/validate", regAuthBase+"/email-verification", "", map[string]any{"code": code})
	if err == nil && status == http.StatusOK {
		return status, data, nil
	}
	sentinel, _ := r.buildSentinel(ctx, "authorize_continue")
	return r.postJSON(ctx, regAuthBase+"/api/accounts/email-otp/validate", regAuthBase+"/email-verification", sentinel, map[string]any{"code": code})
}

func (r *platformRegistrar) exchangeTokens(ctx context.Context, consentURL string) (map[string]string, error) {
	if strings.HasPrefix(consentURL, "/") {
		consentURL = regAuthBase + consentURL
	}
	noRedirect := *r.client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cur := consentURL
	code := ""
	for range 10 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cur, nil)
		req.Header.Set("User-Agent", regUserAgent)
		resp, err := noRedirect.Do(req)
		if err != nil {
			return nil, err
		}
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		resp.Body.Close()
		if c := extractCodeParam(loc); c != "" {
			code = c
			break
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || loc == "" {
			break
		}
		if strings.HasPrefix(loc, "/") {
			cur = regAuthBase + loc
		} else {
			cur = loc
		}
	}
	if code == "" {
		// Try workspace selection from oai-client-auth-session cookie
		u, _ := url.Parse(regAuthBase)
		for _, ck := range r.client.Jar.Cookies(u) {
			if ck.Name == "oai-client-auth-session" {
				first := strings.SplitN(ck.Value, ".", 2)[0]
				if raw, err := base64.RawURLEncoding.DecodeString(first); err == nil {
					var sess map[string]any
					if json.Unmarshal(raw, &sess) == nil {
						if wsList := sliceField(sess, "workspaces"); len(wsList) > 0 {
							wsID := strField(wsList[0], "id")
							if wsID != "" {
								reqBody, _ := json.Marshal(map[string]string{"workspace_id": wsID})
								req, _ := http.NewRequestWithContext(ctx, http.MethodPost, regAuthBase+"/api/accounts/workspace/select", bytes.NewReader(reqBody))
								r.setJSONHeaders(req, consentURL, "")
								if resp, err := noRedirect.Do(req); err == nil {
									loc := resp.Header.Get("Location")
									resp.Body.Close()
									code = extractCodeParam(loc)
								}
							}
						}
					}
				}
			}
		}
	}
	if code == "" {
		return nil, errors.New("未能从授权回调中提取 OAuth code")
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {regRedirectURI},
		"client_id":     {regClientID},
		"code_verifier": {r.codeVerifier},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, regAuthBase+"/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", regUserAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	if resp.StatusCode != http.StatusOK || strField(data, "access_token") == "" {
		return nil, fmt.Errorf("oauth_token HTTP %d: %s", resp.StatusCode, string(raw))
	}
	return map[string]string{
		"access_token":  strField(data, "access_token"),
		"refresh_token": strField(data, "refresh_token"),
		"id_token":      strField(data, "id_token"),
	}, nil
}

func (r *platformRegistrar) postJSON(ctx context.Context, endpoint string, referer string, sentinel string, payload any) (int, map[string]any, error) {
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	r.setJSONHeaders(req, referer, sentinel)
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	data := map[string]any{}
	_ = json.Unmarshal(raw, &data)
	return resp.StatusCode, data, nil
}

func (r *platformRegistrar) setJSONHeaders(req *http.Request, referer string, sentinel string) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", regAuthBase)
	req.Header.Set("Referer", referer)
	req.Header.Set("User-Agent", regUserAgent)
	req.Header.Set("oai-device-id", r.deviceID)
	if sentinel != "" {
		req.Header.Set("openai-sentinel-token", sentinel)
	}
}

func (r *platformRegistrar) buildSentinel(ctx context.Context, flow string) (string, error) {
	pReq := "gAAAAAC" + sentinelConfigB64(1, 20)
	reqPayload, _ := json.Marshal(map[string]any{"p": pReq, "id": r.deviceID, "flow": flow})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://sentinel.openai.com/backend-api/sentinel/req", bytes.NewReader(reqPayload))
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	req.Header.Set("Referer", "https://sentinel.openai.com/backend-api/sentinel/frame.html")
	req.Header.Set("Origin", "https://sentinel.openai.com")
	req.Header.Set("User-Agent", regUserAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data map[string]any
	_ = json.Unmarshal(raw, &data)
	tok := strField(data, "token")
	if resp.StatusCode != http.StatusOK || tok == "" {
		return "", fmt.Errorf("sentinel_req HTTP %d", resp.StatusCode)
	}
	pVal := pReq
	if pow, ok := data["proofofwork"].(map[string]any); ok {
		if reqd, _ := pow["required"].(bool); reqd {
			seed := strField(pow, "seed")
			diff := strField(pow, "difficulty")
			if seed != "" {
				pVal = solveSentinelFNV(seed, diff)
			}
		}
	}
	out, _ := json.Marshal(map[string]any{"p": pVal, "t": "", "c": tok, "id": r.deviceID, "flow": flow})
	return string(out), nil
}

func sentinelConfigB64(iter int, elapsed int) string {
	now := time.Now().UTC()
	arr := []any{
		"1920x1080",
		now.Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)"),
		4294705152,
		iter,
		regUserAgent,
		"https://sentinel.openai.com/sentinel/20260124ceb8/sdk.js",
		nil, nil, "en-US", elapsed,
		"plugins-undefined", "location", "Object",
		12000.5, uuid.NewString(), "", 8, float64(now.UnixMilli()) - 12000.5,
	}
	b, _ := json.Marshal(arr)
	return base64.StdEncoding.EncodeToString(b)
}

func fnv1a32Hex(text string) string {
	var h uint32 = 2166136261
	for i := 0; i < len(text); i++ {
		h ^= uint32(text[i])
		h *= 16777619
	}
	h ^= h >> 16
	h *= 2246822507
	h ^= h >> 13
	h *= 3266489909
	h ^= h >> 16
	return fmt.Sprintf("%08x", h)
}

func solveSentinelFNV(seed string, difficulty string) string {
	if difficulty == "" {
		difficulty = "0"
	}
	started := time.Now()
	for i := range 500000 {
		payload := sentinelConfigB64(i, int(time.Since(started).Milliseconds()))
		h := fnv1a32Hex(seed + payload)
		if len(h) >= len(difficulty) && h[:len(difficulty)] <= difficulty {
			return "gAAAAAB" + payload + "~S"
		}
	}
	return "gAAAAABwQ8Lk5FbGpA2NcR9dShT6gYjU7VxZ4D" + base64.StdEncoding.EncodeToString([]byte(`"None"`))
}

func extractCodeParam(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.Query().Get("code"))
}

func generateRandomPassword(length int) string {
	const upper, lower, digits, sym = "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcdefghijklmnopqrstuvwxyz", "0123456789", "!@#$%"
	all := upper + lower + digits + sym
	return randomFromAlphabet(upper, 2) + randomFromAlphabet(lower, 4) + randomFromAlphabet(digits, 4) + randomFromAlphabet(sym, 2) + randomFromAlphabet(all, max(4, length-12))
}

func randomFullName() string {
	first := []string{"James", "Robert", "John", "Michael", "David", "Mary", "Emma", "Olivia"}
	last := []string{"Smith", "Johnson", "Williams", "Brown", "Jones", "Garcia", "Miller"}
	n1, _ := rand.Int(rand.Reader, big.NewInt(int64(len(first))))
	n2, _ := rand.Int(rand.Reader, big.NewInt(int64(len(last))))
	return first[n1.Int64()] + " " + last[n2.Int64()]
}

func randomBirthdate() string {
	y, _ := rand.Int(rand.Reader, big.NewInt(10))
	m, _ := rand.Int(rand.Reader, big.NewInt(12))
	d, _ := rand.Int(rand.Reader, big.NewInt(28))
	return fmt.Sprintf("%04d-%02d-%02d", 1996+y.Int64(), 1+m.Int64(), 1+d.Int64())
}
