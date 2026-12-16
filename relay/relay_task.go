package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/task/taskcommon"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type TaskSubmitResult struct {
	UpstreamTaskID string
	TaskData       []byte
	Platform       constant.TaskPlatform
	Quota          int
	//PerCallPrice   types.PriceData
}

// ResolveOriginTask 处理基于已有任务的提交（remix / continuation）：
// 查找原始任务、从中提取模型名称、将渠道锁定到原始任务的渠道
// （通过 info.LockedChannel，重试时复用同一渠道并轮换 key），
// 以及提取 OtherRatios（时长、分辨率）。
// 该函数在控制器的重试循环之前调用一次，其结果通过 info 字段和上下文持久化。
func ResolveOriginTask(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	// 检测 remix action
	path := c.Request.URL.Path
	if strings.Contains(path, "/v1/videos/") && strings.HasSuffix(path, "/remix") {
		info.Action = constant.TaskActionRemix
	}

	// 提取 remix 任务的 video_id
	if info.Action == constant.TaskActionRemix {
		videoID := c.Param("video_id")
		if strings.TrimSpace(videoID) == "" {
			return service.TaskErrorWrapperLocal(fmt.Errorf("video_id is required"), "invalid_request", http.StatusBadRequest)
		}
		info.OriginTaskID = videoID
	}

	if info.OriginTaskID == "" {
		return nil
	}

	// 查找原始任务
	originTask, exist, err := model.GetByTaskId(info.UserId, info.OriginTaskID)
	if err != nil {
		return service.TaskErrorWrapper(err, "get_origin_task_failed", http.StatusInternalServerError)
	}
	if !exist {
		return service.TaskErrorWrapperLocal(errors.New("task_origin_not_exist"), "task_not_exist", http.StatusBadRequest)
	}

	// 从原始任务推导模型名称
	if info.OriginModelName == "" {
		if originTask.Properties.OriginModelName != "" {
			info.OriginModelName = originTask.Properties.OriginModelName
		} else if originTask.Properties.UpstreamModelName != "" {
			info.OriginModelName = originTask.Properties.UpstreamModelName
		} else {
			var taskData map[string]interface{}
			_ = common.Unmarshal(originTask.Data, &taskData)
			if m, ok := taskData["model"].(string); ok && m != "" {
				info.OriginModelName = m
			}
		}
	}

	// 锁定到原始任务的渠道（重试时复用同一渠道，轮换 key）
	ch, err := model.GetChannelById(originTask.ChannelId, true)
	if err != nil {
		return service.TaskErrorWrapperLocal(err, "channel_not_found", http.StatusBadRequest)
	}
	if ch.Status != common.ChannelStatusEnabled {
		return service.TaskErrorWrapperLocal(errors.New("the channel of the origin task is disabled"), "task_channel_disable", http.StatusBadRequest)
	}
	info.LockedChannel = ch

	if originTask.ChannelId != info.ChannelId {
		key, _, newAPIError := ch.GetNextEnabledKey()
		if newAPIError != nil {
			return service.TaskErrorWrapper(newAPIError, "channel_no_available_key", newAPIError.StatusCode)
		}
		common.SetContextKey(c, constant.ContextKeyChannelKey, key)
		common.SetContextKey(c, constant.ContextKeyChannelType, ch.Type)
		common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, ch.GetBaseURL())
		common.SetContextKey(c, constant.ContextKeyChannelId, originTask.ChannelId)

		info.ChannelBaseUrl = ch.GetBaseURL()
		info.ChannelId = originTask.ChannelId
		info.ChannelType = ch.Type
		info.ApiKey = key
	}

	// 提取 remix 参数（时长、分辨率 → OtherRatios）
	if info.Action == constant.TaskActionRemix {
		if originTask.PrivateData.BillingContext != nil {
			// 新的 remix 逻辑：直接从原始任务的 BillingContext 中提取 OtherRatios（如果存在）
			for s, f := range originTask.PrivateData.BillingContext.OtherRatios {
				info.PriceData.AddOtherRatio(s, f)
			}
		} else {
			// 旧的 remix 逻辑：直接从 task data 解析 seconds 和 size（如果存在）
			var taskData map[string]interface{}
			_ = common.Unmarshal(originTask.Data, &taskData)
			secondsStr, _ := taskData["seconds"].(string)
			seconds, _ := strconv.Atoi(secondsStr)
			if seconds <= 0 {
				seconds = 4
			}
			sizeStr, _ := taskData["size"].(string)
			if info.PriceData.OtherRatios == nil {
				info.PriceData.OtherRatios = map[string]float64{}
			}
			info.PriceData.OtherRatios["seconds"] = float64(seconds)
			info.PriceData.OtherRatios["size"] = 1
			if sizeStr == "1792x1024" || sizeStr == "1024x1792" {
				info.PriceData.OtherRatios["size"] = 1.666667
			}
		}
	}

	return nil
}

