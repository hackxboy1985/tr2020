package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newBodyStorageContext 构造一个已缓存请求体存储的 gin.Context，
// 模拟中间件阶段 common.GetBodyStorage 之后的上下文状态。
func newBodyStorageContext(t *testing.T, body []byte) (*gin.Context, common.BodyStorage) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/videos/generations", nil)

	storage, err := common.CreateBodyStorage(body)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = storage.Close()
	})
	ctx.Set(common.KeyBodyStorage, storage)
	ctx.Request.Body = io.NopCloser(storage)
	return ctx, storage
}

// TestRequestBodyPreviewShortBody 短请求体原样返回，且读取不消费请求体。
func TestRequestBodyPreviewShortBody(t *testing.T) {
	body := []byte(`{"model":"sora-2","prompt":"a cat"}`)
	ctx, storage := newBodyStorageContext(t, body)

	require.Equal(t, string(body), RequestBodyPreview(ctx))

	// 读取不应该消费请求体：读指针必须复位到开头
	data, err := io.ReadAll(storage)
	require.NoError(t, err)
	require.Equal(t, body, data)
}

// TestRequestBodyPreviewTruncated 超过 SavePromptBodyMaxBytes 时截断，
// 截断标记必须计入上限（总长度 <= limit），否则会被后续写库逻辑二次截断吃掉。
func TestRequestBodyPreviewTruncated(t *testing.T) {
	old := common.SavePromptBodyMaxBytes
	common.SavePromptBodyMaxBytes = 100
	t.Cleanup(func() { common.SavePromptBodyMaxBytes = old })

	body := []byte(strings.Repeat("a", 200))
	ctx, _ := newBodyStorageContext(t, body)

	preview := RequestBodyPreview(ctx)
	require.Equal(t, strings.Repeat("a", 100-len(requestBodyTruncatedMarker))+requestBodyTruncatedMarker, preview)
	require.Len(t, preview, 100)
	require.True(t, strings.HasSuffix(preview, requestBodyTruncatedMarker))
}

// TestRequestBodyPreviewFollowsConfiguredLimit 截断长度严格跟随 SavePromptBodyMaxBytes 配置。
func TestRequestBodyPreviewFollowsConfiguredLimit(t *testing.T) {
	old := common.SavePromptBodyMaxBytes
	common.SavePromptBodyMaxBytes = 1000
	t.Cleanup(func() { common.SavePromptBodyMaxBytes = old })

	body := []byte(strings.Repeat("b", 2000))
	ctx, _ := newBodyStorageContext(t, body)

	preview := RequestBodyPreview(ctx)
	require.Equal(t, strings.Repeat("b", 1000-len(requestBodyTruncatedMarker))+requestBodyTruncatedMarker, preview)
	require.Len(t, preview, 1000)
}

// TestRequestBodyPreviewBinaryContentType 明显二进制的请求体只保存占位说明，
// 避免原始字节（NUL/非法 UTF-8）写入 prompt_log 导致 PostgreSQL/MySQL 写入失败。
func TestRequestBodyPreviewBinaryContentType(t *testing.T) {
	body := []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0xff, 0xfe, 'x'}
	ctx, _ := newBodyStorageContext(t, body)
	ctx.Request.Header.Set("Content-Type", "image/png")

	preview := RequestBodyPreview(ctx)
	require.Contains(t, preview, "image/png")
	require.Contains(t, preview, "8 bytes")
	require.NotContains(t, preview, "\x00")
	require.NotContains(t, preview, "\xff")
}

// TestRequestBodyPreviewWithoutStorage 没有缓存请求体存储时返回空字符串（不报错、不去读 Body）。
func TestRequestBodyPreviewWithoutStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/videos/generations", strings.NewReader("{}"))

	require.Empty(t, RequestBodyPreview(ctx))
}
