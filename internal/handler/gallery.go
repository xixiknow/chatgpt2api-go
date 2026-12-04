package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

type GalleryHandler struct {
	service *service.GalleryService
}

func NewGalleryHandler(service *service.GalleryService) *GalleryHandler {
	return &GalleryHandler{service: service}
}

func (h *GalleryHandler) RegisterUserRoutes(router *gin.RouterGroup) {
	router.GET("/gallery/feed", h.feed)
	router.GET("/gallery/items/:id", h.get)
	router.POST("/gallery/publish", h.publish)
	router.DELETE("/gallery/items/:id", h.delete)
	router.POST("/gallery/published/batch", h.publishedBatch)
}

func (h *GalleryHandler) RegisterAdminRoutes(router *gin.RouterGroup) {
	router.POST("/gallery/items/:id/hide", h.hide)
	router.POST("/gallery/items/:id/unhide", h.unhide)
}

func (h *GalleryHandler) feed(c *gin.Context) {
	includeHidden, _ := strconv.ParseBool(c.Query("include_hidden"))
	limit := intQuery(c.Query("limit"), 24)
	res, err := h.service.Feed(c.Request.Context(), identity(c), requestBaseURL(c), includeHidden, c.Query("cursor"), limit)
	writeResult(c, res, err)
}

func (h *GalleryHandler) get(c *gin.Context) {
	item, err := h.service.Get(c.Request.Context(), identity(c), c.Param("id"), requestBaseURL(c))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("作品不存在"))
		return
	}
	writeResult(c, gin.H{"item": item}, err)
}

func (h *GalleryHandler) publish(c *gin.Context) {
	var body struct {
		ImageRel string `json:"image_rel" binding:"required"`
		Prompt   string `json:"prompt"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		writeError(c, http.StatusBadRequest, errors.New("请提供图片路径"))
		return
	}
	item, err := h.service.Publish(c.Request.Context(), identity(c), body.ImageRel, body.Prompt, requestBaseURL(c))
	if err != nil {
		writeError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"item": item})
}

func (h *GalleryHandler) delete(c *gin.Context) {
	err := h.service.Delete(c.Request.Context(), identity(c), c.Param("id"))
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("作品不存在"))
		return
	}
	if err != nil {
		writeError(c, http.StatusForbidden, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *GalleryHandler) hide(c *gin.Context) {
	err := h.service.SetStatus(c.Request.Context(), c.Param("id"), "hidden")
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("作品不存在"))
		return
	}
	writeResult(c, gin.H{"ok": true, "status": "hidden"}, err)
}

func (h *GalleryHandler) unhide(c *gin.Context) {
	err := h.service.SetStatus(c.Request.Context(), c.Param("id"), "visible")
	if errors.Is(err, repository.ErrNotFound) {
		writeError(c, http.StatusNotFound, errors.New("作品不存在"))
		return
	}
	writeResult(c, gin.H{"ok": true, "status": "visible"}, err)
}

func (h *GalleryHandler) publishedBatch(c *gin.Context) {
	var body struct {
		ImageRels []string `json:"image_rels"`
	}
	_ = c.ShouldBindJSON(&body)
	items, err := h.service.PublishedBatch(c.Request.Context(), identity(c), body.ImageRels)
	writeResult(c, gin.H{"items": items}, err)
}
