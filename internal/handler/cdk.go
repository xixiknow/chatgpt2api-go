package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CDKHandler struct {
	service *service.CDKService
}

func NewCDKHandler(service *service.CDKService) *CDKHandler { return &CDKHandler{service: service} }

func (h *CDKHandler) RegisterPublic(router *gin.Engine) {
	router.POST("/api/cdk/redeem", h.redeem)
}

func (h *CDKHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.POST("/cdk/batch-create", h.batchCreate)
	router.GET("/cdk/list", h.listGet)
	router.POST("/cdk/list", h.listPost)
	router.GET("/cdk/stats", h.stats)
	router.PUT("/cdk/:id", h.update)
	router.DELETE("/cdk/:id", h.delete)
}

func (h *CDKHandler) batchCreate(c *gin.Context) {
	var body struct {
		Count       int            `json:"count"`
		UsageType   string         `json:"usage_type"`
		MaxUses     int            `json:"max_uses"`
		CustomCode  string         `json:"custom_code"`
		ExpiresAt   string         `json:"expires_at"`
		AccountTier string         `json:"account_tier"`
		Plan        []string       `json:"plan"`
		Route       []string       `json:"route"`
		QuotaConfig map[string]any `json:"quota_config"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	if body.Count == 0 {
		body.Count = 1
	}
	exp, err := service.ParseOptionalTime(body.ExpiresAt)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	items, err := h.service.BatchCreate(c.Request.Context(), service.BatchCreateCDKInput{
		Count: body.Count, UsageType: body.UsageType, MaxUses: body.MaxUses,
		CustomCode: body.CustomCode, ExpiresAt: exp, Tier: body.AccountTier,
		Plan: body.Plan, Route: body.Route, QuotaConfig: body.QuotaConfig,
	})
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "count": len(items)})
}

func (h *CDKHandler) listGet(c *gin.Context) {
	limit := intQuery(c.Query("limit"), 20)
	offset := intQuery(c.Query("offset"), 0)
	items, total, err := h.service.List(c.Request.Context(), c.Query("status"), c.Query("query"), offset, limit)
	writeResult(c, gin.H{"items": items, "total": total}, err)
}

func (h *CDKHandler) listPost(c *gin.Context) {
	var body struct {
		Status string `json:"status"`
		Query  string `json:"query"`
		Limit  int    `json:"limit"`
		Offset int    `json:"offset"`
	}
	_ = c.ShouldBindJSON(&body)
	if body.Limit <= 0 {
		body.Limit = 20
	}
	items, total, err := h.service.List(c.Request.Context(), body.Status, body.Query, body.Offset, body.Limit)
	writeResult(c, gin.H{"items": items, "total": total}, err)
}

func (h *CDKHandler) stats(c *gin.Context) {
	stats, err := h.service.Stats(c.Request.Context())
	writeResult(c, stats, err)
}

func (h *CDKHandler) update(c *gin.Context) {
	var body struct {
		ExpiresAt   *string        `json:"expires_at"`
		MaxUses     *int           `json:"max_uses"`
		AccountTier *string        `json:"account_tier"`
		Plan        []string       `json:"plan"`
		Route       []string       `json:"route"`
		QuotaConfig map[string]any `json:"quota_config"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	clearExpiry := false
	expPtr, _ := service.ParseOptionalTime("")
	if body.ExpiresAt != nil {
		if *body.ExpiresAt == "" {
			clearExpiry = true
		} else {
			var parseErr error
			expPtr, parseErr = service.ParseOptionalTime(*body.ExpiresAt)
			if parseErr != nil {
				writeError(c, http.StatusBadRequest, parseErr)
				return
			}
		}
	}
	item, err := h.service.Update(c.Request.Context(), c.Param("id"), expPtr, clearExpiry, body.MaxUses, body.AccountTier, body.Plan, body.Route, body.QuotaConfig)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("CDK 不存在"))
		return
	}
	writeResult(c, gin.H{"item": item}, err)
}

func (h *CDKHandler) delete(c *gin.Context) {
	force, _ := strconv.ParseBool(c.DefaultQuery("force", "false"))
	err := h.service.Delete(c.Request.Context(), c.Param("id"), force)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("CDK 不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *CDKHandler) redeem(c *gin.Context) {
	var body struct {
		Code     string `json:"code" binding:"required"`
		UserName string `json:"user_name" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请填写兑换码和用户名"))
		return
	}
	result, err := h.service.Redeem(c.Request.Context(), body.Code, body.UserName)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
