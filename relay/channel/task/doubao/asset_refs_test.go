package doubao

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
)

// 回归测试：资产错误必须带非空 Error 且 LocalError=true。
// 否则 controller/relay.go 的 types.NewOpenAIError(taskErr.Error, ...) 会 nil panic，
// 且会被当成渠道故障处理。
func TestAssetRefTaskErrorShape(t *testing.T) {
	inner := fmt.Errorf("%w: ast_abc (enable asset_auto_sync to re-register automatically)", service.ErrAssetNotSynced)
	taskErr := assetRefTaskError(&assetRefError{ref: "asset://ast_abc", err: inner})
	if taskErr == nil {
		t.Fatalf("expected task error")
	}
	if taskErr.Error == nil {
		t.Fatalf("Error must be non-nil, otherwise relay path panics")
	}
	if !taskErr.LocalError {
		t.Fatalf("asset error must be LocalError to avoid channel error processing")
	}
	if taskErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected status code: %d", taskErr.StatusCode)
	}
	body, ok := taskErr.ResponseBody.(map[string]interface{})
	if !ok {
		t.Fatalf("ResponseBody must be a map")
	}
	if body["code"] != "InvalidParameter" || body["type"] != "BadRequest" {
		t.Fatalf("unexpected body: %+v", body)
	}
	if body["param"] != nil {
		t.Fatalf("param must be nil")
	}
}

// 素材仍在同步中（超时）→ 可重试：409 + asset_not_ready，且保留 Retry-After 语义。
func TestAssetRefTaskErrorNotReadyReturnsConflict(t *testing.T) {
	inner := fmt.Errorf("%w (status=processing): asset-467f55387dadaf8e03d48fdc", service.ErrAssetNotReady)
	taskErr := assetRefTaskError(&assetRefError{ref: "asset://asset-467f55387dadaf8e03d48fdc", err: inner})
	if taskErr.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want %d", taskErr.StatusCode, http.StatusConflict)
	}
	if taskErr.Code != "asset_not_ready" {
		t.Fatalf("code = %q, want asset_not_ready", taskErr.Code)
	}
	if !taskErr.LocalError {
		t.Fatalf("asset error must be LocalError to avoid channel error processing")
	}
	if taskErr.Error == nil {
		t.Fatalf("Error must be non-nil")
	}
	body, ok := taskErr.ResponseBody.(map[string]interface{})
	if !ok {
		t.Fatalf("ResponseBody must be a map")
	}
	if body["code"] != "asset_not_ready" || body["type"] != "Conflict" {
		t.Fatalf("unexpected body: %+v", body)
	}
	if body["param"] != nil {
		t.Fatalf("param must be nil")
	}
}

// 素材终态失败 → 仍返回 400 InvalidParameter（不可重试）。
func TestAssetRefTaskErrorFailedStaysBadRequest(t *testing.T) {
	inner := fmt.Errorf("%w (status=failed): asset-x", service.ErrAssetNotReady)
	taskErr := assetRefTaskError(&assetRefError{ref: "asset://asset-x", err: inner})
	if taskErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", taskErr.StatusCode, http.StatusBadRequest)
	}
	if taskErr.Code != "InvalidParameter" {
		t.Fatalf("code = %q, want InvalidParameter", taskErr.Code)
	}
	body, ok := taskErr.ResponseBody.(map[string]interface{})
	if !ok {
		t.Fatalf("ResponseBody must be a map")
	}
	if body["code"] != "InvalidParameter" || body["type"] != "BadRequest" {
		t.Fatalf("unexpected body: %+v", body)
	}
}

// Retry-After 建议值与文档建议的素材查询节奏一致。
func TestAssetNotReadyRetryAfter(t *testing.T) {
	if assetNotReadyRetryAfterSeconds != 2 {
		t.Fatalf("assetNotReadyRetryAfterSeconds = %d, want 2", assetNotReadyRetryAfterSeconds)
	}
}

