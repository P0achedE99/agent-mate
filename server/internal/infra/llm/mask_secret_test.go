package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// maskSecrets 的覆盖面测试：上游错误原文透出给用户与日志，任何形态的密钥
// 都不能带出去（仓库硬规约「日志里绝不打印密钥值」）。用例与 llm.go 里
// secretMaskPatterns 注释列出的形态一一对应。
func TestMaskSecretsCommonShapes(t *testing.T) {
	const key = "sk-live-unit-9f8e7d6c5b4a3210"
	cases := []struct {
		name string
		key  string // 该用例用的渠道密钥；为空时用上面的 key
		in   string
		want string
	}{
		{
			name: "本渠道完整密钥",
			in:   "quota exceeded for key " + key + " please top up",
			want: "quota exceeded for key *** please top up",
		},
		{
			name: "Bearer 认证头",
			in:   "Unauthorized: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig is invalid",
			want: "Unauthorized: Bearer *** is invalid",
		},
		{
			name: "Authorization: Token 形态",
			in:   "Authorization: Token abcdefgh12345678 rejected",
			want: "Authorization: Token *** rejected",
		},
		{
			name: "Authorization: Basic 形态（值含 : 与 =）",
			in:   "Authorization: Basic dXNlcjpwYXNzd29yZA== is invalid",
			want: "Authorization: Basic *** is invalid",
		},
		{
			name: "JSON 字段形态",
			in:   `{"message":"Invalid token=ghijklmnop123456 supplied"}`,
			want: `{"message":"Invalid token=*** supplied"}`,
		},
		{
			name: "查询串 key 参数",
			in:   "request to /v1/models?key=AIzaSyABCDEF12345678901234567890123 failed",
			want: "request to /v1/models?key=*** failed",
		},
		{
			name: "URL 编码的密钥（/ + = 回显成 %2F %2B %3D）",
			key:  "uKey/9+ab=",
			in:   "bad key uKey%2F9%2Bab%3D rejected",
			want: "bad key *** rejected",
		},
		{
			name: "厂商前缀 AIza",
			in:   "API key AIzaSyABCDEF12345678901234567890123 expired",
			want: "API key *** expired",
		},
		{
			name: "厂商前缀 gsk_ 与 xai-",
			in:   "groq gsk_abcdefgh and xai xai-abcdefgh rejected",
			want: "groq *** and xai *** rejected",
		},
		{
			name: "已脱敏片段不二次处理",
			in:   "upstream already said *** done",
			want: "upstream already said *** done",
		},
		{
			name: "普通文本不受影响",
			in:   "model gpt-4o is overloaded, retry later",
			want: "model gpt-4o is overloaded, retry later",
		},
	}
	for _, tc := range cases {
		useKey := tc.key
		if useKey == "" {
			useKey = key
		}
		got := maskSecrets(tc.in, useKey)
		if got != tc.want {
			t.Fatalf("%s: maskSecrets(%q, %q) = %q, want %q", tc.name, tc.in, useKey, got, tc.want)
		}
		if strings.Contains(got, useKey) {
			t.Fatalf("%s: 脱敏结果仍含密钥: %q", tc.name, got)
		}
	}

	// 空密钥：只靠通用模式（不整串替换，也不 panic）
	if got := maskSecrets("Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6 slip", ""); !strings.Contains(got, "***") {
		t.Fatalf("空密钥也应命中 Bearer 形态: %q", got)
	}
	// 短密钥（< 8 字符）：跳过整串替换，避免把整段文本打码；普通短串保留
	if got := maskSecrets("attempt 7 failed", "7"); got != "attempt 7 failed" {
		t.Fatalf("短密钥不应做整串替换: %q", got)
	}
}

