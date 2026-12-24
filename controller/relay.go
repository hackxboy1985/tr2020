package controller

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/types"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// shouldSettleHappyWanActualUsage determines eligibility from the channel/model and
// a frozen v2 snapshot, not from human-entered expression punctuation. Settlement
// replays that snapshot with actual upstream usage.duration and SR.
func shouldSettleHappyWanActualUsage(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	snap := info.TieredBillingSnapshot
	return info.ChannelType == constant.ChannelTypeAli && info.UpstreamModelName == "happywan" && snap != nil && snap.ExprVersion == 2
}

func relayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	switch info.RelayMode {
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		err = relay.ImageHelper(c, info)
	case relayconstant.RelayModeAudioSpeech:
		fallthrough
	case relayconstant.RelayModeAudioTranslation:
		fallthrough
	case relayconstant.RelayModeAudioTranscription:
		err = relay.AudioHelper(c, info)
	case relayconstant.RelayModeRerank:
		err = relay.RerankHelper(c, info)
	case relayconstant.RelayModeEmbeddings:
		err = relay.EmbeddingHelper(c, info)
	case relayconstant.RelayModeResponses, relayconstant.RelayModeResponsesCompact:
		err = relay.ResponsesHelper(c, info)
	default:
		err = relay.TextHelper(c, info)
	}
	return err
}

func geminiRelayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	if strings.Contains(c.Request.URL.Path, "embed") {
		err = relay.GeminiEmbeddingHandler(c, info)
	} else {
		err = relay.GeminiHelper(c, info)
	}
	return err
}

func Relay(c *gin.Context, relayFormat types.RelayFormat) {

	requestId := c.GetString(common.RequestIdKey)
	//group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	//originalModel := common.GetContextKeyString(c, constant.ContextKeyOriginalModel)

	var (
		newAPIError *types.NewAPIError
		ws          *websocket.Conn
	)

	if relayFormat == types.RelayFormatOpenAIRealtime {
		var err error
		ws, err = upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			helper.WssError(c, ws, types.NewError(err, types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry()).ToOpenAIError())
			return
		}
		defer ws.Close()
	}

	defer func() {
		if newAPIError != nil {
			logger.LogError(c, fmt.Sprintf("relay error: %s", common.LocalLogPreview(newAPIError.Error())))
			newAPIError.SetMessage(common.MessageWithRequestId(newAPIError.Error(), requestId))
			switch relayFormat {
			case types.RelayFormatOpenAIRealtime:
				helper.WssError(c, ws, newAPIError.ToOpenAIError())
			case types.RelayFormatClaude:
				c.JSON(newAPIError.StatusCode, gin.H{
					"type":  "error",
					"error": newAPIError.ToClaudeError(),
				})
			default:
				c.JSON(newAPIError.StatusCode, gin.H{
					"error": newAPIError.ToOpenAIError(),
				})
			}
		}
	}()

	request, err := helper.GetAndValidateRequest(c, relayFormat)
	if err != nil {
		// Map "request body too large" to 413 so clients can handle it correctly
		if common.IsRequestBodyTooLargeError(err) || errors.Is(err, common.ErrRequestBodyTooLarge) {
			newAPIError = types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
		} else {
			newAPIError = types.NewError(err, types.ErrorCodeInvalidRequest)
		}
		return
	}

	relayInfo, err := relaycommon.GenRelayInfo(c, relayFormat, request, ws)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeGenRelayInfoFailed)
		return
	}

	needSensitiveCheck := setting.ShouldCheckPromptSensitive()
	needCountToken := constant.CountToken
	// Avoid building huge CombineText (strings.Join) when token counting and sensitive check are both disabled.
	var meta *types.TokenCountMeta
	if needSensitiveCheck || needCountToken {
		meta = request.GetTokenCountMeta()
	} else {
		meta = fastTokenCountMetaForPricing(request)
	}

	if needSensitiveCheck && meta != nil {
		contains, words := service.CheckSensitiveText(meta.CombineText)
		if contains {
			logger.LogWarn(c, fmt.Sprintf("user sensitive words detected: %s", strings.Join(words, ", ")))
			newAPIError = types.NewError(err, types.ErrorCodeSensitiveWordsDetected)
			return
		}
	}

	// Store prompt text in context for optional prompt saving (checked later in RecordConsumeLog)
	if meta != nil && meta.CombineText != "" {
		c.Set(string(constant.ContextKeyPromptToSave), meta.CombineText)
	}

	tokens, err := service.EstimateRequestToken(c, meta, relayInfo)

	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeCountTokenFailed)
		return
	}

	relayInfo.SetEstimatePromptTokens(tokens)

	priceData, err := helper.ModelPriceHelper(c, relayInfo, tokens, meta)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(http.StatusBadRequest))
		return
	}

	// common.SetContextKey(c, constant.ContextKeyTokenCountMeta, meta)

	if priceData.FreeModel {
		logger.LogInfo(c, fmt.Sprintf("模型 %s 免费，跳过预扣费", relayInfo.OriginModelName))
	} else {
		newAPIError = service.PreConsumeBilling(c, priceData.QuotaToPreConsume, relayInfo)
		if newAPIError != nil {
			return
		}
	}

	defer func() {
		// Only return quota if downstream failed and quota was actually pre-consumed
		if newAPIError != nil {
			newAPIError = service.NormalizeViolationFeeError(newAPIError)
			if relayInfo.Billing != nil {
				relayInfo.Billing.Refund(c)
			}
			service.ChargeViolationFeeIfNeeded(c, relayInfo, newAPIError)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:        c,
		TokenGroup: relayInfo.TokenGroup,
		ModelName:  relayInfo.OriginModelName,
		Retry:      common.GetPointer(0),
	}
	relayInfo.RetryIndex = 0
	relayInfo.LastError = nil

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		relayInfo.RetryIndex = retryParam.GetRetry()
		channel, channelErr := getChannel(c, relayInfo, retryParam)
		if channelErr != nil {
			logger.LogError(c, channelErr.Error())
			newAPIError = channelErr
			break
		}

		addUsedChannel(c, channel.Id)
		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			// Ensure consistent 413 for oversized bodies even when error occurs later (e.g., retry path)
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
			} else {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		switch relayFormat {
		case types.RelayFormatOpenAIRealtime:
			newAPIError = relay.WssHelper(c, relayInfo)
		case types.RelayFormatClaude:
			newAPIError = relay.ClaudeHelper(c, relayInfo)
		case types.RelayFormatGemini:
			newAPIError = geminiRelayHandler(c, relayInfo)
		default:
			newAPIError = relayHandler(c, relayInfo)
		}

		if newAPIError == nil {
			relayInfo.LastError = nil
			return
		}

		newAPIError = service.NormalizeViolationFeeError(newAPIError)
		relayInfo.LastError = newAPIError

		processChannelError(c, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()), newAPIError)

		if !shouldRetry(c, newAPIError, common.RetryTimes-retryParam.GetRetry()) {
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}
	if newAPIError != nil {
		gopool.Go(func() {
			perfmetrics.RecordRelaySample(relayInfo, false, 0)
		})
	}
}

