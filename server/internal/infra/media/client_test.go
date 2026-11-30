package media

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeObserver 收集用量上报，供各测试断言。
type fakeObserver struct {
	mu      sync.Mutex
	records []UsageRecord
}

func (f *fakeObserver) OnUsage(r UsageRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, r)
}

func (f *fakeObserver) all() []UsageRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]UsageRecord(nil), f.records...)
}

// testOptions 基于假服务构造 Options：复用其 HTTP 客户端并把退避压到最小，
// 让重试类测试不拖慢整个套件。
func testOptions(ts *httptest.Server, mutate func(*Options)) Options {
	opts := Options{
		HTTPClient:     ts.Client(),
		RetryBaseDelay: time.Millisecond,
		Logger:         zerolog.Nop(),
	}
	if mutate != nil {
		mutate(&opts)
	}
	return opts
}

// wantBizErr 断言 err 是指定业务码 / HTTP 状态 / 用户提示片段的业务错误。
func wantBizErr(t *testing.T, err error, code int, msgSub string, httpStatus int) *errs.Error {
	t.Helper()
	if err == nil {
		t.Fatal("期望返回业务错误，实际成功")
	}
	var be *errs.Error
	if !errors.As(err, &be) {
		t.Fatalf("应映射为 errs 业务错误，得到 %T: %v", err, err)
	}
	if be.Code != code {
		t.Fatalf("业务码应为 %d，得到 %d：%v", code, be.Code, err)
	}
	if msgSub != "" && !strings.Contains(be.UserMsg, msgSub) {
		t.Fatalf("用户提示应包含 %q，得到 %q", msgSub, be.UserMsg)
	}
	if httpStatus != 0 && be.HTTP != httpStatus {
		t.Fatalf("HTTP 状态应为 %d，得到 %d", httpStatus, be.HTTP)
	}
	return be
}

// 503 两次后成功：验证重试路径，最多重试 2 次意味着第 3 次尝试能拿到结果。
func TestRetryOn503ThenSuccess(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) <= 2 {
			http.Error(w, `{"error":{"message":"boom","type":"server_error"}}`, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"https://example.com/x.png"}]}`))
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	resp, err := client.Generate(context.Background(), GenerateRequest{Prompt: "一只柴犬"})
	if err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Fatalf("应共尝试 3 次（1 次原始 + 2 次重试），得到 %d", got)
	}
	if len(resp.Data) != 1 {
		t.Fatalf("应解析出 1 张图片，得到 %d", len(resp.Data))
	}
}

// 上游持续 503：重试耗尽后映射为上游故障业务错误。
func TestUpstreamFailureAfterRetriesExhausted(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		http.Error(w, `{"error":{"message":"down"}}`, http.StatusServiceUnavailable)
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
	be := wantBizErr(t, err, codeImageUpstream, "生图服务暂时不可用", http.StatusServiceUnavailable)
	if !strings.Contains(be.Detail(), "down") {
		t.Fatalf("内部细节应带上游响应（Detail，只进日志），得到 %v", be)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Fatalf("应共尝试 3 次，得到 %d", got)
	}
}

// 其余 4xx 不重试：一次失败立即返回。
func TestNoRetryOnOther4xx(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		http.Error(w, `{"error":{"message":"bad size"}}`, http.StatusBadRequest)
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
	wantBizErr(t, err, codeImageInvalidParams, "参数不合法", http.StatusBadRequest)
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("400 不应重试，实际尝试 %d 次", got)
	}
}

// Retry-After 头应被尊重：退避等待取「指数退避」与「Retry-After」中较大者。
func TestRetryAfterHeaderHonored(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error":{"message":"slow down"}}`, http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"u"}]}`))
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	start := time.Now()
	if _, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"}); err != nil {
		t.Fatalf("重试后应成功: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("应按 Retry-After 等待约 1 秒，实际仅 %s", elapsed)
	}
}

// 生成类请求受整体超时约束：上游长时间不响应时按超时业务错误返回。
func TestGenerateOverallTimeout(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"created":1,"data":[]}`))
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"},
		testOptions(ts, func(o *Options) { o.GenerateTimeout = 80 * time.Millisecond }))
	_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"})
	wantBizErr(t, err, codeImageTimeout, "响应超时", http.StatusGatewayTimeout)
}

