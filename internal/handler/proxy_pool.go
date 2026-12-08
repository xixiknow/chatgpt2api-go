package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type ProxyPoolHandler struct {
	service *service.ProxyPoolService
}

func NewProxyPoolHandler(svc *service.ProxyPoolService) *ProxyPoolHandler {
	return &ProxyPoolHandler{service: svc}
}

func (h *ProxyPoolHandler) RegisterRoutes(router *gin.RouterGroup) {
	router.GET("/proxies", h.list)
	router.POST("/proxies", h.add)
	router.POST("/proxies/:id", h.update)
	router.DELETE("/proxies", h.delete)
	router.POST("/proxies/:id/test", h.testOne)
	router.POST("/proxies/test-all", h.testAll)
	router.POST("/proxies/:id/rebind", h.rebind)
}

func (h *ProxyPoolHandler) list(c *gin.Context) {
	items, summary, err := h.service.List(c.Request.Context())
	writeResult(c, gin.H{"items": items, "summary": summary}, err)
}

type AddProxiesRequest struct {
	Items    []service.ProxyImportInput `json:"items"`
	Lines    string                     `json:"lines"`
	EntryURL string                     `json:"entry_url"`
}

func (h *ProxyPoolHandler) add(c *gin.Context) {
	var body AddProxiesRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("代理数据格式不正确"))
		return
	}
	items := body.Items
	if strings.TrimSpace(body.Lines) != "" {
		for _, line := range strings.Split(body.Lines, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			// Optional "name | url" or "name,url"
			name := ""
			rawURL := trimmed
			if left, right, ok := strings.Cut(trimmed, "|"); ok && strings.Contains(right, ":") {
				name, rawURL = strings.TrimSpace(left), strings.TrimSpace(right)
			}
			items = append(items, service.ProxyImportInput{
				Name:     name,
				URL:      rawURL,
				EntryURL: body.EntryURL,
			})
		}
	}
	if len(items) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("请至少填写一个代理地址"))
		return
	}
	added, skipped, failures, err := h.service.AddBatch(c.Request.Context(), items)
	writeResult(c, gin.H{"added": added, "skipped": skipped, "errors": failures}, err)
}

func (h *ProxyPoolHandler) update(c *gin.Context) {
	var body map[string]any
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请求格式不正确"))
		return
	}
	item, err := h.service.Update(c.Request.Context(), c.Param("id"), body)
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("代理节点不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"item": item})
}

type DeleteProxiesRequest struct {
	IDs []string `json:"ids" binding:"required"`
}

func (h *ProxyPoolHandler) delete(c *gin.Context) {
	var body DeleteProxiesRequest
	if err := c.ShouldBindJSON(&body); err != nil || len(body.IDs) == 0 {
		writeError(c, http.StatusBadRequest, errors.New("请选择要删除的代理节点"))
		return
	}
	removed, err := h.service.Delete(c.Request.Context(), body.IDs)
	writeResult(c, gin.H{"removed": removed}, err)
}

func (h *ProxyPoolHandler) testOne(c *gin.Context) {
	item, err := h.service.TestOne(c.Request.Context(), c.Param("id"))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("代理节点不存在"))
		return
	}
	writeResult(c, gin.H{"item": item}, err)
}

func (h *ProxyPoolHandler) testAll(c *gin.Context) {
	items, err := h.service.TestAll(c.Request.Context())
	writeResult(c, gin.H{"items": items}, err)
}

type RebindProxyRequest struct {
	TargetID string `json:"target_id"`
}

func (h *ProxyPoolHandler) rebind(c *gin.Context) {
	var body RebindProxyRequest
	_ = c.ShouldBindJSON(&body)
	moved, target, err := h.service.RebindAccounts(c.Request.Context(), c.Param("id"), body.TargetID)
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"moved": moved, "target_id": target.ProxyID, "target_name": target.Name})
}
