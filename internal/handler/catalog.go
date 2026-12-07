package handler

import (
	"net/http"
	"strconv"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CatalogHandler struct {
	service *service.CatalogService
	config  *config.Config
}

func NewCatalogHandler(service *service.CatalogService, config *config.Config) *CatalogHandler {
	return &CatalogHandler{service: service, config: config}
}

func (h *CatalogHandler) RegisterRoutes(router *gin.RouterGroup) { router.GET("/models", h.list) }

func (h *CatalogHandler) list(c *gin.Context) {
	refresh, _ := strconv.ParseBool(c.Query("refresh"))
	items, err := h.service.ListForIdentity(c.Request.Context(), identity(c), refresh)
	if err != nil {
		writeError(c, http.StatusBadGateway, err)
		return
	}
	data := make([]gin.H, 0, len(items))
	for _, m := range items {
		item := gin.H{
			"id":            m.ID,
			"object":        "model",
			"created":       m.Created,
			"owned_by":      "openai",
			"permission":    []any{},
			"root":          m.ID,
			"parent":        nil,
			"type":          "image",
			"mode":          "standard",
			"resolution":    "1k",
			"require_codex": m.RequiresCodex,
		}
		if m.DisplayName != "" {
			item["display_name"] = m.DisplayName
		}
		data = append(data, item)
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
}
