package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
)

const (
	defaultBaseURL = "https://api.deepseek.com"

	dialTimeout = 10 * time.Second

	defaultMaxRetries   = 2
	defaultRetryDelay   = 500 * time.Millisecond
	defaultSearchPerSec = 100
	defaultFetchPerSec  = 25
	defaultSpeechConc   = 50 // 语音识别与语音合成各自的并发上限
	defaultOCRConc      = 15
	defaultJSONLimit    = 64 << 20  // OCR 1000 页的文本结果可能很大
	defaultAudioLimit   = 256 << 20 // 30 分钟 24kHz 16bit 单声道约 86MB，留足余量
	// maxErrBodyBytes 错误响应只读前缀用于分类，没必要全量读。
	maxErrBodyBytes = 64 << 10
)

// Config 是客户端配置。BaseURL 与 APIKey 为空时调用任何方法都会返回配置类错误；
// HTTPClient 可注入供测试使用，Observer 与 Logger 可选。
type Config struct {
	BaseURL    string         // 上游接口地址前缀，空取 https://api.deepseek.com
	APIKey     string         // DeepSeek API 密钥，只进请求头，绝不进日志
	HTTPClient *http.Client   // 为 nil 时用默认实现（连接层 10 秒超时，不设整体超时）
	Observer   UsageObserver  // 用量观察者，可为 nil
	Logger     zerolog.Logger // 零值时事件自动丢弃
}

// Client 是 DeepSeek 工具接口的网关客户端。构造后即可并发使用。
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client

	maxRetries     int
	retryBaseDelay time.Duration

	limits   rateLimits
	observer UsageObserver
	logger   zerolog.Logger
	set      errorSet
}

// New 构造客户端。BaseURL 为空时取默认地址；密钥缺失不在构造时报错，
// 统一在发请求时以配置类错误返回，方便渠道配置未完成时也能装配。
func New(cfg Config) *Client {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = defaultHTTPClient()
	}
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	// 零值 zerolog.Logger（未注入）写 nil writer，事件自动丢弃，等价于 Nop
	return &Client{
		baseURL:        strings.TrimRight(baseURL, "/"),
		apiKey:         cfg.APIKey,
		http:           hc,
		maxRetries:     defaultMaxRetries,
		retryBaseDelay: defaultRetryDelay,
		limits:         newRateLimits(),
		observer:       cfg.Observer,
		logger:         cfg.Logger.With().Str("pkg", "deepseek").Logger(),
		set:            toolErrors(),
	}
}

// defaultHTTPClient 只定制连接层超时（DNS/TCP/TLS 各 10 秒），不设整体超时：
// 整段语音合成与文字识别的耗时由上游决定，上限交给调用方的 context。
// Proxy 恒为 nil：走代理时 netguard 拨号层看到的只是代理地址而非目标地址，
// 逐 IP 校验会被整体绕过（详见 netguard.Transport 的注释）。
func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           netguard.NewDialer(dialTimeout).DialContext,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   dialTimeout,
			ExpectContinueTimeout: time.Second,
		},
	}
}

// checkConfig 在发请求前拦截渠道配置缺失的情况，避免带着空密钥打上游。
func (c *Client) checkConfig() error {
	if c.apiKey == "" {
		return c.set.config.WithDetail("缺少 API 密钥")
	}
	return nil
}

// url 拼出接口完整地址。BaseURL 允许带子路径（如网关代理前缀）。
func (c *Client) url(path string) string {
	return c.baseURL + path
}

// formField 是 multipart 请求里的普通表单字段。
type formField struct {
	name  string
	value string
}

// do 发送一次可重试的 HTTP 请求，2xx 时返回响应（响应体由调用方读取并关闭），
// 否则返回已分类的业务错误。重试对调用方透明：body 每次从原始字节重建。
// 重试策略：408/429/5xx 最多重试 2 次，指数退避并尊重 Retry-After；
// 402 与其他 4xx 不重试。
func (c *Client) do(ctx context.Context, method, rawURL, contentType string, body []byte) (*http.Response, error) {
	if err := c.checkConfig(); err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, cerr := http.NewRequestWithContext(ctx, method, rawURL, rdr)
		if cerr != nil {
			return nil, c.set.invalidParams.WithDetail("构造请求失败: " + cerr.Error())
		}
		req.Header.Set("Accept", "application/json")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		// 密钥只进请求头；日志与错误细节里绝不出现它
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		resp, err := c.http.Do(req)
		if err == nil {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp, nil
			}
			// 失败响应：读前缀用于分类后立刻关闭，再决定是否重试
			var snippet []byte
			if data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxErrBodyBytes)); rerr == nil {
				snippet = data
			}
			_ = resp.Body.Close()
			if attempt < c.maxRetries && retryableStatus(resp.StatusCode) {
				delay := c.backoffDelay(attempt)
				if ra, ok := retryAfter(resp.Header, time.Now()); ok && ra > delay {
					delay = ra
				}
				c.logger.Warn().Int("status", resp.StatusCode).Int("attempt", attempt+1).Msg("上游返回可重试状态，稍后重试")
				if serr := sleepCtx(ctx, delay); serr != nil {
					return nil, classifyCtx(c.set, serr)
				}
				continue
			}
			return nil, classifyStatus(c.set, resp.StatusCode, snippet)
		}
		// 传输层失败：context 已结束就不再重试
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, classifyCtx(c.set, ctxErr)
		}
		if attempt < c.maxRetries {
			// 连接被重置等瞬时故障与 5xx 同理值得重试
			delay := c.backoffDelay(attempt)
			c.logger.Warn().Err(err).Int("attempt", attempt+1).Msg("请求上游失败，稍后重试")
			if serr := sleepCtx(ctx, delay); serr != nil {
				return nil, classifyCtx(c.set, serr)
			}
			continue
		}
		return nil, classifyTransport(c.set, err)
	}
}

