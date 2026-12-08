package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestStaticInjectsAssetHashesAndPreventsStaleCache(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<link rel="stylesheet" href="/index.css"><script type="module" src="/index.js"></script>`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.css"), []byte(`body{color:#000}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`console.log("v1");`), 0600); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.NoRoute(Static(dir))

	// 1. SPA HTML route injects content hashes and disables HTML caching.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected no-store Cache-Control on HTML, got %q", rec.Header().Get("Cache-Control"))
	}
	body := rec.Body.String()
	jsMatch := regexp.MustCompile(`src="/index\.js\?v=([0-9a-f]{12})"`).FindStringSubmatch(body)
	cssMatch := regexp.MustCompile(`href="/index\.css\?v=([0-9a-f]{12})"`).FindStringSubmatch(body)
	if len(jsMatch) != 2 || len(cssMatch) != 2 {
		t.Fatalf("expected versioned asset URLs in HTML, got %q", body)
	}
	jsHashV1 := jsMatch[1]

	// 2. Requesting versioned asset with matching hash gets immutable cache header.
	recJS := httptest.NewRecorder()
	router.ServeHTTP(recJS, httptest.NewRequest(http.MethodGet, "/index.js?v="+jsHashV1, nil))
	if recJS.Code != http.StatusOK || !strings.Contains(recJS.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("expected 200 + immutable for versioned JS, got code=%d cc=%q", recJS.Code, recJS.Header().Get("Cache-Control"))
	}

	// 3. Requesting unversioned / stale asset disables caching so proxies cannot serve stale JS.
	recUnversioned := httptest.NewRecorder()
	router.ServeHTTP(recUnversioned, httptest.NewRequest(http.MethodGet, "/index.js", nil))
	if recUnversioned.Code != http.StatusOK || !strings.Contains(recUnversioned.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected 200 + no-store for unversioned JS, got code=%d cc=%q", recUnversioned.Code, recUnversioned.Header().Get("Cache-Control"))
	}

	// 4. Updating index.js changes the injected hash immediately.
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`console.log("v2-updated");`), 0600); err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/", nil))
	jsMatch2 := regexp.MustCompile(`src="/index\.js\?v=([0-9a-f]{12})"`).FindStringSubmatch(rec2.Body.String())
	if len(jsMatch2) != 2 || jsMatch2[1] == jsHashV1 {
		t.Fatalf("expected updated JS hash after file change, v1=%q body=%q", jsHashV1, rec2.Body.String())
	}
}
