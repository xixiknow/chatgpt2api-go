package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type RegisterHandler struct {
	service *service.RegisterService
	auth    *service.AuthService
}

func NewRegisterHandler(reg *service.RegisterService, auth *service.AuthService) *RegisterHandler {
	return &RegisterHandler{service: reg, auth: auth}
}

func (h *RegisterHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/register", h.get)
	router.POST("/register", h.save)
	router.POST("/register/start", h.start)
	router.POST("/register/stop", h.stop)
	router.POST("/register/reset", h.reset)
	router.POST("/register/repair-abnormal", h.repair)
}

// RegisterSSE mounts the SSE endpoint supporting both Bearer header and ?token= query param for EventSource.
func (h *RegisterHandler) RegisterSSE(router *gin.Engine) {
	router.GET("/api/register/events", h.events)
}

func (h *RegisterHandler) get(c *gin.Context) {
	c.JSON(http.StatusOK, h.service.Snapshot(c.Request.Context()))
}

func (h *RegisterHandler) save(c *gin.Context) {
	var body service.RegisterConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("注册机配置格式不正确"))
		return
	}
	cfg, err := h.service.SaveConfig(body)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"config": cfg})
}

func (h *RegisterHandler) start(c *gin.Context) {
	if err := h.service.Start(); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, h.service.Snapshot(c.Request.Context()))
}

func (h *RegisterHandler) stop(c *gin.Context) {
	h.service.Stop()
	c.JSON(http.StatusOK, h.service.Snapshot(c.Request.Context()))
}

func (h *RegisterHandler) reset(c *gin.Context) {
	h.service.Reset()
	c.JSON(http.StatusOK, h.service.Snapshot(c.Request.Context()))
}

func (h *RegisterHandler) repair(c *gin.Context) {
	if err := h.service.RepairAbnormal(); err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, h.service.Snapshot(c.Request.Context()))
}

func (h *RegisterHandler) events(c *gin.Context) {
	authHeader := c.GetHeader("Authorization")
	if authHeader == "" {
		if token := c.Query("token"); token != "" {
			authHeader = "Bearer " + token
		}
	}
	id, err := h.auth.Authenticate(c.Request.Context(), authHeader, false)
	if err != nil || id.Role != "admin" {
		writeError(c, http.StatusUnauthorized, service.ErrUnauthorized)
		return
	}
	startSSE(c)
	send := func() bool {
		snap := h.service.Snapshot(c.Request.Context())
		data, err := json.Marshal(snap)
		if err != nil {
			return false
		}
		if _, err := c.Writer.WriteString("data: " + string(data) + "\n\n"); err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}