// 通用字段与认证方案规则的实测漏网（审查发现的、旧规则「分隔符后紧跟值」
// 要求导致原样透出的形态）：分隔符后允许至多一个空白后全部命中。
func TestMaskSecretsFieldShapesWithSpace(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "键值对冒号后带空格",
			in:   "invalid api_key: abcdefgh12345678 supplied",
			want: "invalid api_key: *** supplied",
		},
		{
			name: "字段名大小写混合",
			in:   "Incorrect token: abcdefgh12345678",
			want: "Incorrect token: ***",
		},
		{
			name: "多行 JSON 字段（值带引号）",
			in:   "{\n  \"api_key\": \"abcdefghijklmnopqrstuvwxyz123456\"\n}",
			want: "{\n  \"api_key\": \"***\"\n}",
		},
		{
			name: "x-api-key 头形态",
			in:   "x-api-key: abcdefgh12345678 missing",
			want: "x-api-key: *** missing",
		},
		{
			name: "client_secret_key 字段",
			in:   "client_secret_key: abcdefgh12345678 wrong",
			want: "client_secret_key: *** wrong",
		},
		{
			name: "Authorization: Digest 形态",
			in:   "Authorization: Digest abcdefgh12345678 stale",
			want: "Authorization: Digest *** stale",
		},
		{
			name: "secret 字段",
			in:   "invalid secret: abcdefgh12345678 expired",
			want: "invalid secret: *** expired",
		},
		{
			name: "access_token 字段",
			in:   "access_token: abcdefgh12345678 revoked",
			want: "access_token: *** revoked",
		},
	}
	for _, tc := range cases {
		if got := maskSecrets(tc.in, "unrelated-channel-key-0000"); got != tc.want {
			t.Fatalf("%s: maskSecrets(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// 新补的厂商前缀与裸 JWT 形态。
func TestMaskSecretsPrefixAndJWT(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "sk_ 前缀",
			in:   "bad sk_abcdefgh123456 given",
			want: "bad *** given",
		},
		{
			name: "hf_ 前缀",
			in:   "huggingface hf_abcdefgh123456 revoked",
			want: "huggingface *** revoked",
		},
		{
			name: "裸 JWT 三段",
			in:   "rejected eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
			want: "rejected ***",
		},
	}
	for _, tc := range cases {
		if got := maskSecrets(tc.in, ""); got != tc.want {
			t.Fatalf("%s: maskSecrets(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// 已知误伤：普通文本里的「secret:」「key=」「Bearer」后面跟的不是密钥，
// 不应被打码（规则靠凭据字符集 + 16 字符下限与字段名收紧避开）。
func TestMaskSecretsKeepsPlainSentences(t *testing.T) {
	cases := []string{
		"secret: information is missing",
		"partition key=conversation_id_12345",
		"Bearer authentication failed",
		"token is required for this endpoint",
	}
	for _, in := range cases {
		if got := maskSecrets(in, ""); got != in {
			t.Fatalf("普通句子不应打码: maskSecrets(%q) = %q", in, got)
		}
	}
}

// 解码顺序：先在原文上脱敏，再做 PathUnescape（不会把 + 变空格、游离 %
// 不阻断）后补一轮脱敏。
func TestMaskSecretsDecodeOrder(t *testing.T) {
	// 游离 % 使 QueryUnescape 整体失败，旧实现会原样透出；QueryEscape
	// 形态的整串替换在原文上就能命中
	key := "uKey/9+ab="
	if got := maskSecrets("Used 100% of quota. Key uKey%2F9%2Bab%3D rejected", key); got != "Used 100% of quota. Key *** rejected" {
		t.Fatalf("游离百分号不应阻断脱敏: %q", got)
	}
	// 含 + 的密钥原文形态：旧实现先 QueryUnescape 会把 + 变空格导致落空
	if got := maskSecrets("bad key uKey/9+ab= rejected", key); got != "bad key *** rejected" {
		t.Fatalf("含 + 的密钥原文应整串替换: %q", got)
	}
	// 普通 + 不应被解码成空格
	if got := maskSecrets("1+1 = 2 is fine", key); got != "1+1 = 2 is fine" {
		t.Fatalf("普通文本的 + 不应改动: %q", got)
	}
	// PathUnescape 后命中另一轮规则（原文上 %41 不会命中字段规则）
	if got := maskSecrets("token: %41%42%43%44%45%46%47%48%49%4A%4B%4C%4D%4E%4F%50", key); got != "token: ***" {
		t.Fatalf("解码后应再脱敏一次: %q", got)
	}
	// PathEscape 形态的整串替换（含空格的密钥：PathEscape 把空格编成 %20，
	// 与 QueryEscape 的 + 不同）
	key2 := "u9 Key/ab="
	if got := maskSecrets("tok u9%20Key%2Fab%3D end", key2); got != "tok *** end" {
		t.Fatalf("PathEscape 形态应整串替换: %q", got)
	}
}

// trimUserText：全空白给固定文案、空白压缩、按字符截断（300/301 边界）。
func TestTrimUserText(t *testing.T) {
	if got := trimUserText("  \n\t  "); got != blankUserText {
		t.Fatalf("全空白应给固定文案，得到 %q", got)
	}
	if got := trimUserText("<html>\n  bad gateway \t</html>"); got != "<html> bad gateway </html>" {
		t.Fatalf("空白应压缩成单个空格，得到 %q", got)
	}
	exactly := strings.Repeat("字", 300)
	if got := trimUserText(exactly); got != exactly {
		t.Fatalf("300 字不应截断")
	}
	if got := trimUserText(strings.Repeat("字", 301)); got != exactly+"…（截断）" {
		t.Fatalf("301 字应截到 300 字并加截断标记，得到长度 %d", utf8.RuneCountInString(got))
	}
}

// trimDetail 按字符截断：512/513 边界，多字节字符不许劈出非法 UTF-8。
func TestTrimDetailByRunes(t *testing.T) {
	exactly := strings.Repeat("密", 512)
	if got := trimDetail(exactly); got != exactly {
		t.Fatal("512 字不应截断")
	}
	got := trimDetail(strings.Repeat("密", 513))
	if !utf8.ValidString(got) {
		t.Fatal("截断结果必须是合法 UTF-8")
	}
	if utf8.RuneCountInString(got) != 512+utf8.RuneCountInString("…（截断）") {
		t.Fatalf("应截到 512 字加截断标记，得到 %d 字", utf8.RuneCountInString(got))
	}
}

// upstreamBodyErr 的错误细节与用户文案必须是同一份脱敏结果。
func TestUpstreamBodyErrDetailMasked(t *testing.T) {
	const key = "sk-live-unit-9f8e7d6c5b4a3210"
	be := upstreamBodyErr(key, "quota exceeded for key "+key+" please top up")
	if strings.Contains(be.Detail(), key) || strings.Contains(be.UserMsg, key) {
		t.Fatalf("detail/UserMsg 都不得含密钥: detail=%q userMsg=%q", be.Detail(), be.UserMsg)
	}
	if !strings.Contains(be.Detail(), "***") || !strings.Contains(be.UserMsg, "***") {
		t.Fatalf("detail/UserMsg 都应保留脱敏原文: detail=%q userMsg=%q", be.Detail(), be.UserMsg)
	}
}

// 非 2xx 响应：错误细节（落日志）与用户文案都不得含密钥。
func TestNon2xxDetailMasked(t *testing.T) {
	const key = "sk-live-unit-9f8e7d6c5b4a3210"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key ` + key + `"}}`))
	}))
	t.Cleanup(ts.Close)
	ad, err := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	_, _, cerr := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if cerr == nil {
		t.Fatal("401 应返回错误")
	}
	be := errs.From(cerr)
	if strings.Contains(be.Detail(), key) || strings.Contains(be.UserMsg, key) {
		t.Fatalf("detail/UserMsg 都不得含密钥: detail=%q userMsg=%q", be.Detail(), be.UserMsg)
	}
}

// 200 但响应体不是合法 JSON：错误细节里的原文片段必须先脱敏再进日志。
func TestInvalidJSONDetailMasked(t *testing.T) {
	const key = "sk-live-unit-9f8e7d6c5b4a3210"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html>API key ` + key + ` is invalid</html>`))
	}))
	t.Cleanup(ts.Close)
	ad, err := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	_, _, cerr := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if cerr == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
	if strings.Contains(errs.From(cerr).Detail(), key) {
		t.Fatalf("错误细节不得含密钥: %q", errs.From(cerr).Detail())
	}
}

// 流式数据块不是合法 JSON：错误细节同样先脱敏。
func TestStreamInvalidJSONDetailMasked(t *testing.T) {
	const key = testAPIKey
	out := "data: {\"choices\":[{\"delta\":{\"content\":\"k\"}}]}\n\n" +
		"data: <html>leaked " + key + " here</html>\n\n"
	ep, cap := newStreamServer(t, out)
	ad, _ := New(ep)
	rec := &recorder{}
	_, err := ad.ChatStream(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"}, rec.emit)
	if err == nil {
		t.Fatal("非法 JSON 数据块应返回错误")
	}
	if cap.hits != 1 {
		t.Fatalf("流开始后不应重试，实际请求 %d 次", cap.hits)
	}
	if strings.Contains(errs.From(err).Detail(), key) {
		t.Fatalf("错误细节不得含密钥: %q", errs.From(err).Detail())
	}
}

// 先脱敏后截断：密钥落在报文中后段（跨过 trimDetail 的 512 字符截断点）时，
// 截断后的日志细节也不得留下密钥前缀（旧实现在 parseErrorBody 里先截断，
// 密钥从第 500 字符开始时会漏出前 12 个字符）。
func TestMaskBeforeTrimDetail(t *testing.T) {
	// 用不长得像厂商前缀的密钥，并让它跨过 trimDetail 的 512 字符截断点
	// （从第 505 字符开始、长 10 字符）：先截断会留下密钥前 7 个字符
	const key = "uKey/9+ab="
	body := []byte(strings.Repeat("前", 505) + key + strings.Repeat("后", 50))
	// 内部细节路径（512 字符口径）：脱敏在前，*** 残片可见、密钥不见
	detail := trimDetail(maskSecrets(string(body), key))
	if strings.Contains(detail, "uKey") || !strings.Contains(detail, "***") {
		t.Fatalf("细节应先脱敏后截断: %q", detail)
	}
	// 用户文案路径（300 字符口径）同样不得残留密钥片段
	if got := UpstreamErrorText(body, key); strings.Contains(got, "uKey") {
		t.Fatalf("用户文案不得残留密钥片段: %q", got)
	}
}

// 非 2xx 路径（postOnce 的日志细节）同样先脱敏后截断：密钥跨过截断点时
// detail 里不得残留密钥片段。
func TestNon2xxDetailMaskBeforeTrim(t *testing.T) {
	const key = "uKey/9+ab="
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(strings.Repeat("前", 505) + key + " supplied"))
	}))
	t.Cleanup(ts.Close)
	ad, err := New(Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	_, _, cerr := ad.Chat(context.Background(),
		[]llmtypes.Message{{Role: llmtypes.RoleUser, Content: "x"}},
		llmtypes.RequestOptions{Model: "m"})
	if cerr == nil {
		t.Fatal("401 应返回错误")
	}
	detail := errs.From(cerr).Detail()
	if strings.Contains(detail, "uKey") {
		t.Fatalf("日志细节不得残留密钥片段: %q", detail)
	}
}