// RelayTaskSubmit 完成 task 提交的全部流程（每次尝试调用一次）：
// 刷新渠道元数据 → 确定 platform/adaptor → 验证请求 →
// 估算计费(EstimateBilling) → 计算价格 → 预扣费（仅首次）→
// 构建/发送/解析上游请求 → 提交后计费调整(AdjustBillingOnSubmit)。
// 控制器负责 defer Refund 和成功后 Settle。
func RelayTaskSubmit(c *gin.Context, info *relaycommon.RelayInfo) (*TaskSubmitResult, *dto.TaskError) {
	info.InitChannelMeta(c)

	// 1. 确定 platform → 创建适配器 → 验证请求
	platform := constant.TaskPlatform(c.GetString("platform"))
	if platform == "" {
		platform = GetTaskPlatform(c)
	}
	adaptor := GetTaskAdaptor(platform)
	if adaptor == nil {
		return nil, service.TaskErrorWrapperLocal(fmt.Errorf("invalid api platform: %s", platform), "invalid_api_platform", http.StatusBadRequest)
	}
	adaptor.Init(info)
	if taskErr := adaptor.ValidateRequestAndSetAction(c, info); taskErr != nil {
		return nil, taskErr
	}

	// 2. 确定模型名称
	modelName := info.OriginModelName
	if modelName == "" {
		modelName = service.CoverTaskActionToModelName(platform, info.Action)
	}

	// 2.5 应用渠道的模型映射（与同步任务对齐）
	info.OriginModelName = modelName
	info.UpstreamModelName = modelName
	if err := helper.ModelMappedHelper(c, info, nil); err != nil {
		return nil, service.TaskErrorWrapperLocal(err, "model_mapping_failed", http.StatusBadRequest)
	}

	// 3. 预生成公开 task ID（仅首次）
	if info.PublicTaskID == "" {
		info.PublicTaskID = model.GenerateTaskID()
	}

	// 4. 价格计算：基础模型价格
	info.OriginModelName = modelName
	priceData, err := helper.ModelPriceHelperPerCall(c, info)
	if err != nil {
		return nil, service.TaskErrorWrapper(err, "model_price_error", http.StatusBadRequest)
	}
	info.PriceData = priceData

	// 5. 计费估算：让适配器根据用户请求提供 OtherRatios（时长、分辨率等）
	//    必须在 ModelPriceHelperPerCall 之后调用（它会重建 PriceData）。
	//    ResolveOriginTask 可能已在 remix 路径中预设了 OtherRatios，此处合并。
	if estimatedRatios := adaptor.EstimateBilling(c, info); len(estimatedRatios) > 0 {
		for k, v := range estimatedRatios {
			info.PriceData.AddOtherRatio(k, v)
		}
	}

	// 6. 将 OtherRatios 应用到基础额度
	if !common.StringsContains(constant.TaskPricePatches, modelName) {
		for _, ra := range info.PriceData.OtherRatios {
			if ra != 1.0 {
				info.PriceData.Quota = int(float64(info.PriceData.Quota) * ra)
			}
		}
	}

	// 7. 预扣费（仅首次 — 重试时 info.Billing 已存在，跳过）
	if info.Billing == nil && !info.PriceData.FreeModel {
		info.ForcePreConsume = true
		if apiErr := service.PreConsumeBilling(c, info.PriceData.Quota, info); apiErr != nil {
			return nil, service.TaskErrorFromAPIError(apiErr)
		}
	}

	// 8. 构建请求体（读入内存，慢请求诊断时完整打印）
	requestBodyReader, err := adaptor.BuildRequestBody(c, info)
	if err != nil {
		return nil, service.TaskErrorWrapper(err, "build_request_failed", http.StatusInternalServerError)
	}
	var requestBodyBytes []byte
	if requestBodyReader != nil {
		requestBodyBytes, err = io.ReadAll(requestBodyReader)
		if err != nil {
			return nil, service.TaskErrorWrapper(err, "read_request_body_failed", http.StatusInternalServerError)
		}
	}

	// 9. 发送请求（记录首字节耗时：上游同步创建视频任务可能耗时 1~3 分钟）
	submitStart := time.Now()
	resp, err := adaptor.DoRequest(c, info, bytes.NewReader(requestBodyBytes))
	firstByteElapsed := time.Since(submitStart)
	if err != nil {
		if firstByteElapsed >= 120*time.Second {
			logSlowTaskSubmit(c, info, firstByteElapsed, 0, requestBodyBytes, []byte(err.Error()))
		}
		return nil, service.TaskErrorWrapper(err, "do_request_failed", http.StatusInternalServerError)
	}
	if resp != nil && resp.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(resp.Body)
		if firstByteElapsed >= 120*time.Second {
			logSlowTaskSubmit(c, info, firstByteElapsed, resp.StatusCode, requestBodyBytes, responseBody)
		}
		return nil, service.TaskErrorWrapper(fmt.Errorf("%s", string(responseBody)), "fail_to_fetch_task", resp.StatusCode)
	}

	// 10. 返回 OtherRatios 给下游（header 必须在 DoResponse 写 body 之前设置）
	otherRatios := info.PriceData.OtherRatios
	if otherRatios == nil {
		otherRatios = map[string]float64{}
	}
	ratiosJSON, _ := common.Marshal(otherRatios)
	c.Header("X-New-Api-Other-Ratios", string(ratiosJSON))

	// 11. 解析响应
	upstreamTaskID, taskData, taskErr := adaptor.DoResponse(c, resp, info)
	if taskErr != nil {
		if firstByteElapsed >= 120*time.Second {
			logSlowTaskSubmit(c, info, firstByteElapsed, resp.StatusCode, requestBodyBytes, taskData)
		}
		return nil, taskErr
	}
	if firstByteElapsed >= 120*time.Second {
		logSlowTaskSubmit(c, info, firstByteElapsed, resp.StatusCode, requestBodyBytes, taskData)
	}

	// 提交耗时 / 下游断连诊断：
	// 边缘代理（如 ByteProxy）超时会先给下游返回 504，而本网关仍在同步等待上游创建任务，
	// 完成写回时连接已被断开——日志表现为「耗时很长 + 200」。这里显式打出来便于对齐下游 504。
	submitElapsed := time.Since(submitStart)
	requestId := c.GetString(common.RequestIdKey)
	if submitElapsed >= 60*time.Second {
		common.SysLog(fmt.Sprintf("[Task] slow upstream submit: request_id=%s channel_id=%d model=%s public_task_id=%s upstream_task_id=%s elapsed=%.1fs",
			requestId, info.ChannelId, info.UpstreamModelName, info.PublicTaskID, upstreamTaskID, submitElapsed.Seconds()))
	}
	if c.Request != nil && c.Request.Context().Err() != nil {
		common.SysError(fmt.Sprintf("[Task] downstream connection closed before response (edge/proxy timeout suspected): request_id=%s channel_id=%d model=%s public_task_id=%s upstream_task_id=%s elapsed=%.1fs err=%v",
			requestId, info.ChannelId, info.UpstreamModelName, info.PublicTaskID, upstreamTaskID, submitElapsed.Seconds(), c.Request.Context().Err()))
	}

	// 11. 提交后计费调整：让适配器根据上游实际返回调整 OtherRatios
	finalQuota := info.PriceData.Quota
	if adjustedRatios := adaptor.AdjustBillingOnSubmit(info, taskData); len(adjustedRatios) > 0 {
		// 基于调整后的 ratios 重新计算 quota
		finalQuota = recalcQuotaFromRatios(info, adjustedRatios)
		info.PriceData.OtherRatios = adjustedRatios
		info.PriceData.Quota = finalQuota
	}

	return &TaskSubmitResult{
		UpstreamTaskID: upstreamTaskID,
		TaskData:       sanitizeDoubaoTaskData(platform, taskData),
		Platform:       platform,
		Quota:          finalQuota,
	}, nil
}

