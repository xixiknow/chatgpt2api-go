package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/google/uuid"
)

const (
	AuthModeCodex   = "codex"
	AuthModeSession = "session"
	maxStoredJobs   = 40
)

type CredentialItemInput struct {
	Email     string `json:"email"`
	Password  string `json:"password"`
	MFASecret string `json:"mfa_secret"`
}

type CredentialImportJobRequest struct {
	Mode            string                `json:"mode"`
	WorkspacePolicy string                `json:"workspace_policy"`
	ProxyID         string                `json:"proxy_id"`
	Items           []CredentialItemInput `json:"items"`
}

type CredentialJobItemSnapshot struct {
	Index      int    `json:"index"`
	Email      string `json:"email"`
	Status     string `json:"status"` // queued | running | succeeded | failed | canceled
	Stage      string `json:"stage"`
	StageLabel string `json:"stage_label"`
	ProxyID    string `json:"proxy_id,omitempty"`
	ProxyName  string `json:"proxy_name,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
	Error      string `json:"error,omitempty"`
	AccountID  string `json:"account_id,omitempty"`
	PlanType   string `json:"plan_type,omitempty"`
}

type CredentialImportJobSnapshot struct {
	ID              string                      `json:"id"`
	Mode            string                      `json:"mode"`
	WorkspacePolicy string                      `json:"workspace_policy"`
	Status          string                      `json:"status"` // running | completed | failed | canceled
	Total           int                         `json:"total"`
	Completed       int                         `json:"completed"`
	Succeeded       int                         `json:"succeeded"`
	Failed          int                         `json:"failed"`
	Canceled        int                         `json:"canceled"`
	CreatedAt       string                      `json:"created_at"`
	UpdatedAt       string                      `json:"updated_at"`
	Items           []CredentialJobItemSnapshot `json:"items"`
}

type credentialImportJob struct {
	mu       sync.Mutex
	snapshot CredentialImportJobSnapshot
	cancel   context.CancelFunc
}

type ReloginOptions struct {
	Mode                   string
	AllowWorkspaceReselect bool
	ProxyID                string
}

type CredentialImportService struct {
	repo      *repository.Repository
	accounts  *AccountService
	proxyPool *ProxyPoolService
	logs      *LogService
	config    *config.Config
	client    *AuthServiceClient
	exchanger *CodexOAuthExchanger
	queue     *LoginQueue

	jobsMu   sync.Mutex
	jobs     map[string]*credentialImportJob
	jobOrder []string

	reloginMu     sync.Mutex
	reloginActive map[string]bool
}

func NewCredentialImportService(
	repo *repository.Repository,
	accounts *AccountService,
	proxyPool *ProxyPoolService,
	logs *LogService,
	cfg *config.Config,
) *CredentialImportService {
	s := &CredentialImportService{
		repo:          repo,
		accounts:      accounts,
		proxyPool:     proxyPool,
		logs:          logs,
		config:        cfg,
		client:        NewAuthServiceClient(),
		exchanger:     NewCodexOAuthExchanger(),
		jobs:          map[string]*credentialImportJob{},
		reloginActive: map[string]bool{},
	}
	s.queue = NewLoginQueue(func() int {
		if s.config == nil {
			return 4
		}
		return s.config.AuthServiceSnapshot().MaxConcurrency
	})
	return s
}

func (s *CredentialImportService) HealthCheck(ctx context.Context) AuthServiceHealth {
	return s.client.HealthCheck(ctx, s.config.AuthServiceSnapshot())
}

func (s *CredentialImportService) StartJob(ctx context.Context, req CredentialImportJobRequest) (CredentialImportJobSnapshot, error) {
	cfg := s.config.AuthServiceSnapshot()
	if cfg.BaseURL == "" || cfg.ServiceToken == "" {
		return CredentialImportJobSnapshot{}, errors.New("请先在「设置 → 认证服务」中配置服务地址和 Service Token")
	}
	if len(req.Items) == 0 {
		return CredentialImportJobSnapshot{}, errors.New("请至少提供一条账号信息")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = cfg.DefaultMode
	}
	if mode != AuthModeCodex && mode != AuthModeSession {
		return CredentialImportJobSnapshot{}, errors.New("不支持的登录模式，仅支持 codex 或 session")
	}
	policy := strings.TrimSpace(req.WorkspacePolicy)
	if policy == "" {
		policy = cfg.WorkspacePolicy
	}
	if policy != "auto" && policy != "prefer_organization" && policy != "prefer_personal" {
		policy = "auto"
	}

	// Pre-validate explicit proxy if chosen
	if strings.TrimSpace(req.ProxyID) != "" && s.proxyPool != nil {
		if _, err := s.proxyPool.ResolveSpec(ctx, req.ProxyID); err != nil {
			return CredentialImportJobSnapshot{}, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	jobID := id32()
	jobCtx, cancel := context.WithCancel(context.Background())

	items := make([]CredentialJobItemSnapshot, len(req.Items))
	for i, it := range req.Items {
		items[i] = CredentialJobItemSnapshot{
			Index:      i,
			Email:      strings.ToLower(strings.TrimSpace(it.Email)),
			Status:     "queued",
			Stage:      "queued",
			StageLabel: AuthStageLabel("queued"),
		}
	}

	job := &credentialImportJob{
		cancel: cancel,
		snapshot: CredentialImportJobSnapshot{
			ID:              jobID,
			Mode:            mode,
			WorkspacePolicy: policy,
			Status:          "running",
			Total:           len(req.Items),
			CreatedAt:       now,
			UpdatedAt:       now,
			Items:           items,
		},
	}

	s.jobsMu.Lock()
	s.jobs[jobID] = job
	s.jobOrder = append(s.jobOrder, jobID)
	if len(s.jobOrder) > maxStoredJobs {
		kept := make([]string, 0, len(s.jobOrder))
		excess := len(s.jobOrder) - maxStoredJobs
		for _, id := range s.jobOrder {
			if excess > 0 {
				if oldJob, ok := s.jobs[id]; ok {
					oldJob.mu.Lock()
					running := oldJob.snapshot.Status == "running"
					oldJob.mu.Unlock()
					if !running {
						delete(s.jobs, id)
						excess--
						continue
					}
				} else {
					excess--
					continue
				}
			}
			kept = append(kept, id)
		}
		s.jobOrder = kept
	}
	s.jobsMu.Unlock()

	priority := LoginPriorityBatch
	if len(req.Items) == 1 {
		priority = LoginPriorityManual
	}
	go s.runJob(jobCtx, job, req.Items, mode, policy, strings.TrimSpace(req.ProxyID), priority)

	return job.cloneSnapshot(), nil
}

func (j *credentialImportJob) cloneSnapshot() CredentialImportJobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	cp := j.snapshot
	cp.Items = append([]CredentialJobItemSnapshot(nil), j.snapshot.Items...)
	return cp
}

func (s *CredentialImportService) GetJob(id string) (CredentialImportJobSnapshot, bool) {
	s.jobsMu.Lock()
	job, ok := s.jobs[id]
	s.jobsMu.Unlock()
	if !ok {
		return CredentialImportJobSnapshot{}, false
	}
	return job.cloneSnapshot(), true
}

func (s *CredentialImportService) ListJobs() []CredentialImportJobSnapshot {
	s.jobsMu.Lock()
	ordered := make([]*credentialImportJob, 0, len(s.jobOrder))
	for i := len(s.jobOrder) - 1; i >= 0; i-- {
		if job, ok := s.jobs[s.jobOrder[i]]; ok {
			ordered = append(ordered, job)
		}
	}
	s.jobsMu.Unlock()

	result := make([]CredentialImportJobSnapshot, 0, len(ordered))
	for _, job := range ordered {
		result = append(result, job.cloneSnapshot())
	}
	return result
}

func (s *CredentialImportService) CancelJob(id string) (CredentialImportJobSnapshot, bool) {
	s.jobsMu.Lock()
	job, ok := s.jobs[id]
	s.jobsMu.Unlock()
	if !ok {
		return CredentialImportJobSnapshot{}, false
	}
	job.cancel()
	job.mu.Lock()
	if job.snapshot.Status == "running" {
		job.snapshot.Status = "canceled"
		job.snapshot.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	job.mu.Unlock()
	return job.cloneSnapshot(), true
}

func (s *CredentialImportService) runJob(
	ctx context.Context,
	job *credentialImportJob,
	inputs []CredentialItemInput,
	mode string,
	policy string,
	explicitProxyID string,
	priority int,
) {
	var wg sync.WaitGroup
	// Track already-allocated proxy IDs within this batch so items spread across all available proxies
	var allocMu sync.Mutex
	batchUsedCount := map[string]int{}

	for i, input := range inputs {
		wg.Add(1)
		go func(idx int, item CredentialItemInput) {
			defer wg.Done()
			s.runJobItem(ctx, job, idx, item, mode, policy, explicitProxyID, priority, &allocMu, batchUsedCount)
		}(i, input)
	}
	wg.Wait()

	job.mu.Lock()
	job.snapshot.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if ctx.Err() != nil {
		job.snapshot.Status = "canceled"
	} else if job.snapshot.Succeeded == 0 && job.snapshot.Failed > 0 {
		job.snapshot.Status = "failed"
	} else {
		job.snapshot.Status = "completed"
	}
	snap := job.snapshot
	job.mu.Unlock()

	if s.logs != nil {
		status := "success"
		if snap.Succeeded == 0 {
			status = "failed"
		}
		s.logs.AccountEvent("账密导入任务结束", status, map[string]any{
			"job_id":    snap.ID,
			"mode":      snap.Mode,
			"total":     snap.Total,
			"succeeded": snap.Succeeded,
			"failed":    snap.Failed,
			"canceled":  snap.Canceled,
		})
	}
}

func (s *CredentialImportService) runJobItem(
	ctx context.Context,
	job *credentialImportJob,
	idx int,
	item CredentialItemInput,
	mode string,
	policy string,
	explicitProxyID string,
	priority int,
	allocMu *sync.Mutex,
	batchUsedCount map[string]int,
) {
	updateItem := func(fn func(st *CredentialJobItemSnapshot)) {
		job.mu.Lock()
		fn(&job.snapshot.Items[idx])
		job.snapshot.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		job.mu.Unlock()
	}
	finishItem := func(status string, errCode string, errMsg string, accountID string, planType string) {
		job.mu.Lock()
		st := &job.snapshot.Items[idx]
		st.Status = status
		st.ErrorCode = errCode
		st.Error = errMsg
		if accountID != "" {
			st.AccountID = accountID
		}
		if planType != "" {
			st.PlanType = planType
		}
		job.snapshot.Completed++
		switch status {
		case "succeeded":
			job.snapshot.Succeeded++
		case "canceled":
			job.snapshot.Canceled++
		default:
			job.snapshot.Failed++
		}
		job.snapshot.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		job.mu.Unlock()
	}

	email := strings.ToLower(strings.TrimSpace(item.Email))
	if email == "" || !strings.Contains(email, "@") {
		finishItem("failed", "invalid_request", "邮箱格式不正确", "", "")
		return
	}
	if item.Password == "" {
		finishItem("failed", "invalid_request", "密码不能为空", "", "")
		return
	}
	mfaSecret, err := NormalizeMFASecret(item.MFASecret)
	if err != nil {
		finishItem("failed", AuthErrorCode(err), err.Error(), "", "")
		return
	}

	proxySpec, err := s.pickProxyForImport(ctx, explicitProxyID, allocMu, batchUsedCount)
	if err != nil {
		finishItem("failed", "proxy_required", err.Error(), "", "")
		return
	}
	updateItem(func(st *CredentialJobItemSnapshot) {
		st.ProxyID = proxySpec.ProxyID
		st.ProxyName = proxySpec.Name
	})

	resourceKey := ""
	if proxySpec.ProxyID != "" {
		resourceKey = "proxy:" + proxySpec.ProxyID
	}

	var account repository.Account
	err = s.queue.RunWithBackoff(ctx, priority, resourceKey, 3, func() error {
		updateItem(func(st *CredentialJobItemSnapshot) {
			st.Status = "running"
			st.Stage = "initializing_session"
			st.StageLabel = AuthStageLabel("initializing_session")
		})
		var loginErr error
		account, loginErr = s.executeLogin(ctx, mode, email, item.Password, mfaSecret, proxySpec, policy, "", func(stage string) {
			updateItem(func(st *CredentialJobItemSnapshot) {
				st.Stage = stage
				st.StageLabel = AuthStageLabel(stage)
			})
		})
		return loginErr
	})
	if err != nil {
		if ctx.Err() != nil || AuthErrorCode(err) == "canceled" {
			finishItem("canceled", "canceled", "任务已取消", "", "")
			return
		}
		finishItem("failed", AuthErrorCode(err), err.Error(), "", "")
		return
	}

	updateItem(func(st *CredentialJobItemSnapshot) {
		st.Stage = "saving"
		st.StageLabel = AuthStageLabel("saving")
	})
	if _, _, _, _, addErr := s.accounts.Add(ctx, []repository.Account{account}); addErr != nil {
		finishItem("failed", "save_failed", "保存账号失败："+addErr.Error(), account.AccountID, account.Type)
		return
	}
	finishItem("succeeded", "", "", account.AccountID, account.Type)
}

func (s *CredentialImportService) pickProxyForImport(ctx context.Context, explicitProxyID string, allocMu *sync.Mutex, batchUsedCount map[string]int) (ProxySpec, error) {
	cfg := s.config.AuthServiceSnapshot()
	if explicitProxyID != "" {
		if s.proxyPool == nil {
			return ProxySpec{}, errors.New("代理池未初始化")
		}
		return s.proxyPool.ResolveSpec(ctx, explicitProxyID)
	}
	if s.proxyPool != nil {
		allocMu.Lock()
		spec, err := s.allocateBalancedInBatch(ctx, batchUsedCount)
		allocMu.Unlock()
		if err == nil {
			return spec, nil
		}
		if !cfg.AllowDirect {
			return ProxySpec{}, errors.New("代理池中没有可用代理，请先在「代理池」添加并启用代理")
		}
	}
	if cfg.AllowDirect {
		return ProxySpec{Name: "直连"}, nil
	}
	return ProxySpec{}, errors.New("代理池中没有可用代理且未开启直连")
}

// allocateBalancedInBatch balances allocation across enabled healthy proxies taking into account
// both persisted bound account counts and proxies already handed out within the current batch.
func (s *CredentialImportService) allocateBalancedInBatch(ctx context.Context, batchUsedCount map[string]int) (ProxySpec, error) {
	nodes, err := s.repo.Proxies(ctx)
	if err != nil {
		return ProxySpec{}, err
	}
	counts, err := s.repo.AccountCountByProxyID(ctx)
	if err != nil {
		return ProxySpec{}, err
	}
	var best *repository.ProxyNode
	for i := range nodes {
		n := &nodes[i]
		if !n.Enabled || n.Status == "dead" {
			continue
		}
		scoreN := counts[n.ID] + int64(batchUsedCount[n.ID])
		if best == nil {
			best = n
			continue
		}
		scoreBest := counts[best.ID] + int64(batchUsedCount[best.ID])
		if compareProxyCandidate(n, best, scoreN, scoreBest) < 0 {
			best = n
		}
	}
	if best == nil {
		return ProxySpec{}, errors.New("代理池中没有可用代理节点")
	}
	batchUsedCount[best.ID]++
	return s.proxyPool.specFromNode(*best), nil
}

func (s *CredentialImportService) executeLogin(
	ctx context.Context,
	mode string,
	email string,
	password string,
	mfaSecret *string,
	proxy ProxySpec,
	workspacePolicy string,
	expectedAccountID string,
	onProgress func(stage string),
) (repository.Account, error) {
	cfg := s.config.AuthServiceSnapshot()
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout < 95*time.Second {
		timeout = 300 * time.Second
	}
	if timeout > 540*time.Second {
		timeout = 540 * time.Second
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	mfaStored := ""
	if mfaSecret != nil {
		mfaStored = *mfaSecret
	}

	if mode == AuthModeSession {
		taskID := strings.ToLower(uuid.NewString())
		res, err := s.client.FetchWebSession(ctx, cfg, WebSessionRequest{
			TaskID:    taskID,
			Email:     email,
			Password:  password,
			MFASecret: mfaSecret,
			Proxy:     proxy,
			ExpiresAt: time.Now().UTC().Add(timeout),
		}, onProgress)
		if err != nil {
			return repository.Account{}, err
		}
		acc := repository.Account{
			AccessToken:   res.AccessToken,
			AccountID:     res.AccountID,
			Type:          strings.ToLower(strings.TrimSpace(res.PlanType)),
			Password:      password,
			MFASecret:     mfaStored,
			AuthMode:      AuthModeSession,
			ProxyID:       proxy.ProxyID,
			Status:        "正常",
			LastRefreshAt: &nowStr,
			LastReloginAt: &nowStr,
		}
		if res.UserID != "" {
			uid := res.UserID
			acc.UserID = &uid
		}
		if err := applyTokenClaims(&acc); err != nil {
			return repository.Account{}, &AuthServiceError{Code: "session_incomplete", Detail: err.Error()}
		}
		if acc.Email == nil || strings.ToLower(strings.TrimSpace(*acc.Email)) != email {
			return repository.Account{}, &AuthServiceError{Code: "identity_mismatch"}
		}
		return acc, nil
	}

	// Codex OAuth Callback v2 flow (strict PKCE + single-use exchange + OIDC/JWKS verification)
	session := NewCodexV2Session(email, proxy, workspacePolicy, expectedAccountID, timeout)
	defer session.Cancel()

	authRes, err := s.client.AuthenticateCodex(ctx, cfg, CodexAuthRequest{
		TaskID:            session.TaskID,
		Email:             email,
		Password:          password,
		MFASecret:         mfaSecret,
		AuthURL:           session.AuthURL,
		Proxy:             proxy,
		WorkspacePolicy:   workspacePolicy,
		ExpectedAccountID: expectedAccountID,
		ExpiresAt:         session.ExpiresAt,
	}, onProgress)
	if err != nil {
		return repository.Account{}, err
	}

	code, err := ValidateCodexV2Callback(authRes.CallbackURL, session.State)
	if err != nil {
		return repository.Account{}, err
	}
	if authRes.SelectedWorkspace != nil && expectedAccountID != "" && authRes.SelectedWorkspace.ID != expectedAccountID {
		return repository.Account{}, &AuthServiceError{Code: "identity_mismatch"}
	}

	verifier, err := session.ClaimForExchange()
	if err != nil {
		return repository.Account{}, err
	}
	if onProgress != nil {
		onProgress("exchanging_token")
	}
	tokens, err := s.exchanger.ExchangeCode(ctx, code, verifier, proxy)
	if err != nil {
		return repository.Account{}, err
	}

	targetAccountID := expectedAccountID
	if authRes.SelectedWorkspace != nil && authRes.SelectedWorkspace.ID != "" {
		targetAccountID = authRes.SelectedWorkspace.ID
	}
	if onProgress != nil {
		onProgress("verifying_identity")
	}
	verified, err := s.exchanger.VerifyIDToken(ctx, tokens.IDToken, email, targetAccountID, proxy)
	if err != nil {
		return repository.Account{}, err
	}

	acc := repository.Account{
		AccessToken:   tokens.AccessToken,
		RefreshToken:  tokens.RefreshToken,
		IDToken:       tokens.IDToken,
		AccountID:     verified.AccountID,
		IsCodex:       true,
		Password:      password,
		MFASecret:     mfaStored,
		AuthMode:      AuthModeCodex,
		ProxyID:       proxy.ProxyID,
		Status:        "正常",
		LastRefreshAt: &nowStr,
		LastReloginAt: &nowStr,
	}
	if err := applyTokenClaims(&acc); err != nil {
		return repository.Account{}, &AuthServiceError{Code: "credential_incomplete", Detail: err.Error()}
	}
	if acc.AccountID == "" {
		acc.AccountID = verified.AccountID
	}
	return acc, nil
}

// ReloginAccount re-authenticates an existing account using its stored password + optional 2FA secret.
// trigger is "manual" or "auto".
func (s *CredentialImportService) ReloginAccount(ctx context.Context, email string, trigger string, opts ReloginOptions) (repository.Account, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return repository.Account{}, errors.New("账号邮箱不能为空")
	}
	cfg := s.config.AuthServiceSnapshot()
	if cfg.BaseURL == "" || cfg.ServiceToken == "" {
		return repository.Account{}, errors.New("认证服务未配置")
	}

	// Prevent concurrent relogin for the same account
	s.reloginMu.Lock()
	if s.reloginActive[email] {
		s.reloginMu.Unlock()
		return repository.Account{}, errors.New("该账号正在重新登录中")
	}
	s.reloginActive[email] = true
	s.reloginMu.Unlock()
	defer func() {
		s.reloginMu.Lock()
		delete(s.reloginActive, email)
		s.reloginMu.Unlock()
	}()

	account, err := s.repo.AccountByEmail(ctx, email)
	if err != nil {
		return repository.Account{}, err
	}
	if account.Password == "" {
		return repository.Account{}, errors.New("该账号未保存登录密码，无法自动重登")
	}
	if trigger == "auto" {
		if !cfg.AutoRelogin.Enabled {
			return repository.Account{}, errors.New("自动重登未开启")
		}
		if account.Status == "禁用" {
			return repository.Account{}, errors.New("账号已禁用")
		}
		if account.ReloginPausedReason != nil && *account.ReloginPausedReason != "" {
			return repository.Account{}, fmt.Errorf("自动重登已暂停：%s", *account.ReloginPausedReason)
		}
		if account.ReloginCooldownUntil != nil && *account.ReloginCooldownUntil != "" {
			if until, parseErr := time.Parse(time.RFC3339, *account.ReloginCooldownUntil); parseErr == nil && time.Now().UTC().Before(until) {
				return repository.Account{}, errors.New("账号处于重登冷却期")
			}
		}
	}

	mfaSecret, err := NormalizeMFASecret(account.MFASecret)
	if err != nil {
		s.recordReloginFailure(ctx, account, trigger, AuthErrorCode(err), err.Error())
		return repository.Account{}, err
	}

	proxySpec, err := s.resolveReloginProxy(ctx, account, opts.ProxyID)
	if err != nil {
		s.recordReloginFailure(ctx, account, trigger, "proxy_required", err.Error())
		return repository.Account{}, err
	}

	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(account.AuthMode))
	}
	if mode != AuthModeCodex && mode != AuthModeSession {
		if account.IsCodex {
			mode = AuthModeCodex
		} else {
			mode = AuthModeSession
		}
	}

	expectedAccountID := ""
	if mode == AuthModeCodex && !opts.AllowWorkspaceReselect {
		expectedAccountID = strings.TrimSpace(account.AccountID)
	}
	priority := LoginPriorityAutoRelogin
	if trigger == "manual" {
		priority = LoginPriorityManual
	}
	resourceKey := ""
	if proxySpec.ProxyID != "" {
		resourceKey = "proxy:" + proxySpec.ProxyID
	}

	var refreshed repository.Account
	err = s.queue.RunWithBackoff(ctx, priority, resourceKey, 3, func() error {
		var loginErr error
		refreshed, loginErr = s.executeLogin(ctx, mode, email, account.Password, mfaSecret, proxySpec, cfg.WorkspacePolicy, expectedAccountID, nil)
		return loginErr
	})
	if err != nil {
		s.recordReloginFailure(ctx, account, trigger, AuthErrorCode(err), err.Error())
		return repository.Account{}, err
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	updateValues := map[string]any{
		"access_token":           refreshed.AccessToken,
		"refresh_token":          refreshed.RefreshToken,
		"id_token":               refreshed.IDToken,
		"account_id":             refreshed.AccountID,
		"type":                   refreshed.Type,
		"is_codex":               refreshed.IsCodex,
		"auth_mode":              mode,
		"proxy_id":               proxySpec.ProxyID,
		"status":                 "正常",
		"last_refresh_at":        &nowStr,
		"last_relogin_at":        &nowStr,
		"last_error":             nil,
		"relogin_fail_streak":    0,
		"relogin_cooldown_until": nil,
		"relogin_paused_reason":  nil,
	}
	if refreshed.UserID != nil {
		updateValues["user_id"] = refreshed.UserID
	}
	updated, err := s.repo.UpdateAccount(ctx, email, updateValues)
	if err != nil {
		return repository.Account{}, err
	}
	if s.logs != nil {
		s.logs.AccountEvent("账号重新登录成功", "success", map[string]any{
			"email":   email,
			"trigger": trigger,
			"mode":    mode,
			"proxy":   proxySpec.Name,
		})
	}
	return updated, nil
}

func (s *CredentialImportService) AutoReloginToken(ctx context.Context, email string) (string, error) {
	updated, err := s.ReloginAccount(ctx, email, "auto", ReloginOptions{})
	if err != nil {
		return "", err
	}
	return updated.AccessToken, nil
}

func (s *CredentialImportService) resolveReloginProxy(ctx context.Context, account repository.Account, overrideProxyID string) (ProxySpec, error) {
	cfg := s.config.AuthServiceSnapshot()
	if strings.TrimSpace(overrideProxyID) != "" && s.proxyPool != nil {
		return s.proxyPool.ResolveSpec(ctx, overrideProxyID)
	}
	if strings.TrimSpace(account.ProxyID) != "" && s.proxyPool != nil {
		if spec, err := s.proxyPool.ResolveSpec(ctx, account.ProxyID); err == nil {
			return spec, nil
		}
	}
	if strings.TrimSpace(account.Proxy) != "" {
		spec, err := ValidateProxySpec(ProxySpec{URL: account.Proxy, Name: RedactProxyURL(account.Proxy)})
		if err == nil {
			if strings.HasPrefix(spec.URL, "socks5h://") && s.config != nil {
				if entry, eErr := ValidateEntryProxyURL(s.config.ProxyPoolSnapshot().DefaultEntryProxy); eErr == nil && entry != "" {
					spec.EntryURL = entry
				}
			}
			return spec, nil
		}
	}
	if s.proxyPool != nil {
		if spec, err := s.proxyPool.Allocate(ctx, nil); err == nil {
			return spec, nil
		}
	}
	if cfg.AllowDirect {
		return ProxySpec{Name: "直连"}, nil
	}
	return ProxySpec{}, errors.New("没有可用的代理节点用于重新登录")
}

func (s *CredentialImportService) recordReloginFailure(ctx context.Context, account repository.Account, trigger string, code string, detail string) {
	if account.Email == nil || *account.Email == "" {
		return
	}
	if code == "canceled" {
		return
	}
	cfg := s.config.AuthServiceSnapshot()
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	cooldownUntil := now.Add(time.Duration(cfg.AutoRelogin.CooldownMinutes) * time.Minute).Format(time.RFC3339)
	streak := account.ReloginFailStreak + 1

	values := map[string]any{
		"last_relogin_at":        &nowStr,
		"relogin_fail_streak":    streak,
		"relogin_cooldown_until": &cooldownUntil,
		"last_error":             detail,
	}
	var paused string
	if IsImmediatePauseError(code) {
		paused = code + ": " + AuthErrorMessage(code)
	} else if streak >= cfg.AutoRelogin.MaxFailures {
		paused = fmt.Sprintf("too_many_failures: 连续重登失败 %d 次", streak)
	}
	if paused != "" {
		values["relogin_paused_reason"] = &paused
	}
	_, _ = s.repo.UpdateAccount(ctx, *account.Email, values)
	if s.logs != nil {
		s.logs.AccountEvent("账号重新登录失败", "failed", map[string]any{
			"email":   *account.Email,
			"trigger": trigger,
			"code":    code,
			"streak":  streak,
			"paused":  paused,
			"error":   detail,
		})
	}
}
