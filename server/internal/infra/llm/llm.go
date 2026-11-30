// Package llm 是模型网关：对上游模型厂商的对话、向量、重排序调用做统一封装。
// 网关不写数据库、不落密钥日志；用量经 Observer 回调交给业务模块（providers）
// 接到 usagex 落库。调用方经 New(Endpoint) 拿适配器：openai_compatible 类型
// 返回的对象同时实现 Adapter、Embedder、Reranker，anthropic 与 gemini 只实现
// Adapter（这两家协议不支持本网关的向量/重排序接口），用类型断言取用。
package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/netguard"
	"github.com/rs/zerolog"
)

// 渠道类型取值，与契约 ProviderType 一致。
const (
	TypeOpenAICompatible = "openai_compatible"
	TypeAnthropic        = "anthropic"
	TypeGemini           = "gemini"
	TypeDeepseekTools    = "deepseek_tools"
)

// Endpoint 是一次解析后的上游调用端点。APIKey 是解密后的明文，
// 只在内存里传递，任何实现都不得把它写进日志或错误信息。
type Endpoint struct {
	Type    string
	BaseURL string
	APIKey  string
}

// Adapter 是对话能力的统一入口。ChatStream 增量事件经 emit 回调下发，
// 返回值是最终用量（厂商未回传时为 nil）。
type Adapter interface {
	ChatStream(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions, emit func(llmtypes.StreamEvent)) (*llmtypes.Usage, error)
	Chat(ctx context.Context, msgs []llmtypes.Message, opts llmtypes.RequestOptions) (*llmtypes.Message, *llmtypes.Usage, error)
}

// Embedder 是向量能力入口，输入按顺序返回向量。
type Embedder interface {
	Embed(ctx context.Context, model string, input []string) ([][]float32, *llmtypes.Usage, error)
}

// Reranker 是重排序入口，按相关度从高到低返回文档打分。
type Reranker interface {
	Rerank(ctx context.Context, model, query string, documents []string, topN int) ([]ScoredDoc, error)
}

// ScoredDoc 是重排序结果：原文档的下标与相关度分。
type ScoredDoc struct {
	Index    int
	Score    float64
	Document string
}

// CallKind 一次网关调用的业务类型。
type CallKind string

const (
	KindChat      CallKind = "chat"
	KindEmbedding CallKind = "embedding"
	KindRerank    CallKind = "rerank"
)

// 错误类别，供用量记录与排查用；只分类，不带任何请求内容。
const (
	ErrKindAuth        = "auth"         // 上游 401/403：密钥无效或无权限
	ErrKindRateLimited = "rate_limited" // 上游 429
	ErrKindUpstream    = "upstream"     // 上游其他 4xx/5xx 或返回体异常
	ErrKindNetwork     = "network"      // 连接失败、流提前断开
	ErrKindTimeout     = "timeout"      // 连接/响应头/流空闲超时
	ErrKindCanceled    = "canceled"     // 调用方取消
)

// CallRecord 是一次网关调用的观察记录。只含分类信息与用量，
// 不含请求体与密钥，观察者可以放心记录。
type CallRecord struct {
	Kind     CallKind
	Model    string
	Duration time.Duration
	Usage    *llmtypes.Usage
	Success  bool
	ErrKind  string // 成功时为空串
}

// Observer 观察网关调用，由业务模块实现并注入（providers 模块接到 usagex）。
type Observer interface {
	OnCall(ctx context.Context, rec CallRecord)
}

