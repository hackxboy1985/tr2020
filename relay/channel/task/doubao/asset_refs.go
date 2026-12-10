package doubao

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

const (
	// assetNotReadyCode 素材仍在跨渠道同步中（可重试）时返回给下游的错误码，与客户文档口径一致。
	assetNotReadyCode = "asset_not_ready"
	// assetNotReadyRetryAfterSeconds 可重试场景返回的 Retry-After（秒），
	// 与上游文档建议的“约 2 秒查询一次素材状态”对齐。
	assetNotReadyRetryAfterSeconds = 2
)

// assetRefError 携带出错的具体 asset 引用，便于返回给下游明确的 asset id。
type assetRefError struct {
	ref string
	err error
}

func (e *assetRefError) Error() string { return e.err.Error() }
func (e *assetRefError) Unwrap() error { return e.err }

// resolveAssetRefsForChannel 把任务请求里所有 asset:// 引用翻译成当前请求渠道的素材 ID。
//
// 换渠道后下游仍可能传旧渠道的 asset://<id>；这里按 source_url 惰性补登记
// （受渠道配置 asset_auto_sync 控制），失败时返回约定的资产错误结构。
func resolveAssetRefsForChannel(c *gin.Context, info *relaycommon.RelayInfo, req *relaycommon.TaskSubmitReq) *dto.TaskError {
	if c == nil || info == nil || req == nil {
		return nil
	}
	// 先做纯内存判断：请求里没有 asset:// 引用时完全不碰数据库/渠道（也避免测试环境无 DB）
	if !taskRequestHasAssetRef(req) {
		return nil
	}
	ch, err := model.CacheGetChannel(info.ChannelId)
	if err != nil || ch == nil {
		return nil
	}
	// 诊断日志：一眼确认当前渠道的 asset_auto_sync 实际读到什么值
	assetSettings := ch.GetOtherSettings()
	common.SysLog(fmt.Sprintf(
		"[Doubao Video] asset ref resolution start: channel_id=%d user_id=%d asset_auto_sync=%v asset_upstream_version=%s",
		ch.Id, info.UserId, assetSettings.AssetAutoSyncEnabled(), assetSettings.AssetUpstreamVersion,
	))
	// 本地资产模式：素材同步接口不调上游，asset:// 引用在本地全表查出 source_url
	// 后以普通 URL 透传上游；请求本身用的就是 URL 时不做任何改写（直接透传）。
	if assetSettings.DoubaoAssetLocalModeEnabled() {
		return resolveLocalAssetRefsForChannel(c, info, req, ch)
	}

	adapter, err := service.NewAssetAdapterForChannel(ch)
	if err != nil {
		// 素材能力不可用时不阻塞视频任务，交给上游按原有逻辑报错
		common.SysLog(fmt.Sprintf("[Doubao Video] build asset adapter failed, skip asset ref resolution: %v", err))
		return nil
	}

	resolve := func(raw string) (string, error) {
		resolved, resolveErr := service.EnsureAssetForChannel(info.UserId, ch, adapter, raw)
		if resolveErr != nil {
			return "", &assetRefError{ref: raw, err: resolveErr}
		}
		common.SysLog(fmt.Sprintf("[Doubao Video] asset ref mapped: channel_id=%d %s -> asset://%s", ch.Id, raw, resolved))
		return "asset://" + resolved, nil
	}

	changed, err := rewriteTaskRequestAssetRefs(req, resolve)
	if err != nil {
		taskErr := assetRefTaskError(err)
		if taskErr.StatusCode == http.StatusConflict {
			// 素材还在同步中：返回可重试语义，下游按 Retry-After 稍后重试
			c.Header("Retry-After", strconv.Itoa(assetNotReadyRetryAfterSeconds))
		}
		return taskErr
	}
	if changed {
		// 覆盖 context 中的请求，后续 BuildRequestBody 会取到改写后的版本
		c.Set("task_request", *req)
		common.SysLog("[Doubao Video] asset refs rewritten for current channel")
	}
	return nil
}

