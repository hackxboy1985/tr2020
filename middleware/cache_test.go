package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestCache_ApiNotFoundNotCached 线上故障回归测试：
// /api 下的 404 绝不能被标记为可长期缓存，否则浏览器会把 404 缓存一周，
// 导致后端修复并重新发版后，页面依旧 404。
func TestCache_ApiNotFoundNotCached(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(Cache())
	e.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	})

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/channel?p=1", nil))

	require.Equal(t, http.StatusNotFound, w.Code)
	require.Equal(t, "no-cache", w.Header().Get("Cache-Control"),
		"/api 的 404 必须不可缓存")
}

// TestCache_ApiSuccessNotCached 接口成功响应也不长期缓存（数据需实时）
func TestCache_ApiSuccessNotCached(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(Cache())
	e.GET("/api/status", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
}

// TestCache_StaticAssetCacheable 静态资源仍长期缓存
func TestCache_StaticAssetCacheable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(Cache())
	e.GET("/static/app.abc123.js", func(c *gin.Context) { c.String(http.StatusOK, "js") })

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/app.abc123.js", nil))
	require.Equal(t, "max-age=604800", w.Header().Get("Cache-Control"))
	require.NotEmpty(t, w.Header().Get("Cache-Version"))
}

// TestCache_RootNotCached 首页不缓存
func TestCache_RootNotCached(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(Cache())
	e.GET("/", func(c *gin.Context) { c.String(http.StatusOK, "<html>") })

	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
}

// TestIsDynamicPath 路径判定
func TestIsDynamicPath(t *testing.T) {
	dynamic := []string{"/api/channel", "/v1/chat/completions", "/v1beta/models", "/pg/chat/completions", "/mj/submit/action", "/suno/fetch"}
	for _, p := range dynamic {
		require.True(t, isDynamicPath(p), "%s 应判定为动态路径", p)
	}
	static := []string{"/", "/static/app.js", "/logo.png", "/console/channel"}
	for _, p := range static {
		require.False(t, isDynamicPath(p), "%s 不应判定为动态路径", p)
	}
}