// 业务错误：错误码留在 errs 通用段（10000-10007），提示语按上游语义定制，
// 不泄露密钥与上游原始报文。内部细节一律走 WithDetail 只进日志。
var (
	errUnsupportedType    = errs.New(errs.CodeInvalidParams, http.StatusBadRequest, "暂不支持该渠道类型")
	errUpstreamAuth       = errs.New(errs.CodeForbidden, http.StatusForbidden, "渠道密钥无效或没有访问该模型的权限，请检查服务渠道配置")
	errUpstreamLimited    = errs.New(errs.CodeRateLimited, http.StatusTooManyRequests, "模型服务限流中，请稍后再试")
	errUpstreamBad        = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "模型服务返回错误，请稍后再试")
	errConnFailed         = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "无法连接模型服务，请检查网络与接口地址")
	errStreamBroken       = errs.New(errs.CodeServiceDirty, http.StatusBadGateway, "模型服务的响应流中断，请稍后再试")
	errInvalidProviderURL = errs.New(errs.CodeInvalidParams, http.StatusUnprocessableEntity, "渠道地址不允许访问：必须是公网的 http(s) 地址")
)

// netguardDetail 取校验失败的内部细节（只进日志）。
func netguardDetail(err error) string {
	var d interface{ Detail() string }
	if errors.As(err, &d) {
		return d.Detail()
	}
	return err.Error()
}

// upstreamStreamErrMsg 是流内收到上游错误事件时外发说明的固定前缀，
// 后面拼脱敏后的上游原文（见 upstreamErrText）。
const upstreamStreamErrMsg = "模型服务返回错误："

// credValue 是「看起来像凭据」的值字符集与长度下限：字母数字加上凭据里
// 常见的符号。下限取 16——真实密钥没有短于 16 的，而普通文本里跟在
// 「secret:」「key=」后面的多是短单词或标识符（information、
// conversation_id_12345 这类），放行它们避免把正常报错打成 ***。
const credValue = `[A-Za-z0-9_\-.=/+:|]{16,}`

// secretMaskPatterns 是上游错误原文的通用脱敏规则表：上游透出的原文会直接
// 给用户，任何形态的密钥都不能带出去。规则按顺序生效，命中后留下
// 「key=***」「Bearer ***」的可读形态（分组 1 保留标签，只打码值）。
// 已覆盖的形态（测试一一对应，见 mask_secret_test.go）：
//   - 查询串 key 参数（Gemini 把密钥放在 ?key=）；
//   - 认证方案形态：Bearer/Token/Basic/Digest 前缀（含 Authorization: 后跟
//     方案名的写法）；
//   - 厂商密钥前缀：Google（AIza…）、OpenAI/DeepSeek 等（sk-… 与 sk_…）、
//     Groq（gsk_…）、xAI（xai-…）、HuggingFace（hf_…）、裸 JWT（eyJ 开头
//     三段 base64url）；
//   - JSON 字段与键值对："api_key": "…"、token=…、secret: …、
//     x-api-key: …、client_secret_key: …。
var secretMaskPatterns = []*regexp.Regexp{
	// 查询串里的 key 参数（Gemini 把密钥放在 ?key=）
	regexp.MustCompile(`([?&]key=)[^&\s]+`),
	// 认证方案 + 凭据（大小写不敏感）：值用凭据字符集与 16 字符下限，
	// 「Bearer authentication failed」这类普通句子不打码
	regexp.MustCompile(`(?i)\b((?:authorization|bearer|token|basic|digest)[\s:=]+)` + credValue),
	// 主流厂商密钥前缀。gsk_ 必须排在 sk_ 之前，否则 sk_ 会先吃掉
	// gsk_abcdefgh 的后半截，留下打不干净的「g***」
	regexp.MustCompile(`AIza[\w-]{30,}`),
	regexp.MustCompile(`gsk_[\w-]{8,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9][A-Za-z0-9_-]{7,}`),
	regexp.MustCompile(`sk_[\w-]{8,}`),
	regexp.MustCompile(`xai-[\w-]{8,}`),
	regexp.MustCompile(`hf_[\w-]{8,}`),
	// 裸 JWT：eyJ 开头的三段 base64url（每段至少 6 字符，防误伤普通文本）
	regexp.MustCompile(`(?:eyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,})`),
	// JSON 字段与键值对形态。分隔符后允许至多一个空白（「api_key: 值」是
	// 上游常见回显）；字段名不含裸 key——「partition key=…」这类参数名
	// 误伤太多，且本渠道密钥有整串替换、查询串有专属规则兜着。不加词边界：
	// client_secret_key 里 secret 前面是下划线，\b 会把整条规则挡掉。
	regexp.MustCompile(`(?i)((?:api[_-]?key|secret[_-]?key|access[_-]?token|token|secret)\s*["':=]+\s?["']?)` + credValue),
}

