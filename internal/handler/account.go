package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type AccountHandler struct {
	service   *service.AccountService
	proxyPool *service.ProxyPoolService
}

func NewAccountHandler(service *service.AccountService) *AccountHandler {
	return &AccountHandler{service: service}
}

func (h *AccountHandler) SetProxyPool(pool *service.ProxyPoolService) {
	h.proxyPool = pool
}

func (h *AccountHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/accounts", h.list)
	router.GET("/accounts/summary", h.summary)
	router.POST("/accounts", h.add)
	router.DELETE("/accounts", h.delete)
	router.POST("/accounts/update", h.update)
	router.POST("/accounts/unbind-proxy", h.unbindProxy)
	router.POST("/accounts/quota/refresh", h.refreshQuota)
}

func (h *AccountHandler) list(c *gin.Context) {
	page, pageSize := intQuery(c.Query("page"), 1), intQuery(c.Query("page_size"), 10)
	items, total, types, err := h.service.List(c.Request.Context(), page, pageSize, c.Query("query"), c.Query("type"), c.Query("status"))
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	var proxyNames map[string]string
	if h.proxyPool != nil {
		proxyNames = h.proxyPool.ProxyNameMap(c.Request.Context())
	}
	responses := make([]AccountResponse, 0, len(items))
	for _, item := range items {
		responses = append(responses, toAccountResponse(item, proxyNames))
	}
	c.JSON(http.StatusOK, gin.H{"items": responses, "total": total, "page": page, "page_size": pageSize, "types": types})
}

func (h *AccountHandler) summary(c *gin.Context) {
	result, err := h.service.Summary(c.Request.Context())
	writeResult(c, result, err)
}

func (h *AccountHandler) add(c *gin.Context) {
	var body []AccountRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("账号数据格式不正确"))
		return
	}
	items := make([]repository.Account, 0, len(body))
	for _, item := range body {
		items = append(items, accountFromRequest(item))
	}
	added, skipped, refreshed, failures, err := h.service.Add(c.Request.Context(), items)
	writeResult(c, gin.H{"added": added, "skipped": skipped, "refreshed": refreshed, "errors": failures}, err)
}

func (h *AccountHandler) delete(c *gin.Context) {
	var body DeleteAccountsRequest
	if err := c.ShouldBindJSON(&body); err != nil || len(body.Tokens) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("请选择要删除的账号"))
		return
	}
	removed, err := h.service.Delete(c.Request.Context(), body.Tokens)
	writeResult(c, gin.H{"removed": removed}, err)
}

func (h *AccountHandler) unbindProxy(c *gin.Context) {
	var body UnbindAccountsProxyRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请求参数格式不正确"))
		return
	}
	if !body.All && len(body.Tokens) == 0 && len(body.ProxyIDs) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("请选择要取消绑定代理的账号或代理节点"))
		return
	}
	unbound, err := h.service.UnbindProxy(c.Request.Context(), body.Tokens, body.ProxyIDs, body.All)
	writeResult(c, gin.H{"unbound": unbound}, err)
}

func (h *AccountHandler) update(c *gin.Context) {
	var body UpdateAccountRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择要修改的账号"))
		return
	}
	values := map[string]any{}
	if body.Type != nil {
		values["type"] = *body.Type
	}
	if body.Status != nil {
		values["status"] = *body.Status
	}
	if body.Quota != nil {
		values["quota"] = *body.Quota
	}
	if body.Proxy != nil {
		values["proxy"] = *body.Proxy
	}
	if body.ProxyID != nil {
		values["proxy_id"] = strings.TrimSpace(*body.ProxyID)
	}
	if body.AuthMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*body.AuthMode))
		if mode != "" && mode != service.AuthModeCodex && mode != service.AuthModeSession {
			writeError(c, http.StatusBadRequest, errors.New("登录模式仅支持 codex 或 session"))
			return
		}
		values["auth_mode"] = mode
	}
	resetReloginGuard := false
	if body.Password != nil {
		values["password"] = *body.Password
		resetReloginGuard = true
	}
	if body.MFASecret != nil {
		normalized, err := service.NormalizeMFASecret(*body.MFASecret)
		if err != nil {
			writeError(c, http.StatusBadRequest, err)
			return
		}
		if normalized == nil {
			values["mfa_secret"] = ""
		} else {
			values["mfa_secret"] = *normalized
		}
		resetReloginGuard = true
	}
	if body.ClearReloginPause {
		resetReloginGuard = true
	}
	if resetReloginGuard {
		values["relogin_fail_streak"] = 0
		values["relogin_cooldown_until"] = nil
		values["relogin_paused_reason"] = nil
	}
	if len(values) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("还没有检测到改动，请修改后再保存"))
		return
	}
	item, err := h.service.Update(c.Request.Context(), body.AccessToken, values)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	var proxyNames map[string]string
	if h.proxyPool != nil {
		proxyNames = h.proxyPool.ProxyNameMap(c.Request.Context())
	}
	items, _, _, err := h.service.List(c.Request.Context(), 1, 1000000, "", "", "")
	responses := make([]AccountResponse, 0, len(items))
	for _, account := range items {
		responses = append(responses, toAccountResponse(account, proxyNames))
	}
	writeResult(c, gin.H{"item": toAccountResponse(item, proxyNames), "items": responses}, err)
}

