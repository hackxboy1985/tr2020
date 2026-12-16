package ali

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the published request bodies verbatim, including media order and false flags.
func TestHappyWanDocumentation(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/happywan-api.md")
	require.NoError(t, err)
	examples := regexp.MustCompile("(?s)### 3[.]([0-9]+ [^\n]+)\n.*?<<'JSON'\n(.*?)\nJSON\n").FindAllStringSubmatch(string(doc), -1)
	require.Len(t, examples, 11)
	require.Equal(t, strings.Count(string(doc), "-X POST"), len(examples))
	for _, example := range examples {
		t.Run(example[1], func(t *testing.T) { checkHappyWanSubmit(t, example[2], example[2]) })
	}
}

func TestHappyWanSubmit(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"native", `{"model":"happywan","input":{"prompt":"test"},"parameters":{"audio":false,"watermark":false,"return_last_frame":false,"duration":-1}}`, `{"model":"happywan","input":{"prompt":"test"},"parameters":{"audio":false,"watermark":false,"return_last_frame":false,"duration":-1}}`},
		{"media only", `{"model":"happywan","input":{"media":[{"type":"reference_video","url":"https://example.org/a.mp4"}]},"parameters":{"reference_task_type":"edit"}}`, `{"model":"happywan","input":{"media":[{"type":"reference_video","url":"https://example.org/a.mp4"}]},"parameters":{"reference_task_type":"edit"}}`},
		{"compatible", `{"model":"happywan","prompt":"cat","input_reference":"https://example.org/a.png","seconds":"5","size":"720p","metadata":{"parameters":{"audio":false}}}`, `{"model":"happywan","input":{"prompt":"cat","media":[{"type":"first_frame","url":"https://example.org/a.png"}]},"parameters":{"audio":false,"resolution":"720P","duration":5}}`},
		{"zero", `{"model":"happywan","prompt":"cat","duration":0}`, ""},
		{"empty", `{"model":"happywan"}`, ""},
		{"mixed", `{"model":"happywan","input":{"media":[{"type":"last_frame","url":"a"},{"type":"reference_image","url":"b"}]}}`, ""},
		{"override", `{"model":"happywan","prompt":"test","metadata":{"model":"other"}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { checkHappyWanSubmit(t, tc.body, tc.want) })
	}
}

func checkHappyWanSubmit(t *testing.T, body, want string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	info := &relaycommon.RelayInfo{OriginModelName: "happywan", ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: "https://ws-example.cn-beijing.maas.aliyuncs.com/", UpstreamModelName: "happywan", ApiKey: "test-key"}, TaskRelayInfo: &relaycommon.TaskRelayInfo{}}
	a := &TaskAdaptor{}
	a.Init(info)
	err := a.ValidateRequestAndSetAction(c, info)
	if want == "" {
		require.NotNil(t, err)
		require.Equal(t, 400, err.StatusCode)
		return
	}
	require.Nil(t, err)
	require.Empty(t, a.EstimateBilling(c, info))
	url, e := a.BuildRequestURL(info)
	require.NoError(t, e)
	require.Equal(t, "https://ws-example.cn-beijing.maas.aliyuncs.com/api/v1/services/aigc/video-generation/video-synthesis", url)
	req, _ := http.NewRequest(http.MethodPost, url, nil)
	require.NoError(t, a.BuildRequestHeader(c, req, info))
	require.Equal(t, "enable", req.Header.Get("X-DashScope-Async"))
	require.Equal(t, "Bearer test-key", req.Header.Get("Authorization"))
	reader, e := a.BuildRequestBody(c, info)
	require.NoError(t, e)
	data, e := io.ReadAll(reader)
	require.NoError(t, e)
	require.JSONEq(t, want, string(data))
	info.PublicTaskID = "task_example"
	upstream := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"output":{"task_id":"private-id","task_status":"PENDING"}}`))}
	id, _, taskErr := a.DoResponse(c, upstream, info)
	require.Nil(t, taskErr)
	require.Equal(t, "private-id", id)
	var video dto.OpenAIVideo
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &video))
	require.Equal(t, info.PublicTaskID, video.ID)
	require.Equal(t, "queued", video.Status)
	require.NotContains(t, recorder.Body.String(), id)
}

func TestHappyWanSettlement(t *testing.T) {
	const expr = `v2: tier("happywan", (param("parameters.resolution") == "480P" ? 0.30 : (param("parameters.resolution") == "720P" ? 0.60 : 1.20)) * isnull(param("parameters.duration"), 0.0))`
	snap := &billingexpr.BillingSnapshot{ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), ExprVersion: 2, QuotaPerUnit: 500000, GroupRatio: 1}
	for _, tc := range []struct {
		name, usage string
		ratio       float64
		want        int
	}{
		{"input already included", `{"SR":480,"duration":7.0,"input_video_duration":5.0,"output_video_duration":2.0}`, 1, 1050000},
		{"fractional components", `{"SR":720,"input_video_duration":3.0,"output_video_duration":2.7}`, 1, 1710000},
		{"30 seconds", `{"SR":720,"duration":30}`, 1, 9000000},
		{"45 seconds", `{"SR":720,"duration":45}`, 1, 13500000},
		{"group discount", `{"SR":1080,"duration":10}`, 0.5, 3000000},
		{"no usage", "null", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap.GroupRatio = tc.ratio
			task := &model.Task{Data: []byte(`{"output":{"task_status":"SUCCEEDED"},"usage":` + tc.usage + "}")}
			task.PrivateData.BillingContext = &model.TaskBillingContext{HappyWanPricing: snap}
			a := &TaskAdaptor{}
			result, err := a.ParseTaskResult(task.Data)
			require.NoError(t, err)
			require.Equal(t, tc.want, a.AdjustBillingOnComplete(task, result))
			task.PrivateData.BillingContext.HappyWanPricing = nil
			require.Zero(t, a.AdjustBillingOnComplete(task, result))
		})
	}
}

func TestHappyWanResult(t *testing.T) {
	a := &TaskAdaptor{}
	data := []byte(`{"model":"happywan","output":{"task_status":"SUCCEEDED","video_url":"https://example.org/v.mov","last_frame_url":"https://example.org/f.jpg","output_format":"mov"},"usage":{"duration":5.7,"input_video_duration":3.0,"output_video_duration":2.7,"SR":720}}`)
	result, err := a.ParseTaskResult(data)
	require.NoError(t, err)
	require.Equal(t, model.TaskStatusSuccess, result.Status)
	require.Equal(t, "https://example.org/v.mov", result.Url)
	out, err := a.ConvertToOpenAIVideo(&model.Task{Data: data, TaskID: "public"})
	require.NoError(t, err)
	var video dto.OpenAIVideo
	require.NoError(t, common.Unmarshal(out, &video))
	require.Equal(t, "https://example.org/f.jpg", video.Metadata["last_frame_url"])
	require.Equal(t, "mov", video.Metadata["output_format"])
	require.Equal(t, 5.7, video.Metadata["usage"].(map[string]any)["duration"])
}