// sanitizeDoubaoTaskData 清理任务中持久化及返回给下游的 Doubao Ark 响应字段。
// Other.response_body 使用调用前捕获的原始响应，因此这里不会影响审计原文。
func sanitizeDoubaoTaskData(platform constant.TaskPlatform, body []byte) []byte {
	if platform != constant.TaskPlatform(strconv.Itoa(constant.ChannelTypeDoubaoVideo)) {
		return body
	}
	clean, err := stripDoubaoInternalFields(body)
	if err != nil {
		common.SysError(fmt.Sprintf("[Doubao Video] failed to sanitize task data: %v", err))
		return body
	}
	return clean
}

// stripDoubaoInternalFields 删除上游私有 billing 元数据，并将 usage 收窄到兼容响应的两字段。
func stripDoubaoInternalFields(body []byte) ([]byte, error) {
	var response map[string]json.RawMessage
	if err := common.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	delete(response, "billing")
	if rawUsage, ok := response["usage"]; ok && string(rawUsage) != "null" {
		var usage map[string]json.RawMessage
		if err := common.Unmarshal(rawUsage, &usage); err != nil {
			return nil, err
		}
		for key := range usage {
			if key != "completion_tokens" && key != "total_tokens" {
				delete(usage, key)
			}
		}
		encoded, err := common.Marshal(usage)
		if err != nil {
			return nil, err
		}
		response["usage"] = encoded
	}
	return common.Marshal(response)
}

// logSlowTaskSubmit 记录"首字节返回超过 120 秒"的完整请求与响应（含用户、渠道、耗时），
// 用于对齐边缘代理/下游超时（例如下游先收到 504、网关随后才 200）的问题。
func logSlowTaskSubmit(c *gin.Context, info *relaycommon.RelayInfo, firstByte time.Duration, upstreamStatus int, requestBody, responseBody []byte) {
	requestID := ""
	userID := 0
	tokenID := 0
	tokenName := ""
	if c != nil {
		requestID = c.GetString(common.RequestIdKey)
		userID = c.GetInt("id")
		tokenID = c.GetInt("token_id")
		tokenName = c.GetString("token_name")
	}
	channelID := 0
	channelName := ""
	modelName := ""
	publicTaskID := ""
	if c != nil {
		channelName = c.GetString("channel_name")
	}
	if info != nil {
		channelID = info.ChannelId
		modelName = info.UpstreamModelName
		publicTaskID = info.PublicTaskID
	}
	common.SysLog(fmt.Sprintf(
		"[Task] slow first-byte >=120s: request_id=%s user_id=%d token_id=%d token_name=%q channel_id=%d channel_name=%q model=%s public_task_id=%s upstream_status=%d first_byte=%.1fs request_body=%s response_body=%s",
		requestID, userID, tokenID, tokenName, channelID, channelName, modelName, publicTaskID,
		upstreamStatus, firstByte.Seconds(), string(requestBody), string(responseBody)))
}