// maskOnce 在一段文本上做一轮脱敏：本渠道完整明文密钥整串替换（含其
// URL 编码形态——上游回显常把密钥整体编码过一次），再过通用规则表。
func maskOnce(msg, apiKey string) string {
	// 太短（< 8 字符）的密钥不整串替换——把单个字符全换成 *** 会把整段
	// 文本打码，交给通用模式兜底即可。
	if apiKey != "" && utf8.RuneCountInString(apiKey) >= 8 {
		msg = strings.ReplaceAll(msg, apiKey, "***")
		if esc := url.QueryEscape(apiKey); esc != apiKey {
			msg = strings.ReplaceAll(msg, esc, "***")
		}
		if esc := url.PathEscape(apiKey); esc != apiKey {
			msg = strings.ReplaceAll(msg, esc, "***")
		}
	}
	for _, re := range secretMaskPatterns {
		msg = re.ReplaceAllString(msg, "$1***")
	}
	return msg
}

// maskSecrets 把文本里的密钥全部替换成 ***：覆盖本渠道完整明文密钥（原样
// 与 URL 编码形态）、主流厂商密钥前缀、认证方案头、JSON/键值对字段与查询
// 串里的 key。
func maskSecrets(msg, apiKey string) string {
	// 先在原文上脱敏：全文预解码会把「1+1 = 2」里的 + 变成空格、遇到游离
	// 的 %（「Used 100% of quota」）整体失败走原文，两条路都不对。
	masked := maskOnce(msg, apiKey)
	// 再补一次解码后脱敏：密钥含 /、+、= 时上游回显常把它整体做过一次 URL
	// 编码（%2F、%2B、%3D）。用 PathUnescape（不会把 + 变空格），解码成功
	// 且确实发生变化时在解码文本上再脱敏一次并返回解码结果；解码失败按
	// 原文处理。
	if dec, err := url.PathUnescape(msg); err == nil && dec != msg {
		masked = maskOnce(dec, apiKey)
	}
	return masked
}

// blankUserText 是上游原文清洗后为空时的固定文案（上游回了纯空白的错误页）。
const blankUserText = "（上游没有返回错误说明）"

// trimUserText 清洗给用户看的上游原文：压缩空白（异常上游会回 HTML 错误页，
// 带换行的源码片段不适合按纯文本展示）、按字符数截断——异常上游的超长报文
// 不应整屏外发（内部日志走 trimDetail 的 512 字符口径，比这里宽松）。
func trimUserText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return blankUserText
	}
	const max = 300
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max]) + "…（截断）"
	}
	return s
}

// upstreamErrText 组装「无状态码」场景（流内错误事件、200 响应体里的错误
// 对象）给用户看的说明：中文前缀 + 脱敏截断后的上游原文。
func upstreamErrText(msg, apiKey string) string {
	return upstreamStreamErrMsg + trimUserText(maskSecrets(msg, apiKey))
}

// upstreamStatusText 组装带上游 HTTP 状态码的用户说明（余额不足、鉴权失败
// 等非 2xx 响应）：状态码与原文都透出，原文先脱敏。
func upstreamStatusText(status int, msg, apiKey string) string {
	return fmt.Sprintf("模型服务返回 %d：%s", status, trimUserText(maskSecrets(msg, apiKey)))
}