var upgrader = websocket.Upgrader{
	Subprotocols: []string{"realtime"}, // WS 握手支持的协议，如果有使用 Sec-WebSocket-Protocol，则必须在此声明对应的 Protocol TODO add other protocol
	CheckOrigin: func(r *http.Request) bool {
		return true // 允许跨域
	},
}

func addUsedChannel(c *gin.Context, channelId int) {
	useChannel := c.GetStringSlice("use_channel")
	useChannel = append(useChannel, fmt.Sprintf("%d", channelId))
	c.Set("use_channel", useChannel)
}

func fastTokenCountMetaForPricing(request dto.Request) *types.TokenCountMeta {
	if request == nil {
		return &types.TokenCountMeta{}
	}
	meta := &types.TokenCountMeta{
		TokenType: types.TokenTypeTokenizer,
	}
	switch r := request.(type) {
	case *dto.GeneralOpenAIRequest:
		maxCompletionTokens := lo.FromPtrOr(r.MaxCompletionTokens, uint(0))
		maxTokens := lo.FromPtrOr(r.MaxTokens, uint(0))
		if maxCompletionTokens > maxTokens {
			meta.MaxTokens = int(maxCompletionTokens)
		} else {
			meta.MaxTokens = int(maxTokens)
		}
	case *dto.OpenAIResponsesRequest:
		meta.MaxTokens = int(lo.FromPtrOr(r.MaxOutputTokens, uint(0)))
	case *dto.ClaudeRequest:
		meta.MaxTokens = int(lo.FromPtr(r.MaxTokens))
	case *dto.ImageRequest:
		// Pricing for image requests depends on ImagePriceRatio; safe to compute even when CountToken is disabled.
		return r.GetTokenCountMeta()
	default:
		// Best-effort: leave CombineText empty to avoid large allocations.
	}
	return meta
}