func TestRewriteTaskRequestAssetRefs(t *testing.T) {
	resolve := func(raw string) (string, error) {
		switch raw {
		case "asset://old-a":
			return "asset://new-a", nil
		case "asset://old-b":
			return "asset://new-b", nil
		case "asset://bad":
			return "", errors.New("asset not ready")
		default:
			return raw, nil
		}
	}

	req := &relaycommon.TaskSubmitReq{
		Image:   "asset://old-a",
		Images:  []string{"asset://old-b", "https://cdn.example.com/x.png"},
		Content: []map[string]interface{}{{"type": "image_url", "image_url": map[string]interface{}{"url": "asset://old-a"}}},
		Metadata: map[string]interface{}{
			"content": []interface{}{map[string]interface{}{"video_url": map[string]interface{}{"url": "asset://old-b"}}},
		},
	}

	changed, err := rewriteTaskRequestAssetRefs(req, resolve)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if req.Image != "asset://new-a" {
		t.Fatalf("image not rewritten: %q", req.Image)
	}
	if req.Images[0] != "asset://new-b" || req.Images[1] != "https://cdn.example.com/x.png" {
		t.Fatalf("images not rewritten: %+v", req.Images)
	}
	if req.Content[0]["image_url"].(map[string]interface{})["url"] != "asset://new-a" {
		t.Fatalf("content not rewritten")
	}
	nested := req.Metadata["content"].([]interface{})[0].(map[string]interface{})
	if nested["video_url"].(map[string]interface{})["url"] != "asset://new-b" {
		t.Fatalf("metadata content not rewritten")
	}

	// 非 asset:// 不动
	plain := &relaycommon.TaskSubmitReq{Image: "https://cdn.example.com/x.png"}
	if changed, err := rewriteTaskRequestAssetRefs(plain, resolve); err != nil || changed {
		t.Fatalf("plain request should not change: changed=%v err=%v", changed, err)
	}

	// 解析失败向上返回
	bad := &relaycommon.TaskSubmitReq{Image: "asset://bad"}
	if _, err := rewriteTaskRequestAssetRefs(bad, resolve); err == nil {
		t.Fatalf("expected resolve error")
	}
}

// 本地资产模式：asset:// 引用被解析成普通 URL，请求里不应再残留 asset://；
// 请求本身用的就是 URL 时保持不变（直接透传上游）。
func TestRewriteTaskRequestAssetRefsToURLs(t *testing.T) {
	urls := map[string]string{
		"asset://asset-local-1": "https://cdn.example.com/1.png",
		"asset://asset-local-2": "https://cdn.example.com/2.mp4",
	}
	resolve := func(raw string) (string, error) {
		if resolved, ok := urls[raw]; ok {
			return resolved, nil
		}
		return "", fmt.Errorf("%w: %s", service.ErrAssetNotFound, raw)
	}

	req := &relaycommon.TaskSubmitReq{
		Image:          "asset://asset-local-1",
		Images:         []string{"https://cdn.example.com/keep.png", "asset://asset-local-1"},
		InputReference: "https://cdn.example.com/keep.mp4",
		Content: []map[string]interface{}{
			{"type": "image_url", "image_url": map[string]interface{}{"url": "asset://asset-local-1"}},
			{"type": "video_url", "video_url": map[string]interface{}{"url": "asset://asset-local-2"}},
		},
	}
	changed, err := rewriteTaskRequestAssetRefs(req, resolve)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true")
	}
	if req.Image != urls["asset://asset-local-1"] {
		t.Fatalf("image = %q, want resolved url", req.Image)
	}
	if req.Images[0] != "https://cdn.example.com/keep.png" {
		t.Fatalf("plain url must stay untouched: %q", req.Images[0])
	}
	if req.Images[1] != urls["asset://asset-local-1"] {
		t.Fatalf("image ref = %q, want resolved url", req.Images[1])
	}
	if req.InputReference != "https://cdn.example.com/keep.mp4" {
		t.Fatalf("plain input_reference must stay untouched: %q", req.InputReference)
	}
	for i, item := range req.Content {
		for key, value := range item {
			if key == "type" {
				continue
			}
			media, ok := value.(map[string]interface{})
			if !ok {
				continue
			}
			if url, _ := media["url"].(string); strings.HasPrefix(url, "asset://") {
				t.Fatalf("content[%d] still contains asset:// reference: %q", i, url)
			}
		}
	}
}

// 本地资产模式：素材存在但没有 source_url → 400 InvalidParameter，错误体与其它资产错误一致。
func TestAssetRefTaskErrorSourceURLMissing(t *testing.T) {
	inner := fmt.Errorf("%w: asset-local-x", service.ErrAssetSourceURLMissing)
	taskErr := assetRefTaskError(&assetRefError{ref: "asset://asset-local-x", err: inner})
	if taskErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", taskErr.StatusCode, http.StatusBadRequest)
	}
	if taskErr.Code != "InvalidParameter" {
		t.Fatalf("code = %q, want InvalidParameter", taskErr.Code)
	}
	if !taskErr.LocalError || taskErr.Error == nil {
		t.Fatalf("asset error must be LocalError with non-nil Error")
	}
	body, ok := taskErr.ResponseBody.(map[string]interface{})
	if !ok {
		t.Fatalf("ResponseBody must be a map")
	}
	if body["code"] != "InvalidParameter" || body["type"] != "BadRequest" {
		t.Fatalf("unexpected body: %+v", body)
	}
	message, _ := body["message"].(string)
	if !strings.Contains(message, "has no source url") {
		t.Fatalf("message = %q, want it to mention missing source url", message)
	}
}
