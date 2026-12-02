package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/sleeppool"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 本文件锁定「auto 分组全休眠修复」与「备用模型兜底」之间的触发条件：
// 只有原模型在所有分组里都没有健康渠道时（AllChannelsSleeping=true），才允许切换备用模型。

const (
	fbOriginModel   = "origin-model"
	fbFallbackModel = "fallback-model"
	fbGroup         = "gemini-cli"
	fbFallbackChId  = 99
)

func markSleepingForTest(t *testing.T, modelName string, channelId int) {
	t.Helper()
	require.NoError(t, sleeppool.Mark(sleeppool.Entry{
		ModelName: modelName,
		ChannelId: channelId,
	}, 120))
}

// installFallbackStubs 让备用模型「有可用渠道」，这样才能真正走到切换成功分支；
// 否则测试会因为找不到备用模型渠道而提前返回，从而无法验证守卫是否生效。
func installFallbackStubs(t *testing.T) {
	t.Helper()
	prevCandidates := getSatisfiedChannelCandidatesFn
	prevSelected := selectChannelAvoidingExcludedFn
	prevFilter := filterChannelsCausingFallbackCycleFn
	t.Cleanup(func() {
		getSatisfiedChannelCandidatesFn = prevCandidates
		selectChannelAvoidingExcludedFn = prevSelected
		filterChannelsCausingFallbackCycleFn = prevFilter
	})

	// 正常流程依赖渠道缓存做「映射回原模型」的循环检测；测试环境没有渠道缓存，
	// 直接放行全部候选，等价于「没有渠道会把备用模型映射回原模型」。
	filterChannelsCausingFallbackCycleFn = func(c *gin.Context, candidates []model.ChannelCandidate, originModel, fallbackModel string) ([]model.ChannelCandidate, []string) {
		return candidates, nil
	}

	getSatisfiedChannelCandidatesFn = func(group, modelName string) []model.ChannelCandidate {
		if modelName == fbFallbackModel {
			return []model.ChannelCandidate{{ChannelId: fbFallbackChId, Priority: 100, Weight: 100}}
		}
		return nil
	}
	selectChannelAvoidingExcludedFn = func(candidates []model.ChannelCandidate, retry int, exclude map[int]struct{}) (*model.ChannelSelectionResult, error) {
		return &model.ChannelSelectionResult{
			Channel: &model.Channel{Id: fbFallbackChId, Name: "fb-ch"},
		}, nil
	}
}

type fallbackCase struct {
	ctx         *gin.Context
	info        *relaycommon.RelayInfo
	retryParam  *service.RetryParam
	originChann *model.Channel
}

func newFallbackCase(t *testing.T, allSleeping bool, tokenSwitch uint8) *fallbackCase {
	t.Helper()
	setupSleepPoolControllerTest(t)
	c := setupFallbackTestContext(t, fbOriginModel+"="+fbFallbackModel, tokenSwitch)
	info := &relaycommon.RelayInfo{OriginModelName: fbOriginModel, UsingGroup: fbGroup}
	retryParam := &service.RetryParam{Ctx: c, ModelName: fbOriginModel, AllChannelsSleeping: allSleeping}
	return &fallbackCase{
		ctx:         c,
		info:        info,
		retryParam:  retryParam,
		originChann: &model.Channel{Id: 71, Name: "ch71"},
	}
}

// TestTryFallbackModel_SkippedWhenHealthyChannelExists
//
// 核心不变式（本次 auto 分组修复的直接后果）：
// 只要还有其它分组提供了健康渠道，选择阶段就不会置 AllChannelsSleeping。
// 此时即使当前渠道仍在休眠池中，也绝不能切换到备用模型。
func TestTryFallbackModel_SkippedWhenHealthyChannelExists(t *testing.T) {
	tc := newFallbackCase(t, false, 1)
	installFallbackStubs(t)
	markSleepingForTest(t, fbOriginModel, 71)

	got := tryFallbackModel(tc.ctx, tc.info, tc.retryParam, tc.originChann, fbGroup)

	require.Same(t, tc.originChann, got, "仍有健康渠道可用时不应切换备用模型")
	require.Equal(t, fbOriginModel, tc.retryParam.ModelName, "模型名不应被改写")
}

// TestTryFallbackModel_SwitchesWhenAllChannelsSleeping
//
// 正向用例：原模型全部渠道休眠 + 密钥开关打开 → 必须真的切换到备用模型，
// 且计费基准模型（OriginModelName）保持不变。
func TestTryFallbackModel_SwitchesWhenAllChannelsSleeping(t *testing.T) {
	tc := newFallbackCase(t, true, 1)
	installFallbackStubs(t)
	markSleepingForTest(t, fbOriginModel, 71)

	got := tryFallbackModel(tc.ctx, tc.info, tc.retryParam, tc.originChann, fbGroup)

	require.NotNil(t, got)
	require.Equal(t, fbFallbackChId, got.Id, "全部休眠且开关打开时应切换到备用模型的渠道")
	require.Equal(t, fbFallbackModel, tc.retryParam.ModelName, "后续重试应使用备用模型选渠道")
	require.Equal(t, fbOriginModel, tc.info.OriginModelName, "计费基准必须是原模型")
}

// TestTryFallbackModel_RespectsTokenSwitch
//
// 全部休眠 + 渠道确实休眠，但密钥开关关闭 → 不切换，继续用「最后一个渠道」重试。
func TestTryFallbackModel_RespectsTokenSwitch(t *testing.T) {
	tc := newFallbackCase(t, true, 2) // 开关关闭
	installFallbackStubs(t)
	markSleepingForTest(t, fbOriginModel, 71)

	got := tryFallbackModel(tc.ctx, tc.info, tc.retryParam, tc.originChann, fbGroup)

	require.Same(t, tc.originChann, got, "密钥兜底开关关闭时必须回退到原模型的最后一个渠道")
	require.Equal(t, fbOriginModel, tc.retryParam.ModelName)
}

// TestTryFallbackModel_SkippedWhenChannelNotSleeping
//
// 二次确认：即使标记了 AllChannelsSleeping，只要当前渠道其实不在休眠池
// （例如该标记由其它分组残留而来），也不应切换。
func TestTryFallbackModel_SkippedWhenChannelNotSleeping(t *testing.T) {
	tc := newFallbackCase(t, true, 1)
	installFallbackStubs(t)
	tc.originChann = &model.Channel{Id: 88, Name: "ch88"} // 未标记休眠

	got := tryFallbackModel(tc.ctx, tc.info, tc.retryParam, tc.originChann, fbGroup)

	require.Same(t, tc.originChann, got, "当前渠道不在休眠池时不应切换备用模型")
}
