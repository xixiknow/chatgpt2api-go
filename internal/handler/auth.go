package handler

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type AuthHandler struct {
	service *service.AuthService
	version string
}

func NewAuthHandler(service *service.AuthService, version string) *AuthHandler {
	return &AuthHandler{service: service, version: version}
}

func (h *AuthHandler) RegisterLogin(router *gin.Engine) { router.POST("/auth/login", h.login) }

func (h *AuthHandler) RegisterUserRoutes(router *gin.RouterGroup) {
	router.GET("/auth/me", h.me)
}

func (h *AuthHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/auth/users", h.list)
	router.POST("/auth/users", h.create)
	router.POST("/auth/users/:keyID", h.update)
	router.DELETE("/auth/users/:keyID", h.delete)
	router.GET("/auth/users/:keyID/key", h.revealKey)
	router.POST("/auth/users/:keyID/regenerate", h.regenerate)
	router.GET("/auth/groups", h.listGroups)
	router.POST("/auth/groups", h.createGroup)
	router.POST("/auth/groups/:groupID", h.updateGroup)
	router.DELETE("/auth/groups/:groupID", h.deleteGroup)
}

func (h *AuthHandler) login(c *gin.Context) {
	id, err := h.service.Authenticate(c.Request.Context(), c.GetHeader("Authorization"), true)
	if err != nil {
		writeError(c, http.StatusUnauthorized, service.ErrUnauthorized)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": true, "version": h.version, "role": id.Role, "subject_id": id.ID, "name": id.Name,
		"account_tier": id.Tier, "can_use_high_resolution": id.Role == "admin" || id.Tier == "premium",
	})
}

func (h *AuthHandler) me(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	data, err := h.service.Me(c.Request.Context(), identity(c))
	writeResult(c, data, err)
}

func (h *AuthHandler) list(c *gin.Context) {
	items, err := h.service.List(c.Request.Context())
	if err != nil {
		writeResult(c, nil, err)
		return
	}
	groups, _ := h.service.GroupsMap(c.Request.Context())
	writeResult(c, gin.H{"items": toAPIKeyResponses(items, groups)}, nil)
}

func (h *AuthHandler) create(c *gin.Context) {
	var body CreateAPIKeyRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("参数格式不正确"))
		return
	}
	item, err := h.service.CreateFull(c.Request.Context(), service.CreateKeyInput{
		Name: body.Name, Key: body.Key, Tier: body.AccountTier,
		Plan: body.Plan, Route: body.Route, GroupID: body.GroupID, Quota: body.QuotaInput,
	})
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, err := h.service.List(c.Request.Context())
	groups, _ := h.service.GroupsMap(c.Request.Context())
	writeResult(c, gin.H{"item": toAPIKeyResponse(item, groups), "items": toAPIKeyResponses(items, groups)}, err)
}

func (h *AuthHandler) update(c *gin.Context) {
	var body UpdateAPIKeyRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("参数格式不正确"))
		return
	}
	item, err := h.service.UpdateFull(c.Request.Context(), c.Param("keyID"), service.UpdateKeyInput{
		Name: body.Name, Enabled: body.Enabled, Key: body.Key, Tier: body.AccountTier,
		Plan: body.Plan, Route: body.Route, GroupID: body.GroupID, Quota: body.QuotaInput,
	})
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("这条用户密钥不存在，可能已经被删除"))
		return
	}
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, err := h.service.List(c.Request.Context())
	groups, _ := h.service.GroupsMap(c.Request.Context())
	writeResult(c, gin.H{"item": toAPIKeyResponse(item, groups), "items": toAPIKeyResponses(items, groups)}, err)
}

func (h *AuthHandler) revealKey(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	item, err := h.service.ByID(c.Request.Context(), c.Param("keyID"))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("用户密钥不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": item.ID, "key": item.Key, "key_visible": item.Key != ""})
}

func (h *AuthHandler) regenerate(c *gin.Context) {
	var body struct {
		Key string `json:"key"`
	}
	_ = c.ShouldBindJSON(&body)
	item, err := h.service.Regenerate(c.Request.Context(), c.Param("keyID"), body.Key)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("用户密钥不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, _ := h.service.List(c.Request.Context())
	groups, _ := h.service.GroupsMap(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"item": toAPIKeyResponse(item, groups), "key": item.Key, "items": toAPIKeyResponses(items, groups)})
}

func (h *AuthHandler) delete(c *gin.Context) {
	err := h.service.Delete(c.Request.Context(), c.Param("keyID"))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("这条用户密钥不存在，可能已经被删除"))
		return
	}
	items, listErr := h.service.List(c.Request.Context())
	if err == nil {
		err = listErr
	}
	groups, _ := h.service.GroupsMap(c.Request.Context())
	writeResult(c, gin.H{"items": toAPIKeyResponses(items, groups)}, err)
}

