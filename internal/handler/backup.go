package handler

import (
	"errors"
	"net/http"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type BackupHandler struct {
	service *service.BackupService
}

func NewBackupHandler(service *service.BackupService) *BackupHandler {
	return &BackupHandler{service: service}
}

func (h *BackupHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.POST("/backup/test", h.test)
	router.GET("/backups", h.list)
	router.POST("/backups/run", h.run)
	router.GET("/backups/detail", h.detail)
	router.GET("/backups/download", h.download)
	router.POST("/backups/delete", h.delete)
}

func (h *BackupHandler) test(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"result": h.service.Test(c.Request.Context())})
}

func (h *BackupHandler) list(c *gin.Context) {
	items, err := h.service.List(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"items": []any{}, "state": h.service.State(), "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "state": h.service.State()})
}

func (h *BackupHandler) run(c *gin.Context) {
	state, err := h.service.Run(c.Request.Context())
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"state": state})
}

func (h *BackupHandler) detail(c *gin.Context) {
	key := c.Query("key")
	if key == "" {
		writeError(c, http.StatusBadRequest, errors.New("缺少备份文件 key"))
		return
	}
	detail, err := h.service.Detail(c.Request.Context(), key)
	writeResult(c, detail, err)
}

func (h *BackupHandler) download(c *gin.Context) {
	key := c.Query("key")
	if key == "" {
		writeError(c, http.StatusBadRequest, errors.New("缺少备份文件 key"))
		return
	}
	data, name, err := h.service.Download(c.Request.Context(), key)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	c.Data(http.StatusOK, "application/octet-stream", data)
}

func (h *BackupHandler) delete(c *gin.Context) {
	var body struct {
		Key string `json:"key" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	err := h.service.Delete(c.Request.Context(), body.Key)
	writeResult(c, gin.H{"ok": true}, err)
}