// resolveLocalAssetRefsForChannel 本地资产模式下的 asset:// 解析。
//
// 不访问上游素材接口：按 assetId 在本地素材表查出登记的 source_url，把请求里的
// asset://<assetId> 直接替换成该 URL。assetId 可能是在其它渠道同步登记过的，
// 因此查询范围是整张素材表（同一用户优先，其次全表）。
func resolveLocalAssetRefsForChannel(c *gin.Context, info *relaycommon.RelayInfo, req *relaycommon.TaskSubmitReq, ch *model.Channel) *dto.TaskError {
	resolve := func(raw string) (string, error) {
		sourceURL, resolveErr := service.ResolveLocalAssetSourceURL(info.UserId, raw)
		if resolveErr != nil {
			return "", &assetRefError{ref: raw, err: resolveErr}
		}
		common.SysLog(fmt.Sprintf("[Doubao Video] local asset ref resolved: channel_id=%d user_id=%d %s -> %s",
			ch.Id, info.UserId, raw, truncateLogBody(sourceURL, 300)))
		return sourceURL, nil
	}

	changed, err := rewriteTaskRequestAssetRefs(req, resolve)
	if err != nil {
		return assetRefTaskError(err)
	}
	if changed {
		// 覆盖 context 中的请求，后续 BuildRequestBody 会取到改写后的版本
		c.Set("task_request", *req)
		common.SysLog("[Doubao Video] local asset refs rewritten to source urls")
	}
	return nil
}

// assetRefTaskError 资产解析失败 → 下游约定结构：
//
//	素材仍在同步中（可重试）：HTTP 409 + Retry-After，
//	{"code":"asset_not_ready","message":"asset not ready (status=processing): <id>","param":null,"type":"Conflict"}
//	其他资产问题（终态/配置问题）：HTTP 400 + {"code":"InvalidParameter",...}
func assetRefTaskError(err error) *dto.TaskError {
	var refErr *assetRefError
	ref := ""
	if errors.As(err, &refErr) {
		ref = refErr.ref
	}
	assetID := service.NormalizeAssetRef(ref)
	status := "failed"
	if strings.Contains(err.Error(), "status=processing") {
		status = "processing"
	}
	code := "InvalidParameter"
	statusCode := http.StatusBadRequest
	// 沿用既有错误体约定：type 不带空格（BadRequest / Conflict），与下游现有解析保持一致。
	errorType := "BadRequest"
	message := fmt.Sprintf("asset not ready (status=%s): %s", status, assetID)
	switch {
	case errors.Is(err, service.ErrAssetNotFound):
		message = fmt.Sprintf("asset not found: %s", assetID)
	case errors.Is(err, service.ErrAssetSourceURLMissing):
		// 本地资产模式：素材记录存在但没有登记 source_url，无法还原成上游 URL
		message = fmt.Sprintf("asset has no source url: %s", assetID)
	case errors.Is(err, service.ErrAssetRequiresReverification):
		message = fmt.Sprintf("asset requires re-verification (status=failed): %s", assetID)
	case errors.Is(err, service.ErrAssetNotSynced), errors.Is(err, service.ErrAssetNotReady):
		message = fmt.Sprintf("asset not ready (status=%s): %s", status, assetID)
		// 素材还在同步中：可重试（客户文档约定 409 asset_not_ready + Retry-After）；
		// failed 是终态，保持 400 InvalidParameter。
		if status == "processing" {
			code = assetNotReadyCode
			statusCode = http.StatusConflict
			errorType = "Conflict"
		}
	}

	common.SysError(fmt.Sprintf("[Doubao Video] asset ref resolution failed: asset=%s err=%v", assetID, err))
	return &dto.TaskError{
		Code:       code,
		Message:    message,
		StatusCode: statusCode,
		// LocalError: 素材引用问题不是渠道故障，不应触发渠道错误处理/自动封禁
		LocalError: true,
		// Error 必须非空：controller/relay.go 会用 taskErr.Error 构造 OpenAI 错误，
		// 为 nil 时 NewOpenAIError 内 err.Error() 会 panic
		Error: err,
		ResponseBody: map[string]interface{}{
			"code":    code,
			"message": message,
			"param":   nil,
			"type":    errorType,
		},
	}
}