// recalcQuotaFromRatios 根据 adjustedRatios 重新计算 quota。
// 公式: baseQuota × ∏(ratio) — 其中 baseQuota 是不含 OtherRatios 的基础额度。
func recalcQuotaFromRatios(info *relaycommon.RelayInfo, ratios map[string]float64) int {
	// 从 PriceData 获取不含 OtherRatios 的基础价格
	baseQuota := info.PriceData.Quota
	// 先除掉原有的 OtherRatios 恢复基础额度
	for _, ra := range info.PriceData.OtherRatios {
		if ra != 1.0 && ra > 0 {
			baseQuota = int(float64(baseQuota) / ra)
		}
	}
	// 应用新的 ratios
	result := float64(baseQuota)
	for _, ra := range ratios {
		if ra != 1.0 {
			result *= ra
		}
	}
	return int(result)
}

var fetchRespBuilders = map[int]func(c *gin.Context) (respBody []byte, taskResp *dto.TaskError){
	relayconstant.RelayModeSunoFetchByID:      sunoFetchByIDRespBodyBuilder,
	relayconstant.RelayModeSunoFetch:          sunoFetchRespBodyBuilder,
	relayconstant.RelayModeVideoFetchByID:     videoFetchByIDRespBodyBuilder,
	relayconstant.RelayModeImageTaskFetchByID: imageTaskFetchByIDRespBodyBuilder,
}

func RelayTaskFetch(c *gin.Context, relayMode int) (taskResp *dto.TaskError) {
	respBuilder, ok := fetchRespBuilders[relayMode]
	if !ok {
		taskResp = service.TaskErrorWrapperLocal(errors.New("invalid_relay_mode"), "invalid_relay_mode", http.StatusBadRequest)
	}

	respBody, taskErr := respBuilder(c)
	if taskErr != nil {
		return taskErr
	}
	if len(respBody) == 0 {
		respBody = []byte("{\"code\":\"success\",\"data\":null}")
	}

	c.Writer.Header().Set("Content-Type", "application/json")
	_, err := io.Copy(c.Writer, bytes.NewBuffer(respBody))
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "copy_response_body_failed", http.StatusInternalServerError)
		return
	}
	return
}

func sunoFetchRespBodyBuilder(c *gin.Context) (respBody []byte, taskResp *dto.TaskError) {
	userId := c.GetInt("id")
	var condition = struct {
		IDs    []any  `json:"ids"`
		Action string `json:"action"`
	}{}
	err := c.BindJSON(&condition)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "invalid_request", http.StatusBadRequest)
		return
	}
	var tasks []any
	if len(condition.IDs) > 0 {
		taskModels, err := model.GetByTaskIds(userId, condition.IDs)
		if err != nil {
			taskResp = service.TaskErrorWrapper(err, "get_tasks_failed", http.StatusInternalServerError)
			return
		}
		for _, task := range taskModels {
			tasks = append(tasks, TaskModel2Dto(task))
		}
	} else {
		tasks = make([]any, 0)
	}
	respBody, err = common.Marshal(dto.TaskResponse[[]any]{
		Code: "success",
		Data: tasks,
	})
	return
}

func sunoFetchByIDRespBodyBuilder(c *gin.Context) (respBody []byte, taskResp *dto.TaskError) {
	taskId := c.Param("id")
	userId := c.GetInt("id")

	originTask, exist, err := model.GetByTaskId(userId, taskId)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "get_task_failed", http.StatusInternalServerError)
		return
	}
	if !exist {
		taskResp = service.TaskErrorWrapperLocal(errors.New("task_not_exist"), "task_not_exist", http.StatusBadRequest)
		return
	}

	respBody, err = common.Marshal(dto.TaskResponse[any]{
		Code: "success",
		Data: TaskModel2Dto(originTask),
	})
	return
}