func getChannel(c *gin.Context, info *relaycommon.RelayInfo, retryParam *service.RetryParam) (*model.Channel, *types.NewAPIError) {
	if info.ChannelMeta == nil {
		autoBan := c.GetBool("auto_ban")
		autoBanInt := 1
		if !autoBan {
			autoBanInt = 0
		}
		return &model.Channel{
			Id:      c.GetInt("channel_id"),
			Type:    c.GetInt("channel_type"),
			Name:    c.GetString("channel_name"),
			AutoBan: &autoBanInt,
		}, nil
	}
	channel, selectGroup, err := service.CacheGetRandomSatisfiedChannel(retryParam)

	info.PriceData.GroupRatioInfo = helper.HandleGroupRatio(c, info)

	if err != nil {
		return nil, types.NewError(fmt.Errorf("获取分组 %s 下模型 %s 的可用渠道失败（retry）: %s", selectGroup, info.OriginModelName, err.Error()), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if channel == nil {
		return nil, types.NewError(fmt.Errorf("分组 %s 下模型 %s 的可用渠道不存在（retry）", selectGroup, info.OriginModelName), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}

	newAPIError := middleware.SetupContextForSelectedChannel(c, channel, info.OriginModelName)
	if newAPIError != nil {
		return nil, newAPIError
	}
	return channel, nil
}

func shouldRetry(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) bool {
	if openaiErr == nil {
		return false
	}
	if service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return false
	}
	if types.IsChannelError(openaiErr) {
		return true
	}
	if types.IsSkipRetryError(openaiErr) {
		return false
	}
	if retryTimes <= 0 {
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		return false
	}
	code := openaiErr.StatusCode
	if code >= 200 && code < 300 {
		return false
	}
	if code < 100 || code > 599 {
		return true
	}
	if operation_setting.IsAlwaysSkipRetryCode(openaiErr.GetErrorCode()) {
		return false
	}
	return operation_setting.ShouldRetryByStatusCode(code)
}

func processChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError) {
	logger.LogError(c, fmt.Sprintf("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.Error())))
	// 不要使用context获取渠道信息，异步处理时可能会出现渠道信息不一致的情况
	// do not use context to get channel info, there may be inconsistent channel info when processing asynchronously
	if service.ShouldDisableChannel(err) && channelError.AutoBan {
		gopool.Go(func() {
			service.DisableChannel(channelError, err.ErrorWithStatusCode())
		})
	}

	if constant.ErrorLogEnabled && types.IsRecordErrorLog(err) {
		// 保存错误日志到mysql中
		userId := c.GetInt("id")
		tokenName := c.GetString("token_name")
		modelName := c.GetString("original_model")
		tokenId := c.GetInt("token_id")
		userGroup := c.GetString("group")
		channelId := c.GetInt("channel_id")
		other := make(map[string]interface{})
		if c.Request != nil && c.Request.URL != nil {
			other["request_path"] = c.Request.URL.Path
		}
		other["error_type"] = err.GetErrorType()
		other["error_code"] = err.GetErrorCode()
		other["status_code"] = err.StatusCode
		other["channel_id"] = channelId
		other["channel_name"] = c.GetString("channel_name")
		other["channel_type"] = c.GetInt("channel_type")
		adminInfo := make(map[string]interface{})
		adminInfo["use_channel"] = c.GetStringSlice("use_channel")
		isMultiKey := common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey)
		if isMultiKey {
			adminInfo["is_multi_key"] = true
			adminInfo["multi_key_index"] = common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
		}
		service.AppendChannelAffinityAdminInfo(c, adminInfo)
		other["admin_info"] = adminInfo
		// 失败请求的请求体 / 响应体不写入 other：other 会随日志列表整体加载，
		// 体积变大会放大查询与解析开销。请求体改写到提示词日志（prompt_log），
		// 可复用 /api/log/:id/prompt 接口查询；上游响应体本身已在错误日志 content 中。
		var requestBody string
		if common.SavePromptEnabled {
			// 总开关关闭时无需读取请求体（RequestBodyPreview 内部还有一次保护）
			requestBody = service.RequestBodyPreview(c)
		}
		promptText := c.GetString(string(constant.ContextKeyPromptToSave))
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeSeconds := int(time.Since(startTime).Seconds())
		logId := model.RecordErrorLog(c, userId, channelId, modelName, tokenName, err.MaskSensitiveErrorWithStatusCode(), tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
		// 失败请求的请求体写入提示词日志，与成功请求同表（prompt_log）：
		// 管理员失败后通常会立刻打开日志列表，必须立即可见，因此这里同步写入
		// （EnqueuePromptLogSync），不走 5 秒批量队列，也避免队列满时丢失。
		// 长度沿用现有配置 SavePromptBodyMaxBytes（写入前会再清洗 + 截断一次）；
		// SavePromptEnabled 总开关仍然生效。
		// 注意：失败请求不受 SavePromptUserVisible / token / 用户级 opt-in 限制，
		// 否则管理员无法定位失败原因（需求明确要求失败时管理员可见请求内容）。
		// 只要有请求体或提示词就落一条记录：失败场景通常拿不到 prompt 文本，
		// 但管理员仍需要看到用户实际提交的请求内容。
		if logId > 0 && (requestBody != "" || promptText != "") {
			model.EnqueuePromptLogSync(logId, promptText, requestBody, "")
		}
	}

}

func RelayMidjourney(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatMjProxy, nil, nil)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"description": fmt.Sprintf("failed to generate relay info: %s", err.Error()),
			"type":        "upstream_error",
			"code":        4,
		})
		return
	}

	var mjErr *dto.MidjourneyResponse
	switch relayInfo.RelayMode {
	case relayconstant.RelayModeMidjourneyNotify:
		mjErr = relay.RelayMidjourneyNotify(c)
	case relayconstant.RelayModeMidjourneyTaskFetch, relayconstant.RelayModeMidjourneyTaskFetchByCondition:
		mjErr = relay.RelayMidjourneyTask(c, relayInfo.RelayMode)
	case relayconstant.RelayModeMidjourneyTaskImageSeed:
		mjErr = relay.RelayMidjourneyTaskImageSeed(c)
	case relayconstant.RelayModeSwapFace:
		mjErr = relay.RelaySwapFace(c, relayInfo)
	default:
		mjErr = relay.RelayMidjourneySubmit(c, relayInfo)
	}
	//err = relayMidjourneySubmit(c, relayMode)
	log.Println(mjErr)
	if mjErr != nil {
		statusCode := http.StatusBadRequest
		if mjErr.Code == 30 {
			mjErr.Result = "当前分组负载已饱和，请稍后再试，或升级账户以提升服务质量。"
			statusCode = http.StatusTooManyRequests
		}
		c.JSON(statusCode, gin.H{
			"description": fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result),
			"type":        "upstream_error",
			"code":        mjErr.Code,
		})
		channelId := c.GetInt("channel_id")
		logger.LogError(c, fmt.Sprintf("relay error (channel #%d, status code %d): %s", channelId, statusCode, fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result)))
	}
}

