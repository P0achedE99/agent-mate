package media

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
	"golang.org/x/sync/semaphore"
)

const (
	dialTimeout = 10 * time.Second

	defaultMaxRetries  = 2
	defaultRetryDelay  = 500 * time.Millisecond
	defaultGenTimeout  = 120 * time.Second
	defaultConcurrency = 4

	// maxResponseBytes 限制 JSON 响应体的读取上限：b64 图片响应可能有好几 MB，
	// 上限只为防止异常服务把内存撑爆。
	maxResponseBytes = 64 << 20
	// maxErrBodyBytes 错误响应只读前缀用于分类，没必要全量读。
	maxErrBodyBytes = 64 << 10
)

// Options 是客户端的可调参数，全部有默认值，零值即可用。
type Options struct {
	HTTPClient      *http.Client   // 为 nil 时用默认实现（连接 10 秒超时）
	MaxRetries      int            // 408/429/5xx 的重试上限；0 取默认 2，负数表示不重试
	RetryBaseDelay  time.Duration  // 指数退避基数；<=0 取默认 500ms
	GenerateTimeout time.Duration  // 生成类请求整体上限；0 取默认 120s，负数表示不设上限
	MaxConcurrent   int64          // 图片请求进程内并发上限；<=0 取默认 4（仅 ImageClient 生效）
	Observer        UsageObserver  // 用量观察者，可为 nil
	Logger          zerolog.Logger // 默认丢弃
}

// defaultHTTPClient 只定制连接层超时（DNS/TCP 10 秒、TLS 握手 10 秒），
// 不设整体超时：生成请求的上限由 withOverallTimeout 按 Options 控制。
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

// baseClient 是图片/视频客户端共用的骨架：地址、密钥、重试、错误分类与用量上报。
type baseClient struct {
	baseURL  string
	apiKey   string
	model    string // 渠道默认模型
	provider string // 渠道 ID，仅用于用量上报

	http          *http.Client
	maxRetries    int
	baseDelay     time.Duration
	genTimeout    time.Duration
	maxConcurrent int64
	// sem 是带权重信号量的进程内并发上限，仅图片客户端持有；当前每个请求
	// 权重为 1，权重位留给未来按更细粒度（如图片张数）占用。
	sem      *semaphore.Weighted
	observer UsageObserver
	logger   zerolog.Logger
	set      errorSet
}

func newBaseClient(baseURL, apiKey, model, providerID string, opts Options, set errorSet) *baseClient {
	hc := opts.HTTPClient
	if hc == nil {
		hc = defaultHTTPClient()
	}
	retries := defaultMaxRetries
	if opts.MaxRetries > 0 {
		retries = opts.MaxRetries
	} else if opts.MaxRetries < 0 {
		retries = 0
	}
	delay := opts.RetryBaseDelay
	if delay <= 0 {
		delay = defaultRetryDelay
	}
	genTimeout := defaultGenTimeout
	if opts.GenerateTimeout > 0 {
		genTimeout = opts.GenerateTimeout
	} else if opts.GenerateTimeout < 0 {
		genTimeout = -1 // 负数表示不设整体上限，交给调用方的 context
	}
	concurrency := opts.MaxConcurrent
	if concurrency <= 0 {
		concurrency = defaultConcurrency
	}
	// 零值 zerolog.Logger（未注入）写 nil writer，事件自动丢弃，等价于 Nop
	return &baseClient{
		baseURL:       strings.TrimRight(baseURL, "/"),
		apiKey:        apiKey,
		model:         model,
		provider:      providerID,
		http:          hc,
		maxRetries:    retries,
		baseDelay:     delay,
		genTimeout:    genTimeout,
		maxConcurrent: concurrency,
		observer:      opts.Observer,
		logger:        opts.Logger.With().Str("pkg", "media").Logger(),
		set:           set,
	}
}

// checkConfig 在发请求前拦截渠道配置缺失的情况，避免带着空密钥打上游。
func (b *baseClient) checkConfig() error {
	if b.baseURL == "" || b.apiKey == "" {
		return b.set.config
	}
	return nil
}

// resolveModel 请求显式传了模型就用它，否则用渠道默认模型。
func (b *baseClient) resolveModel(reqModel string) string {
	if reqModel != "" {
		return reqModel
	}
	return b.model
}

// acquire 占用一个并发名额（图片客户端），返回释放函数。等待期间 context
// 取消或超时会以业务错误返回。
func (b *baseClient) acquire(ctx context.Context) (func(), error) {
	if b.sem == nil {
		return func() {}, nil
	}
	if err := b.sem.Acquire(ctx, 1); err != nil {
		return nil, classifyCtx(b.set, err)
	}
	return func() { b.sem.Release(1) }, nil
}

// notify 上报用量；观察者由调用方保证快速返回，这里不再额外兜底。
func (b *baseClient) notify(r UsageRecord) {
	if b.observer != nil {
		b.observer.OnUsage(r)
	}
}

