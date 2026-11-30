package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务码段 11700-11799（本包独占）。每个类别一个码，供上层按类别分支或对账；
// 给用户看的中文信息统一在这里维护，内部细节只经 WithDetail 进日志，不外发。
const (
	codeConfig        = 11700 // 渠道缺接口地址或密钥
	codeInvalidParams = 11701 // 参数不合法
	codeModerated     = 11702 // 内容审核拦截
	codeRateLimited   = 11703 // 限流
	codeNoBalance     = 11704 // 余额不足
	codeTimeout       = 11705 // 超时（含调用方主动取消）
	codeUpstream      = 11706 // 上游故障
	codeAuth          = 11707 // 鉴权失败
)

// Category 标记错误类别，供调用方用 errors.As 拿到 *Error 后按类别分支。
// 类别与业务码一一对应，是比中文信息更稳定的判定依据。
type Category int

const (
	CategoryUnknown Category = iota
	CategoryConfig
	CategoryInvalidParams
	CategoryModerated
	CategoryRateLimited
	CategoryNoBalance
	CategoryTimeout
	CategoryUpstream
	CategoryAuth
)

func (c Category) String() string {
	switch c {
	case CategoryConfig:
		return "config"
	case CategoryInvalidParams:
		return "invalid_params"
	case CategoryModerated:
		return "moderated"
	case CategoryRateLimited:
		return "rate_limited"
	case CategoryNoBalance:
		return "no_balance"
	case CategoryTimeout:
		return "timeout"
	case CategoryUpstream:
		return "upstream"
	case CategoryAuth:
		return "auth"
	default:
		return "unknown"
	}
}

// baseErr 只是别名不是新类型：嵌入字段必须用类型名做字段名，直接嵌 *errs.Error
// 会得到名为 Error 的字段，与提升的 Error() 方法同名冲突，导致 *Error 不实现
// error 接口；换成别名后嵌入字段叫 baseErr，Error()/Code/UserMsg 等照常提升。
type baseErr = errs.Error

// Error 在 errs.Error 之上附带错误类别。Unwrap 后仍是 *errs.Error，
// 因此 errs.From / errs.HTTPStatus 照常工作；业务层拿到原始调用错误后
// 用 errors.As(*deepseek.Error) 判类别即可。
type Error struct {
	*baseErr
	Category Category
}

// Unwrap 交给 errors.As 沿链找到 *errs.Error。
func (e *Error) Unwrap() error { return e.baseErr }

// WithDetail 附带内部细节（只进日志，不返回给用户），保留类别信息。
func (e *Error) WithDetail(detail string) *Error {
	if e == nil {
		return nil
	}
	return &Error{baseErr: e.baseErr.WithDetail(detail), Category: e.Category}
}

// errorSet 是本包的完整错误集合，预构造避免每次请求分配；
// 需要携带细节时用 WithDetail（返回副本，不影响预构造的原值）。
type errorSet struct {
	config        *Error
	invalidParams *Error
	moderated     *Error
	rateLimited   *Error
	noBalance     *Error
	timeout       *Error
	upstream      *Error
	auth          *Error
}

// toolErrors 五类工具共用一套错误：都来自同一个上游，提示统一以 DeepSeek 开头。
// 鉴权失败按简报要求明确指出「DeepSeek 密钥无效」。
func toolErrors() errorSet {
	return errorSet{
		config:        &Error{baseErr: errs.New(codeConfig, http.StatusInternalServerError, "DeepSeek 工具渠道未配置接口地址或密钥，请先完善渠道设置"), Category: CategoryConfig},
		invalidParams: &Error{baseErr: errs.New(codeInvalidParams, http.StatusBadRequest, "请求参数不合法，请调整后重试"), Category: CategoryInvalidParams},
		moderated:     &Error{baseErr: errs.New(codeModerated, http.StatusBadRequest, "内容未通过 DeepSeek 的安全审核，请调整后重试"), Category: CategoryModerated},
		rateLimited:   &Error{baseErr: errs.New(codeRateLimited, http.StatusTooManyRequests, "请求过于频繁，请稍后再试"), Category: CategoryRateLimited},
		noBalance:     &Error{baseErr: errs.New(codeNoBalance, http.StatusPaymentRequired, "DeepSeek 服务余额不足，请充值后重试"), Category: CategoryNoBalance},
		timeout:       &Error{baseErr: errs.New(codeTimeout, http.StatusGatewayTimeout, "请求超时，请稍后再试"), Category: CategoryTimeout},
		upstream:      &Error{baseErr: errs.New(codeUpstream, http.StatusServiceUnavailable, "DeepSeek 工具服务暂时不可用，请稍后再试"), Category: CategoryUpstream},
		auth:          &Error{baseErr: errs.New(codeAuth, http.StatusUnauthorized, "DeepSeek 密钥无效，请检查渠道配置"), Category: CategoryAuth},
	}
}

