package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CredentialImportHandler struct {
	service *service.CredentialImportService
}

func NewCredentialImportHandler(svc *service.CredentialImportService) *CredentialImportHandler {
	return &CredentialImportHandler{service: svc}
}

func (h *CredentialImportHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.POST("/auth-service/test", h.testHealth)
	router.GET("/accounts/import/credentials/jobs", h.listJobs)
	router.POST("/accounts/import/credentials/jobs", h.startJob)
	router.GET("/accounts/import/credentials/jobs/:id", h.getJob)
	router.DELETE("/accounts/import/credentials/jobs/:id", h.cancelJob)
	router.POST("/accounts/relogin", h.relogin)
}

func (h *CredentialImportHandler) testHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"result": h.service.HealthCheck(c.Request.Context())})
}

func (h *CredentialImportHandler) startJob(c *gin.Context) {
	var body service.CredentialImportJobRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("导入参数格式不正确"))
		return
	}
	snap, err := h.service.StartJob(c.Request.Context(), body)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"job": snap})
}

func (h *CredentialImportHandler) listJobs(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"jobs": h.service.ListJobs()})
}

func (h *CredentialImportHandler) getJob(c *gin.Context) {
	snap, ok := h.service.GetJob(c.Param("id"))
	if !ok {
		writeError(c, http.StatusNotFound, errors.New("导入任务不存在或已过期"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"job": snap})
}

func (h *CredentialImportHandler) cancelJob(c *gin.Context) {
	snap, ok := h.service.CancelJob(c.Param("id"))
	if !ok {
		writeError(c, http.StatusNotFound, errors.New("导入任务不存在"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"job": snap})
}

type ReloginAccountRequest struct {
	Email                  string `json:"email" binding:"required"`
	Mode                   string `json:"mode"`
	ProxyID                string `json:"proxy_id"`
	AllowWorkspaceReselect bool   `json:"allow_workspace_reselect"`
}

func (h *CredentialImportHandler) relogin(c *gin.Context) {
	var body ReloginAccountRequest
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Email) == "" {
		writeError(c, http.StatusBadRequest, errors.New("请指定要重新登录的账号邮箱"))
		return
	}
	item, err := h.service.ReloginAccount(c.Request.Context(), body.Email, "manual", service.ReloginOptions{
		Mode:                   body.Mode,
		ProxyID:                body.ProxyID,
		AllowWorkspaceReselect: body.AllowWorkspaceReselect,
	})
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"item": toAccountResponse(item, nil)})
}