// rewriteTaskRequestAssetRefs 遍历任务请求常见位置，把 asset:// 引用替换成 resolver 的结果。
func rewriteTaskRequestAssetRefs(req *relaycommon.TaskSubmitReq, resolve func(string) (string, error)) (bool, error) {
	if req == nil || resolve == nil {
		return false, nil
	}
	changed := false
	var err error
	var c bool

	if req.Image, c, err = rewriteAssetRefString(req.Image, resolve); err != nil {
		return false, err
	}
	changed = changed || c

	for i := range req.Images {
		if req.Images[i], c, err = rewriteAssetRefString(req.Images[i], resolve); err != nil {
			return false, err
		}
		changed = changed || c
	}

	if req.InputReference, c, err = rewriteAssetRefString(req.InputReference, resolve); err != nil {
		return false, err
	}
	changed = changed || c

	for i := range req.Content {
		var item interface{}
		if item, c, err = rewriteAssetRefAny(req.Content[i], resolve); err != nil {
			return false, err
		}
		if c {
			if m, ok := item.(map[string]interface{}); ok {
				req.Content[i] = m
				changed = true
			}
		}
	}

	if req.Metadata != nil {
		var metadata interface{}
		if metadata, c, err = rewriteAssetRefAny(req.Metadata, resolve); err != nil {
			return false, err
		}
		if c {
			if m, ok := metadata.(map[string]interface{}); ok {
				req.Metadata = m
				changed = true
			}
		}
	}

	return changed, nil
}

func isAssetRef(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "asset://")
}

// taskRequestHasAssetRef 纯内存扫描任务请求里是否包含 asset:// 引用。
func taskRequestHasAssetRef(req *relaycommon.TaskSubmitReq) bool {
	if req == nil {
		return false
	}
	if isAssetRef(req.Image) || isAssetRef(req.InputReference) {
		return true
	}
	for _, image := range req.Images {
		if isAssetRef(image) {
			return true
		}
	}
	return valueHasAssetRef(req.Content) || valueHasAssetRef(req.Metadata)
}

func valueHasAssetRef(value interface{}) bool {
	switch typed := value.(type) {
	case string:
		return isAssetRef(typed)
	case []string:
		for _, item := range typed {
			if isAssetRef(item) {
				return true
			}
		}
	case []interface{}:
		for _, item := range typed {
			if valueHasAssetRef(item) {
				return true
			}
		}
	case []map[string]interface{}:
		for _, item := range typed {
			if valueHasAssetRef(item) {
				return true
			}
		}
	case map[string]interface{}:
		for _, item := range typed {
			if valueHasAssetRef(item) {
				return true
			}
		}
	}
	return false
}

func rewriteAssetRefString(raw string, resolve func(string) (string, error)) (string, bool, error) {
	if !isAssetRef(raw) {
		return raw, false, nil
	}
	resolved, err := resolve(strings.TrimSpace(raw))
	if err != nil {
		return "", false, err
	}
	return resolved, true, nil
}

func rewriteAssetRefAny(value interface{}, resolve func(string) (string, error)) (interface{}, bool, error) {
	switch typed := value.(type) {
	case string:
		return rewriteAssetRefString(typed, resolve)
	case []string:
		changed := false
		for i := range typed {
			resolved, c, err := rewriteAssetRefString(typed[i], resolve)
			if err != nil {
				return nil, false, err
			}
			if c {
				typed[i] = resolved
				changed = true
			}
		}
		return typed, changed, nil
	case []interface{}:
		changed := false
		for i := range typed {
			item, c, err := rewriteAssetRefAny(typed[i], resolve)
			if err != nil {
				return nil, false, err
			}
			if c {
				typed[i] = item
				changed = true
			}
		}
		return typed, changed, nil
	case []map[string]interface{}:
		changed := false
		for i := range typed {
			item, c, err := rewriteAssetRefAny(typed[i], resolve)
			if err != nil {
				return nil, false, err
			}
			if c {
				if m, ok := item.(map[string]interface{}); ok {
					typed[i] = m
					changed = true
				}
			}
		}
		return typed, changed, nil
	case map[string]interface{}:
		changed := false
		for key, item := range typed {
			resolved, c, err := rewriteAssetRefAny(item, resolve)
			if err != nil {
				return nil, false, err
			}
			if c {
				typed[key] = resolved
				changed = true
			}
		}
		return typed, changed, nil
	default:
		return value, false, nil
	}
}

// truncateLogBody 截断日志中的长请求体，避免刷爆日志。
func truncateLogBody(body string, limit int) string {
	if limit <= 0 || len(body) <= limit {
		return body
	}
	return body[:limit] + fmt.Sprintf("...(truncated, total=%d bytes)", len(body))
}
