package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务码段 11800-11899（本包独占）：11800-11809 图片生成，11820-11829 视频生成。
// 每个错误都带面向用户的中文提示；内部细节只经 WithDetail 进日志，不外发。
const (
	codeImageConfig        = 11800 // 渠道缺接口地址或密钥
	codeImageInvalidParams = 11801
	codeImageModerated     = 11802
	codeImageRateLimited   = 11803
	codeImageNoBalance     = 11804
	codeImageTimeout       = 11805
	codeImageUpstream      = 11806
	codeImageAuth          = 11807
	codeImageDownload      = 11808
	codeImageTooLarge      = 11809

	codeVideoConfig        = 11820
	codeVideoInvalidParams = 11821
	codeVideoModerated     = 11822
	codeVideoRateLimited   = 11823
	codeVideoNoBalance     = 11824
	codeVideoTimeout       = 11825
	codeVideoUpstream      = 11826
	codeVideoAuth          = 11827
	codeVideoDownload      = 11828
	codeVideoTooLarge      = 11829
)

// errorSet 是一类客户端（图片/视频）的完整错误集合。预构造避免每次请求分配；
// 需要携带细节时用 WithDetail（返回副本，不影响预构造的原值）。
type errorSet struct {
	config        *errs.Error
	invalidParams *errs.Error
	moderated     *errs.Error
	rateLimited   *errs.Error
	noBalance     *errs.Error
	timeout       *errs.Error
	upstream      *errs.Error
	auth          *errs.Error
	download      *errs.Error
	tooLarge      *errs.Error
}

// imageErrors 图片类错误集：用户提示以「生图服务」开头，鉴权失败按简报要求
// 明确指出「生图服务的密钥无效」。
func imageErrors() errorSet {
	return errorSet{
		config:        errs.New(codeImageConfig, http.StatusInternalServerError, "生图渠道未配置接口地址或密钥，请先完善渠道设置"),
		invalidParams: errs.New(codeImageInvalidParams, http.StatusBadRequest, "图片生成参数不合法"),
		moderated:     errs.New(codeImageModerated, http.StatusBadRequest, "提示词未通过生图服务的安全审核，请调整后重试"),
		rateLimited:   errs.New(codeImageRateLimited, http.StatusTooManyRequests, "生图服务请求过于频繁，请稍后再试"),
		noBalance:     errs.New(codeImageNoBalance, http.StatusPaymentRequired, "生图服务余额不足，请充值后重试"),
		timeout:       errs.New(codeImageTimeout, http.StatusGatewayTimeout, "生图服务响应超时，请稍后再试"),
		upstream:      errs.New(codeImageUpstream, http.StatusServiceUnavailable, "生图服务暂时不可用，请稍后再试"),
		auth:          errs.New(codeImageAuth, http.StatusUnauthorized, "生图服务的密钥无效，请检查渠道配置"),
		download:      errs.New(codeImageDownload, http.StatusBadGateway, "生成的图片下载失败，请稍后重试"),
		tooLarge:      errs.New(codeImageTooLarge, http.StatusRequestEntityTooLarge, "生成的图片超过 50 MB，无法获取"),
	}
}

// videoErrors 视频类错误集：用户提示以「生视频服务」开头。
func videoErrors() errorSet {
	return errorSet{
		config:        errs.New(codeVideoConfig, http.StatusInternalServerError, "生视频渠道未配置接口地址或密钥，请先完善渠道设置"),
		invalidParams: errs.New(codeVideoInvalidParams, http.StatusBadRequest, "视频生成参数不合法"),
		moderated:     errs.New(codeVideoModerated, http.StatusBadRequest, "提示词未通过生视频服务的安全审核，请调整后重试"),
		rateLimited:   errs.New(codeVideoRateLimited, http.StatusTooManyRequests, "生视频服务请求过于频繁，请稍后再试"),
		noBalance:     errs.New(codeVideoNoBalance, http.StatusPaymentRequired, "生视频服务余额不足，请充值后重试"),
		timeout:       errs.New(codeVideoTimeout, http.StatusGatewayTimeout, "生视频服务响应超时，请稍后再试"),
		upstream:      errs.New(codeVideoUpstream, http.StatusServiceUnavailable, "生视频服务暂时不可用，请稍后再试"),
		auth:          errs.New(codeVideoAuth, http.StatusUnauthorized, "生视频服务的密钥无效，请检查渠道配置"),
		download:      errs.New(codeVideoDownload, http.StatusBadGateway, "视频下载失败，请稍后重试"),
		tooLarge:      errs.New(codeVideoTooLarge, http.StatusRequestEntityTooLarge, "生成的视频超过大小限制，无法获取"),
	}
}

// apiError 是上游错误体的通用形态（OpenAI 风格：{"error":{"message":..}}）。
// Code 用 any 接收：各家实现里可能是字符串也可能是数字。
type apiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

func (e *apiError) codeString() string {
	if e == nil || e.Code == nil {
		return ""
	}
	return fmt.Sprint(e.Code)
}

func (e *apiError) empty() bool {
	return e.Message == "" && e.Type == "" && e.codeString() == ""
}

// text 拼接错误体里全部可用于分类的文本。
func (e *apiError) text() string {
	parts := make([]string, 0, 3)
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if e.Type != "" {
		parts = append(parts, e.Type)
	}
	if c := e.codeString(); c != "" {
		parts = append(parts, c)
	}
	return truncateDetail(strings.Join(parts, " "))
}

