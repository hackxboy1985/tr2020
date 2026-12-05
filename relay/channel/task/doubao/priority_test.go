package doubao

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
)

// validateTaskBody 用真实的 ValidateBasicTaskRequest 解析下游请求体，
// 与线上 task 提交入口保持一致（含 Ark 根级字段归一化）。
func validateTaskBody(t *testing.T, body string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/videos", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if bs, err := common.CreateBodyStorage([]byte(body)); err == nil {
		c.Set(common.KeyBodyStorage, bs)
	}
	info := &relaycommon.RelayInfo{TaskRelayInfo: &relaycommon.TaskRelayInfo{Action: "generate"}}
	if taskErr := relaycommon.ValidateBasicTaskRequest(c, info, "generate"); taskErr != nil {
		t.Fatalf("ValidateBasicTaskRequest 失败: %s", taskErr.Message)
	}
	return c
}

func buildUpstreamPayload(t *testing.T, c *gin.Context) map[string]any {
	t.Helper()
	req, err := relaycommon.GetTaskRequest(c)
	if err != nil {
		t.Fatalf("GetTaskRequest: %v", err)
	}
	return marshalPayload(t, &req)
}

func marshalPayload(t *testing.T, req *relaycommon.TaskSubmitReq) map[string]any {
	t.Helper()
	return marshalPayloadWithAdaptor(t, &TaskAdaptor{}, req)
}

// marshalPayloadWithAdaptor 用指定 adaptor（可带渠道级优先级策略）构建上游请求体。
func marshalPayloadWithAdaptor(t *testing.T, adaptor *TaskAdaptor, req *relaycommon.TaskSubmitReq) map[string]any {
	t.Helper()
	payload, err := adaptor.convertToRequestPayload(req)
	if err != nil {
		t.Fatalf("convertToRequestPayload: %v", err)
	}
	body, err := common.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var got map[string]any
	if err := common.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	return got
}

func priorityRaw(v string) json.RawMessage {
	return json.RawMessage(v)
}

// OpenAI 兼容格式 /v1/videos：根级 priority 必须透传到上游请求体。
func TestPriorityOpenAICompatiblePassthrough(t *testing.T) {
	c := validateTaskBody(t, `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"seconds":"5","priority":3}`)
	got := buildUpstreamPayload(t, c)
	v, ok := got["priority"]
	if !ok {
		t.Fatalf("上游请求体缺少 priority: %v", got)
	}
	if v != float64(3) {
		t.Fatalf("priority 应为 3, got %v", v)
	}
}

// Ark 原生格式 /api/v3/contents/generations/tasks：根级 priority 必须透传。
func TestPriorityArkNativePassthrough(t *testing.T) {
	c := validateTaskBody(t, `{"model":"doubao-seedance-2-0-260128","content":[{"type":"text","text":"海边日落"}],"resolution":"720p","priority":7}`)
	got := buildUpstreamPayload(t, c)
	v, ok := got["priority"]
	if !ok {
		t.Fatalf("上游请求体缺少 priority: %v", got)
	}
	if v != float64(7) {
		t.Fatalf("priority 应为 7, got %v", v)
	}
}

// 显式传 0 时必须原样透传（不能因为零值被 omitempty 丢掉）。
func TestPriorityExplicitZeroPassthrough(t *testing.T) {
	c := validateTaskBody(t, `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":0}`)
	got := buildUpstreamPayload(t, c)
	v, ok := got["priority"]
	if !ok {
		t.Fatalf("显式 priority=0 被丢弃: %v", got)
	}
	if v != float64(0) {
		t.Fatalf("priority 应为 0, got %v", v)
	}
}

// 下游不传 priority 时，按缺省值 5 下发（上游请求始终显式带 priority）。
func TestPriorityDefaultedToFiveWhenAbsent(t *testing.T) {
	c := validateTaskBody(t, `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"}}`)
	got := buildUpstreamPayload(t, c)
	t.Logf("下游未传 priority 时的上游请求体: %v", got)
	v, ok := got["priority"]
	if !ok {
		t.Fatalf("未传 priority 时应按缺省值下发, got %v", got)
	}
	if v != float64(5) {
		t.Fatalf("缺省 priority 应为 5, got %v", v)
	}
}

// multipart 表单 / metadata 写法：priority 落在 metadata 中，也要透传。
func TestPriorityFromMetadataFallback(t *testing.T) {
	req := &relaycommon.TaskSubmitReq{
		Model:  "doubao-seedance-2-0-260128",
		Prompt: "海边日落",
		Metadata: map[string]interface{}{
			"priority":   3,
			"resolution": "720p",
		},
	}
	got := marshalPayload(t, req)
	if v, ok := got["priority"]; !ok || v != float64(3) {
		t.Fatalf("metadata.priority 应透传为 3, got %v (present=%v)", v, ok)
	}
}

