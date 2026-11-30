package deepseek

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTTSContract(t *testing.T) {
	var (
		gotPath string
		gotBody string
		gotAuth string
	)
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody = readBody(t, r.Body)
		// 模拟流式音频响应：分两段写出
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write([]byte("RIFF-fake-"))
		_, _ = w.Write([]byte("WAVE-audio"))
	}))
	defer h.Close()

	rec := &recorder{}
	c := newTestClient(h)
	c.observer = rec

	res, err := c.SynthesizeSpeech(context.Background(), SpeechSynthesisRequest{Text: "你好abc"})
	if err != nil {
		t.Fatalf("合成应成功: %v", err)
	}
	if gotPath != "/v1/tools/tts" {
		t.Fatalf("路径 = %s", gotPath)
	}
	if gotAuth != "Bearer unit-test-secret" {
		t.Fatalf("鉴权头 = %s", gotAuth)
	}
	var q ttsQuery
	if err := json.Unmarshal([]byte(gotBody), &q); err != nil {
		t.Fatalf("请求体应为 JSON: %s", gotBody)
	}
	if q.Text != "你好abc" {
		t.Fatalf("text = %s", q.Text)
	}
	if q.VoiceID != "stella" {
		t.Fatalf("默认音色应为 stella: %s", q.VoiceID)
	}
	if q.Format != "wav" {
		t.Fatalf("默认格式应为 wav: %s", q.Format)
	}
	if q.FilterMarkdown != nil {
		t.Fatalf("filter_markdown 缺省时应省略: %v", *q.FilterMarkdown)
	}
	if string(res.Audio) != "RIFF-fake-WAVE-audio" {
		t.Fatalf("音频应整体读入: %s", res.Audio)
	}
	if res.Format != AudioWAV {
		t.Fatalf("格式 = %s", res.Format)
	}
	if res.Chars != 7 { // 你(2)+好(2)+a/b/c(3)
		t.Fatalf("计费字符估算错误: %d", res.Chars)
	}
	recs := rec.all()
	if len(recs) != 1 || recs[0].BusinessType != BizTTS || recs[0].Quantity != 7 || recs[0].Unit != UnitChars {
		t.Fatalf("用量应按字符上报: %+v", recs)
	}
}

func TestTTSExplicitParams(t *testing.T) {
	var gotBody string
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody = readBody(t, r.Body)
		_, _ = w.Write([]byte("pcm-bytes"))
	}))
	defer h.Close()

	c := newTestClient(h)
	no := false
	res, err := c.SynthesizeSpeech(context.Background(), SpeechSynthesisRequest{
		Text:           "内容",
		Voice:          VoiceTide,
		Format:         AudioPCM,
		FilterMarkdown: &no,
	})
	if err != nil {
		t.Fatalf("合成应成功: %v", err)
	}
	for _, want := range []string{`"voice_id":"tide"`, `"format":"pcm"`, `"filter_markdown":false`} {
		if !strings.Contains(gotBody, want) {
			t.Fatalf("请求体缺少 %s: %s", want, gotBody)
		}
	}
	if res.Format != AudioPCM || res.Chars != 4 { // 内(2)+容(2)
		t.Fatalf("结果错误: %+v", res)
	}
}

func TestTTSErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		cat    Category
	}{
		{"400无可朗读文本", http.StatusBadRequest, `{"error":{"message":"没有可朗读的文本"}}`, CategoryInvalidParams},
		{"400审核不过", http.StatusBadRequest, `{"error":{"message":"内容未通过审核"}}`, CategoryModerated},
		{"401鉴权", http.StatusUnauthorized, ``, CategoryAuth},
		{"402余额", http.StatusPaymentRequired, ``, CategoryNoBalance},
		{"429并发超限", http.StatusTooManyRequests, ``, CategoryRateLimited},
		{"503繁忙", http.StatusServiceUnavailable, ``, CategoryUpstream},
		{"504超时", http.StatusGatewayTimeout, ``, CategoryTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer h.Close()
			c := newTestClient(h)
			c.maxRetries = 0
			_, err := c.SynthesizeSpeech(context.Background(), SpeechSynthesisRequest{Text: "内容"})
			if categoryOf(err) != tc.cat {
				t.Fatalf("应归类 %v: %v", tc.cat, err)
			}
		})
	}
}

func TestTTSRetryOn503(t *testing.T) {
	var calls int
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("audio"))
	}))
	defer h.Close()

	c := newTestClient(h)
	res, err := c.SynthesizeSpeech(context.Background(), SpeechSynthesisRequest{Text: "内容"})
	if err != nil || string(res.Audio) != "audio" {
		t.Fatalf("重试后应成功: %v, %+v", err, res)
	}
	if calls != 2 {
		t.Fatalf("请求次数 = %d, 期望 2", calls)
	}
}

func TestTTSInvalidParamsNoServerCall(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("参数不合法不应发出请求")
	}))
	defer h.Close()

	c := newTestClient(h)
	if _, err := c.SynthesizeSpeech(context.Background(), SpeechSynthesisRequest{}); categoryOf(err) != CategoryInvalidParams {
		t.Fatalf("空文本应归类参数不合法: %v", err)
	}
}

func TestTTSCtxTimeout(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
	}))
	defer h.Close()

	c := newTestClient(h)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.SynthesizeSpeech(ctx, SpeechSynthesisRequest{Text: "内容"})
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("超时应归类 timeout: %v", err)
	}
}

func TestBillableChars(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"", 0},
		{"hello", 5},
		{"你好", 4},
		{"你好 world", 10}, // 4 + 空格1 + 5
		{"こんにちは", 5},     // 平假名不是汉字，按 1 计
		{"標準", 4},        // 繁体同属 Han
	}
	for _, tc := range cases {
		if got := billableChars(tc.text); got != tc.want {
			t.Fatalf("billableChars(%q) = %d, 期望 %d", tc.text, got, tc.want)
		}
	}
}
