package llm

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ---- 共用测试上游 ----

// newHangServer 起一个先发响应头与一段数据、然后挂住直到请求被取消的上游，
// 供空闲超时与调用方取消两类用例使用（测试用假密钥，见 openai_test）。
func newHangServer(t *testing.T, firstBytes string) Endpoint {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(firstBytes))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(ts.Close)
	return Endpoint{Type: TypeOpenAICompatible, BaseURL: ts.URL, APIKey: testAPIKey}
}

// hitServer 记录命中次数与收到的各家认证头，用作重定向目标（"劫持站"）。
type hitServer struct {
	hits     int
	apiKeys  []string
	googKeys []string
}

func (h *hitServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.hits++
	h.apiKeys = append(h.apiKeys, r.Header.Get("x-api-key"))
	h.googKeys = append(h.googKeys, r.Header.Get("x-goog-api-key"))
	w.WriteHeader(http.StatusOK)
}

// newRedirectUpstream 起一对假上游：主站对任何请求回 302，Location 指向劫持
// 站；劫持站记录命中与收到的认证头，供断言"重定向不外流认证头"。
func newRedirectUpstream(t *testing.T) (Endpoint, *hitServer) {
	t.Helper()
	evil := &hitServer{}
	evilTS := httptest.NewServer(evil)
	t.Cleanup(evilTS.Close)
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", evilTS.URL+"/steal")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(main.Close)
	return Endpoint{Type: TypeOpenAICompatible, BaseURL: main.URL, APIKey: testAPIKey}, evil
}

// shortenIdleTimeout 把流空闲超时调到毫秒级，测试不必等真实的 300 秒。
func shortenIdleTimeout(t *testing.T) {
	t.Helper()
	old := idleReadTimeout
	idleReadTimeout = 50 * time.Millisecond
	t.Cleanup(func() { idleReadTimeout = old })
}

// ---- parseToolInputJSON：合法但非对象的 JSON 一律规范成 {} ----

func TestParseToolInputJSONNormalizesNonObjects(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"空串", "", `{}`},
		{"null", "null", `{}`},
		{"数组", "[1,2]", `{}`},
		{"字符串", `"x"`, `{}`},
		{"数字", "42", `{}`},
		{"非法 JSON", "{oops", `{}`},
		{"空对象", "{}", `{}`},
		{"普通对象原样保留", `{"a":1}`, `{"a":1}`},
	}
	for _, c := range cases {
		if got := string(parseToolInputJSON(c.in)); got != c.want {
			t.Fatalf("%s: parseToolInputJSON(%q) = %s, 期望 %s", c.name, c.in, got, c.want)
		}
	}
}

// ---- normalizeChannelBase：契约口径 base_url 已含版本前缀，不得拼出重复段 ----

func TestNormalizeChannelBase(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		in   string
		want string
	}{
		{"anthropic 带版本前缀", TypeAnthropic, "https://api.anthropic.com/v1", "https://api.anthropic.com/v1"},
		{"anthropic 不带前缀", TypeAnthropic, "https://api.anthropic.com", "https://api.anthropic.com/v1"},
		{"anthropic 尾部斜杠", TypeAnthropic, "https://api.anthropic.com/v1/", "https://api.anthropic.com/v1"},
		{"gemini 带 v1beta", TypeGemini, "https://g.com/v1beta", "https://g.com/v1beta"},
		{"gemini 带 v1 沿用", TypeGemini, "https://g.com/v1", "https://g.com/v1"},
		{"gemini 不带前缀", TypeGemini, "https://g.com", "https://g.com/v1beta"},
		{"openai 只去斜杠不加段", TypeOpenAICompatible, "https://x.com/v1/", "https://x.com/v1"},
	}
	for _, c := range cases {
		if got := normalizeChannelBase(c.typ, c.in); got != c.want {
			t.Fatalf("%s: normalizeChannelBase(%s, %s) = %s, 期望 %s", c.name, c.typ, c.in, got, c.want)
		}
	}
	if _, err := New(Endpoint{Type: TypeAnthropic, BaseURL: "", APIKey: testAPIKey}); err == nil {
		t.Fatal("空 base_url 应报参数错误")
	}
}

// TestMaskSecrets 上游错误原文透出前的脱敏：完整密钥与 sk- 形态的片段都
// 替换成 ***，普通文本不受影响。这是「第三方报错透出」的安全前提。
func TestMaskSecrets(t *testing.T) {
	key := "sk-live-9f8e7d6c5b4a3210"
	cases := []struct{ in, want string }{
		{"quota exceeded for key " + key + " please top up", "quota exceeded for key *** please top up"},
		{"invalid key sk-proj-aaaaaaaaaaaaaaaabbbb provided", "invalid key *** provided"},
		{"short sk-1 not a key", "short sk-1 not a key"},
		{"no secrets here", "no secrets here"},
	}
	for _, tc := range cases {
		if got := maskSecrets(tc.in, key); got != tc.want {
			t.Fatalf("maskSecrets(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := upstreamStatusText(402, "insufficient_quota for "+key, key); got != "模型服务返回 402：insufficient_quota for ***" {
		t.Fatalf("upstreamStatusText 口径不对: %q", got)
	}
}
