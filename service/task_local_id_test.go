package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestLogTaskConsumptionUsesLocalTaskIDForOfficialFormat(t *testing.T) {
	truncate(t)
	seedUser(t, 1, 1000000)
	seedChannel(t, 1)

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks", nil)
	c.Set("doubao_official_format", true)
	c.Set("token_name", "tok")
	c.Set("username", "test_user")
	c.Set(string(constant.ContextKeyVideoResponseBody), `{"id":"task_upstream","upstream_task_id":"cgt-1"}`)

	info := &relaycommon.RelayInfo{
		UserId:          1,
		TokenId:         1,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: 1},
		UsingGroup:      "default",
		OriginModelName: "doubao-seedance-2-0-fast-260128",
		TaskRelayInfo:   &relaycommon.TaskRelayInfo{Action: "generate", PublicTaskID: "task_local"},
	}
	info.PriceData = types.PriceData{ModelPrice: 0.02, Quota: 100}

	LogTaskConsumption(c, info)

	var log model.Log
	require.NoError(t, model.LOG_DB.Order("id desc").First(&log).Error)
	require.Equal(t, "task_local", log.TaskId)
	require.Equal(t, "task_upstream", log.UpstreamTaskId)
	require.Contains(t, log.Other, `"upstream_task_id":"task_upstream"`)
}