// doNoAuth 与 do 相同，但不携带渠道密钥的 Authorization 头。用于下载
// 上游生成的临时资源地址：地址来自上游响应体，目标主机不受渠道配置约束，
// 带着密钥重放给第三方地址等于把凭据送出去。
func (b *baseClient) doNoAuth(ctx context.Context, method, rawURL, contentType string, body []byte) (*http.Response, error) {
	return b.do(ctx, method, rawURL, contentType, body, false)
}

// do 发送一次可重试的 HTTP 请求，2xx 时返回响应（响应体由调用方读取并关闭），
// 否则返回已分类的业务错误。重试对调用方透明：body 每次从原始字节重建。
func (b *baseClient) do(ctx context.Context, method, rawURL, contentType string, body []byte, withAuth bool) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, cerr := http.NewRequestWithContext(ctx, method, rawURL, rdr)
		if cerr != nil {
			return nil, b.set.invalidParams.WithDetail("构造请求失败: " + cerr.Error())
		}
		// 用 httptrace 判断「请求是否已完整写出」：WroteRequest 在请求体
		// 全部写完后触发（写失败时带 Err）。这是后续区分「请求未发出，重试
		// 无重复计费风险」与「可能已建任务，绝不重试」的唯一可靠依据——
		// 靠匹配错误文本无法覆盖各家客户端的措辞差异。
		var wroteReq atomic.Bool
		trace := &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				wroteReq.Store(info.Err == nil)
			},
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
		req.Header.Set("Accept", "application/json")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		// 密钥只进请求头；日志与错误细节里绝不出现它
		if b.apiKey != "" && withAuth {
			req.Header.Set("Authorization", "Bearer "+b.apiKey)
		}
		resp, err := b.http.Do(req)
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
			if attempt < b.maxRetries && retryableStatus(resp.StatusCode) {
				delay := backoffDelay(attempt, b.baseDelay)
				if ra, ok := retryAfter(resp.Header, time.Now()); ok && ra > delay {
					delay = ra
				}
				b.logger.Warn().Int("status", resp.StatusCode).Int("attempt", attempt+1).Msg("上游返回可重试状态，稍后重试")
				if serr := sleepCtx(ctx, delay); serr != nil {
					return nil, classifyCtx(b.set, serr)
				}
				continue
			}
			return nil, classifyStatus(b.set, resp.StatusCode, snippet)
		}
		// 传输层失败：context 已结束就不再重试
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, classifyCtx(b.set, ctxErr)
		}
		if attempt < b.maxRetries {
			// 连接被重置等瞬时故障与 5xx 同理值得重试
			delay := backoffDelay(attempt, b.baseDelay)
			b.logger.Warn().Err(err).Int("attempt", attempt+1).Msg("请求上游失败，稍后重试")
			if serr := sleepCtx(ctx, delay); serr != nil {
				return nil, classifyCtx(b.set, serr)
			}
			continue
		}
		var berr error = classifyTransport(b.set, err)
		// 请求从未完整写出（连接、TLS 握手等阶段就失败）：上游不可能收到
		// 请求，把标记带给调用方——生视频创建远端任务的场景可据此安全重试。
		// 已写出后的失败（等响应头超时、EOF、连接被重置）不带标记，维持
		// 「可能已建任务」的保守假设；这里只加标记，不改变本层的重试行为。
		if !wroteReq.Load() {
			berr = MarkRequestNotSent(berr)
		}
		return nil, berr
	}
}

// readJSONBody 读取 2xx 响应体并关闭。
func (b *baseClient) readJSONBody(resp *http.Response) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	_ = resp.Body.Close()
	if err != nil {
		return nil, b.set.upstream.WithDetail("读取响应失败: " + err.Error())
	}
	if len(data) > maxResponseBytes {
		return nil, b.set.upstream.WithDetail("响应体超过大小上限")
	}
	return data, nil
}

// callJSON 发送会返回 JSON 的 POST 请求并读取响应体，受生成类整体超时约束。
func (b *baseClient) callJSON(ctx context.Context, rawURL, contentType string, body []byte) ([]byte, error) {
	cctx, cancel := withOverallTimeout(ctx, b.genTimeout)
	defer cancel()
	resp, err := b.do(cctx, http.MethodPost, rawURL, contentType, body, true)
	if err != nil {
		return nil, err
	}
	return b.readJSONBody(resp)
}

// retryableStatus 判断是否按重试策略处理：408、429、5xx；其余 4xx 不重试。
func retryableStatus(code int) bool {
	return code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests ||
		code >= 500
}

// backoffDelay 指数退避：第 attempt 次重试等待 base * 2^attempt。
func backoffDelay(attempt int, base time.Duration) time.Duration {
	d := base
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

// withOverallTimeout 给生成类请求套上整体上限；调用方 context 已设更紧的
// 截止时间时保持不动（取 min 的语义）。d 为负表示不设上限。
func withOverallTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d < 0 {
		return context.WithCancel(ctx)
	}
	if dl, ok := ctx.Deadline(); ok && dl.Before(time.Now().Add(d)) {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}
