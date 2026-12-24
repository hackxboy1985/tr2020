package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestShouldSettleHappyWanActualUsage(t *testing.T) {
	snap := &billingexpr.BillingSnapshot{ExprVersion: 2, ExprString: "v2: tier(\"result\", param(\"parameters. duration\") * 1.2)"}
	makeInfo := func(tp int, model string, s *billingexpr.BillingSnapshot) *common.RelayInfo {
		return &common.RelayInfo{ChannelMeta: &common.ChannelMeta{ChannelType: tp, UpstreamModelName: model}, TieredBillingSnapshot: s}
	}
	require.True(t, shouldSettleHappyWanActualUsage(makeInfo(constant.ChannelTypeAli, "happywan", snap)), "snapshot eligibility must not depend on punctuation in a user-edited expression")
	require.False(t, shouldSettleHappyWanActualUsage(makeInfo(constant.ChannelTypeAli, "happywan", nil)))
	require.False(t, shouldSettleHappyWanActualUsage(makeInfo(constant.ChannelTypeOpenAI, "happywan", snap)))
	require.False(t, shouldSettleHappyWanActualUsage(makeInfo(constant.ChannelTypeAli, "other", snap)))
	require.False(t, shouldSettleHappyWanActualUsage(makeInfo(constant.ChannelTypeAli, "happywan", &billingexpr.BillingSnapshot{ExprVersion: 1})))
	var nilInfo *common.RelayInfo
	require.False(t, shouldSettleHappyWanActualUsage(nilInfo))
}