func RelayNotImplemented(c *gin.Context) {
	err := types.OpenAIError{
		Message: "API not implemented",
		Type:    "new_api_error",
		Param:   "",
		Code:    "api_not_implemented",
	}
	c.JSON(http.StatusNotImplemented, gin.H{
		"error": err,
	})
}

func RelayNotFound(c *gin.Context) {
	err := types.OpenAIError{
		Message: fmt.Sprintf("Invalid URL (%s %s)", c.Request.Method, c.Request.URL.Path),
		Type:    "invalid_request_error",
		Param:   "",
		Code:    "",
	}
	c.JSON(http.StatusNotFound, gin.H{
		"error": err,
	})
}

func RelayTaskFetch(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if taskErr := relay.RelayTaskFetch(c, relayInfo.RelayMode); taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

func RelayTask(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}

	if taskErr := relay.ResolveOriginTask(c, relayInfo); taskErr != nil {
		respondTaskError(c, taskErr)
		return
	}

	var result *relay.TaskSubmitResult
	var taskErr *dto.TaskError
	defer func() {
		if taskErr != nil && relayInfo.Billing != nil {
			relayInfo.Billing.Refund(c)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:        c,
		TokenGroup: relayInfo.TokenGroup,
		ModelName:  relayInfo.OriginModelName,
		Retry:      common.GetPointer(0),
	}

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		var channel *model.Channel

		if lockedCh, ok := relayInfo.LockedChannel.(*model.Channel); ok && lockedCh != nil {
			channel = lockedCh
			if retryParam.GetRetry() > 0 {
				if setupErr := middleware.SetupContextForSelectedChannel(c, channel, relayInfo.OriginModelName); setupErr != nil {
					taskErr = service.TaskErrorWrapperLocal(setupErr.Err, "setup_locked_channel_failed", http.StatusInternalServerError)
					break
				}
			}
		} else {
			var channelErr *types.NewAPIError
			channel, channelErr = getChannel(c, relayInfo, retryParam)
			if channelErr != nil {
				logger.LogError(c, channelErr.Error())
				taskErr = service.TaskErrorWrapperLocal(channelErr.Err, "get_channel_failed", http.StatusInternalServerError)
				break
			}
		}

		addUsedChannel(c, channel.Id)
		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusRequestEntityTooLarge)
			} else {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusBadRequest)
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		result, taskErr = relay.RelayTaskSubmit(c, relayInfo)
		if taskErr == nil {
			break
		}

		if !taskErr.LocalError {
			// TaskError.Error 允许为空（例如自定义 ResponseBody 的本地错误），
			// 这里兜底，避免 types.NewOpenAIError 内 err.Error() 解引用 nil 造成 panic
			innerErr := taskErr.Error
			if innerErr == nil {
				innerErr = fmt.Errorf("%s", taskErr.Message)
			}
			processChannelError(c,
				*types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey,
					common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()),
				types.NewOpenAIError(innerErr, types.ErrorCodeBadResponseStatusCode, taskErr.StatusCode))
		}

		if !shouldRetryTaskRelay(c, channel.Id, taskErr, common.RetryTimes-retryParam.GetRetry()) {
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}

	// ── 成功：结算 + 日志 + 插入任务 ──
	if taskErr == nil {
		if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
			common.SysError("settle task billing error: " + settleErr.Error())
		}

		// 设置请求体和 prompt，供 LogTaskConsumption → savePrompt 使用
		if bs, bsErr := common.GetBodyStorage(c); bsErr == nil {
			if _, seekErr := bs.Seek(0, io.SeekStart); seekErr == nil {
				if bodyBytes, readErr := io.ReadAll(bs); readErr == nil && len(bodyBytes) > 0 {
					c.Set(string(constant.ContextKeyVideoRequestBody), string(bodyBytes))
				}
			}
		}
		if v, exists := c.Get("task_request"); exists {
			if req, ok := v.(relaycommon.TaskSubmitReq); ok && req.Prompt != "" {
				c.Set(string(constant.ContextKeyPromptToSave), req.Prompt)
			}
		}

		service.LogTaskConsumption(c, relayInfo)

		task := model.InitTask(result.Platform, relayInfo)
		task.PrivateData.UpstreamTaskID = result.UpstreamTaskID

		// 对于 Doubao 官方格式，使用上游任务 ID 作为主键，确保查询时能找到
		if c.GetBool("doubao_official_format") && result.UpstreamTaskID != "" {
			task.TaskID = result.UpstreamTaskID
		}

		// 任务提交成功，设置状态为已提交（用于异步轮询和查询）
		if result.UpstreamTaskID != "" {
			task.Status = model.TaskStatusSubmitted
		}

		task.PrivateData.BillingSource = relayInfo.BillingSource
		task.PrivateData.SubscriptionId = relayInfo.SubscriptionId
		task.PrivateData.TokenId = relayInfo.TokenId
		task.PrivateData.BillingContext = &model.TaskBillingContext{
			ModelPrice:      relayInfo.PriceData.ModelPrice,
			GroupRatio:      relayInfo.PriceData.GroupRatioInfo.GroupRatio,
			ModelRatio:      relayInfo.PriceData.ModelRatio,
			OtherRatios:     relayInfo.PriceData.OtherRatios,
			OriginModelName: relayInfo.OriginModelName,
			PerCallBilling:  common.StringsContains(constant.TaskPricePatches, relayInfo.OriginModelName) || relayInfo.PriceData.UsePrice,
		}
		// HappyWan 的最终计费时长包含参考视频，提交时还不知道实际用量。
		if shouldSettleHappyWanActualUsage(relayInfo) {
			bc := task.PrivateData.BillingContext
			bc.HappyWanPricing = relayInfo.TieredBillingSnapshot
			bc.PerCallBilling = false
		}
		task.Quota = result.Quota
		task.Data = result.TaskData
		task.Action = relayInfo.Action
		if v, exists := c.Get("task_request"); exists {
			if req, ok := v.(relaycommon.TaskSubmitReq); ok && req.Prompt != "" {
				task.Properties.Input = req.Prompt
			}
		}
		if rb := c.GetString(string(constant.ContextKeyVideoRequestBody)); rb != "" {
			task.PrivateData.RequestBody = service.TruncateBody(rb)
		}
		if len(result.TaskData) > 0 {
			task.PrivateData.SubmitRespBody = service.TruncateBody(string(result.TaskData))
		}
		if insertErr := task.Insert(); insertErr != nil {
			common.SysError("insert task error: " + insertErr.Error())
		}
	}

	if taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

