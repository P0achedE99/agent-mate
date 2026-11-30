package deepseek

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newTestClient 构造指向假服务的客户端，重试退避缩到最短以免测试拖慢。
func newTestClient(h *httptest.Server) *Client {
	c := New(Config{
		BaseURL:    h.URL,
		APIKey:     "unit-test-secret",
		HTTPClient: h.Client(),
	})
	c.retryBaseDelay = time.Millisecond
	return c
}

// categoryOf 取业务错误的类别，非本包错误返回 CategoryUnknown。
func categoryOf(err error) Category {
	var de *Error
	if errors.As(err, &de) {
		return de.Category
	}
	return CategoryUnknown
}

func TestNewDefaults(t *testing.T) {
	c := New(Config{})
	if c.baseURL != defaultBaseURL {
		t.Fatalf("默认 BaseURL = %s", c.baseURL)
	}
	c = New(Config{BaseURL: "https://api.example.com/"})
	if c.baseURL != "https://api.example.com" {
		t.Fatalf("BaseURL 应去掉尾部斜杠: %s", c.baseURL)
	}
}

func TestDoRetriesOn503ThenSucceeds(t *testing.T) {
	var calls int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer unit-test-secret" {
			t.Error("请求应携带 Bearer 密钥头")
		}
		if atomic.AddInt32(&calls, 1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer h.Close()

	c := newTestClient(h)
	resp, err := c.do(context.Background(), http.MethodPost, c.url("/v1/tools/search"), "application/json", []byte(`{}`))
	if err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	_ = resp.Body.Close()
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("请求次数 = %d, 期望 3（首试 + 2 次重试）", got)
	}
}

func TestDoExhaustsRetriesOn500(t *testing.T) {
	var calls int32
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer h.Close()

	c := newTestClient(h)
	_, err := c.do(context.Background(), http.MethodPost, c.url("/x"), "application/json", []byte(`{}`))
	if categoryOf(err) != CategoryUpstream {
		t.Fatalf("应归类为上游故障: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("请求次数 = %d, 期望 3", got)
	}
}

func TestDoNoRetryOn4xx(t *testing.T) {
	cases := []struct {
		status int
		cat    Category
	}{
		{http.StatusBadRequest, CategoryInvalidParams},
		{http.StatusPaymentRequired, CategoryNoBalance},
		{http.StatusUnauthorized, CategoryAuth},
	}
	for _, tc := range cases {
		var calls int32
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(tc.status)
		}))
		c := newTestClient(h)
		_, err := c.do(context.Background(), http.MethodPost, c.url("/x"), "application/json", []byte(`{}`))
		h.Close()
		if categoryOf(err) != tc.cat {
			t.Fatalf("状态 %d 应归类 %v: %v", tc.status, tc.cat, err)
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Fatalf("状态 %d 不应重试，实际请求 %d 次", tc.status, got)
		}
	}
}

func TestDoHonorsRetryAfter(t *testing.T) {
	var calls int32
	start := time.Now()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("Retry-After", "0") // 0 秒：立即重试，验证头被采纳且不额外阻塞
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer h.Close()

	c := newTestClient(h)
	if _, err := c.do(context.Background(), http.MethodPost, c.url("/x"), "application/json", []byte(`{}`)); err != nil {
		t.Fatalf("应成功: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Retry-After=0 不应等待: %v", elapsed)
	}
}

func TestDoCtxCancelMapsTimeout(t *testing.T) {
	release := make(chan struct{})
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer h.Close()
	defer close(release)

	c := newTestClient(h)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	_, err := c.do(ctx, http.MethodPost, c.url("/x"), "application/json", []byte(`{}`))
	if categoryOf(err) != CategoryTimeout {
		t.Fatalf("取消应归类为超时: %v", err)
	}
}

func TestDoMissingKeyMapsConfig(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("缺密钥不应发出请求")
	}))
	defer h.Close()

	c := New(Config{BaseURL: h.URL})
	_, err := c.do(context.Background(), http.MethodPost, c.url("/x"), "application/json", []byte(`{}`))
	if categoryOf(err) != CategoryConfig {
		t.Fatalf("缺密钥应归类为配置错误: %v", err)
	}
}

func TestValidateFetchURL(t *testing.T) {
	c := New(Config{APIKey: "unit-test-secret"})
	bad := []string{
		"",
		"ftp://example.com/a",
		"/relative/path",
		"http://user:pass@example.com/a",
		strings.Repeat("http://example.com/?q=", 1) + strings.Repeat("a", 8192),
	}
	for _, raw := range bad {
		if err := c.validateFetchURL(raw); err == nil {
			t.Fatalf("%q 应校验失败", raw)
		}
	}
	good := []string{
		"http://example.com/a?b=1#frag",
		"https://example.com",
		"https://例.dom.ain/路径",
	}
	for _, raw := range good {
		if err := c.validateFetchURL(raw); err != nil {
			t.Fatalf("%q 应通过: %v", raw, err)
		}
	}
}
