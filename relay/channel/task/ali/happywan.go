package ali

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// HappyWan uses ordered media rather than the older Wan img_url fields.
type happyWanMedia struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type happyWanRequest struct {
	Model string `json:"model"`
	Input struct {
		Prompt *string         `json:"prompt,omitempty"`
		Media  []happyWanMedia `json:"media,omitempty"`
	} `json:"input"`
	Parameters struct {
		TaskType   *string `json:"reference_task_type,omitempty"`
		Resolution *string `json:"resolution,omitempty"`
		Ratio      *string `json:"ratio,omitempty"`
		Duration   *int    `json:"duration,omitempty"`
		Audio      *bool   `json:"audio,omitempty"`
		LastFrame  *bool   `json:"return_last_frame,omitempty"`
		Format     *string `json:"output_format,omitempty"`
		Watermark  *bool   `json:"watermark,omitempty"`
	} `json:"parameters"`
}

// Validation runs before the relay applies the channel's model mapping.
func isHappyWanRequest(c *gin.Context, info *relaycommon.RelayInfo) (bool, error) {
	probe := &relaycommon.RelayInfo{OriginModelName: info.OriginModelName, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: info.OriginModelName}}
	if err := helper.ModelMappedHelper(c, probe, nil); err != nil {
		return false, err
	}
	return probe.UpstreamModelName == "happywan", nil
}

func (a *TaskAdaptor) validateHappyWan(c *gin.Context, info *relaycommon.RelayInfo) *dto.TaskError {
	endpoint, err := url.Parse(a.baseURL)
	if err != nil || endpoint.Hostname() == "" || strings.HasPrefix(endpoint.Hostname(), "dashscope.") || strings.HasPrefix(endpoint.Hostname(), "dashscope-") {
		return service.TaskErrorWrapperLocal(fmt.Errorf("happywan requires the Bailian workspace base URL (https://{WorkspaceId}.{region}.maas.aliyuncs.com)"), "invalid_channel_base_url", http.StatusBadGateway)
	}
	invalid := func(err error) *dto.TaskError {
		return service.TaskErrorWrapperLocal(err, "invalid_happywan_request", http.StatusBadRequest)
	}
	// Accept the native input/parameters layout and the gateway's /v1/videos fields.
	var body struct {
		happyWanRequest
		Prompt    string          `json:"prompt"`
		Size      string          `json:"size"`
		Duration  dto.StringValue `json:"duration"`
		Seconds   dto.StringValue `json:"seconds"`
		Image     string          `json:"image"`
		Images    []string        `json:"images"`
		Reference string          `json:"input_reference"`
		Metadata  map[string]any  `json:"metadata"`
	}
	if err := common.UnmarshalBodyReusable(c, &body); err != nil {
		return invalid(err)
	}
	if body.Model == "" {
		return invalid(fmt.Errorf("model is required"))
	}
	req := &body.happyWanRequest
	req.Model = "happywan"
	if _, ok := body.Metadata["model"]; ok {
		return invalid(fmt.Errorf("metadata cannot override model"))
	}
	task := relaycommon.TaskSubmitReq{Model: info.OriginModelName, Metadata: body.Metadata}
	if err := task.UnmarshalMetadata(req); err != nil {
		return invalid(err)
	}
	if req.Model != "happywan" {
		return invalid(fmt.Errorf("metadata cannot override model"))
	}
	if req.Input.Prompt == nil && body.Prompt != "" {
		req.Input.Prompt = &body.Prompt
	}
	if body.Reference != "" {
		body.Images = append(body.Images, body.Reference)
	}
	if body.Image != "" {
		body.Images = append(body.Images, body.Image)
	}
	if len(body.Images) > 0 && len(req.Input.Media) > 0 {
		return invalid(fmt.Errorf("use either images or input.media"))
	}
	for _, image := range body.Images {
		kind := "first_frame"
		if len(body.Images) > 1 {
			kind = "reference_image"
		}
		req.Input.Media = append(req.Input.Media, happyWanMedia{kind, image})
	}
	p := &req.Parameters
	if p.Resolution == nil && body.Size != "" {
		resolution := strings.ToUpper(body.Size)
		if !strings.HasSuffix(resolution, "P") {
			resolution += "P"
		}
		p.Resolution = &resolution
	}
	if p.Duration == nil && (body.Duration != "" || body.Seconds != "") {
		value := body.Duration
		if value == "" {
			value = body.Seconds
		}
		duration, err := strconv.Atoi(string(value))
		if err != nil {
			return invalid(fmt.Errorf("invalid duration"))
		}
		p.Duration = &duration
	}
	if err := req.validate(); err != nil {
		return invalid(err)
	}
	a.happyWan, err = common.Marshal(req)
	if err != nil {
		return invalid(err)
	}
	// Price the normalized upstream fields, including aliases and metadata overrides.
	// Keep the original duration (-1 or absent) in the generated upstream request.
	if p.Resolution == nil {
		resolution := "1080P"
		p.Resolution = &resolution
	}
	if p.Duration == nil || *p.Duration == -1 {
		estimated := 45
		p.Duration = &estimated
	}
	billingBody, err := common.Marshal(req)
	if err != nil {
		return invalid(err)
	}
	info.BillingRequestInput = &billingexpr.RequestInput{Body: billingBody}
	if req.Input.Prompt != nil {
		task.Prompt = *req.Input.Prompt
	}
	if p.Duration != nil {
		task.Duration = *p.Duration
	}
	info.Action = constant.TaskActionTextGenerate
	if len(req.Input.Media) > 0 {
		info.Action = constant.TaskActionGenerate
	}
	c.Set("task_request", task)
	return nil
}

