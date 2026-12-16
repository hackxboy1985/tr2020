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