func videoFetchByIDRespBodyBuilder(c *gin.Context) (respBody []byte, taskResp *dto.TaskError) {
	taskId := c.Param("task_id")
	if taskId == "" {
		taskId = c.GetString("task_id")
	}
	userId := c.GetInt("id")

	originTask, exist, err := model.GetByTaskId(userId, taskId)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "get_task_failed", http.StatusInternalServerError)
		return
	}
	if !exist {
		taskResp = service.TaskErrorWrapperLocal(errors.New("task_not_exist"), "task_not_exist", http.StatusBadRequest)
		return
	}

	isOpenAIVideoAPI := strings.HasPrefix(c.Request.RequestURI, "/v1/videos/")
	isDoubaoOfficialAPI := strings.Contains(c.Request.RequestURI, "/api/v3/contents/generations/tasks")

	// HappyWan 在两种视频接口共用的路径刷新，保留各接口原有的响应格式。
	if realtimeResp := tryRealtimeFetch(originTask, isOpenAIVideoAPI); len(realtimeResp) > 0 {
		respBody = realtimeResp
		return
	}

	// Doubao official API 格式: 返回 doubao responseTask 格式
	if isDoubaoOfficialAPI {
		// 尝试从上游实时拉取最新状态（当本地Data字段不完整时）
		if realtimeResp := tryDoubaoRealtimeFetch(originTask, c); len(realtimeResp) > 0 {
			respBody = realtimeResp
			return
		}

		// 直接返回存储的上游响应数据（doubao 官方格式）
		// task.Data 中的 status 已经是官方格式（succeeded/running/queued等），不需要转换
		var taskData map[string]interface{}
		if err := common.Unmarshal(originTask.Data, &taskData); err == nil {
			// 删除 upstream_task_id 字段，保持与 doubao 官方格式一致
			delete(taskData, "upstream_task_id")
			// 替换为我们的 public task ID（task.Data 中的 id 是上游 ID）
			taskData["id"] = originTask.TaskID

			// 替换为用户请求时的模型名（上游返回的是映射后的模型名）
			if originTask.Properties.OriginModelName != "" {
				taskData["model"] = originTask.Properties.OriginModelName
			}

			// 如果 task.Data 中没有 status（刚创建时），使用本地状态并转换为官方格式
			if _, hasStatus := taskData["status"]; !hasStatus {
				taskData["status"] = originTask.Status.ToDoubaoStatus()
			}

			// 需要本服务代理拉流的渠道（sdos2 / allow_non_official_video_url）：
			// 把上游地址换成本服务的成片下载入口
			if ch, chErr := model.CacheGetChannel(originTask.ChannelId); chErr == nil {
				rewriteDoubaoVideoContentURL(taskData, originTask.TaskID, ch)
			}

			// 不需要转换 status：task.Data 存储的是上游原始响应，status 已经是官方格式
			respBody, _ = common.Marshal(taskData)
		} else {
			respBody = originTask.Data
		}
		return
	}

	// OpenAI Video API 格式: 走各 adaptor 的 ConvertToOpenAIVideo
	if isOpenAIVideoAPI {
		// 尝试从上游实时拉取最新状态（如果开启了强制查询）
		if !isHappyWanTask(originTask) {
			if realtimeResp := tryOpenAIVideoRealtimeFetch(originTask, c); len(realtimeResp) > 0 {
				respBody = realtimeResp
				return
			}
		}

		adaptor := GetTaskAdaptor(originTask.Platform)
		if adaptor == nil {
			taskResp = service.TaskErrorWrapperLocal(fmt.Errorf("invalid channel id: %d", originTask.ChannelId), "invalid_channel_id", http.StatusBadRequest)
			return
		}
		if converter, ok := adaptor.(channel.OpenAIVideoConverter); ok {
			openAIVideoData, err := converter.ConvertToOpenAIVideo(originTask)
			if err != nil {
				taskResp = service.TaskErrorWrapper(err, "convert_to_openai_video_failed", http.StatusInternalServerError)
				return
			}
			respBody = openAIVideoData
			return
		}
		taskResp = service.TaskErrorWrapperLocal(fmt.Errorf("not_implemented:%s", originTask.Platform), "not_implemented", http.StatusNotImplemented)
		return
	}

	// 通用 TaskDto 格式
	respBody, err = common.Marshal(dto.TaskResponse[any]{
		Code: "success",
		Data: TaskModel2Dto(originTask),
	})
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "marshal_response_failed", http.StatusInternalServerError)
	}
	return
}

