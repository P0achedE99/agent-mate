package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"golang.org/x/sync/semaphore"
)

// response_format 的合法取值。
const (
	ResponseFormatURL = "url"
	ResponseFormatB64 = "b64_json"
)

// MaxImageBytes 是「把地址取成字节」时单文件的大小上限。
const MaxImageBytes = 50 << 20

// ImageConfig 描述一个用户自配置的生图渠道。
type ImageConfig struct {
	BaseURL    string // 接口地址，OpenAI 兼容中转站通常以 /v1 结尾
	APIKey     string // 用户自己的密钥，只进请求头，不落日志
	Model      string // 默认模型（如 gpt-image-2）
	ProviderID string // 渠道 ID，仅用于用量上报
}

// ImageClient 是 OpenAI 兼容 Images 接口的客户端。
type ImageClient struct {
	base *baseClient
}

// NewImageClient 构造图片客户端。
func NewImageClient(cfg ImageConfig, opts Options) *ImageClient {
	b := newBaseClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.ProviderID, opts, imageErrors())
	b.sem = semaphore.NewWeighted(b.maxConcurrent)
	return &ImageClient{base: b}
}

// GenerateRequest 是文生图的入参。ResponseFormat 为空则不传该字段，
// 由服务端自行决定返回地址还是 base64。
type GenerateRequest struct {
	Model          string // 为空则用渠道默认模型
	Prompt         string // 必填
	N              int    // 张数，<=0 按 1 处理
	Size           string // 如 1024x1024，可空
	Quality        string // 如 standard / hd，可空
	Background     string // 背景处理：transparent / opaque，可空；空串不传该字段
	Style          string // 如 vivid / natural，可空
	ResponseFormat string // url 或 b64_json，可空
	User           string // 终端用户标识，可空
	UserID         string // 以下三项用于用量上报
	RequestID      string
	SessionID      string
}

// EditRequest 是图片编辑（局部重绘）的入参，走 multipart/form-data。
type EditRequest struct {
	Model      string   // 为空则用渠道默认模型
	Prompt     string   // 必填
	Images     [][]byte // 参考图/原图，至少一张
	ImageMIME  string   // 图片 MIME，空则按 image/png
	Mask       []byte   // 蒙版，可空（OpenAI 要求 png 透明蒙版）
	N          int      // 张数，<=0 按 1 处理
	Size       string   // 可空
	Background string   // 背景处理：transparent / opaque，可空；空串不传该字段
	UserID     string   // 以下三项用于用量上报
	RequestID  string
	SessionID  string
}

// ImageResult 是单张图片的统一结果：上游给地址或 base64 的任意一种，
// 调用方用 ImageBytes 统一取字节，不必关心具体格式。
type ImageResult struct {
	URL           string // 图片地址（上游返回地址格式时有值）
	B64JSON       string // base64 图片数据（上游返回 base64 格式时有值）
	RevisedPrompt string // 上游改写后的提示词，可能为空
}

// ImageResponse 是一次生成/编辑的统一结果。
type ImageResponse struct {
	Created int64
	Data    []ImageResult
}