// convertDoubaoStatusToInternal converts doubao official status to internal status
func convertDoubaoStatusToInternal(doubaoStatus string) string {
	return string(model.DoubaoStatusToInternal(doubaoStatus))
}

// convertInternalStatusToDoubao converts internal status to doubao official status
func convertInternalStatusToDoubao(internalStatus string) string {
	return model.TaskStatus(internalStatus).ToDoubaoStatus()
}

// RelayTaskFetchList handles GET /api/v3/contents/generations/tasks (query task list)
func RelayTaskFetchList(c *gin.Context) {
	userId := c.GetInt("id")

	// Parse query parameters - 支持 doubao 官方参数
	pageNum := c.DefaultQuery("page_num", "1")
	pageSize := c.DefaultQuery("page_size", "20")

	// 兼容旧参数名
	if pageNum == "1" && c.Query("page") != "" {
		pageNum = c.Query("page")
	}
	if pageSize == "20" && c.Query("page_size") != "" {
		pageSize = c.Query("page_size")
	}

	// 筛选参数
	filterStatus := c.Query("filter.status")
	filterModel := c.Query("filter.model")
	filterServiceTier := c.Query("filter.service_tier")
	filterTaskIds := c.QueryArray("filter.task_ids")

	// 状态值转换：doubao 官方格式 -> 系统内部格式
	if filterStatus != "" {
		filterStatus = convertDoubaoStatusToInternal(filterStatus)
	}

	pageInt, _ := strconv.Atoi(pageNum)
	pageSizeInt, _ := strconv.Atoi(pageSize)
	if pageInt < 1 {
		pageInt = 1
	}
	if pageSizeInt < 1 || pageSizeInt > 500 {
		pageSizeInt = 20
	}

	startIdx := (pageInt - 1) * pageSizeInt

	queryParams := model.SyncTaskQueryParams{}
	if filterStatus != "" {
		queryParams.Status = filterStatus
	}

	// Check if doubao official format
	isDoubaoOfficialAPI := strings.Contains(c.Request.RequestURI, "/api/v3/contents/generations/tasks")

	// Doubao 官方格式：使用数据库筛选 model_name 和 token_id
	if isDoubaoOfficialAPI {
		if filterModel != "" {
			queryParams.ModelName = filterModel
		}
		tokenId := c.GetInt("token_id")
		if tokenId > 0 {
			queryParams.TokenId = tokenId
		}
	}

	// 如果指定了 task_ids，直接查询这些任务
	if len(filterTaskIds) > 0 {
		taskIds := make([]any, len(filterTaskIds))
		for i, id := range filterTaskIds {
			taskIds[i] = id
		}
		tasks, err := model.GetByTaskIds(userId, taskIds)
		if err != nil {
			c.JSON(http.StatusInternalServerError, &dto.TaskError{
				Code:       "get_tasks_failed",
				Message:    err.Error(),
				StatusCode: http.StatusInternalServerError,
			})
			return
		}

		if isDoubaoOfficialAPI {
			// Doubao official format
			var items []map[string]interface{}
			for _, task := range tasks {
				var taskData map[string]interface{}
				_ = common.Unmarshal(task.Data, &taskData)
				// 删除内部字段
				delete(taskData, "upstream_task_id")

				// 替换为我们的 public task ID（task.Data 中的 id 是上游 ID）
				taskData["id"] = task.TaskID

				// 不需要转换 status：task.Data 存储的是上游原始响应，status 已经是官方格式

				// service_tier 筛选（model 和 token 已在数据库层筛选）
				if filterServiceTier != "" {
					if tier, ok := taskData["service_tier"].(string); !ok || tier != filterServiceTier {
						continue
					}
				}
				items = append(items, taskData)
			}
			c.JSON(http.StatusOK, map[string]interface{}{
				"items": items,
				"total": len(items),
			})
		} else {
			// Generic format
			var taskDtos []*dto.TaskDto
			for _, task := range tasks {
				taskDtos = append(taskDtos, relay.TaskModel2Dto(task))
			}
			c.JSON(http.StatusOK, dto.TaskResponse[interface{}]{
				Code: "success",
				Data: taskDtos,
			})
		}
		return
	}

	// 正常分页查询
	tasks := model.TaskGetAllUserTask(userId, startIdx, pageSizeInt, queryParams)
	total := model.TaskCountAllUserTask(userId, queryParams)

	if isDoubaoOfficialAPI {
		// Doubao official format: return items array
		var items []map[string]interface{}
		for _, task := range tasks {
			var taskData map[string]interface{}
			_ = common.Unmarshal(task.Data, &taskData)
			// 删除内部字段
			delete(taskData, "upstream_task_id")

			// 替换为我们的 public task ID（task.Data 中的 id 是上游 ID）
			taskData["id"] = task.TaskID

			// 不需要转换 status：task.Data 存储的是上游原始响应，status 已经是官方格式

			// service_tier 筛选（model 和 token 已在数据库层筛选）
			if filterServiceTier != "" {
				if tier, ok := taskData["service_tier"].(string); !ok || tier != filterServiceTier {
					continue
				}
			}
			items = append(items, taskData)
		}
		c.JSON(http.StatusOK, map[string]interface{}{
			"items": items,
			"total": total,
		})
	} else {
		// Generic format
		var taskDtos []*dto.TaskDto
		for _, task := range tasks {
			taskDtos = append(taskDtos, relay.TaskModel2Dto(task))
		}
		c.JSON(http.StatusOK, dto.TaskResponse[interface{}]{
			Code: "success",
			Data: taskDtos,
		})
	}
}