// tryDoubaoRealtimeFetch 尝试从上游实时拉取 Doubao 任务状态。
// 默认仅当 task.Data 字段不完整时触发实时查询。
// 可通过渠道配置 doubao_video_always_fetch_upstream=true 强制每次都查询上游。
// 查询成功后更新本地任务状态，并返回 Doubao 官方格式的响应体。
func tryDoubaoRealtimeFetch(task *model.Task, c *gin.Context) []byte {
	// 获取渠道配置
	channelModel, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		logger.LogError(c, fmt.Sprintf("[Doubao实时查询] 获取渠道失败: %v", err))
		return nil
	}

	settings := channelModel.GetSetting()
	alwaysFetch := false
	if channelModel.Other != "" {
		var otherSettings dto.ChannelOtherSettings
		if err := common.Unmarshal([]byte(channelModel.Other), &otherSettings); err == nil {
			alwaysFetch = otherSettings.DoubaoVideoAlwaysFetchUpstream
		}
	}

	// 检查 task.Data 是否完整
	var taskData map[string]interface{}
	if err := common.Unmarshal(task.Data, &taskData); err != nil {
		return nil
	}

	dataComplete := false
	if _, hasStatus := taskData["status"]; hasStatus {
		dataComplete = true
	}
	if _, hasModel := taskData["model"]; hasModel {
		dataComplete = true
	}
	if _, hasCreatedAt := taskData["created_at"]; hasCreatedAt {
		dataComplete = true
	}

	// 判断是否需要查询上游
	shouldFetch := false
	if alwaysFetch {
		// 强制实时查询模式
		shouldFetch = true
		logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 强制实时查询模式，任务 %s 发起上游查询", task.TaskID))
	} else if !dataComplete {
		// Data 不完整，需要实时查询上游
		shouldFetch = true
		logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 任务 %s 的 Data 字段不完整，发起上游查询", task.TaskID))
	}

	if !shouldFetch {
		// Data 完整且未开启强制查询，不需要实时查询
		return nil
	}

	baseURL := constant.ChannelBaseURLs[channelModel.Type]
	if channelModel.GetBaseURL() != "" {
		baseURL = channelModel.GetBaseURL()
	}
	proxy := settings.Proxy
	adaptor := GetTaskAdaptor(constant.TaskPlatform(strconv.Itoa(channelModel.Type)))
	if adaptor == nil {
		logger.LogError(c, "[Doubao实时查询] 获取适配器失败")
		return nil
	}

	// 初始化 adaptor，加载配置
	info := &relaycommon.RelayInfo{}
	c.Set(string(constant.ContextKeyChannelType), channelModel.Type)
	c.Set(string(constant.ContextKeyChannelId), channelModel.Id)
	c.Set(string(constant.ContextKeyChannelBaseUrl), baseURL)
	c.Set(string(constant.ContextKeyChannelKey), channelModel.Key)
	if channelModel.Other != "" {
		var otherSettings dto.ChannelOtherSettings
		if err := common.Unmarshal([]byte(channelModel.Other), &otherSettings); err == nil {
			c.Set(string(constant.ContextKeyChannelOtherSetting), otherSettings)
		}
	}
	info.InitChannelMeta(c)
	adaptor.Init(info)

	upstreamTaskID := task.GetUpstreamTaskID()
	logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 查询上游任务: %s", upstreamTaskID))
	logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] baseURL: %s", baseURL))
	logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 渠道类型: %d", channelModel.Type))

	resp, err := adaptor.FetchTask(baseURL, channelModel.Key, map[string]any{
		"task_id": upstreamTaskID,
		"action":  task.Action,
	}, proxy)
	if err != nil || resp == nil {
		logger.LogError(c, fmt.Sprintf("[Doubao实时查询] 查询上游失败: %v", err))
		return nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LogError(c, fmt.Sprintf("[Doubao实时查询] 读取响应失败: %v", err))
		return nil
	}

	logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 上游响应状态码: %d", resp.StatusCode))
	logger.LogInfo(c, fmt.Sprintf("[Doubao实时查询] 上游响应体: %s", string(body)))

	if resp.StatusCode != http.StatusOK {
		return nil
	}

	if err := service.ApplyVideoTaskResult(c.Request.Context(), adaptor, task, body); err != nil {
		logger.LogError(c, fmt.Sprintf("[Doubao实时查询] 处理任务结果失败: %v", err))
		return nil
	}
	// A competing poller may already have committed a different result.
	body = task.Data

	// 构建返回给下游的响应：删除内部字段，保持 id 为上游任务ID
	var responseData map[string]interface{}
	if err := common.Unmarshal(body, &responseData); err == nil {
		// 删除上游的内部字段
		delete(responseData, "upstream_task_id")
		// id 字段保持为上游任务ID（用户查询时使用的ID）
		responseData["id"] = task.TaskID

		// 需要本服务代理拉流的渠道：把上游地址换成本服务的成片下载入口
		rewriteDoubaoVideoContentURL(responseData, task.TaskID, channelModel)

		if respBody, err := common.Marshal(responseData); err == nil {
			return respBody
		}
	}

	return body
}

// rewriteDoubaoVideoContentURL 按「逐 URL 判定」决定是否把 doubao ark 响应里的
// content.video_url 替换为本服务的成片下载入口（/v1/videos/{publicTaskID}/content）。
//
//   - 官链（.volces.com）：下游可直连，保持原地址，不代理；
//   - allow_non_official_video_url 打开时，绝对 http(s) 非官链原样返回；
//     相对路径，以及 sdos2 这类受保护接口，才替换为代理入口。
func rewriteDoubaoVideoContentURL(taskData map[string]interface{}, publicTaskID string, ch *model.Channel) {
	if taskData == nil || strings.TrimSpace(publicTaskID) == "" || ch == nil {
		return
	}
	content, ok := taskData["content"].(map[string]interface{})
	if !ok || content == nil {
		return
	}
	rawURL, ok := content["video_url"].(string)
	if !ok || strings.TrimSpace(rawURL) == "" {
		return
	}
	if !service.ShouldProxyVideoURL(ch, rawURL) {
		return
	}
	trimmedBase := strings.TrimRight(strings.TrimSpace(service.ResolveVideoContentBaseURL(ch)), "/")
	if trimmedBase != "" {
		content["video_url"] = fmt.Sprintf("%s/v1/videos/%s/content", trimmedBase, publicTaskID)
		return
	}
	content["video_url"] = taskcommon.BuildProxyURL(publicTaskID)
}

