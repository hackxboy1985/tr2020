package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// staticCacheVersion 静态资源缓存版本号。
const staticCacheVersion = "b688f2fb5be447c25e5aa3bd063087a83db32a288bf6a4f35f2d8db310e40b14"

// Cache 为前端静态资源设置缓存头。
//
// 重要背景（真实故障）：
// 本中间件原先对所有响应（"/" 除外）无条件写入 Cache-Control: max-age=604800。
// 而 NoRoute 对 /api、/v1 等路径返回 404 时，该头同样被写入，于是浏览器把这个
// 404 缓存了整整一周。后果是：即使后端随后修复了路由并重新发版，浏览器也不会
// 再发请求，页面持续 404，只有手动清缓存才恢复。
//
// 因此这里在「写响应之前」按路径判定：
//   - 接口/动态路径（/api、/v1 等）：一律 no-cache，错误响应也不会被缓存；
//   - "/" 与 SPA 的 index.html：no-cache，保证发版后立即生效；
//   - 其余静态资源（带版本号/哈希的 js、css、图片）：长期缓存。
//
// 注意：必须在 c.Next() 之前设置，因为 gin 在响应写出后再改 Header 已无效。
func Cache() func(c *gin.Context) {
	return func(c *gin.Context) {
		c.Header("Cache-Version", staticCacheVersion)

		requestURI := c.Request.RequestURI
		if requestURI == "/" || isDynamicPath(requestURI) {
			c.Header("Cache-Control", "no-cache")
		} else {
			c.Header("Cache-Control", "max-age=604800") // one week
		}
		c.Next()
	}
}

// isDynamicPath 判断是否为接口/动态路径。这类响应绝不长期缓存。
func isDynamicPath(requestURI string) bool {
	for _, prefix := range []string{"/api", "/v1", "/v1beta", "/pg/", "/mj/", "/suno/"} {
		if strings.HasPrefix(requestURI, prefix) {
			return true
		}
	}
	return false
}