// moderationMarkers / balanceMarkers 中英混合：中转站与各家的措辞不统一，
// 用关键词兜底识别。匹配时统一转小写（对中文无影响）。
var moderationMarkers = []string{
	"content_policy", "content policy", "content_filter", "content filter",
	"moderation", "safety_system", "flagged",
	"审核", "敏感", "违规",
}

var balanceMarkers = []string{
	"insufficient_quota", "insufficient balance", "quota_exceeded", "quota exceeded",
	"billing_hard_limit", "余额不足", "欠费", "配额",
}

// classifyStatus 把上游 HTTP 状态与错误体映射成业务错误。顺序刻意安排：
// 状态码语义优先（鉴权/余额/超时/限流），再用错误体关键词兜底识别审核与余额——
// 不少中转站把业务性拒绝塞进 400，甚至用 200 包错误体返回。
func classifyStatus(set errorSet, status int, body []byte) *errs.Error {
	text := errorText(status, body)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return set.auth.WithDetail(text)
	case status == http.StatusPaymentRequired:
		return set.noBalance.WithDetail(text)
	case status == http.StatusRequestTimeout:
		return set.timeout.WithDetail(text)
	case status == http.StatusTooManyRequests && containsAny(text, balanceMarkers):
		// OpenAI 把配额耗尽也放在 429（code=insufficient_quota），语义是余额不足
		return set.noBalance.WithDetail(text)
	case status == http.StatusTooManyRequests:
		return set.rateLimited.WithDetail(text)
	case containsAny(text, moderationMarkers):
		return set.moderated.WithDetail(text)
	case containsAny(text, balanceMarkers):
		return set.noBalance.WithDetail(text)
	case status >= 500:
		return set.upstream.WithDetail(text)
	case status >= 400:
		return set.invalidParams.WithDetail(text)
	default:
		return set.upstream.WithDetail(fmt.Sprintf("上游返回了意外的状态码 %d", status))
	}
}

// classifyAPIError 处理「200 但错误体里有 error 对象」的中转站行为。
func classifyAPIError(set errorSet, ae *apiError) *errs.Error {
	text := ae.text()
	switch {
	case containsAny(text, moderationMarkers):
		return set.moderated.WithDetail(text)
	case containsAny(text, balanceMarkers):
		return set.noBalance.WithDetail(text)
	default:
		return set.upstream.WithDetail(text)
	}
}

// classifyCtx 把 context 层面的失败归为超时类（用户主动取消也归这里，
// 对用户而言表现都是「这次请求没有结果」）。
func classifyCtx(set errorSet, err error) *errs.Error {
	if errors.Is(err, context.Canceled) {
		return set.timeout.WithDetail("请求已被取消")
	}
	return set.timeout.WithDetail(err.Error())
}

// classifyTransport 非 context 原因的传输层失败按上游故障处理。
func classifyTransport(set errorSet, err error) *errs.Error {
	return set.upstream.WithDetail("网络错误: " + err.Error())
}

// notSentError 标记「请求未完整写出」的传输层失败：连接、TLS 握手等阶段就
// 失败了，请求体从未发往上游，上游不可能据此创建任务。带 Unwrap 保证
// errs.From 仍能取到原业务错误（业务码、HTTP 状态、用户提示都不变）。
type notSentError struct{ err error }

func (e *notSentError) Error() string { return e.err.Error() }

func (e *notSentError) Unwrap() error { return e.err }

// MarkRequestNotSent 把 err 标记为「请求未发出」。只用于判定成立的场合
// （写请求之前就失败）；重复标记返回原值。供 videogen 的测试用假网关
// 造出与生产客户端一致的错误形态。
func MarkRequestNotSent(err error) error {
	if err == nil {
		return nil
	}
	var ns *notSentError
	if errors.As(err, &ns) {
		return err
	}
	return &notSentError{err: err}
}

// RequestNotSent 判断错误是否属于「请求未发出」：true 表示请求体没有完整
// 到达上游，重试没有重复计费风险；false（含请求已完整写出后的失败）必须
// 按「可能已建任务」的保守假设处理。
func RequestNotSent(err error) bool {
	var ns *notSentError
	return errors.As(err, &ns)
}

// errorText 生成供分类与日志用的错误描述：能解析出标准错误结构就用结构化字段，
// 否则退回原文（截断）。兼容嵌套 {"error":{...}} 与平铺两种错误体形态。
func errorText(status int, body []byte) string {
	var nested struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(body, &nested); err == nil && nested.Error != nil && !nested.Error.empty() {
		return fmt.Sprintf("HTTP %d: %s", status, nested.Error.text())
	}
	var flat apiError
	if err := json.Unmarshal(body, &flat); err == nil && !flat.empty() {
		return fmt.Sprintf("HTTP %d: %s", status, flat.text())
	}
	s := strings.TrimSpace(string(body))
	if s == "" {
		return fmt.Sprintf("HTTP %d（无响应体）", status)
	}
	return fmt.Sprintf("HTTP %d: %s", status, truncateDetail(s))
}

// containsAny 判断文本里是否出现任一标记词。
func containsAny(text string, markers []string) bool {
	lower := strings.ToLower(text)
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// truncateDetail 限制内部细节长度：错误响应可能携带大段提示词或数据，
// 不截断会撑爆日志。
func truncateDetail(s string) string {
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) > 500 {
		return string(rs[:500]) + "…(已截断)"
	}
	return s
}