// UpstreamErrorText 供渠道模块的连通性探测复用：从错误响应体解析上游消息
// 并脱敏（明文密钥由调用方传入，只用于替换，不落日志）。
func UpstreamErrorText(body []byte, apiKey string) string {
	return trimUserText(maskSecrets(parseErrorBody(body), apiKey))
}

// upstreamBodyErr 200 状态但响应体携带错误对象时共用：原文脱敏后透出给
// 用户，错误细节与用户文案用同一份脱敏结果——日志里绝不打印密钥值。
func upstreamBodyErr(apiKey, msg string) *errs.Error {
	shown := upstreamErrText(msg, apiKey)
	return errUpstreamBad.WithUserMsg(shown).
		WithDetail("上游返回错误: " + shown)
}

// 超时与重试参数。用变量便于测试缩短等待；生产值依据实测：
// 连接 10 秒、响应头 120 秒（推理模型首字节慢）、流空闲 300 秒。
var (
	dialTimeout     = 10 * time.Second
	headerTimeout   = 120 * time.Second
	idleReadTimeout = 300 * time.Second
	retryMax        = 2 // 流开始前的重试上限
	retryBaseDelay  = 500 * time.Millisecond
	retryAfterCap   = 60 * time.Second // Retry-After 过大时截断，避免请求悬挂
)

// sharedTransport 是进程共享的 HTTP 传输层。ResponseHeaderTimeout
// 精确实现"等待响应头最多 120 秒"，整个响应体不受全局超时约束，
// 流式读取由空闲超时看护。
var sharedTransport = &http.Transport{
	// 出站拨号经 netguard 校验：重定向与 DNS 重绑定都发生在建连那一刻，
	// 逐跳拒绝内网、环回与云元数据地址（SSRF 防护）
	DialContext:           netguard.NewDialer(dialTimeout).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: headerTimeout,
	MaxIdleConns:          200,
	MaxIdleConnsPerHost:   20,
	IdleConnTimeout:       90 * time.Second,
}

// sharedClient 不设整体超时：流式响应可持续数分钟，超时策略分三层
// （连接、响应头、读空闲）分别控制。
var sharedClient = &http.Client{Transport: sharedTransport}