// RelayTaskDelete handles DELETE /api/v3/contents/generations/tasks/:task_id (cancel task)
func RelayTaskDelete(c *gin.Context) {
	taskId := c.Param("task_id")
	userId := c.GetInt("id")

	if taskId == "" {
		c.JSON(http.StatusBadRequest, &dto.TaskError{
			Code:       "invalid_request",
			Message:    "task_id is required",
			StatusCode: http.StatusBadRequest,
		})
		return
	}

	// Get task from database
	task, exist, err := model.GetByTaskId(userId, taskId)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "get_task_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if !exist {
		c.JSON(http.StatusNotFound, &dto.TaskError{
			Code:       "task_not_found",
			Message:    "task not found",
			StatusCode: http.StatusNotFound,
		})
		return
	}

	// Check if task can be cancelled
	// 根据官方文档：只有 queued 状态可以取消，running 状态会被上游拒绝
	if task.Status == model.TaskStatusInProgress {
		// running 状态：上游必定返回 409，在本地直接拒绝避免浪费 API 调用
		logger.LogInfo(c, fmt.Sprintf("[Cancel] 任务状态为 %s (%s)，无法取消，未调用上游", task.Status, task.Status.ToDoubaoStatus()))
		c.JSON(http.StatusConflict, &dto.TaskError{
			Code:       "task_not_cancellable",
			Message:    fmt.Sprintf("task is in %s state, cannot be cancelled", task.Status.ToDoubaoStatus()),
			StatusCode: http.StatusConflict,
		})
		return
	}

	// 允许取消的状态：NOT_START, SUBMITTED, QUEUED（官方格式都是 queued）
	if task.Status != model.TaskStatusNotStart &&
		task.Status != model.TaskStatusQueued &&
		task.Status != model.TaskStatusSubmitted {
		// 已完成/失败/已取消的任务不能取消
		logger.LogInfo(c, fmt.Sprintf("[Cancel] 任务状态为 %s (%s)，无法取消，未调用上游", task.Status, task.Status.ToDoubaoStatus()))
		c.JSON(http.StatusBadRequest, &dto.TaskError{
			Code:       "task_not_cancellable",
			Message:    fmt.Sprintf("task is in %s state, cannot be cancelled", task.Status.ToDoubaoStatus()),
			StatusCode: http.StatusBadRequest,
		})
		return
	}

	// Get channel info
	channel, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "get_channel_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}

	// Get adaptor
	adaptor := relay.GetTaskAdaptor(task.Platform)
	if adaptor == nil {
		c.JSON(http.StatusInternalServerError, &dto.TaskError{
			Code:       "invalid_platform",
			Message:    fmt.Sprintf("platform %s not supported", task.Platform),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}

	// Initialize adaptor with minimal RelayInfo
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelType:    channel.Type,
		ChannelBaseUrl: channel.GetBaseURL(),
		ApiKey:         channel.Key,
	}

	// Load channel other settings if available
	if channel.Other != "" {
		var channelOtherSettings dto.ChannelOtherSettings
		if err := common.UnmarshalJsonStr(channel.Other, &channelOtherSettings); err == nil {
			info.ChannelMeta.ChannelOtherSettings = channelOtherSettings
		}
	}

	adaptor.Init(info)

	// Call upstream cancel API
	type TaskCanceller interface {
		CancelTask(upstreamTaskID string) error
	}
	canceller, ok := adaptor.(TaskCanceller)
	if !ok {
		c.JSON(http.StatusNotImplemented, &dto.TaskError{
			Code:       "not_implemented",
			Message:    fmt.Sprintf("platform %s does not support cancel task", task.Platform),
			StatusCode: http.StatusNotImplemented,
		})
		return
	}

	upstreamTaskID := task.GetUpstreamTaskID()
	if upstreamTaskID == "" {
		c.JSON(http.StatusBadRequest, &dto.TaskError{
			Code:       "invalid_task",
			Message:    "upstream task id not found",
			StatusCode: http.StatusBadRequest,
		})
		return
	}

	if err := canceller.CancelTask(upstreamTaskID); err != nil {
		// Parse error message
		errMsg := err.Error()
		statusCode := http.StatusInternalServerError
		errorCode := "cancel_failed"

		if strings.Contains(errMsg, "task_not_exist") || strings.Contains(errMsg, "not found") {
			statusCode = http.StatusNotFound
			errorCode = "task_not_exist"
			errMsg = "task not found or already deleted"
		} else if strings.Contains(errMsg, "running") || strings.Contains(errMsg, "cannot cancel") {
			statusCode = http.StatusConflict
			errorCode = "task_not_cancellable"
			// 使用adaptor层已经重写好的用户友好消息
			// errMsg 保持从 adaptor 返回的消息不变
		}

		// 如果是Doubao官方格式，返回官方错误格式
		if c.GetBool("doubao_official_format") {
			c.JSON(statusCode, gin.H{
				"error": gin.H{
					"code":    errorCode,
					"message": errMsg,
					"type":    http.StatusText(statusCode),
				},
			})
		} else {
			c.JSON(statusCode, &dto.TaskError{
				Code:       errorCode,
				Message:    errMsg,
				StatusCode: statusCode,
			})
		}
		return
	}

	// Success: return empty response (doubao official format)
	// Note: We don't modify local task status here, let polling task handle it
	c.JSON(http.StatusOK, gin.H{})
}

