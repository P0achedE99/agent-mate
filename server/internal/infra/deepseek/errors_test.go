package deepseek

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func TestClassifyStatus(t *testing.T) {
	set := toolErrors()
	cases := []struct {
		name     string
		status   int
		body     string
		wantCat  Category
		wantCode int
	}{
		{"鉴权失败401", http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`, CategoryAuth, codeAuth},
		{"鉴权失败403", http.StatusForbidden, ``, CategoryAuth, codeAuth},
		{"余额不足402", http.StatusPaymentRequired, ``, CategoryNoBalance, codeNoBalance},
		{"超时408", http.StatusRequestTimeout, ``, CategoryTimeout, codeTimeout},
		{"限流429", http.StatusTooManyRequests, `{"error":{"message":"rate limit"}}`, CategoryRateLimited, codeRateLimited},
		{"429配额耗尽按余额不足", http.StatusTooManyRequests, `{"error":{"code":"insufficient_quota"}}`, CategoryNoBalance, codeNoBalance},
		{"400审核拦截", http.StatusBadRequest, `{"error":{"code":"content_filter"}}`, CategoryModerated, codeModerated},
		{"400审核关键词", http.StatusBadRequest, `{"error":{"message":"内容未通过审核"}}`, CategoryModerated, codeModerated},
		{"400普通参数错误", http.StatusBadRequest, `{"error":{"message":"bad request"}}`, CategoryInvalidParams, codeInvalidParams},
		{"503上游故障", http.StatusServiceUnavailable, ``, CategoryUpstream, codeUpstream},
		{"504按超时", http.StatusGatewayTimeout, ``, CategoryTimeout, codeTimeout},
		{"200意外状态", http.StatusOK, ``, CategoryUpstream, codeUpstream},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be := classifyStatus(set, tc.status, []byte(tc.body))
			if be.Category != tc.wantCat {
				t.Fatalf("类别 = %v, 期望 %v（detail=%s）", be.Category, tc.wantCat, be.Error())
			}
			if be.Code != tc.wantCode {
				t.Fatalf("业务码 = %d, 期望 %d", be.Code, tc.wantCode)
			}
		})
	}
}

func TestClassifyFinishCode(t *testing.T) {
	set := toolErrors()
	cases := []struct {
		code    string
		wantCat Category
	}{
		{"invalid_input", CategoryInvalidParams},
		{"content_filter", CategoryModerated},
		{"input_timeout", CategoryTimeout},
		{"service_error", CategoryUpstream},
		{"unknown_code", CategoryUpstream},
	}
	for _, tc := range cases {
		be := classifyFinishCode(set, tc.code, "说明文字")
		if be.Category != tc.wantCat {
			t.Fatalf("code=%s 类别 = %v, 期望 %v", tc.code, be.Category, tc.wantCat)
		}
	}
}

func TestErrorCategoryAndUnwrap(t *testing.T) {
	set := toolErrors()
	var origin error = set.auth.WithDetail("HTTP 401: bad key")

	// 类别判定：调用方用 errors.As 拿到 *Error 后按 Category 分支
	var de *Error
	if !errors.As(origin, &de) {
		t.Fatal("errors.As(*deepseek.Error) 失败")
	}
	if de.Category != CategoryAuth {
		t.Fatalf("类别 = %v, 期望 auth", de.Category)
	}

	// 归一为业务错误后仍能拿到正确的业务码与 HTTP 状态
	be := errs.From(origin)
	if be.Code != codeAuth {
		t.Fatalf("业务码 = %d, 期望 %d", be.Code, codeAuth)
	}
	if errs.HTTPStatus(origin) != http.StatusUnauthorized {
		t.Fatalf("HTTP 状态 = %d, 期望 401", errs.HTTPStatus(origin))
	}

	// 内部细节只进 Detail()（日志），不进 Error() 与给用户的 UserMsg
	var detailer interface{ Detail() string }
	if !errors.As(origin, &detailer) || !strings.Contains(detailer.Detail(), "bad key") {
		t.Fatalf("内部细节应保留在 Detail: %s", origin.Error())
	}
	if strings.Contains(be.UserMsg, "bad key") {
		t.Fatalf("用户提示不应含内部细节: %s", be.UserMsg)
	}
}

func TestWithDetailKeepsCategory(t *testing.T) {
	set := toolErrors()
	d := set.moderated.WithDetail("HTTP 400: filtered")
	if d.Category != CategoryModerated {
		t.Fatalf("WithDetail 后类别丢失: %v", d.Category)
	}
	// 原值不受影响：预构造错误不含内部细节
	if strings.Contains(set.moderated.Error(), "内部细节") {
		t.Fatal("WithDetail 不应改动预构造错误的原值")
	}
}

func TestErrorTextTruncation(t *testing.T) {
	long := strings.Repeat("a", 2000)
	got := truncateDetail(long)
	if len([]rune(got)) > 520 {
		t.Fatalf("截断后长度异常: %d", len([]rune(got)))
	}
	if got == long {
		t.Fatal("超长细节应被截断")
	}
}

func TestErrorTextParsesBody(t *testing.T) {
	got := errorText(http.StatusBadRequest, []byte(`{"error":{"message":"无有效文本","code":"invalid_input"}}`))
	if !strings.Contains(got, "400") || !strings.Contains(got, "invalid_input") || !strings.Contains(got, "无有效文本") {
		t.Fatalf("errorText 应含状态码与上游错误码、简短信息: %s", got)
	}
	// 平铺形态
	got = errorText(http.StatusBadRequest, []byte(`{"message":"bad","code":400}`))
	if !strings.Contains(got, "bad") {
		t.Fatalf("平铺错误体解析失败: %s", got)
	}
	// 非错误体：只带状态码与原文截断，绝不拼整个响应体
	got = errorText(http.StatusBadRequest, []byte(`plain body`))
	if !strings.Contains(got, "plain body") {
		t.Fatalf("兜底原文解析失败: %s", got)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	h := http.Header{}
	if _, ok := retryAfter(h, time.Now()); ok {
		t.Fatal("无 Retry-After 头应返回 false")
	}
	h.Set("Retry-After", "2")
	d, ok := retryAfter(h, time.Now())
	if !ok || d != 2*time.Second {
		t.Fatalf("秒数解析 = %v %v", d, ok)
	}
	h.Set("Retry-After", time.Now().UTC().Add(3*time.Second).Format(http.TimeFormat))
	d, ok = retryAfter(h, time.Now())
	if !ok || d <= 0 || d > 4*time.Second {
		t.Fatalf("HTTP 日期解析 = %v %v", d, ok)
	}
	h.Set("Retry-After", "garbage")
	if _, ok = retryAfter(h, time.Now()); ok {
		t.Fatal("无法解析的值应返回 false")
	}
}

func TestAPIKeyCodeString(t *testing.T) {
	num := &apiError{Code: float64(1204)}
	if num.codeString() != "1204" {
		t.Fatalf("数字错误码转字符串失败: %s", num.codeString())
	}
	var nilErr *apiError
	if !nilErr.empty() {
		t.Fatal("nil apiError 应视为空")
	}
	if !(&apiError{}).empty() {
		t.Fatal("全空 apiError 应视为空")
	}
}