// 传输层失败（连接被掐断）应重试并在恢复后成功。
func TestTransportErrorRetried(t *testing.T) {
	var attempts int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("假服务应支持 Hijack")
				return
			}
			conn, _, _ := hj.Hijack()
			_ = conn.Close() // 不响应直接断开，模拟瞬时网络故障
			return
		}
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"u"}]}`))
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	if _, err := client.Generate(context.Background(), GenerateRequest{Prompt: "猫"}); err != nil {
		t.Fatalf("传输层抖动后重试应成功: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Fatalf("应共尝试 2 次，得到 %d", got)
	}
}

// 并发限制：默认最多 4 个图片请求同时在途，带权重信号量生效。
func TestImageConcurrencyLimit(t *testing.T) {
	var inflight, peak int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt32(&inflight, 1)
		for {
			old := atomic.LoadInt32(&peak)
			if cur <= old || atomic.CompareAndSwapInt32(&peak, old, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&inflight, -1)
		_, _ = w.Write([]byte(`{"created":1,"data":[{"url":"u"}]}`))
	}))
	defer ts.Close()

	client := NewImageClient(ImageConfig{BaseURL: ts.URL, APIKey: "unit-test-secret", Model: "gpt-image-2"}, testOptions(ts, nil))
	const total = 8
	errCh := make(chan error, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Generate(context.Background(), GenerateRequest{Prompt: "x"})
			errCh <- err
		}()
	}
	wg.Wait()
	for i := 0; i < total; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("并发请求不应失败: %v", err)
		}
	}
	if p := atomic.LoadInt32(&peak); p > 4 {
		t.Fatalf("在途请求峰值不应超过 4，得到 %d", p)
	} else if p < 2 {
		t.Fatalf("在途请求峰值 %d，说明并发没有真正发生", p)
	}
}

// withOverallTimeout 语义：调用方更紧的截止时间优先；否则应用整体上限。
func TestWithOverallTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c1, cancel1 := withOverallTimeout(ctx, time.Second)
	defer cancel1()
	if d1, ok := c1.Deadline(); !ok || time.Until(d1) > 100*time.Millisecond {
		t.Fatalf("调用方更紧时应保持调用方截止时间，得到 %s", time.Until(d1))
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel2()
	c2, cancel2b := withOverallTimeout(ctx2, 200*time.Millisecond)
	defer cancel2b()
	if d2, ok := c2.Deadline(); !ok || time.Until(d2) > time.Second {
		t.Fatalf("应被整体上限截到约 200ms，得到 %s", time.Until(d2))
	}
}

// Retry-After 头解析：秒数、HTTP 日期、非法值三种形态。
func TestRetryAfterParsing(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "2")
	if d, ok := retryAfter(h, time.Now()); !ok || d != 2*time.Second {
		t.Fatalf("秒数形态应解析为 2s，得到 %v (ok=%v)", d, ok)
	}
	h.Set("Retry-After", "not-a-number")
	if _, ok := retryAfter(h, time.Now()); ok {
		t.Fatal("非法值应返回 false")
	}
	h.Set("Retry-After", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
	if d, ok := retryAfter(h, time.Now()); !ok || d != 0 {
		t.Fatalf("过去的 HTTP 日期应解析为 0，得到 %v (ok=%v)", d, ok)
	}
	if _, ok := retryAfter(http.Header{}, time.Now()); ok {
		t.Fatal("缺头应返回 false")
	}
}

func TestRetryableStatus(t *testing.T) {
	for _, code := range []int{408, 429, 500, 502, 503, 504} {
		if !retryableStatus(code) {
			t.Fatalf("%d 应可重试", code)
		}
	}
	for _, code := range []int{400, 401, 402, 403, 404, 422} {
		if retryableStatus(code) {
			t.Fatalf("%d 不应重试", code)
		}
	}
}

// notSentVideoOptions 生产视频客户端同款参数：关掉传输层透明重试，让错误
// 直达调用方（标记是否带上才可观测）。
func notSentVideoOptions(hc *http.Client) Options {
	return Options{
		HTTPClient: hc,
		MaxRetries: -1,
		Logger:     zerolog.Nop(),
	}
}

// 连接 / TLS 握手阶段失败：请求体从未发往上游，错误应带「未发出」标记，
// 且 errs.From 仍穿透包装拿到原业务错误（11826、503、中文提示）。
func TestRequestNotSentBeforeRequestWritten(t *testing.T) {
	t.Run("连接被拒", func(t *testing.T) {
		// 起一个服务立刻关掉：对已关闭端口的连接在 dial 阶段就被拒
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Error("请求不应到达服务端")
		}))
		url := ts.URL
		ts.Close()

		client := NewVideoClient(VideoConfig{BaseURL: url, APIKey: "unit-test-secret"}, notSentVideoOptions(nil))
		_, err := client.CreateJob(context.Background(), VideoCreateRequest{Prompt: "海浪", Model: "sora-2"})
		if err == nil {
			t.Fatal("连接被拒应返回错误")
		}
		if !RequestNotSent(err) {
			t.Fatalf("请求未写出（dial 阶段失败）应判定为未发出，得到 %v", err)
		}
		be := errs.From(err)
		if be.Code != codeVideoUpstream || be.HTTP != http.StatusServiceUnavailable ||
			!strings.Contains(be.UserMsg, "生视频服务暂时不可用") {
			t.Fatalf("errs.From 应取到原业务错误（11826/503/中文提示），得到 %+v", be)
		}
		if !strings.Contains(be.Detail(), "网络错误") {
			t.Fatalf("内部细节应保留「网络错误」前缀（只进日志），得到 %q", be.Detail())
		}
	})

	t.Run("TLS握手失败", func(t *testing.T) {
		// 不信任服务端证书的客户端：TLS 握手阶段就失败，与线上
		// 「TLS handshake timeout」同属请求写出之前的失败
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Error("请求不应到达服务端")
		}))
		defer ts.Close()
		hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{}}}

		client := NewVideoClient(VideoConfig{BaseURL: ts.URL, APIKey: "unit-test-secret"}, notSentVideoOptions(hc))
		_, err := client.CreateJob(context.Background(), VideoCreateRequest{Prompt: "海浪", Model: "sora-2"})
		if err == nil {
			t.Fatal("TLS 握手失败应返回错误")
		}
		if !RequestNotSent(err) {
			t.Fatalf("TLS 握手阶段失败（请求未写出）应判定为未发出，得到 %v", err)
		}
	})
}

// 请求已完整写出后的失败（服务端读走请求体后不回响应直接断开）：上游可能
// 已建任务，绝不能标成「未发出」。
func TestRequestWrittenFailureNotMarkedNotSent(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // 读完整请求体：确保客户端已完整写出
		time.Sleep(50 * time.Millisecond)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("假服务应支持 Hijack")
			return
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close() // 不回响应直接断开，模拟「请求已到、响应丢失」
	}))
	defer ts.Close()

	client := NewVideoClient(VideoConfig{BaseURL: ts.URL, APIKey: "unit-test-secret"},
		notSentVideoOptions(ts.Client()))
	_, err := client.CreateJob(context.Background(), VideoCreateRequest{Prompt: "海浪", Model: "sora-2"})
	if err == nil {
		t.Fatal("无响应的断开应返回错误")
	}
	if RequestNotSent(err) {
		t.Fatalf("请求已完整写出后的失败不得标成未发出，得到 %v", err)
	}
	be := errs.From(err)
	if be.Code != codeVideoUpstream {
		t.Fatalf("业务分类不受标记影响，应仍为 11826，得到 %d", be.Code)
	}
}

// MarkRequestNotSent / RequestNotSent 的包装语义：带 Unwrap、可被 errors.Is /
// errors.As / errs.From 穿透，重复标记幂等，nil 与普通错误不误判。
func TestMarkRequestNotSentSemantics(t *testing.T) {
	if RequestNotSent(nil) {
		t.Fatal("nil 不是未发出错误")
	}
	base := errs.New(codeVideoUpstream, http.StatusServiceUnavailable, "生视频服务暂时不可用，请稍后再试").
		WithDetail("网络错误: TLS handshake timeout")
	if RequestNotSent(base) {
		t.Fatal("未标记的普通业务错误不应判定为未发出")
	}

	marked := MarkRequestNotSent(base)
	if !RequestNotSent(marked) {
		t.Fatalf("标记后应判定为未发出，得到 %v", marked)
	}
	if RequestNotSent(base) {
		t.Fatal("标记应返回包装副本，不污染原错误")
	}
	if marked.Error() != base.Error() {
		t.Fatalf("包装不应改变错误文本：%q vs %q", marked.Error(), base.Error())
	}
	be := errs.From(marked)
	if be.Code != codeVideoUpstream || be.HTTP != http.StatusServiceUnavailable ||
		be.UserMsg != base.UserMsg || be.Detail() != base.Detail() {
		t.Fatalf("errs.From 应穿透包装拿到原业务错误，得到 %+v", be)
	}
	if !errors.Is(marked, base) {
		t.Fatal("errors.Is 应穿透包装命中原错误")
	}
	var ns *notSentError
	if !errors.As(marked, &ns) {
		t.Fatal("errors.As 应能取出 notSentError")
	}
	if again := MarkRequestNotSent(marked); again != marked {
		t.Fatalf("重复标记应幂等返回原值，得到 %v", again)
	}
	if got := MarkRequestNotSent(nil); got != nil {
		t.Fatalf("MarkRequestNotSent(nil) 应返回 nil，得到 %v", got)
	}
}
