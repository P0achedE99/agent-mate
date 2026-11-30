package media

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// VideoStatus 是 OpenAI 视频任务的状态取值。【骨架常量】未经真实服务验证，
// 拿到密钥后需要对齐。
const (
	VideoStatusQueued     = "queued"
	VideoStatusInProgress = "in_progress"
	VideoStatusCompleted  = "completed"
	VideoStatusFailed     = "failed"
	VideoStatusCancelled  = "cancelled"
)

// VideoConfig 描述一个用户自配置的生视频渠道。
type VideoConfig struct {
	BaseURL    string // 接口地址，通常以 /v1 结尾
	APIKey     string // 用户自己的密钥，只进请求头，不落日志
	Model      string // 默认模型（如 sora-2）
	ProviderID string // 渠道 ID，仅用于用量上报
}

// VideoCreateRequest 创建视频任务的入参。Seconds 沿用 OpenAI 的字符串形态
// （如 "4"/"8"/"12"），便于兼容非整数或站点自定义取值。
type VideoCreateRequest struct {
	Model          string // 为空则用渠道默认模型
	Prompt         string // 必填
	Seconds        string // 生成时长，可空
	Size           string // 分辨率，可空
	InputReference []byte // 可选参考图
	ReferenceMIME  string // 参考图 MIME，空则按 image/png
	UserID         string // 以下三项用于用量上报
	RequestID      string
	SessionID      string
}

// VideoJob 是任务查询结果。Status 取值见 VideoStatus* 常量；Progress 是
// 0-100 的进度；Failure 在失败时给出原因。【骨架字段】未经真实服务验证。
type VideoJob struct {
	ID       string
	Status   string
	Progress float64
	Failure  string
}

// VideoClient 是视频生成客户端接口（预留入口，与 ImageClient 同一风格）。
//
// 【未经真实服务验证】当前唯一实现按 OpenAI 视频接口的公开形态写成骨架，
// 拿到密钥后需要对齐请求字段、状态取值与进度语义再投入使用。
type VideoClient interface {
	// CreateJob 创建一个生成任务，返回任务 ID。
	CreateJob(ctx context.Context, req VideoCreateRequest) (string, error)
	// GetJob 查询任务：状态、进度（0-100）、失败原因；失败原因也进业务错误的细节。
	GetJob(ctx context.Context, jobID string) (VideoJob, error)
	// Download 下载已完成任务的成片流，调用方负责 Close。
	Download(ctx context.Context, jobID string) (io.ReadCloser, error)
}

// openAIVideoClient 是按 OpenAI 视频接口写的实现骨架。
// 未经真实服务验证，拿到密钥后需要对齐。
type openAIVideoClient struct {
	base *baseClient
}

// NewVideoClient 构造视频客户端骨架。返回接口类型，后续若某站点的实现
// 形态不同，可在不动调用方的前提下替换实现。
func NewVideoClient(cfg VideoConfig, opts Options) VideoClient {
	return &openAIVideoClient{base: newBaseClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.ProviderID, opts, videoErrors())}
}

type videoCreatePayload struct {
	ID    string    `json:"id"`
	Error *apiError `json:"error"`
}

type videoJobPayload struct {
	ID       string    `json:"id"`
	Status   string    `json:"status"`
	Progress float64   `json:"progress"`
	Error    *apiError `json:"error"`
}

