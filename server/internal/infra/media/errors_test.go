package media

import (
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 状态分类的纯单元测试：不经过 HTTP，直接喂状态码与错误体。
func TestClassifyStatus(t *testing.T) {
	set := imageErrors()
	cases := []struct {
		name          string
		body          string
		status        int
		wantCode      int
		wantDetailSub string
	}{
		{"403归鉴权", `{"error":{"message":"forbidden"}}`, 403, codeImageAuth, "forbidden"},
		{"平铺错误体", `{"message":"plain error","type":"invalid_request_error"}`, 400, codeImageInvalidParams, "plain error"},
		{"非JSON原文进细节", "gateway said no", 502, codeImageUpstream, "gateway said no"},
		{"空错误体", "", 500, codeImageUpstream, "无响应体"},
		{"数字code也参与匹配", `{"error":{"message":"x","code":123}}`, 400, codeImageInvalidParams, "123"},
		{"中文余额关键词", "账户余额不足，请充值", 400, codeImageNoBalance, "余额不足"},
		{"英文审核关键词大小写", "Content Filter hit", 400, codeImageModerated, ""},
		{"408归超时", "", 408, codeImageTimeout, "408"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be := classifyStatus(set, tc.status, []byte(tc.body))
			if be.Code != tc.wantCode {
				t.Fatalf("业务码应为 %d，得到 %d", tc.wantCode, be.Code)
			}
			if tc.wantDetailSub != "" && !strings.Contains(be.Detail(), tc.wantDetailSub) {
				t.Fatalf("细节应包含 %q（Detail，只进日志），得到 %v", tc.wantDetailSub, be)
			}
		})
	}
}

// 200 包错误体的分类：审核、余额、其余归上游。
func TestClassifyAPIErrorObject(t *testing.T) {
	set := imageErrors()
	if got := classifyAPIError(set, &apiError{Message: "prompt failed moderation"}); got.Code != codeImageModerated {
		t.Fatalf("审核关键词应归审核，得到 %d", got.Code)
	}
	if got := classifyAPIError(set, &apiError{Message: "insufficient_quota"}); got.Code != codeImageNoBalance {
		t.Fatalf("配额关键词应归余额，得到 %d", got.Code)
	}
	if got := classifyAPIError(set, &apiError{Message: "something else"}); got.Code != codeImageUpstream {
		t.Fatalf("无标记词应归上游，得到 %d", got.Code)
	}
}

// 视频错误集：提示语与码段检查。
func TestVideoErrorsMessages(t *testing.T) {
	set := videoErrors()
	if !strings.Contains(set.auth.UserMsg, "生视频服务的密钥无效") {
		t.Fatalf("视频鉴权提示不对: %q", set.auth.UserMsg)
	}
	if !strings.Contains(set.moderated.UserMsg, "生视频服务") {
		t.Fatalf("视频审核提示不对: %q", set.moderated.UserMsg)
	}
	for _, e := range []*errs.Error{set.config, set.invalidParams, set.moderated, set.rateLimited, set.noBalance, set.timeout, set.upstream, set.auth, set.download, set.tooLarge} {
		if e.Code < 11800 || e.Code > 11899 {
			t.Fatalf("业务码 %d 超出本包码段 11800-11899", e.Code)
		}
	}
}

// 细节截断：超长错误体不会原样进日志。
func TestTruncateDetail(t *testing.T) {
	long := strings.Repeat("汉", 600)
	got := truncateDetail(long)
	if len([]rune(got)) > 510 {
		t.Fatalf("细节应被截断，长度 %d", len([]rune(got)))
	}
	if got := truncateDetail("短"); got != "短" {
		t.Fatalf("短文本不应截断: %q", got)
	}
}

// HTTP 状态映射抽查：给用户的业务错误带正确的 HTTP 状态。
func TestErrsHTTPMapping(t *testing.T) {
	cases := map[int]int{
		codeImageAuth:        http.StatusUnauthorized,
		codeImageRateLimited: http.StatusTooManyRequests,
		codeImageNoBalance:   http.StatusPaymentRequired,
		codeImageTimeout:     http.StatusGatewayTimeout,
		codeImageUpstream:    http.StatusServiceUnavailable,
		codeImageTooLarge:    http.StatusRequestEntityTooLarge,
	}
	set := imageErrors()
	get := func(code int) *errs.Error {
		for _, e := range []*errs.Error{set.config, set.invalidParams, set.moderated, set.rateLimited, set.noBalance, set.timeout, set.upstream, set.auth, set.download, set.tooLarge} {
			if e.Code == code {
				return e
			}
		}
		return nil
	}
	for code, wantHTTP := range cases {
		e := get(code)
		if e == nil {
			t.Fatalf("找不到业务码 %d 对应的错误", code)
		}
		if e.HTTP != wantHTTP {
			t.Fatalf("业务码 %d 的 HTTP 状态应为 %d，得到 %d", code, wantHTTP, e.HTTP)
		}
	}
}
