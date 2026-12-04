package model

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newErrorLogContext 构造 RecordErrorLog 需要的测试上下文。
func newErrorLogContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/videos/generations", nil)
	ctx.Set("username", "error-log-user")
	return ctx
}

// TestRecordErrorLogReturnsCreatedLogID 验证错误日志写入后返回日志 ID。
// 该 ID 是失败请求把请求体写入提示词日志（prompt_log）的关联键。
func TestRecordErrorLogReturnsCreatedLogID(t *testing.T) {
	truncateTables(t)
	ctx := newErrorLogContext()

	logId := RecordErrorLog(ctx, 1001, 66, "sora-2", "token-a", "status_code=400", 7, 5, false, "default",
		map[string]interface{}{"status_code": 400, "request_path": "/v1/videos/generations"})
	require.Greater(t, logId, 0)

	var row Log
	require.NoError(t, LOG_DB.First(&row, logId).Error)
	require.Equal(t, LogTypeError, row.Type)
	require.Equal(t, "status_code=400", row.Content)
	require.Equal(t, 66, row.ChannelId)
}

// TestRecordErrorLogDoesNotWritePromptLog 验证 RecordErrorLog 本身不再写 prompt_log：
// 失败请求的请求体由调用方（processChannelError）通过 EnqueuePromptLogSync 写入，
// 避免错误路径出现两条 log_id 相同的记录（prompt_log.log_id 是唯一索引）。
func TestRecordErrorLogDoesNotWritePromptLog(t *testing.T) {
	truncateTables(t)
	ctx := newErrorLogContext()

	logId := RecordErrorLog(ctx, 1002, 67, "sora-2", "token-b", "status_code=400", 8, 5, false, "default",
		map[string]interface{}{"status_code": 400})
	require.Greater(t, logId, 0)

	_, err := GetPromptLogByLogId(logId)
	require.Error(t, err)

	exists, err := CheckPromptLogsExistence([]int{logId})
	require.NoError(t, err)
	require.False(t, exists[logId])
}

// TestEnqueuePromptLogSyncStoresSanitizedBody 验证失败请求的请求体可以同步落库、
// 立即可查，并且会清洗 NUL / 非法 UTF-8，避免 PostgreSQL/MySQL 写入失败。
func TestEnqueuePromptLogSyncStoresSanitizedBody(t *testing.T) {
	truncateTables(t)
	oldEnabled := common.SavePromptEnabled
	common.SavePromptEnabled = true
	t.Cleanup(func() { common.SavePromptEnabled = oldEnabled })

	// 请求体里混入 NUL 与非法 UTF-8 字节：直接落库会被 PostgreSQL/MySQL 拒绝
	body := "{\"model\":\"doubao-seedance-2-5-flash\"}\x00\xff\xfe"
	EnqueuePromptLogSync(9102, "", body, "")

	pl, err := GetPromptLogByLogId(9102)
	require.NoError(t, err)
	require.Contains(t, pl.RequestBody, "doubao-seedance-2-5-flash")
	require.NotContains(t, pl.RequestBody, "\x00")
	require.True(t, utf8.ValidString(pl.RequestBody))

	exists, err := CheckPromptLogsExistence([]int{9102, 9103})
	require.NoError(t, err)
	require.True(t, exists[9102])
	require.False(t, exists[9103])
}

// TestEnqueuePromptLogSyncRespectsMasterSwitch 总开关关闭时不落库。
func TestEnqueuePromptLogSyncRespectsMasterSwitch(t *testing.T) {
	truncateTables(t)
	oldEnabled := common.SavePromptEnabled
	common.SavePromptEnabled = false
	t.Cleanup(func() { common.SavePromptEnabled = oldEnabled })

	EnqueuePromptLogSync(9104, "", `{"model":"m"}`, "")

	exists, err := CheckPromptLogsExistence([]int{9104})
	require.NoError(t, err)
	require.False(t, exists[9104])
}
