package doubao

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Ark 视频任务的执行优先级取值范围（官方文档 priority 参数）：
// 数值越大，在同一推理接入点（Endpoint）的排队队列中越靠前，默认 0。
// 该参数只影响排队顺序，不会中断已处于 running 的任务，也不跨 Endpoint 生效。
const (
	MinTaskPriority = 0
	MaxTaskPriority = 9
	// DefaultTaskPriority 缺省执行优先级：下游未传 priority 时按该值显式下发。
	// 官方默认是 0，这里按业务要求抬到 5，让未指定优先级的请求优先于官方默认档。
	DefaultTaskPriority = 5
	// InvalidTaskPriority 下游传入非法 priority（越界/小数/非数字）时的降级值。
	// 可选参数写错不阻断请求，按最低优先级 0 透传上游。
	InvalidTaskPriority = 0
)

// taskPriorityPolicy 渠道级执行优先级策略。零值等价于「开关开启 + 内置缺省 5」，
// 便于测试或未初始化场景直接使用。
type taskPriorityPolicy struct {
	// disabled 渠道级开关：true 时忽略下游 priority，上游请求不带该字段。
	disabled bool
	// defaultPriority 渠道配置的缺省值；nil 表示使用内置缺省 DefaultTaskPriority。
	defaultPriority *int
}

// resolve 计算最终下发的优先级，返回 (值, 是否下发)。
func (p taskPriorityPolicy) resolve(req *relaycommon.TaskSubmitReq) (int, bool) {
	if p.disabled {
		return 0, false
	}
	value, provided, valid := resolveTaskPriorityInput(req)
	if !provided {
		return p.effectiveDefault(), true
	}
	if !valid {
		return InvalidTaskPriority, true
	}
	return value, true
}

// effectiveDefault 返回当前生效的缺省优先级（渠道配置优先，否则内置 5）。
func (p taskPriorityPolicy) effectiveDefault() int {
	if p.defaultPriority != nil {
		return *p.defaultPriority
	}
	return DefaultTaskPriority
}

// ResolveTaskPriority 按内置默认策略（开启、缺省 5）计算最终发往上游的 priority，永不失败：
//
//   - 下游显式传入合法整数 [0,9]（根级 priority 优先，其次 metadata.priority）：原样透传；
//   - 下游未传（nil / null）：按 DefaultTaskPriority（5）兜底；
//   - 下游传了非法值（越界 / 小数 / 非数字）：降级为 InvalidTaskPriority（0）透传。
//
// 渠道适配器内部走 taskPriorityPolicy.resolve，以支持渠道级开关与缺省值覆盖。
func ResolveTaskPriority(req *relaycommon.TaskSubmitReq) int {
	value, _ := (taskPriorityPolicy{}).resolve(req)
	return value
}

// resolveTaskPriorityInput 解析下游显式传入的 priority，返回 (值, 是否传入, 是否合法)。
func resolveTaskPriorityInput(req *relaycommon.TaskSubmitReq) (value int, provided bool, valid bool) {
	if req == nil {
		return 0, false, false
	}
	if raw := strings.TrimSpace(string(req.Priority)); raw != "" && !strings.EqualFold(raw, "null") {
		return normalizeParsedPriority(parsePriorityJSON(req.Priority))
	}
	if req.Metadata == nil {
		return 0, false, false
	}
	raw, ok := req.Metadata["priority"]
	if !ok || raw == nil {
		return 0, false, false
	}
	return normalizeParsedPriority(taskPriorityFromMetadata(raw))
}

// normalizeParsedPriority 把解析结果归一化为 (值, 已传入, 是否合法)。
func normalizeParsedPriority(parsed int, err error) (int, bool, bool) {
	if err != nil {
		return 0, true, false
	}
	if parsed < MinTaskPriority || parsed > MaxTaskPriority {
		return 0, true, false
	}
	return parsed, true, true
}

// parsePriorityJSON 解析根级 priority：整数、整数值浮点、整数字符串都接受；
// 小数 / 非数字 / 布尔等返回错误，由调用方降级处理。
func parsePriorityJSON(raw json.RawMessage) (int, error) {
	var n int
	if err := common.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var f float64
	if err := common.Unmarshal(raw, &f); err == nil {
		if f != math.Trunc(f) {
			return 0, fmt.Errorf("priority must be an integer, got %v", f)
		}
		return int(f), nil
	}
	var s string
	if err := common.Unmarshal(raw, &s); err == nil {
		return strconv.Atoi(strings.TrimSpace(s))
	}
	return 0, fmt.Errorf("priority must be an integer")
}

// taskPriorityFromMetadata 把 metadata 里的 priority 归一化成整数。
// metadata 由 JSON 反序列化得到时是 float64，由 multipart 表单得到时是 int。
func taskPriorityFromMetadata(raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != math.Trunc(v) {
			return 0, fmt.Errorf("priority must be an integer, got %v", v)
		}
		return int(v), nil
	case string:
		n, convErr := strconv.Atoi(strings.TrimSpace(v))
		if convErr != nil {
			return 0, fmt.Errorf("priority must be an integer, got %q", v)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("priority must be an integer")
	}
}