// respondTaskError 统一输出 Task 错误响应（含 429 限流提示改写）
func respondTaskError(c *gin.Context, taskErr *dto.TaskError) {
	if taskErr.StatusCode == http.StatusTooManyRequests {
		taskErr.Message = "Current group upstream load is saturated, please try again later"
	}
	// 资产类错误使用专门的响应结构：{"code","message","param","type"}
	if taskErr.ResponseBody != nil {
		c.JSON(taskErr.StatusCode, taskErr.ResponseBody)
		return
	}
	c.JSON(taskErr.StatusCode, taskErr)
}

func shouldRetryTaskRelay(c *gin.Context, channelId int, taskErr *dto.TaskError, retryTimes int) bool {
	if taskErr == nil {
		return false
	}
	if service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return false
	}
	if retryTimes <= 0 {
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		return false
	}
	if taskErr.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if taskErr.StatusCode == 307 {
		return true
	}
	if taskErr.StatusCode/100 == 5 {
		// 超时不重试
		if operation_setting.IsAlwaysSkipRetryStatusCode(taskErr.StatusCode) {
			return false
		}
		return true
	}
	if taskErr.StatusCode == http.StatusBadRequest {
		return false
	}
	if taskErr.StatusCode == 408 {
		// azure处理超时不重试
		return false
	}
	if taskErr.LocalError {
		return false
	}
	if taskErr.StatusCode/100 == 2 {
		return false
	}
	return true
}