// generatePayload 是生成接口的请求体；可空字段一律 omitempty，
// 避免把服务端当成显式传了空值。
type generatePayload struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	Background     string `json:"background,omitempty"`
	Style          string `json:"style,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	User           string `json:"user,omitempty"`
}

// imageResultPayload / imagePayload 对应上游响应：不同模型给 url、b64_json、
// revised_prompt 的组合不一，全部按可选字段收。
type imageResultPayload struct {
	URL           string `json:"url"`
	B64JSON       string `json:"b64_json"`
	RevisedPrompt string `json:"revised_prompt"`
}

type imagePayload struct {
	Created int64                `json:"created"`
	Data    []imageResultPayload `json:"data"`
	Error   *apiError            `json:"error"`
}

// Generate 文生图：POST {BaseURL}/images/generations。
func (c *ImageClient) Generate(ctx context.Context, req GenerateRequest) (*ImageResponse, error) {
	if err := c.base.checkConfig(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, c.base.set.invalidParams.WithDetail("prompt 不能为空")
	}
	model := c.base.resolveModel(req.Model)
	if strings.TrimSpace(model) == "" {
		return nil, c.base.set.invalidParams.WithDetail("model 不能为空")
	}
	if req.ResponseFormat != "" && req.ResponseFormat != ResponseFormatURL && req.ResponseFormat != ResponseFormatB64 {
		return nil, c.base.set.invalidParams.WithDetail("response_format 只支持 url 或 b64_json")
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	body, err := json.Marshal(generatePayload{
		Model:          model,
		Prompt:         req.Prompt,
		N:              n,
		Size:           req.Size,
		Quality:        req.Quality,
		Background:     req.Background,
		Style:          req.Style,
		ResponseFormat: req.ResponseFormat,
		User:           req.User,
	})
	if err != nil {
		return nil, c.base.set.invalidParams.WithDetail("序列化请求失败: " + err.Error())
	}

	release, err := c.base.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	data, err := c.base.callJSON(ctx, c.base.baseURL+"/images/generations", "application/json", body)
	if err != nil {
		return nil, err
	}
	resp, err := parseImageResponse(c.base.set, data)
	if err != nil {
		return nil, err
	}
	c.base.notify(UsageRecord{
		UserID:       req.UserID,
		ProviderID:   c.base.provider,
		BusinessType: BizImageGeneration,
		Model:        model,
		Quantity:     float64(len(resp.Data)),
		Unit:         UnitImages,
		RequestID:    req.RequestID,
		SessionID:    req.SessionID,
	})
	return resp, nil
}

// Edit 图片编辑：POST {BaseURL}/images/edits，multipart/form-data。
// 多张图沿用字段名 image 重复出现（OpenAI 的 gpt-image 系列对 image 与
// image[] 两种写法都兼容，这里统一用单数形式）。
func (c *ImageClient) Edit(ctx context.Context, req EditRequest) (*ImageResponse, error) {
	if err := c.base.checkConfig(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, c.base.set.invalidParams.WithDetail("prompt 不能为空")
	}
	if len(req.Images) == 0 {
		return nil, c.base.set.invalidParams.WithDetail("至少需要一张图片")
	}
	for i, img := range req.Images {
		if len(img) == 0 {
			return nil, c.base.set.invalidParams.WithDetail(fmt.Sprintf("第 %d 张图片内容为空", i+1))
		}
	}
	model := c.base.resolveModel(req.Model)
	if strings.TrimSpace(model) == "" {
		return nil, c.base.set.invalidParams.WithDetail("model 不能为空")
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	body, contentType, err := buildEditBody(req, model, n)
	if err != nil {
		return nil, c.base.set.invalidParams.WithDetail("构造 multipart 请求失败: " + err.Error())
	}

	release, err := c.base.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	data, err := c.base.callJSON(ctx, c.base.baseURL+"/images/edits", contentType, body)
	if err != nil {
		return nil, err
	}
	resp, err := parseImageResponse(c.base.set, data)
	if err != nil {
		return nil, err
	}
	c.base.notify(UsageRecord{
		UserID:       req.UserID,
		ProviderID:   c.base.provider,
		BusinessType: BizImageGeneration,
		Model:        model,
		Quantity:     float64(len(resp.Data)),
		Unit:         UnitImages,
		RequestID:    req.RequestID,
		SessionID:    req.SessionID,
	})
	return resp, nil
}

// parseImageResponse 解析生成/编辑的共同响应格式。
func parseImageResponse(set errorSet, data []byte) (*ImageResponse, error) {
	var parsed imagePayload
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, set.upstream.WithDetail("解析响应失败: " + err.Error())
	}
	if parsed.Error != nil && !parsed.Error.empty() {
		// 部分中转站出错时仍返回 200，按错误体内容分类
		return nil, classifyAPIError(set, parsed.Error)
	}
	if len(parsed.Data) == 0 {
		return nil, set.upstream.WithDetail("响应 data 为空")
	}
	out := &ImageResponse{Created: parsed.Created, Data: make([]ImageResult, 0, len(parsed.Data))}
	for _, it := range parsed.Data {
		out.Data = append(out.Data, ImageResult{
			URL:           it.URL,
			B64JSON:       it.B64JSON,
			RevisedPrompt: it.RevisedPrompt,
		})
	}
	return out, nil
}

// ImageBytes 把统一结果取成图片字节：base64 直接解码（兼容 data URI 前缀），
// 地址则用可注入的 HTTP 客户端下载并限制最大 50 MB。
func (c *ImageClient) ImageBytes(ctx context.Context, r ImageResult) ([]byte, error) {
	if r.B64JSON != "" {
		raw, err := decodeB64(r.B64JSON)
		if err != nil {
			return nil, c.base.set.upstream.WithDetail("base64 解码失败: " + err.Error())
		}
		return raw, nil
	}
	if r.URL == "" {
		return nil, c.base.set.upstream.WithDetail("结果里既没有地址也没有 base64 数据")
	}
	// 上游返回的临时地址不带渠道密钥下载：地址可能指向任意外部主机，
	// 把渠道密钥的 Authorization 头重放给它是凭据泄露
	resp, err := c.base.doNoAuth(ctx, http.MethodGet, r.URL, "", nil)
	if err != nil {
		return nil, err
	}
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, MaxImageBytes+1))
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, c.base.set.download.WithDetail("下载失败: " + rerr.Error())
	}
	if len(data) > MaxImageBytes {
		return nil, c.base.set.tooLarge
	}
	return data, nil
}

// decodeB64 解码 base64 图片数据。个别中转站会带 data URI 前缀，先剥掉；
// 少数实现省略 padding，用 Raw 编码兜底。
func decodeB64(s string) ([]byte, error) {
	if strings.HasPrefix(s, "data:") {
		if i := strings.IndexByte(s, ','); i >= 0 {
			s = s[i+1:]
		}
	}
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return raw, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// buildEditBody 组装编辑接口的 multipart 请求体，返回内容与 Content-Type。
func buildEditBody(req EditRequest, model string, n int) ([]byte, string, error) {
	mime := req.ImageMIME
	if mime == "" {
		mime = "image/png"
	}
	ext := "png"
	if mime == "image/jpeg" {
		ext = "jpg"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i, img := range req.Images {
		// 手写 part 头而不是 CreateFormFile：后者固定 application/octet-stream，
		// 个别严格的中转站会拒绝非图片 MIME
		if err := writeFormFile(mw, "image", fmt.Sprintf("image_%d.%s", i, ext), mime, img); err != nil {
			return nil, "", err
		}
	}
	if len(req.Mask) > 0 {
		// 蒙版固定 png：OpenAI 的蒙版要求是带透明通道的 png
		if err := writeFormFile(mw, "mask", "mask.png", "image/png", req.Mask); err != nil {
			return nil, "", err
		}
	}
	for _, kv := range []struct{ k, v string }{
		{"prompt", req.Prompt},
		{"model", model},
		{"n", strconv.Itoa(n)},
	} {
		if err := mw.WriteField(kv.k, kv.v); err != nil {
			return nil, "", err
		}
	}
	if req.Size != "" {
		if err := mw.WriteField("size", req.Size); err != nil {
			return nil, "", err
		}
	}
	if req.Background != "" {
		if err := mw.WriteField("background", req.Background); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// writeFormFile 写一个带显式 MIME 的文件 part。
func writeFormFile(mw *multipart.Writer, field, filename, mime string, data []byte) error {
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition",
		fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(field), escapeQuotes(filename)))
	h.Set("Content-Type", mime)
	fw, err := mw.CreatePart(h)
	if err != nil {
		return err
	}
	_, err = fw.Write(data)
	return err
}

// escapeQuotes 转义 Content-Disposition 里的特殊字符（与 mime/multipart 内部做法一致）。
func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}