// CreateJob 创建生成任务：POST {BaseURL}/videos，multipart/form-data
// （model、prompt、seconds、size、input_reference）。
func (c *openAIVideoClient) CreateJob(ctx context.Context, req VideoCreateRequest) (string, error) {
	if err := c.base.checkConfig(); err != nil {
		return "", err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return "", c.base.set.invalidParams.WithDetail("prompt 不能为空")
	}
	model := c.base.resolveModel(req.Model)
	if strings.TrimSpace(model) == "" {
		return "", c.base.set.invalidParams.WithDetail("model 不能为空")
	}
	body, contentType, err := buildVideoCreateBody(req, model)
	if err != nil {
		return "", c.base.set.invalidParams.WithDetail("构造 multipart 请求失败: " + err.Error())
	}

	data, err := c.base.callJSON(ctx, c.base.baseURL+"/videos", contentType, body)
	if err != nil {
		return "", err
	}
	var parsed videoCreatePayload
	if uerr := json.Unmarshal(data, &parsed); uerr != nil {
		return "", c.base.set.upstream.WithDetail("解析响应失败: " + uerr.Error())
	}
	if parsed.Error != nil && !parsed.Error.empty() {
		return "", classifyAPIError(c.base.set, parsed.Error)
	}
	if parsed.ID == "" {
		return "", c.base.set.upstream.WithDetail("响应缺少任务 id")
	}
	// 用量口径：能从 seconds 解析出秒数按秒计，否则按一次调用计
	quantity, unit := videoUsage(req.Seconds)
	c.base.notify(UsageRecord{
		UserID:       req.UserID,
		ProviderID:   c.base.provider,
		BusinessType: BizVideoGeneration,
		Model:        model,
		Quantity:     quantity,
		Unit:         unit,
		RequestID:    req.RequestID,
		SessionID:    req.SessionID,
	})
	return parsed.ID, nil
}

// GetJob 查询任务：GET {BaseURL}/videos/{id}。
func (c *openAIVideoClient) GetJob(ctx context.Context, jobID string) (VideoJob, error) {
	if err := c.base.checkConfig(); err != nil {
		return VideoJob{}, err
	}
	if strings.TrimSpace(jobID) == "" {
		return VideoJob{}, c.base.set.invalidParams.WithDetail("jobID 不能为空")
	}
	resp, err := c.base.do(ctx, http.MethodGet, c.base.baseURL+"/videos/"+url.PathEscape(jobID), "", nil, true)
	if err != nil {
		return VideoJob{}, err
	}
	data, err := c.base.readJSONBody(resp)
	if err != nil {
		return VideoJob{}, err
	}
	var parsed videoJobPayload
	if uerr := json.Unmarshal(data, &parsed); uerr != nil {
		return VideoJob{}, c.base.set.upstream.WithDetail("解析响应失败: " + uerr.Error())
	}
	job := VideoJob{ID: parsed.ID, Status: parsed.Status, Progress: parsed.Progress}
	if parsed.Error != nil {
		job.Failure = parsed.Error.Message
	}
	if job.Status == VideoStatusFailed && job.Failure == "" {
		job.Failure = "视频生成失败"
	}
	return job, nil
}

// Download 下载成片：GET {BaseURL}/videos/{id}/content，返回原始字节流，
// 大小上限交给调用方按业务决定（视频文件普遍超过图片的 50 MB 线）。
func (c *openAIVideoClient) Download(ctx context.Context, jobID string) (io.ReadCloser, error) {
	if err := c.base.checkConfig(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(jobID) == "" {
		return nil, c.base.set.invalidParams.WithDetail("jobID 不能为空")
	}
	resp, err := c.base.do(ctx, http.MethodGet, c.base.baseURL+"/videos/"+url.PathEscape(jobID)+"/content", "", nil, true)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// buildVideoCreateBody 组装创建任务的 multipart 请求体。
func buildVideoCreateBody(req VideoCreateRequest, model string) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if len(req.InputReference) > 0 {
		mime := req.ReferenceMIME
		if mime == "" {
			mime = "image/png"
		}
		ext := "png"
		if mime == "image/jpeg" {
			ext = "jpg"
		}
		if err := writeFormFile(mw, "input_reference", "reference."+ext, mime, req.InputReference); err != nil {
			return nil, "", err
		}
	}
	for _, kv := range []struct{ k, v string }{
		{"prompt", req.Prompt},
		{"model", model},
	} {
		if err := mw.WriteField(kv.k, kv.v); err != nil {
			return nil, "", err
		}
	}
	if req.Seconds != "" {
		if err := mw.WriteField("seconds", req.Seconds); err != nil {
			return nil, "", err
		}
	}
	if req.Size != "" {
		if err := mw.WriteField("size", req.Size); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// videoUsage 决定视频用量口径：seconds 能解析出正整数按秒计，否则按一次调用计。
func videoUsage(seconds string) (float64, string) {
	if s, err := strconv.Atoi(strings.TrimSpace(seconds)); err == nil && s > 0 {
		return float64(s), UnitSeconds
	}
	return 1, UnitCalls
}
