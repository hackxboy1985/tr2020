package service

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/sleeppool"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// fakeChannelPool 用于在不依赖数据库/渠道缓存的情况下模拟分组与休眠状态。
type fakeChannelPool struct {
	candidates map[string][]int // 分组 -> 渠道 ID 列表（按候选顺序，最后一个=最末渠道）
	sleeping   map[int]bool     // 渠道 ID -> 是否处于休眠池
	autoGroups []string         // auto 分组顺序
}

func (p *fakeChannelPool) install(t *testing.T) {
	t.Helper()
	prevCand := getSatisfiedChannelCandidatesFn
	prevSleep := getOverloadSleepExcludedFn
	prevAuto := getUserAutoGroupFn
	prevGet := cacheGetChannelFn
	t.Cleanup(func() {
		getSatisfiedChannelCandidatesFn = prevCand
		getOverloadSleepExcludedFn = prevSleep
		getUserAutoGroupFn = prevAuto
		cacheGetChannelFn = prevGet
	})

	getSatisfiedChannelCandidatesFn = func(group, modelName string) []model.ChannelCandidate {
		ids := p.candidates[group]
		out := make([]model.ChannelCandidate, 0, len(ids))
		for _, id := range ids {
			out = append(out, model.ChannelCandidate{ChannelId: id, Priority: 100, Weight: 100})
		}
		return out
	}
	getOverloadSleepExcludedFn = func(modelName string, ids []int) map[int]*sleeppool.Entry {
		out := make(map[int]*sleeppool.Entry)
		for _, id := range ids {
			if p.sleeping[id] {
				out[id] = &sleeppool.Entry{
					ChannelId:  id,
					ModelName:  modelName,
					SleepUntil: common.GetTimestamp() + 60,
				}
			}
		}
		return out
	}
	getUserAutoGroupFn = func(userGroup string) []string { return p.autoGroups }
	cacheGetChannelFn = func(id int) (*model.Channel, error) {
		return &model.Channel{Id: id, Name: fmt.Sprintf("ch-%d", id)}, nil
	}
}

func newRetryParamForTest(tokenGroup, modelName string) (string, *RetryParam) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	retry := 0
	return "", &RetryParam{Ctx: c, TokenGroup: tokenGroup, ModelName: modelName, Retry: &retry}
}

// TestAutoGroupSkipsAllSleepingGroup 核心回归测试：
//
//	场景：模型在 gemini-cli 组只有渠道 71（休眠中），在 gemini 组有渠道 70（健康）。
//	期望：跳过「组内全部休眠」的 gemini-cli，直接使用 gemini 组的 70；
//	      而不是在 gemini-cli 组里反复拿 71 兜底（旧实现的错误行为）。
func TestAutoGroupSkipsAllSleepingGroup(t *testing.T) {
	setupOverloadSleepRedis(t)

	pool := &fakeChannelPool{
		candidates: map[string][]int{
			"gemini-cli": {71},
			"gemini":     {70},
		},
		sleeping:   map[int]bool{71: true},
		autoGroups: []string{"gemini-cli", "gemini"},
	}
	pool.install(t)

	_, param := newRetryParamForTest("auto", "gemini-3.8-flash")
	channel, group, err := CacheGetRandomSatisfiedChannel(param)

	require.NoError(t, err)
	require.NotNil(t, channel)
	require.Equal(t, 70, channel.Id,
		"71 休眠时应跳过 gemini-cli 组，改用 gemini 组中健康的 70")
	require.Equal(t, "gemini", group)
	require.False(t, param.AllChannelsSleeping,
		"最终用的是健康渠道，不应标记为全部休眠")
}

// TestAutoGroupAllSleepingFallsBackToLastChannel
// 所有分组都全休眠时，才使用兜底渠道，并标记 AllChannelsSleeping（备用模型兜底依赖此标记）。
func TestAutoGroupAllSleepingFallsBackToLastChannel(t *testing.T) {
	setupOverloadSleepRedis(t)

	pool := &fakeChannelPool{
		candidates: map[string][]int{
			"gemini-cli": {71},
			"gemini":     {70},
		},
		sleeping:   map[int]bool{71: true, 70: true},
		autoGroups: []string{"gemini-cli", "gemini"},
	}
	pool.install(t)

	_, param := newRetryParamForTest("auto", "gemini-3.8-flash")
	channel, _, err := CacheGetRandomSatisfiedChannel(param)

	require.NoError(t, err)
	require.NotNil(t, channel, "不能一个渠道都不请求")
	require.True(t, param.AllChannelsSleeping,
		"全部渠道休眠时必须标记，供备用模型兜底与日志使用")
}

// TestSpecificGroupAllSleepingUsesLastChannel
// 指定分组（非 auto）不允许跨分组：组内全部休眠时取该组最后一个渠道。
func TestSpecificGroupAllSleepingUsesLastChannel(t *testing.T) {
	setupOverloadSleepRedis(t)

	pool := &fakeChannelPool{
		candidates: map[string][]int{
			"gemini-cli": {71, 72},
		},
		sleeping:   map[int]bool{71: true, 72: true},
		autoGroups: []string{"gemini-cli"},
	}
	pool.install(t)

	_, param := newRetryParamForTest("gemini-cli", "gemini-3.8-flash")
	channel, group, err := CacheGetRandomSatisfiedChannel(param)

	require.NoError(t, err)
	require.NotNil(t, channel)
	require.Equal(t, 72, channel.Id, "指定分组时取该组最后一个渠道")
	require.Equal(t, "gemini-cli", group)
	require.True(t, param.AllChannelsSleeping)
}
