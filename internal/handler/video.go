package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	bvidPattern = regexp.MustCompile(`(?i)\b(BV[0-9A-Za-z]{10})\b`)
	aidPattern  = regexp.MustCompile(`(?i)\bav(\d+)\b`)
)

type VideoHandler struct {
	mu    sync.Mutex
	cache map[string]cachedVideoMeta
}

type cachedVideoMeta struct {
	data      map[string]any
	expiresAt time.Time
}

func NewVideoHandler() *VideoHandler {
	return &VideoHandler{cache: map[string]cachedVideoMeta{}}
}

func (h *VideoHandler) RegisterPublic(router *gin.Engine) {
	router.GET("/api/video/cover", h.cover)
}

func (h *VideoHandler) RegisterUserRoutes(router *gin.RouterGroup) {
	router.GET("/video/metadata", h.metadata)
}

func (h *VideoHandler) metadata(c *gin.Context) {
	rawURL := strings.TrimSpace(c.Query("url"))
	if rawURL == "" {
		writeError(c, http.StatusBadRequest, errors.New("url is required"))
		return
	}
	h.mu.Lock()
	if cached, ok := h.cache[rawURL]; ok && time.Now().Before(cached.expiresAt) {
		h.mu.Unlock()
		c.JSON(http.StatusOK, cached.data)
		return
	}
	h.mu.Unlock()

	resolved := rawURL
	parsed, err := url.Parse(rawURL)
	if err != nil {
		writeError(c, http.StatusBadRequest, errors.New("invalid url"))
		return
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "b23.tv" || host == "bili2233.cn" {
		client := &http.Client{Timeout: 8 * time.Second}
		if resp, err := client.Get(rawURL); err == nil {
			resolved = resp.Request.URL.String()
			resp.Body.Close()
		}
	}

	var apiEndpoint, vid string
	if m := bvidPattern.FindStringSubmatch(resolved); len(m) > 1 {
		vid = m[1]
		apiEndpoint = "https://api.bilibili.com/x/web-interface/view?bvid=" + url.QueryEscape(vid)
	} else if m := aidPattern.FindStringSubmatch(resolved); len(m) > 1 {
		vid = "av" + m[1]
		apiEndpoint = "https://api.bilibili.com/x/web-interface/view?aid=" + url.QueryEscape(m[1])
	} else {
		writeError(c, http.StatusBadRequest, errors.New("仅支持解析 Bilibili 视频链接"))
		return
	}

	req, _ := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, apiEndpoint, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://www.bilibili.com/")
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeError(c, http.StatusBadGateway, err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Bvid  string `json:"bvid"`
			Title string `json:"title"`
			Pic   string `json:"pic"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Code != 0 || payload.Data.Bvid == "" {
		writeError(c, http.StatusBadGateway, errors.New("获取 Bilibili 视频信息失败"))
		return
	}
	pic := payload.Data.Pic
	if strings.HasPrefix(pic, "//") {
		pic = "https:" + pic
	} else if strings.HasPrefix(pic, "http://") {
		pic = "https://" + strings.TrimPrefix(pic, "http://")
	}
	result := map[string]any{
		"provider":      "bilibili",
		"id":            payload.Data.Bvid,
		"title":         payload.Data.Title,
		"raw_thumb_url": pic,
		"thumb_url":     "/api/video/cover?url=" + url.QueryEscape(pic),
		"watch_url":     fmt.Sprintf("https://www.bilibili.com/video/%s", payload.Data.Bvid),
		"embed_url":     fmt.Sprintf("https://player.bilibili.com/player.html?bvid=%s&autoplay=1&high_quality=1", payload.Data.Bvid),
	}
	h.mu.Lock()
	h.cache[rawURL] = cachedVideoMeta{data: result, expiresAt: time.Now().Add(10 * time.Minute)}
	h.mu.Unlock()
	c.JSON(http.StatusOK, result)
}

func (h *VideoHandler) cover(c *gin.Context) {
	rawURL := strings.TrimSpace(c.Query("url"))
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		c.Status(http.StatusBadRequest)
		return
	}
	host := strings.ToLower(parsed.Hostname())
	allowed := strings.HasSuffix(host, ".hdslb.com") || host == "hdslb.com" ||
		strings.HasSuffix(host, ".bilibili.com") || host == "bilibili.com" ||
		strings.HasSuffix(host, ".bilivideo.com")
	if !allowed {
		c.Status(http.StatusForbidden)
		return
	}
	req, _ := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, rawURL, nil)
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		c.Status(http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(ct), "image/") {
		c.Status(http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		c.Status(http.StatusBadGateway)
		return
	}
	c.Header("Cache-Control", "public, max-age=3600")
	c.Data(http.StatusOK, ct, data)
}