// 根级 priority 优先于 metadata.priority。
func TestPriorityRootOverridesMetadata(t *testing.T) {
	req := &relaycommon.TaskSubmitReq{
		Model:    "doubao-seedance-2-0-260128",
		Prompt:   "海边日落",
		Priority: priorityRaw("9"),
		Metadata: map[string]interface{}{"priority": 1, "resolution": "720p"},
	}
	got := marshalPayload(t, req)
	if v, ok := got["priority"]; !ok || v != float64(9) {
		t.Fatalf("根级 priority 应优先, got %v (present=%v)", v, ok)
	}
}

// 非法 priority（越界/负数/小数/非数字）不报错，统一降级为 0 透传。
func TestPriorityInvalidDowngradedToZero(t *testing.T) {
	bodies := map[string]string{
		"越界 10":   `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":10}`,
		"负数 -1":   `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":-1}`,
		"小数 5.5":  `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":5.5}`,
		"字符串 abc": `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":"abc"}`,
		"布尔 true": `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":true}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			got := buildUpstreamPayload(t, validateTaskBody(t, body))
			v, ok := got["priority"]
			if !ok {
				t.Fatalf("非法 priority 也应透传（降级为 0）, got %v", got)
			}
			if v != float64(0) {
				t.Fatalf("非法 priority 应降级为 0, got %v", v)
			}
		})
	}
}

// 非法 priority 不能把整个任务提交打成 400：走完整校验入口必须放行。
func TestPriorityInvalidDoesNotRejectRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"model":"doubao-seedance-2-0-260128","prompt":"海边日落","metadata":{"resolution":"720p"},"priority":10}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/videos", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if bs, err := common.CreateBodyStorage([]byte(body)); err == nil {
		c.Set(common.KeyBodyStorage, bs)
	}

	info := &relaycommon.RelayInfo{TaskRelayInfo: &relaycommon.TaskRelayInfo{Action: "generate"}}
	if taskErr := (&TaskAdaptor{}).ValidateRequestAndSetAction(c, info); taskErr != nil {
		t.Fatalf("priority=10 不应被拒绝, got code=%s msg=%s", taskErr.Code, taskErr.Message)
	}
	got := buildUpstreamPayload(t, c)
	if v, ok := got["priority"]; !ok || v != float64(0) {
		t.Fatalf("priority=10 应降级为 0 透传, got %v (present=%v)", v, ok)
	}
}

// 归一化规则表：缺省 5、合法原样、非法 0。
func TestResolveTaskPriorityNormalization(t *testing.T) {
	cases := []struct {
		name string
		req  *relaycommon.TaskSubmitReq
		want int
	}{
		{name: "未传", req: &relaycommon.TaskSubmitReq{}, want: DefaultTaskPriority},
		{name: "null 视为未传", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("null")}, want: DefaultTaskPriority},
		{name: "显式 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("0")}, want: 0},
		{name: "显式 5", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("5")}, want: 5},
		{name: "边界 9", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("9")}, want: 9},
		{name: "越界 10 降级 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("10")}, want: 0},
		{name: "负数 -1 降级 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("-1")}, want: 0},
		{name: "小数 5.5 降级 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("5.5")}, want: 0},
		{name: "整数值小数 5.0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("5.0")}, want: 5},
		{name: "字符串 \"6\"", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("\"6\"")}, want: 6},
		{name: "非法串 abc 降级 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("\"abc\"")}, want: 0},
		{name: "布尔降级 0", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("true")}, want: 0},
		{name: "metadata 整数 4", req: &relaycommon.TaskSubmitReq{Metadata: map[string]interface{}{"priority": 4}}, want: 4},
		{name: "metadata 整数串 6", req: &relaycommon.TaskSubmitReq{Metadata: map[string]interface{}{"priority": "6"}}, want: 6},
		{name: "metadata 越界 10 降级 0", req: &relaycommon.TaskSubmitReq{Metadata: map[string]interface{}{"priority": 10}}, want: 0},
		{name: "metadata 小数 5.5 降级 0", req: &relaycommon.TaskSubmitReq{Metadata: map[string]interface{}{"priority": 5.5}}, want: 0},
		{name: "metadata 非法串降级 0", req: &relaycommon.TaskSubmitReq{Metadata: map[string]interface{}{"priority": "abc"}}, want: 0},
		{name: "根级覆盖 metadata", req: &relaycommon.TaskSubmitReq{Priority: priorityRaw("9"), Metadata: map[string]interface{}{"priority": 1}}, want: 9},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveTaskPriority(tc.req); got != tc.want {
				t.Fatalf("应得到 %d, got %d", tc.want, got)
			}
		})
	}
}

// TaskSubmitReq 解析必须宽容：非法 priority 不能导致整个请求体解析失败（400）。
func TestTaskSubmitReqPriorityParseNeverFails(t *testing.T) {
	bodies := []string{
		`{"prompt":"x","priority":5.5}`,
		`{"prompt":"x","priority":10}`,
		`{"prompt":"x","priority":"abc"}`,
		`{"prompt":"x","priority":true}`,
		`{"prompt":"x","priority":null}`,
	}
	for _, body := range bodies {
		var req relaycommon.TaskSubmitReq
		if err := common.Unmarshal([]byte(body), &req); err != nil {
			t.Fatalf("请求体 %s 不应解析失败: %v", body, err)
		}
		if len(req.Priority) == 0 {
			t.Fatalf("请求体 %s 的 priority 原始值应被保留", body)
		}
	}
}

// 渠道级开关关闭时，下游传的 priority 与缺省值都不下发。
func TestChannelPrioritySwitchDisabled(t *testing.T) {
	adaptor := &TaskAdaptor{priorityPolicy: taskPriorityPolicy{disabled: true}}
	got := marshalPayloadWithAdaptor(t, adaptor, &relaycommon.TaskSubmitReq{
		Model:    "doubao-seedance-2-0-260128",
		Prompt:   "海边日落",
		Priority: priorityRaw("9"),
		Metadata: map[string]interface{}{"resolution": "720p"},
	})
	if v, ok := got["priority"]; ok {
		t.Fatalf("开关关闭时不应下发 priority, got %v", v)
	}
}

// 渠道配置的缺省值覆盖内置 5（下游未传时生效）。
func TestChannelDefaultPriorityOverride(t *testing.T) {
	for _, want := range []int{0, 7, 9} {
		adaptor := &TaskAdaptor{priorityPolicy: taskPriorityPolicy{defaultPriority: intPtr(want)}}
		got := marshalPayloadWithAdaptor(t, adaptor, &relaycommon.TaskSubmitReq{
			Model:    "doubao-seedance-2-0-260128",
			Prompt:   "海边日落",
			Metadata: map[string]interface{}{"resolution": "720p"},
		})
		if v, ok := got["priority"]; !ok || v != float64(want) {
			t.Fatalf("缺省值应为 %d, got %v (present=%v)", want, v, ok)
		}
	}
}

// 渠道缺省值不覆盖下游显式传入的合法值。
func TestChannelDefaultPriorityKeepsExplicit(t *testing.T) {
	adaptor := &TaskAdaptor{priorityPolicy: taskPriorityPolicy{defaultPriority: intPtr(7)}}
	got := marshalPayloadWithAdaptor(t, adaptor, &relaycommon.TaskSubmitReq{
		Model:    "doubao-seedance-2-0-260128",
		Prompt:   "海边日落",
		Priority: priorityRaw("3"),
		Metadata: map[string]interface{}{"resolution": "720p"},
	})
	if v, ok := got["priority"]; !ok || v != float64(3) {
		t.Fatalf("应保留显式值 3, got %v (present=%v)", v, ok)
	}
}

// Init 从渠道「其他设置」解析开关与缺省值；越界配置忽略并回退内置缺省。
func TestInitReadsPrioritySettings(t *testing.T) {
	newInfo := func(enabled *bool, def *int) *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelOtherSettings: dto.ChannelOtherSettings{
					DoubaoPriorityEnabled: enabled,
					DoubaoDefaultPriority: def,
				},
			},
		}
	}

	// 关闭 + 缺省 7
	adaptor := &TaskAdaptor{}
	adaptor.Init(newInfo(lo.ToPtr(false), lo.ToPtr(7)))
	if !adaptor.priorityPolicy.disabled {
		t.Fatal("doubao_priority_enabled=false 应关闭下发")
	}
	if got := adaptor.priorityPolicy.effectiveDefault(); got != 7 {
		t.Fatalf("缺省值应为 7, got %d", got)
	}

	// 未配置：开启 + 内置 5
	adaptor = &TaskAdaptor{}
	adaptor.Init(newInfo(nil, nil))
	if adaptor.priorityPolicy.disabled {
		t.Fatal("未配置时应默认开启")
	}
	if got := adaptor.priorityPolicy.effectiveDefault(); got != DefaultTaskPriority {
		t.Fatalf("内置缺省应为 %d, got %d", DefaultTaskPriority, got)
	}

	// 越界配置：忽略并回退内置缺省
	adaptor = &TaskAdaptor{}
	adaptor.Init(newInfo(nil, lo.ToPtr(12)))
	if adaptor.priorityPolicy.defaultPriority != nil {
		t.Fatal("越界配置应被忽略")
	}
	if got := adaptor.priorityPolicy.effectiveDefault(); got != DefaultTaskPriority {
		t.Fatalf("越界配置应回退 %d, got %d", DefaultTaskPriority, got)
	}
}

func intPtr(v int) *int {
	return lo.ToPtr(v)
}