// tryOpenAIVideoRealtimeFetch 尝试从上游实时拉取任务状态（OpenAI Video API 格式）。
// 默认情况下 OpenAI Video API 格式永不调用上游，总是读取数据库。
// 可通过渠道配置 openai_video_always_fetch_upstream=true 强制每次都查询上游。
// 查询成功后更新本地任务状态，并返回 OpenAI Video 格式的响应体。
func tryOpenAIVideoRealtimeFetch(task *model.Task, c *gin.Context) []byte {
	// 获取渠道配置
	channelModel, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 获取渠道失败: %v", err))
		return nil
	}

	// 检查是否开启了强制查询
	alwaysFetch := false
	if channelModel.Other != "" {
		var otherSettings dto.ChannelOtherSettings
		if err := common.Unmarshal([]byte(channelModel.Other), &otherSettings); err == nil {
			alwaysFetch = otherSettings.OpenAIVideoAlwaysFetchUpstream != nil && *otherSettings.OpenAIVideoAlwaysFetchUpstream
		}
	}

	if !alwaysFetch {
		// 未开启强制查询，使用默认行为（不查询上游）
		return nil
	}

	// 强制实时查询模式
	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 强制实时查询模式，任务 %s 发起上游查询", task.TaskID))

	settings := channelModel.GetSetting()
	baseURL := constant.ChannelBaseURLs[channelModel.Type]
	if channelModel.GetBaseURL() != "" {
		baseURL = channelModel.GetBaseURL()
	}
	proxy := settings.Proxy
	adaptor := GetTaskAdaptor(constant.TaskPlatform(strconv.Itoa(channelModel.Type)))
	if adaptor == nil {
		logger.LogError(c, "[OpenAI Video实时查询] 获取适配器失败")
		return nil
	}

	// 初始化 adaptor，加载配置
	info := &relaycommon.RelayInfo{}
	c.Set(string(constant.ContextKeyChannelType), channelModel.Type)
	c.Set(string(constant.ContextKeyChannelId), channelModel.Id)
	c.Set(string(constant.ContextKeyChannelBaseUrl), baseURL)
	c.Set(string(constant.ContextKeyChannelKey), channelModel.Key)
	if channelModel.Other != "" {
		var otherSettings dto.ChannelOtherSettings
		if err := common.Unmarshal([]byte(channelModel.Other), &otherSettings); err == nil {
			c.Set(string(constant.ContextKeyChannelOtherSetting), otherSettings)
		}
	}
	info.InitChannelMeta(c)
	adaptor.Init(info)

	upstreamTaskID := task.GetUpstreamTaskID()
	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 查询上游任务: %s", upstreamTaskID))
	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] baseURL: %s", baseURL))
	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 渠道类型: %d", channelModel.Type))

	resp, err := adaptor.FetchTask(baseURL, channelModel.Key, map[string]any{
		"task_id": upstreamTaskID,
		"action":  task.Action,
	}, proxy)
	if err != nil || resp == nil {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 查询上游失败: %v", err))
		return nil
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 读取响应失败: %v", err))
		return nil
	}

	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 上游响应状态码: %d", resp.StatusCode))
	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 上游响应体: %s", string(body)))

	if resp.StatusCode != http.StatusOK {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 上游返回错误: %d, %s", resp.StatusCode, string(body)))
		return nil
	}

	if err := service.ApplyVideoTaskResult(c.Request.Context(), adaptor, task, body); err != nil {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 处理任务结果失败: %v", err))
		return nil
	}

	// 转换为 OpenAI Video 格式
	converter, ok := adaptor.(channel.OpenAIVideoConverter)
	if !ok {
		logger.LogError(c, "[OpenAI Video实时查询] 适配器不支持 OpenAI Video 格式转换")
		return nil
	}

	openAIVideoData, err := converter.ConvertToOpenAIVideo(task)
	if err != nil {
		logger.LogError(c, fmt.Sprintf("[OpenAI Video实时查询] 转换为 OpenAI Video 格式失败: %v", err))
		return nil
	}

	logger.LogInfo(c, fmt.Sprintf("[OpenAI Video实时查询] 查询成功，返回 OpenAI Video 格式"))
	return openAIVideoData
}

func isHappyWanTask(task *model.Task) bool {
	if task.Platform != constant.TaskPlatform(strconv.Itoa(constant.ChannelTypeAli)) {
		return false
	}
	name := task.Properties.UpstreamModelName
	if name == "" {
		name = task.Properties.OriginModelName
	}
	if name == "" {
		name = task.ModelName
	}
	return name == "happywan"
}

// tryRealtimeFetch refreshes the stored task before rendering either video API.
func tryRealtimeFetch(task *model.Task, isOpenAIVideoAPI bool) []byte {
	happyWan := isHappyWanTask(task)
	if happyWan && (task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure || task.Status == model.TaskStatusCancelled) {
		return nil
	}
	channelModel, err := model.GetChannelById(task.ChannelId, true)
	if err != nil {
		return nil
	}
	if happyWan {
		if channelModel.Type != constant.ChannelTypeAli {
			return nil
		}
		if enabled := channelModel.GetOtherSettings().OpenAIVideoAlwaysFetchUpstream; enabled != nil && !*enabled {
			return nil
		}
	} else if channelModel.Type != constant.ChannelTypeVertexAi && channelModel.Type != constant.ChannelTypeGemini {
		return nil
	}

	baseURL := constant.ChannelBaseURLs[channelModel.Type]
	if channelModel.GetBaseURL() != "" {
		baseURL = channelModel.GetBaseURL()
	}
	proxy := channelModel.GetSetting().Proxy
	adaptor := GetTaskAdaptor(constant.TaskPlatform(strconv.Itoa(channelModel.Type)))
	if adaptor == nil {
		return nil
	}

	key := channelModel.Key
	if happyWan && task.PrivateData.Key != "" {
		key = task.PrivateData.Key
	}
	resp, err := adaptor.FetchTask(baseURL, key, map[string]any{
		"task_id": task.GetUpstreamTaskID(),
		"action":  task.Action,
	}, proxy)
	if err != nil || resp == nil {
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil
	}

	if resp.StatusCode != http.StatusOK {
		return nil
	}

	if err := service.ApplyVideoTaskResult(context.Background(), adaptor, task, body); err != nil {
		logger.LogError(context.Background(), fmt.Sprintf("[Video实时查询] 处理任务结果失败: %v", err))
		return nil
	}
	body = task.Data

	// OpenAI Video API 由调用者的 ConvertToOpenAIVideo 分支处理
	if isOpenAIVideoAPI || happyWan {
		return nil
	}

	// 非 OpenAI Video API: 构建自定义格式响应
	format := detectVideoFormat(body)
	out := map[string]any{
		"error":    nil,
		"format":   format,
		"metadata": nil,
		"status":   mapTaskStatusToSimple(task.Status),
		"task_id":  task.TaskID,
		"url":      task.GetResultURL(),
	}
	respBody, _ := common.Marshal(dto.TaskResponse[any]{
		Code: "success",
		Data: out,
	})
	return respBody
}

