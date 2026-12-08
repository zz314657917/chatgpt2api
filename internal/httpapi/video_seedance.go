package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"chatgpt2api/internal/protocol"
	"chatgpt2api/internal/service"
	"chatgpt2api/internal/util"
)

const (
	seedanceArkTaskPath = "v1/contents/generations/tasks"
	seedanceV2TaskPath  = "v2/model-center/tasks"
)

func sub2APISeedanceSpec(model string) (sub2APIVideoModelSpec, bool) {
	spec := sub2APIVideoModelSpec{
		seedanceTaskPath: seedanceArkTaskPath, ratioField: "ratio", durationMin: 4, durationMax: 15,
		allowedRatios: []string{"16:9", "9:16", "1:1", "4:3", "3:4", "21:9", "adaptive"}, defaultRatio: "adaptive",
		allowedResolutions: []string{"480p", "720p"}, maxImages: 9, allowAutoDuration: true,
	}
	switch strings.TrimSpace(model) {
	case "doubao-seedance-2-0-260128":
		spec.allowedResolutions = append(spec.allowedResolutions, "1080p", "4k")
	case "doubao-seedance-2-0-fast-260128", "doubao-seedance-2-0-mini-260615":
	case "doubao-seedance-2-5-260628":
		spec.allowedResolutions = append(spec.allowedResolutions, "1080p", "4k")
		spec.durationMax = 30
		spec.maxImages = 30
		spec.allowedOutputFormats = []string{"mp4", "mov"}
	case "sd_2.0_special", "sd_2.0_fast_special", "sd_2.0_mini_special", "sd_2.5_flash_special", "sd_2.5_special_v1", "sd_2.5_ORelay_special":
		spec.seedanceTaskPath, spec.ratioField, spec.defaultRatio = seedanceV2TaskPath, "aspect_ratio", "16:9"
		// Sub2API caps time-priced V2 requests at 15 seconds, regardless of the upstream model's limit.
		spec.allowAutoDuration = false
		spec.allowedResolutions = []string{"720p"}
		switch model {
		case "sd_2.0_special":
			spec.allowedResolutions = append(spec.allowedResolutions, "1080p", "2k", "4k")
		case "sd_2.5_flash_special":
			spec.maxImages = 10
		case "sd_2.5_special_v1", "sd_2.5_ORelay_special":
			spec.allowedResolutions = append(spec.allowedResolutions, "1080p")
			spec.maxImages = 30
		}
	default:
		return sub2APIVideoModelSpec{}, false
	}
	return spec, true
}

func sub2APISeedancePayload(model string, payload map[string]any, spec sub2APIVideoModelSpec) (map[string]any, error) {
	resolution := normalizedVideoResolution(payload["resolution"], spec)
	if raw := strings.ToLower(util.Clean(payload["resolution"])); raw != "" && raw != "auto" && resolution == "" {
		return nil, fmt.Errorf("当前 Seedance 模型不支持此分辨率")
	}
	duration := util.ToInt(payload["duration"], 5)
	if duration != normalizedVideoDuration(duration, spec) {
		return nil, fmt.Errorf("当前 Seedance 模型不支持此视频时长")
	}
	prompt := util.Clean(payload["prompt"])
	body := map[string]any{
		"model": model, "duration": duration, "resolution": firstNonEmpty(resolution, "720p"),
		spec.ratioField: normalizedVideoRatio(payload["aspect_ratio"], spec), "generate_audio": util.ToBool(payload["generate_audio"]),
	}
	if spec.seedanceTaskPath == seedanceV2TaskPath {
		body["prompt"] = prompt
		refs := util.AsStringSlice(payload["video_reference_image_urls"])
		if len(refs) > spec.maxImages {
			return nil, seedanceImageLimitError(spec.maxImages)
		}
		if len(refs) > 0 {
			body["reference_images"] = refs
		}
		return body, nil
	}
	images := uploadedImagesFromPayload(payload["images"])
	if len(images) > spec.maxImages {
		return nil, seedanceImageLimitError(spec.maxImages)
	}
	content := []map[string]any{{"type": "text", "text": prompt}}
	for _, image := range images {
		if source := uploadedImageDataURL(image); source != "" {
			content = append(content, map[string]any{"type": "image_url", "role": "reference_image", "image_url": map[string]string{"url": source}})
		}
	}
	body["content"] = content
	if format := normalizedVideoOutputFormat(payload["output_format"], spec); format != "" {
		body["output_format"] = format
	}
	return body, nil
}

