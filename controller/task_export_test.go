package controller

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func TestExportAllTasksFindsLogsAfterLocalTaskIDNormalization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTokenControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Task{}, &model.Log{}))

	const (
		localTaskID    = "task_5CZa6F1aU3XkGWyeyQT0jiHtDaL7kX6I"
		upstreamTaskID = "task_RmrVYYfAJV4COAJFqWlP1aIo9GbeZZbM"
	)
	task := model.Task{
		TaskID:     upstreamTaskID,
		UserId:     16,
		ChannelId:  2,
		ModelName:  "doubao-seedance-2-0-fast-260128",
		Quota:      3700000,
		Status:     model.TaskStatusSuccess,
		SubmitTime: 1795142234,
		PrivateData: model.TaskPrivateData{
			PublicTaskID:   localTaskID,
			UpstreamTaskID: upstreamTaskID,
			BillingContext: &model.TaskBillingContext{GroupRatio: 0.8},
		},
	}
	require.NoError(t, db.Create(&task).Error)
	logs := []model.Log{
		{CreatedAt: 1795142234, Type: model.LogTypeConsume, TaskId: localTaskID, UpstreamTaskId: upstreamTaskID, Quota: 3700000},
		{CreatedAt: 1795142385, Type: model.LogTypeRefund, TaskId: localTaskID, UpstreamTaskId: upstreamTaskID, Quota: -2207302},
	}
	require.NoError(t, db.Create(&logs).Error)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/task/export", nil)
	ExportAllTasks(c)

	f, err := excelize.OpenReader(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	defer f.Close()
	rows, err := f.GetRows("Tasks")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, upstreamTaskID, rows[1][0])
	require.Equal(t, upstreamTaskID, rows[1][1])
	require.Equal(t, "3700000", rows[1][6])
	require.Equal(t, "-2207302", rows[1][8])
}