// detectVideoFormat 从 Gemini/Vertex 原始响应中探测视频格式
func detectVideoFormat(rawBody []byte) string {
	var raw map[string]any
	if err := common.Unmarshal(rawBody, &raw); err != nil {
		return "mp4"
	}
	respObj, ok := raw["response"].(map[string]any)
	if !ok {
		return "mp4"
	}
	vids, ok := respObj["videos"].([]any)
	if !ok || len(vids) == 0 {
		return "mp4"
	}
	v0, ok := vids[0].(map[string]any)
	if !ok {
		return "mp4"
	}
	mt, ok := v0["mimeType"].(string)
	if !ok || mt == "" || strings.Contains(mt, "mp4") {
		return "mp4"
	}
	return mt
}

// mapTaskStatusToSimple 将内部 TaskStatus 映射为简化状态字符串
func mapTaskStatusToSimple(status model.TaskStatus) string {
	switch status {
	case model.TaskStatusSuccess:
		return "succeeded"
	case model.TaskStatusFailure:
		return "failed"
	case model.TaskStatusQueued, model.TaskStatusSubmitted:
		return "queued"
	default:
		return "processing"
	}
}

func TaskModel2Dto(task *model.Task) *dto.TaskDto {
	return &dto.TaskDto{
		ID:         task.ID,
		CreatedAt:  task.CreatedAt,
		UpdatedAt:  task.UpdatedAt,
		TaskID:     task.TaskID,
		Platform:   string(task.Platform),
		UserId:     task.UserId,
		Group:      task.Group,
		ChannelId:  task.ChannelId,
		Quota:      task.Quota,
		Action:     task.Action,
		Status:     string(task.Status),
		FailReason: task.FailReason,
		FailCode:   task.FailCode,
		ResultURL:  task.GetResultURL(),
		SubmitTime: task.SubmitTime,
		StartTime:  task.StartTime,
		FinishTime: task.FinishTime,
		Progress:   task.Progress,
		Properties: task.Properties,
		Username:   task.Username,
		Data:       task.Data,
	}
}

// imageTaskFetchByIDRespBodyBuilder handles GET /v1/images/tasks/:task_id
// Returns image task status in the image.task format defined in the design doc.
func imageTaskFetchByIDRespBodyBuilder(c *gin.Context) (respBody []byte, taskResp *dto.TaskError) {
	taskId := c.Param("task_id")
	if taskId == "" {
		taskId = c.GetString("task_id")
	}
	userId := c.GetInt("id")

	originTask, exist, err := model.GetByTaskId(userId, taskId)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "get_task_failed", http.StatusInternalServerError)
		return
	}
	if !exist {
		taskResp = service.TaskErrorWrapperLocal(errors.New("task_not_exist"), "task_not_exist", http.StatusBadRequest)
		return
	}

	resp := map[string]any{
		"id":      originTask.TaskID,
		"object":  "image.task",
		"status":  mapTaskStatusToImageStatus(originTask.Status),
		"model":   originTask.Properties.OriginModelName,
		"created": originTask.CreatedAt,
	}

	switch originTask.Status {
	case model.TaskStatusSuccess:
		resultURL := originTask.GetResultURL()
		var imageData []map[string]string
		for _, u := range strings.Split(resultURL, ",") {
			u = strings.TrimSpace(u)
			if u != "" {
				imageData = append(imageData, map[string]string{"url": u})
			}
		}
		resp["result"] = map[string]any{"data": imageData}
	case model.TaskStatusFailure:
		resp["error"] = map[string]string{
			"message": originTask.FailReason,
			"code":    "task_failed",
		}
	}

	respBody, err = common.Marshal(resp)
	if err != nil {
		taskResp = service.TaskErrorWrapper(err, "marshal_response_failed", http.StatusInternalServerError)
	}
	return
}

// mapTaskStatusToImageStatus maps internal TaskStatus to image task status string
func mapTaskStatusToImageStatus(status model.TaskStatus) string {
	switch status {
	case model.TaskStatusSuccess:
		return "succeeded"
	case model.TaskStatusFailure:
		return "failed"
	default:
		return "processing"
	}
}