func seedanceImageLimitError(limit int) error {
	return fmt.Errorf("当前 Seedance 模型最多支持 %d 张参考图", limit)
}

func (a *App) prepareSub2APIVideoInputs(identity service.Identity, model string, refs []service.CanvasImageRef, options *service.VideoGenerationOptions, metadata map[string]any) ([]protocol.UploadedImage, error) {
	spec, ok := sub2APIVideoSpec(model)
	if !ok {
		return nil, fmt.Errorf("当前视频模型没有已验证的参数契约")
	}
	if spec.seedanceTaskPath == "" {
		if !strings.EqualFold(model, "seedance-2.5") {
			options.Duration = max(5, min(15, options.Duration))
		}
		return a.canvasUploadedImagesFromRefs(identity, refs)
	}
	if a.config.LuoyeIndependentMode() || util.Clean(metadata["team_id"]) != "" {
		return nil, fmt.Errorf("此 Seedance 通道暂不支持创作站默认钱包或团队额度，请使用已绑定 Sub2API API Key 的个人创作通道")
	}
	if _, ok := a.sub2APIBindingForIdentity(identity); !ok {
		return nil, sub2APIKeyBindingRequiredError()
	}
	if _, err := sub2APISeedancePayload(model, map[string]any{"duration": options.Duration, "resolution": options.Resolution}, spec); err != nil {
		return nil, err
	}
	if len(refs) > spec.maxImages {
		return nil, seedanceImageLimitError(spec.maxImages)
	}
	if spec.seedanceTaskPath == seedanceArkTaskPath {
		return a.canvasUploadedImagesFromRefs(identity, refs)
	}
	for _, ref := range refs {
		value := firstNonEmpty(ref.Path, ref.LocalURL, ref.URL)
		download, err := a.images.ImageDownloadURL("", value, imageAccessScope(identity))
		if err != nil || !download.Direct || !isSeedanceHTTPURL(download.URL) {
			return nil, fmt.Errorf("Seedance 特价版需要服务端可签名的公网参考图，请使用对象存储中的个人素材")
		}
		options.ReferenceImageURLs = append(options.ReferenceImageURLs, download.URL)
	}
	return nil, nil
}

var seedanceTaskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func (a *App) callSub2APISeedanceTask(ctx context.Context, payload map[string]any, binding service.Sub2APIBinding, taskPath string, body map[string]any) (map[string]any, error) {
	if binding.SystemDefault || !binding.HasAPIKey() {
		return nil, sub2APIKeyBindingRequiredError()
	}
	binding.GatewayBaseURL = strings.TrimSuffix(strings.TrimRight(binding.GatewayBaseURL, "/"), "/v1")
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	headers := http.Header{}
	if taskPath == seedanceV2TaskPath {
		taskID := util.Clean(payload["client_task_id"])
		if taskID == "" {
			return nil, fmt.Errorf("client_task_id is required")
		}
		key := sha256.Sum256([]byte("chatgpt2api:seedance:" + binding.OwnerID + "\x00" + taskID))
		headers.Set("Idempotency-Key", fmt.Sprintf("%x", key))
	}
	created, err := a.doSub2APIRequestWithOptions(ctx, binding, http.MethodPost, taskPath, "application/json", bytes.NewReader(raw), headers)
	if err != nil {
		return nil, err
	}
	taskID, _ := created["id"].(string)
	if !seedanceTaskIDPattern.MatchString(taskID) || strings.Trim(taskID, ".") == "" {
		return nil, seedanceTaskError("Seedance 上游未返回有效的任务 ID，请勿直接重复提交")
	}
	delay := videoTaskPollInitialDelay
	for {
		if err := waitVideoTaskPoll(ctx, delay); err != nil {
			return nil, err
		}
		result, err := a.doSub2APIRequestWithOptions(ctx, binding, http.MethodGet, taskPath+"/"+taskID, "", nil, http.Header{})
		if err != nil {
			if protocolErrorHTTPStatus(err) == http.StatusServiceUnavailable {
				// Sub2API can report pending settlement on this task's GET.
				delay = videoTaskPollInterval
				continue
			}
			return nil, err
		}
		if returnedID, _ := result["id"].(string); returnedID != taskID {
			return nil, seedanceTaskError("Seedance 查询结果与提交的任务 ID 不一致")
		}
		status := util.Clean(result["status"])
		switch status {
		case "completed", "succeeded":
			if (taskPath == seedanceV2TaskPath && status != "completed") || (taskPath == seedanceArkTaskPath && status != "succeeded") {
				return nil, seedanceTaskError("Seedance 上游返回未知任务状态")
			}
			videoURL := util.Clean(result["result_url"])
			if taskPath == seedanceArkTaskPath {
				videoURL = util.Clean(util.StringMap(result["content"])["video_url"])
			}
			if !isSeedanceHTTPURL(videoURL) {
				return nil, seedanceTaskError("Seedance 任务已完成但未返回有效的视频链接，请勿直接重复提交")
			}
			return a.formatSub2APIVideoResult(ctx, map[string]any{"task_id": taskID, "video_url": videoURL}, binding)
		case "failed", "cancelled", "canceled", "expired":
			return nil, seedanceTaskError(fmt.Sprintf("Seedance 上游任务未完成（%s）", status))
		case "queued", "running", "processing":
			delay = videoTaskPollInterval
		default:
			return nil, seedanceTaskError("Seedance 上游返回未知任务状态")
		}
	}
}

func isSeedanceHTTPURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}

func (a *App) sub2APISeedanceModelOptions(ctx context.Context, binding service.Sub2APIBinding) []canvasModelOption {
	if a.config.LuoyeIndependentMode() || binding.SystemDefault || !binding.HasAPIKey() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	binding.GatewayBaseURL = strings.TrimSuffix(strings.TrimRight(binding.GatewayBaseURL, "/"), "/v1")
	result, err := a.doSub2APIRequestWithOptions(ctx, binding, http.MethodGet, "v1/sub2api/video/prices", "", nil, http.Header{})
	if err != nil {
		return nil
	}
	return seedanceModelOptionsFromPrices(result)
}

func seedanceModelOptionsFromPrices(result map[string]any) []canvasModelOption {
	models := make(map[string]canvasModelOption)
	for _, row := range util.AsMapSlice(result["items"]) {
		model := util.Clean(row["model"])
		spec, ok := sub2APISeedanceSpec(model)
		if !ok || util.ToBool(row["has_reference_video"]) || util.Clean(row["quote_status"]) != "quoted" {
			continue
		}
		provider := "3zapi"
		if spec.seedanceTaskPath == seedanceV2TaskPath {
			provider = "3zapi_v2"
		}
		resolution := normalizedVideoResolution(row["resolution"], spec)
		if util.Clean(row["provider"]) != provider || resolution == "" {
			continue
		}
		item, exists := models[model]
		if !exists {
			item = newCanvasModelOption(model, model, true)
		}
		item.VideoResolutions = dedupe(append(item.VideoResolutions, resolution))
		models[model] = item
	}
	return sortedCanvasModelOptions(models)
}

func seedanceTaskError(message string) error {
	return &protocol.ImageGenerationError{Message: message, StatusCode: http.StatusBadGateway, Type: "server_error", Code: "upstream_error"}
}