// apiError 是上游错误体的通用形态（{"error":{"message":...,"code":...}} 或平铺）。
// Code 用 any 接收：可能是字符串也可能是数字。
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
	return e == nil || (e.Message == "" && e.Type == "" && e.codeString() == "")
}

// text 拼接错误体里全部可用于分类的文本（状态码之外的部分）。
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

// moderationMarkers / balanceMarkers 中英混合：上游措辞可能调整，用关键词兜底
// 识别审核拦截与余额不足。匹配时统一转小写（对中文无影响）。
var moderationMarkers = []string{
	"content_filter", "content filter", "content policy", "content_policy",
	"moderation", "flagged",
	"审核", "敏感", "违规",
}

var balanceMarkers = []string{
	"insufficient", "billing", "quota",
	"余额不足", "欠费", "请充值",
}

// classifyStatus 把上游 HTTP 状态与错误体映射成业务错误。顺序刻意安排：
// 状态码语义优先（鉴权/余额/超时/限流），再用错误体关键词兜底识别审核与余额，
// 最后落到按状态码的默认归类——审核类拒绝常以 400 出现，必须先于通用 400 判定。
func classifyStatus(set errorSet, status int, body []byte) *Error {
	text := errorText(status, body)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return set.auth.WithDetail(text)
	case status == http.StatusPaymentRequired:
		return set.noBalance.WithDetail(text)
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		// 408 与 504（整段语音合成的超时错误码）都按超时归类
		return set.timeout.WithDetail(text)
	case status == http.StatusTooManyRequests && containsAny(text, balanceMarkers):
		// 少数网关把配额耗尽也放在 429，语义是余额不足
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

// classifyFinishCode 把语音合成 WebSocket 的结束事件 code 映射成业务错误；
// "success" 由调用方先行处理，不会走到这里。
func classifyFinishCode(set errorSet, code, message string) *Error {
	detail := truncateDetail("TTS finish code=" + code)
	if message != "" {
		detail += " " + truncateDetail(message)
	}
	switch code {
	case "invalid_input":
		return set.invalidParams.WithDetail(detail)
	case "content_filter":
		return set.moderated.WithDetail(detail)
	case "input_timeout":
		return set.timeout.WithDetail(detail)
	default: // service_error 与未知 code 都按上游故障处理
		return set.upstream.WithDetail(detail)
	}
}

// classifyCtx 把 context 层面的失败归为超时类（调用方主动取消也归这里，
// 对用户而言表现都是「这次调用没有结果」）。
func classifyCtx(set errorSet, err error) *Error {
	if errors.Is(err, context.Canceled) {
		return set.timeout.WithDetail("请求已被取消")
	}
	return set.timeout.WithDetail(err.Error())
}

// classifyTransport 非 context 原因的传输层失败按上游故障处理。
func classifyTransport(set errorSet, err error) *Error {
	return set.upstream.WithDetail("网络错误: " + err.Error())
}

// errorText 生成供分类与日志用的错误描述：能解析出标准错误结构就用结构化字段，
// 否则退回原文（截断）。兼容嵌套 {"error":{...}} 与平铺两种错误体形态。
// 错误信息里只带状态码与上游错误码、简短信息，绝不带完整响应体。
func errorText(status int, body []byte) string {
	var nested struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(body, &nested); err == nil && !nested.Error.empty() {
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

// truncateDetail 限制内部细节长度：错误响应可能携带大段内容，不截断会撑爆日志。
func truncateDetail(s string) string {
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) > 500 {
		return string(rs[:500]) + "…(已截断)"
	}
	return s
}