// postJSON 发送 JSON 请求并解析 JSON 响应到 out。
func (c *Client) postJSON(ctx context.Context, path string, payload any, out any) error {
	body, merr := json.Marshal(payload)
	if merr != nil {
		return c.set.invalidParams.WithDetail("请求序列化失败: " + merr.Error())
	}
	resp, err := c.do(ctx, http.MethodPost, c.url(path), "application/json", body)
	if err != nil {
		return err
	}
	return c.decodeJSON(resp, out)
}

// postForm 上传 multipart 表单（file 字段 + 若干普通字段）并解析 JSON 响应。
func (c *Client) postForm(ctx context.Context, path string, fields []formField, fileKey, filename, fileContentType string, file []byte, out any) error {
	body, contentType, berr := buildMultipart(fields, fileKey, filename, fileContentType, file)
	if berr != nil {
		return c.set.invalidParams.WithDetail("构造上传请求失败: " + berr.Error())
	}
	resp, err := c.do(ctx, http.MethodPost, c.url(path), contentType, body)
	if err != nil {
		return err
	}
	return c.decodeJSON(resp, out)
}

// decodeJSON 读取 2xx 响应体并按 JSON 解析后关闭。
func (c *Client) decodeJSON(resp *http.Response, out any) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, defaultJSONLimit+1))
	_ = resp.Body.Close()
	if err != nil {
		return c.set.upstream.WithDetail("读取响应失败: " + err.Error())
	}
	if len(data) > defaultJSONLimit {
		return c.set.upstream.WithDetail("响应体超过大小上限")
	}
	if err := json.Unmarshal(data, out); err != nil {
		return c.set.upstream.WithDetail("响应不是合法 JSON: " + err.Error())
	}
	return nil
}

// buildMultipart 构造 multipart/form-data 请求体，返回请求体与 Content-Type（含边界）。
// 不用 CreateFormFile：它把文件部分的 Content-Type 写死为 octet-stream，
// 而语音识别需要声明 audio/wav、audio/ogg 等真实类型。
func buildMultipart(fields []formField, fileKey, filename, fileContentType string, file []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := w.WriteField(f.name, f.value); err != nil {
			return nil, "", err
		}
	}
	if fileContentType == "" {
		fileContentType = "application/octet-stream"
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, fileKey, filename))
	h.Set("Content-Type", fileContentType)
	part, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(file); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}

// report 上报用量；观察者由调用方保证快速返回，这里不再额外兜底。
func (c *Client) report(ctx context.Context, rec UsageRecord) {
	if c.observer != nil {
		c.observer.OnUsage(ctx, rec)
	}
}

// retryableStatus 判断是否按重试策略处理：408、429、5xx；其余 4xx 不重试。
func retryableStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests ||
		code >= 500
}

// backoffDelay 指数退避：第 attempt 次重试等待 base * 2^attempt。
func (c *Client) backoffDelay(attempt int) time.Duration {
	d := c.retryBaseDelay
	for i := 0; i < attempt && d < time.Minute; i++ {
		d *= 2
	}
	return d
}

// retryAfter 解析 Retry-After 头，支持秒数与 HTTP 日期两种格式。
func retryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			secs = 0
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

// sleepCtx 可被 context 取消的休眠。
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// validateStringLen 校验字符串长度在 [min, max]（按 rune 计），不合法则返回参数错误。
func (c *Client) validateStringLen(field, s string, min, max int) error {
	n := len([]rune(s))
	if n < min || n > max {
		return c.set.invalidParams.WithDetail(fmt.Sprintf("字段 %s 长度须在 %d 到 %d 之间，当前 %d", field, min, max, n))
	}
	return nil
}

// fileContentType 按文件名扩展名推断 MIME 类型；未知扩展名退回 octet-stream，
// 由上游按内容嗅探。
func fileContentType(name string) string {
	switch strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")) {
	case "wav":
		return "audio/wav"
	case "ogg", "opus", "oga":
		return "audio/ogg"
	case "pdf":
		return "application/pdf"
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	case "bmp":
		return "image/bmp"
	case "tif", "tiff":
		return "image/tiff"
	case "docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case "pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	default:
		return "application/octet-stream"
	}
}

// validateFetchURL 校验网页抓取的 URL：http/https、有主机名、不带用户名密码、不超过 8192 字符。
func (c *Client) validateFetchURL(raw string) error {
	if raw == "" {
		return c.set.invalidParams.WithDetail("url 不能为空")
	}
	if len(raw) > 8192 {
		return c.set.invalidParams.WithDetail("url 长度不能超过 8192 字符")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return c.set.invalidParams.WithDetail("url 无法解析: " + err.Error())
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return c.set.invalidParams.WithDetail("url 必须是 http 或 https 地址")
	}
	if u.Hostname() == "" {
		return c.set.invalidParams.WithDetail("url 必须带主机名")
	}
	if u.User != nil {
		return c.set.invalidParams.WithDetail("url 不能携带用户名密码")
	}
	return nil
}
