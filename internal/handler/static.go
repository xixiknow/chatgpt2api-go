package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type cachedAssetDigest struct {
	modTime time.Time
	size    int64
	hash    string
}

type staticAssetCache struct {
	mu      sync.RWMutex
	digests map[string]cachedAssetDigest
}

func (s *staticAssetCache) hashFor(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	s.mu.RLock()
	entry, ok := s.digests[path]
	s.mu.RUnlock()
	if ok && entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) && entry.hash != "" {
		return entry.hash
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])[:12]
	s.mu.Lock()
	s.digests[path] = cachedAssetDigest{modTime: info.ModTime(), size: info.Size(), hash: hash}
	s.mu.Unlock()
	return hash
}

func Static(root string) gin.HandlerFunc {
	cache := &staticAssetCache{digests: map[string]cachedAssetDigest{}}
	serveIndex := func(c *gin.Context, base string) {
		indexPath := filepath.Join(base, "index.html")
		raw, err := os.ReadFile(indexPath)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		html := string(raw)
		if cssHash := cache.hashFor(filepath.Join(base, "index.css")); cssHash != "" {
			html = strings.Replace(html, `href="/index.css"`, `href="/index.css?v=`+cssHash+`"`, 1)
		}
		if jsHash := cache.hashFor(filepath.Join(base, "index.js")); jsHash != "" {
			html = strings.Replace(html, `src="/index.js"`, `src="/index.js?v=`+jsHash+`"`, 1)
		}
		c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
		c.Header("Pragma", "no-cache")
		if c.Request.Method == http.MethodHead {
			c.Header("Content-Type", "text/html; charset=utf-8")
			c.Status(http.StatusOK)
			return
		}
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(html))
	}

	return func(c *gin.Context) {
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Status(http.StatusNotFound)
			return
		}
		base, _ := filepath.Abs(root)
		cleanPath := strings.TrimPrefix(c.Request.URL.Path, "/")
		if cleanPath == "" || cleanPath == "index.html" {
			serveIndex(c, base)
			return
		}
		requested, _ := filepath.Abs(filepath.Join(base, filepath.FromSlash(cleanPath)))
		if requested != base && !strings.HasPrefix(requested, base+string(os.PathSeparator)) {
			c.Status(http.StatusNotFound)
			return
		}
		if info, err := os.Stat(requested); err == nil && !info.IsDir() {
			if cleanPath == "index.js" || cleanPath == "index.css" {
				if hash := cache.hashFor(requested); hash != "" {
					c.Header("ETag", `"`+hash+`"`)
					if c.Query("v") == hash {
						c.Header("Cache-Control", "public, max-age=31536000, immutable")
					} else {
						c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
						c.Header("Pragma", "no-cache")
					}
					c.File(requested)
					return
				}
			}
			c.Header("Cache-Control", "no-cache")
			c.File(requested)
			return
		}
		if strings.HasPrefix(c.Request.URL.Path, "/assets/") || filepath.Ext(c.Request.URL.Path) != "" {
			c.Status(http.StatusNotFound)
			return
		}
		serveIndex(c, base)
	}
}
