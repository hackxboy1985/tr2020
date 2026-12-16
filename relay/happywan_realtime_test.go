package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

func TestHappyWanRealtimeFetch(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	redis, batch := common.RedisEnabled, common.BatchUpdateEnabled
	defer func() { common.RedisEnabled, common.BatchUpdateEnabled = redis, batch }()
	common.RedisEnabled, common.BatchUpdateEnabled = false, false
	oldDB, oldLog := model.DB, model.LOG_DB
	defer func() { model.DB, model.LOG_DB = oldDB, oldLog }()
	model.DB, model.LOG_DB = db, db
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Task{}, &model.Log{}, &model.User{}))
	service.InitHttpClient()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tasks/upstream" || r.Header.Get("Authorization") != "Bearer selected-key" {
			t.Errorf("wrong request path or channel key")
			w.WriteHeader(403)
			return
		}
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(503)
		case 2:
			fmt.Fprint(w, `{"output":{"task_status":"RUNNING"}}`)
		default:
			fmt.Fprint(w, `{"output":{"task_status":"SUCCEEDED","video_url":"https://example.org/result.mp4"},"usage":{"SR":720,"duration":7,"input_video_duration":5,"output_video_duration":2}}`)
		}
	}))
	defer server.Close()
	const on = `{"openai_video_always_fetch_upstream":true}`
	const off = `{"openai_video_always_fetch_upstream":false}`
	ch := model.Channel{Type: constant.ChannelTypeAli, Key: "channel-key", BaseURL: &server.URL, Other: on, OtherSettings: off}
	require.NoError(t, db.Create(&ch).Error)
	require.NoError(t, db.Create(&model.User{Id: 12, Username: "viewer", Quota: 10000}).Error)
	const expr = `v2: tier("base", 0.60 * isnull(param("parameters.duration"), 0.0))`
	task := model.Task{ChannelId: ch.Id, UserId: 12, TaskID: "public", Platform: constant.TaskPlatform(strconv.Itoa(ch.Type)), Status: model.TaskStatusSubmitted, Quota: 1200, Properties: model.Properties{OriginModelName: "alias", UpstreamModelName: "happywan"}, Data: []byte(`{"output":{"task_status":"PENDING"}}`)}
	task.PrivateData.Key = "selected-key"
	task.PrivateData.UpstreamTaskID = "upstream"
	task.PrivateData.BillingContext = &model.TaskBillingContext{HappyWanPricing: &billingexpr.BillingSnapshot{ExprVersion: 2, ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), QuotaPerUnit: 1000, GroupRatio: 1}}
	require.NoError(t, db.Create(&task).Error)
	fetch := func(path string) gjson.Result {
		t.Helper()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", path+"public", nil)
		c.Params = gin.Params{{Key: "task_id", Value: "public"}}
		c.Set("id", 12)
		b, taskErr := videoFetchByIDRespBodyBuilder(c)
		require.Nil(t, taskErr)
		return gjson.ParseBytes(b)
	}
	const openai = "/v1/videos/"
	const generic = "/v1/video/generations/"
	require.Equal(t, "queued", fetch(openai).Get("status").String())
	fetch(generic)
	require.Zero(t, calls.Load())
	require.NoError(t, db.Model(&ch).Update("settings", on).Error)
	require.Equal(t, "queued", fetch(openai).Get("status").String())
	require.EqualValues(t, 1, calls.Load())
	require.NoError(t, db.Model(&ch).Updates(map[string]any{"other": "", "settings": "{}"}).Error)
	require.Equal(t, "IN_PROGRESS", fetch(generic).Get("data.status").String())
	require.Equal(t, "completed", fetch(openai).Get("status").String())
	require.EqualValues(t, 4200, fetch(generic).Get("data.quota").Int())
	fetch(openai)
	require.EqualValues(t, 3, calls.Load())
	var user model.User
	require.NoError(t, db.First(&user, 12).Error)
	require.Equal(t, 7000, user.Quota)
}
