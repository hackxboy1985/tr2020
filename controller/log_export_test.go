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

func readExportRows(t *testing.T, body []byte) [][]string {
	t.Helper()

	f, err := excelize.OpenReader(bytes.NewReader(body))
	require.NoError(t, err)
	defer f.Close()

	rows, err := f.GetRows("Logs")
	require.NoError(t, err)
	return rows
}

func seedLogExportTestLogs(t *testing.T) {
	t.Helper()

	db := openTokenControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))

	logs := []model.Log{
		{
			UserId: 1, CreatedAt: 200, Type: model.LogTypeConsume, ModelName: "video-model",
			Quota: 3700000, Group: "vip80", TaskId: "task_public", UpstreamTaskId: "task_query",
			Other: `{"group_ratio":0.8,"upstream_task_id":"task_query"}`,
		},
		{
			UserId: 1, CreatedAt: 100, Type: model.LogTypeRefund, ModelName: "video-model",
			Quota: -2207302, Group: "vip80", TaskId: "task_query", UpstreamTaskId: "task_query",
			Other: `{"group_ratio":0.8,"upstream_task_id":"task_query"}`,
		},
		{
			UserId: 2, CreatedAt: 50, Type: model.LogTypeConsume, ModelName: "video-model",
			Quota: 1, TaskId: "task_other", UpstreamTaskId: "upstream_other", Other: `{}`,
		},
	}
	require.NoError(t, db.Create(&logs).Error)
}

func TestAdminLogExportIncludesUpstreamTaskID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seedLogExportTestLogs(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/log/export?task_id=task_query", nil)

	ExportAllLogs(c)

	rows := readExportRows(t, w.Body.Bytes())
	require.Len(t, rows, 3)
	require.Len(t, rows[0], 20)
	require.Equal(t, "任务ID", rows[0][18])
	require.Equal(t, "上游任务ID", rows[0][19])

	byTaskID := map[string][]string{}
	for _, row := range rows[1:] {
		byTaskID[row[18]] = row
	}
	require.Equal(t, []string{"task_query", "task_query"}, []string{byTaskID["task_query"][18], byTaskID["task_query"][19]})
	require.Equal(t, []string{"task_public", "task_query"}, []string{byTaskID["task_public"][18], byTaskID["task_public"][19]})
}

func TestAdminLogExportFallsBackToOtherUpstreamTaskID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openTokenControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	require.NoError(t, db.Create(&model.Log{
		CreatedAt: 100, Type: model.LogTypeConsume, ModelName: "video-model", Quota: 1,
		TaskId: "task_legacy", Other: `{"upstream_task_id":"legacy_upstream"}`,
	}).Error)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/log/export?type=2&upstream_task_id=legacy_upstream", nil)

	ExportAllLogs(c)

	rows := readExportRows(t, w.Body.Bytes())
	require.Len(t, rows, 2)
	require.Equal(t, "legacy_upstream", rows[1][19])
}

func TestUserLogExportHidesUpstreamTaskID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seedLogExportTestLogs(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("id", 1)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/log/export/self?task_id=task_query", nil)

	ExportUserLogs(c)

	rows := readExportRows(t, w.Body.Bytes())
	require.Len(t, rows, 3)
	require.Len(t, rows[0], 16)
	for _, header := range rows[0] {
		require.NotEqual(t, "上游任务ID", header)
	}
}