func (h *AccountHandler) refreshQuota(c *gin.Context) {
	var body AccountQuotaRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请选择要查询额度的账号"))
		return
	}
	item, err := h.service.RefreshQuota(c.Request.Context(), body.AccessToken)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("账号不存在"))
		return
	}
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	var proxyNames map[string]string
	if h.proxyPool != nil {
		proxyNames = h.proxyPool.ProxyNameMap(c.Request.Context())
	}
	c.JSON(http.StatusOK, gin.H{"item": toAccountResponse(item, proxyNames)})
}

func accountFromRequest(r AccountRequest) repository.Account {
	return repository.Account{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, IDToken: r.IDToken, Email: r.Email, UserID: r.UserID, AccountID: r.AccountID, Type: r.Type, IsCodex: r.IsCodex, Status: r.Status, Quota: r.Quota, Proxy: r.Proxy, Remaining: r.Remaining, ResetAfter: r.ResetAfter, Success: r.Success, Fail: r.Fail, LastUsedAt: r.LastUsedAt, LastRefreshAt: r.LastRefreshAt, LastError: r.LastError, CreatedAt: r.CreatedAt}
}

func toAccountResponse(item repository.Account, proxyNames map[string]string) AccountResponse {
	proxyName := ""
	if item.ProxyID != "" && proxyNames != nil {
		proxyName = proxyNames[item.ProxyID]
	}
	return AccountResponse{
		AccountRequest: AccountRequest{
			AccessToken: item.AccessToken, RefreshToken: item.RefreshToken, IDToken: item.IDToken,
			Email: item.Email, UserID: item.UserID, AccountID: item.AccountID, Type: item.Type,
			IsCodex: item.IsCodex, Status: item.Status, Quota: item.Quota, Proxy: item.Proxy,
			Remaining: item.Remaining, ResetAfter: item.ResetAfter, Success: item.Success,
			Fail: item.Fail, LastUsedAt: item.LastUsedAt, LastRefreshAt: item.LastRefreshAt,
			LastError: item.LastError, CreatedAt: item.CreatedAt,
		},
		ImageInflight:        item.ImageInflight,
		ProxyID:              item.ProxyID,
		ProxyName:            proxyName,
		AuthMode:             item.AuthMode,
		HasCredentials:       item.Password != "",
		HasMFA:               item.MFASecret != "",
		ReloginFailStreak:    item.ReloginFailStreak,
		ReloginCooldownUntil: item.ReloginCooldownUntil,
		ReloginPausedReason:  item.ReloginPausedReason,
		LastReloginAt:        item.LastReloginAt,
	}
}

func intQuery(value string, fallback int) int {
	if value == "" {
		return fallback
	}
	result, err := strconv.Atoi(value)
	if err != nil || result < 1 {
		return fallback
	}
	return result
}

// AccountRequest is the payload used to import or create an account.
type AccountRequest struct {
	AccessToken   string  `json:"access_token" binding:"required"`
	RefreshToken  string  `json:"refresh_token"`
	IDToken       string  `json:"id_token"`
	Email         *string `json:"email"`
	UserID        *string `json:"user_id"`
	AccountID     string  `json:"account_id"`
	Type          string  `json:"type"`
	IsCodex       bool    `json:"is_codex"`
	Status        string  `json:"status"`
	Quota         int     `json:"quota"`
	Proxy         string  `json:"proxy"`
	Remaining     int     `json:"remaining"`
	ResetAfter    *string `json:"reset_after"`
	Success       int     `json:"success"`
	Fail          int     `json:"fail"`
	LastUsedAt    *string `json:"last_used_at"`
	LastRefreshAt *string `json:"last_refresh_at"`
	LastError     *string `json:"last_error"`
	CreatedAt     string  `json:"created_at"`
}

// AccountResponse is the account representation returned by the API.
type AccountResponse struct {
	AccountRequest
	ImageInflight        int     `json:"image_inflight"`
	ProxyID              string  `json:"proxy_id"`
	ProxyName            string  `json:"proxy_name"`
	AuthMode             string  `json:"auth_mode"`
	HasCredentials       bool    `json:"has_credentials"`
	HasMFA               bool    `json:"has_mfa"`
	ReloginFailStreak    int     `json:"relogin_fail_streak"`
	ReloginCooldownUntil *string `json:"relogin_cooldown_until"`
	ReloginPausedReason  *string `json:"relogin_paused_reason"`
	LastReloginAt        *string `json:"last_relogin_at"`
}

// DeleteAccountsRequest contains the access tokens of accounts to remove.
type DeleteAccountsRequest struct {
	Tokens []string `json:"tokens" binding:"required"`
}

// UnbindAccountsProxyRequest clears proxy bindings for selected accounts, proxy nodes, or all bound accounts.
type UnbindAccountsProxyRequest struct {
	Tokens   []string `json:"tokens"`
	ProxyIDs []string `json:"proxy_ids"`
	All      bool     `json:"all"`
}

type AccountQuotaRequest struct {
	AccessToken string `json:"access_token" binding:"required"`
}

// UpdateAccountRequest contains editable account fields.
type UpdateAccountRequest struct {
	AccessToken       string  `json:"access_token" binding:"required"`
	Type              *string `json:"type"`
	Status            *string `json:"status"`
	Quota             *int    `json:"quota"`
	Proxy             *string `json:"proxy"`
	ProxyID           *string `json:"proxy_id"`
	Password          *string `json:"password"`
	MFASecret         *string `json:"mfa_secret"`
	AuthMode          *string `json:"auth_mode"`
	ClearReloginPause bool    `json:"clear_relogin_pause"`
}
