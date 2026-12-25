package model

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestInitTaskStoresLocalPublicTaskID(t *testing.T) {
	info := &relaycommon.RelayInfo{
		TaskRelayInfo:   &relaycommon.TaskRelayInfo{PublicTaskID: "task_local", Action: "generate"},
		UserId:          1,
		TokenId:         1,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: 1},
		UsingGroup:      "default",
		OriginModelName: "video-model",
	}
	task := InitTask(constant.TaskPlatform("54"), info)
	require.Equal(t, "task_local", task.TaskID)
	require.Equal(t, "task_local", task.PrivateData.PublicTaskID)
	require.Equal(t, "task_local", task.GetLocalTaskID())

	// 豆包官方格式会将该任务的主键替换为上游任务ID，但本地公开 ID 仍需保留。
	task.TaskID = "task_upstream"
	task.PrivateData.UpstreamTaskID = "task_upstream"
	require.Equal(t, "task_local", task.GetLocalTaskID())
	require.Equal(t, "task_upstream", task.GetUpstreamTaskID())
}

func TestTaskGetLocalTaskIDFallsBackToTaskID(t *testing.T) {
	task := &Task{TaskID: "task_legacy"}
	require.Equal(t, "task_legacy", task.GetLocalTaskID())
}