// noRedirectClient 返回不跟随重定向的 client（复用共享 Transport，各家协议
// 适配器各持一个实例）。Go 在跨域重定向时只剥离 Authorization 等少数头，
// x-api-key、x-goog-api-key 会被原样发往重定向目标；这里对任何 3xx 直接把
// 首个响应交给调用方按非 2xx 错误处理，认证头绝不流向第二个主机。
func noRedirectClient() *http.Client {
	return &http.Client{
		Transport: sharedTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// rolePadText 是历史裁剪后首条为 assistant/model 时补位 user 消息的
// 非空中性占位文本。上游对空内容不友好：Anthropic 的文本内容块要求非空、
// Gemini 的空部件合法性未核实，空串大概率整条请求被拒；用一句不携带
// 指令语义的中性话兜底，避免误导模型把占位当成新指令。
const rolePadText = "（接上文继续）"

// normalizeChannelBase 按渠道类型规范化 base_url。契约（openapi Provider 的
// base_url 示例）约定地址已含版本前缀（如 https://api.anthropic.com/v1），
// 而各协议的路径拼接各要各的前缀，这里统一补齐，避免拼出 /v1/v1/messages：
//   - anthropic：以 /v1 结尾就沿用，否则补 /v1；
//   - gemini：以 /v1beta 或 /v1 结尾就沿用，否则补 /v1beta；
//   - openai_compatible 及其他类型：仅去尾部斜杠，行为不变。
func normalizeChannelBase(typ, base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	switch typ {
	case TypeAnthropic:
		if strings.HasSuffix(base, "/v1") {
			return base
		}
		return base + "/v1"
	case TypeGemini:
		if strings.HasSuffix(base, "/v1beta") || strings.HasSuffix(base, "/v1") {
			return base
		}
		return base + "/v1beta"
	default:
		return base
	}
}

// ClientOption 定制客户端的可选依赖。可变参保持既有调用不变。
type ClientOption func(*clientOptions)

type clientOptions struct {
	// log 是内部提示日志器（当前仅 Gemini 适配器用于"丢弃 http 图片"这类
	// 提醒）。默认 Nop：生产环境不得为内部提示绕过配置的日志级别往标准
	// 错误打日志，需要时由装配层显式注入进程日志器。
	log zerolog.Logger
}

// WithLogger 注入内部提示日志器。
func WithLogger(log zerolog.Logger) ClientOption {
	return func(o *clientOptions) { o.log = log }
}

// New 按渠道类型构造适配器。
func New(ep Endpoint, opts ...ClientOption) (Adapter, error) {
	return newClient(ep, nil, opts...)
}

// NewWithObserver 同 New，额外挂一个用量观察者。
func NewWithObserver(ep Endpoint, obs Observer, opts ...ClientOption) (Adapter, error) {
	return newClient(ep, obs, opts...)
}

// newClient 是类型分发的实现。openai_compatible 走 OpenAI 兼容协议；
// anthropic/gemini 各走自家对话协议（见 anthropic.go / gemini.go）；
// deepseek_tools 的七种能力网关由独立切片提供，本包同样不构造。
func newClient(ep Endpoint, obs Observer, opts ...ClientOption) (Adapter, error) {
	base := normalizeChannelBase(ep.Type, ep.BaseURL)
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, errs.ErrInvalidParams.WithDetail("渠道 base_url 必须是 http(s) 地址")
	}
	// 客户端创建处再做一次前置校验（拨号层还有逐跳校验兜底）
	if err := netguard.Check(context.Background(), base); err != nil {
		return nil, errInvalidProviderURL.WithDetail(netguardDetail(err))
	}
	ep = Endpoint{Type: ep.Type, BaseURL: base, APIKey: ep.APIKey}
	var co clientOptions
	co.log = zerolog.Nop()
	for _, o := range opts {
		o(&co)
	}
	switch ep.Type {
	case TypeOpenAICompatible:
		return &openaiClient{ep: ep, obs: obs, http: sharedClient}, nil
	case TypeAnthropic:
		return &anthropicClient{ep: ep, obs: obs, http: noRedirectClient()}, nil
	case TypeGemini:
		return &geminiClient{ep: ep, obs: obs, http: noRedirectClient(), log: co.log}, nil
	default:
		return nil, errUnsupportedType.WithDetail("未知渠道类型 " + ep.Type)
	}
}

// kindedError 在业务错误上附带错误类别，供 classify 读取。
// Unwrap 保持 *errs.Error 可被 errors.As 找到，不影响既有错误处理。
type kindedError struct {
	kind string
	err  *errs.Error
}

func (e *kindedError) Error() string { return e.err.Error() }

func (e *kindedError) Unwrap() error { return e.err }

// WithDetail 透传内部细节，保持类别不变。
func (e *kindedError) WithDetail(detail string) *kindedError {
	return &kindedError{kind: e.kind, err: e.err.WithDetail(detail)}
}

// withKind 给业务错误标注类别。
func withKind(be *errs.Error, kind string) *kindedError {
	return &kindedError{kind: kind, err: be}
}

// errTimeout 标记本包内部判定的超时（流空闲、读中断），与其他网络错误区分。
var errTimeout = errors.New("模型服务响应超时")

// classify 归类一次调用的失败原因，供观察记录使用。
func classify(err error) string {
	if err == nil {
		return ""
	}
	var ke *kindedError
	if errors.As(err, &ke) {
		return ke.kind
	}
	if errors.Is(err, errTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return ErrKindTimeout
	}
	if errors.Is(err, context.Canceled) {
		return ErrKindCanceled
	}
	return ErrKindUpstream
}