func (h *AuthHandler) listGroups(c *gin.Context) {
	items, err := h.service.ListGroups(c.Request.Context())
	writeResult(c, gin.H{"items": items}, err)
}

func (h *AuthHandler) createGroup(c *gin.Context) {
	var body KeyGroupRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("参数格式不正确"))
		return
	}
	item, err := h.service.CreateGroup(c.Request.Context(), service.KeyGroupInput{
		Name: body.Name, Description: body.Description, ImageMode: body.ImageMode,
		Models: body.Models, Plan: body.Plan, Route: body.Route, Enabled: body.Enabled,
	})
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, err := h.service.ListGroups(c.Request.Context())
	writeResult(c, gin.H{"item": item, "items": items}, err)
}

func (h *AuthHandler) updateGroup(c *gin.Context) {
	var body KeyGroupRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("参数格式不正确"))
		return
	}
	item, err := h.service.UpdateGroup(c.Request.Context(), c.Param("groupID"), service.KeyGroupInput{
		Name: body.Name, Description: body.Description, ImageMode: body.ImageMode,
		Models: body.Models, Plan: body.Plan, Route: body.Route, Enabled: body.Enabled,
	})
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("该分组不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, err := h.service.ListGroups(c.Request.Context())
	writeResult(c, gin.H{"item": item, "items": items}, err)
}

func (h *AuthHandler) deleteGroup(c *gin.Context) {
	err := h.service.DeleteGroup(c.Request.Context(), c.Param("groupID"))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("该分组不存在"))
		return
	}
	items, listErr := h.service.ListGroups(c.Request.Context())
	if err == nil {
		err = listErr
	}
	writeResult(c, gin.H{"items": items}, err)
}

func toAPIKeyResponse(item repository.APIKey, groups map[string]repository.KeyGroup) APIKeyResponse {
	tier := item.Tier
	if tier == "" {
		tier = "free"
	}
	groupName, imageMode := "", "native"
	if item.GroupID != "" {
		if g, ok := groups[item.GroupID]; ok {
			groupName = g.Name
			imageMode = service.NormalizeGroupImageMode(g.ImageMode)
		}
	}
	return APIKeyResponse{
		ID: item.ID, Name: item.Name, Role: item.Role, Key: item.Key,
		AccountTier: tier, Plan: strings.Split(item.Plan, ","), Route: strings.Split(item.Route, ","),
		GroupID: item.GroupID, GroupName: groupName, ImageMode: imageMode,
		Enabled: item.Enabled, CreatedAt: item.CreatedAt, LastUsedAt: item.LastUsedAt,
		Quotas: service.KeyQuotaSnapshot(item),
	}
}

func toAPIKeyResponses(items []repository.APIKey, groups map[string]repository.KeyGroup) []APIKeyResponse {
	result := make([]APIKeyResponse, 0, len(items))
	for _, item := range items {
		result = append(result, toAPIKeyResponse(item, groups))
	}
	return result
}

type APIKeyResponse struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Role        string                `json:"role"`
	Key         string                `json:"key"`
	AccountTier string                `json:"account_tier"`
	Plan        []string              `json:"plan"`
	Route       []string              `json:"route"`
	GroupID     string                `json:"group_id"`
	GroupName   string                `json:"group_name"`
	ImageMode   string                `json:"image_mode"`
	Enabled     bool                  `json:"enabled"`
	CreatedAt   time.Time             `json:"created_at"`
	LastUsedAt  *time.Time            `json:"last_used_at"`
	Quotas      service.QuotaSnapshot `json:"quotas"`
}
type CreateAPIKeyRequest struct {
	Name        string   `json:"name"`
	Key         string   `json:"key"`
	AccountTier string   `json:"account_tier"`
	Plan        []string `json:"plan" binding:"omitempty,dive,oneof=free plus team pro"`
	Route       []string `json:"route" binding:"omitempty,dive,oneof=web codex"`
	GroupID     string   `json:"group_id"`
	service.QuotaInput
}
type UpdateAPIKeyRequest struct {
	Name        *string  `json:"name"`
	Enabled     *bool    `json:"enabled"`
	Key         *string  `json:"key"`
	AccountTier *string  `json:"account_tier"`
	Plan        []string `json:"plan" binding:"omitempty,dive,oneof=free plus team pro"`
	Route       []string `json:"route" binding:"omitempty,dive,oneof=web codex"`
	GroupID     *string  `json:"group_id"`
	service.QuotaInput
}
type KeyGroupRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	ImageMode   string   `json:"image_mode"`
	Models      []string `json:"models"`
	Plan        []string `json:"plan" binding:"omitempty,dive,oneof=free plus team pro"`
	Route       []string `json:"route" binding:"omitempty,dive,oneof=web codex"`
	Enabled     *bool    `json:"enabled"`
}