// AdjustBillingOnComplete replays the frozen per-second rule with actual usage.
// usage.duration already includes the input video; audio and images add no seconds.
func (a *TaskAdaptor) AdjustBillingOnComplete(task *model.Task, result *relaycommon.TaskInfo) int {
	bc := task.PrivateData.BillingContext
	if bc == nil || bc.HappyWanPricing == nil || result.Status != model.TaskStatusSuccess {
		return 0
	}
	var resp AliVideoResponse
	if err := common.Unmarshal(task.Data, &resp); err != nil || resp.Usage == nil {
		return 0
	}
	u := resp.Usage
	seconds, _ := u.Duration.Float64()
	if seconds <= 0 && u.OutputVideoDuration != nil {
		seconds = *u.OutputVideoDuration
		if u.InputVideoDuration != nil {
			seconds += *u.InputVideoDuration
		}
	}
	if seconds <= 0 || (u.SR != 480 && u.SR != 720 && u.SR != 1080) {
		return 0
	}
	body, err := common.Marshal(map[string]any{"parameters": map[string]any{"duration": seconds, "resolution": fmt.Sprintf("%dP", u.SR)}})
	if err != nil {
		return 0
	}
	settled, err := billingexpr.ComputeTieredQuotaWithRequest(bc.HappyWanPricing, billingexpr.TokenParams{}, billingexpr.RequestInput{Body: body})
	if err != nil {
		common.SysError(fmt.Sprintf("HappyWan settlement %s: %v", task.TaskID, err))
		return 0
	}
	return settled.ActualQuotaAfterGroup
}

func (r *happyWanRequest) validate() error {
	if len(r.Input.Media) == 0 && (r.Input.Prompt == nil || strings.TrimSpace(*r.Input.Prompt) == "") {
		return fmt.Errorf("prompt or media is required")
	}
	limits := map[string]int{"first_frame": 1, "last_frame": 1, "reference_image": 50, "reference_video": 10, "reference_audio": 10}
	counts := map[string]int{}
	for _, m := range r.Input.Media {
		counts[m.Type]++
		if strings.TrimSpace(m.URL) == "" || counts[m.Type] > limits[m.Type] {
			return fmt.Errorf("invalid or excessive media: %s", m.Type)
		}
	}
	frames := counts["first_frame"] + counts["last_frame"]
	if frames > 0 && frames != len(r.Input.Media) {
		return fmt.Errorf("cannot mix frames with reference media")
	}
	p := r.Parameters
	if p.Duration != nil && *p.Duration != -1 && (*p.Duration < 2 || *p.Duration > 45) {
		return fmt.Errorf("duration must be -1 or 2-45 seconds")
	}
	if p.Resolution != nil && !slices.Contains([]string{"480P", "720P", "1080P"}, *p.Resolution) {
		return fmt.Errorf("invalid resolution")
	}
	if p.Ratio != nil && !slices.Contains([]string{"adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"}, *p.Ratio) {
		return fmt.Errorf("invalid ratio")
	}
	if p.Format != nil && *p.Format != "mp4" && *p.Format != "mov" {
		return fmt.Errorf("invalid output_format")
	}
	if p.TaskType == nil || *p.TaskType == "auto" {
		return nil
	}
	if frames > 0 || len(r.Input.Media) == 0 {
		return fmt.Errorf("text and frame inputs require auto mode")
	}
	switch *p.TaskType {
	case "reference":
		return nil
	case "edit":
		if counts["reference_video"] == 0 || (p.Duration != nil && *p.Duration != -1) {
			return fmt.Errorf("edit requires a video and automatic duration")
		}
	case "extend":
		if counts["reference_video"] != len(r.Input.Media) {
			return fmt.Errorf("extend accepts only videos")
		}
	default:
		return fmt.Errorf("invalid reference_task_type")
	}
	if p.Ratio != nil && *p.Ratio != "adaptive" {
		return fmt.Errorf("edit and extend require adaptive ratio")
	}
	return nil
}
