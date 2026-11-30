package httpx

// drain_test.go：请求体吸收的字节上限、跳过条件与截止设置（假 writer）。
// 真实 TCP 上的端到端行为（延迟请求体、卡住的客户端、keep-alive 复用）
// 在 internal/pkg/resp 的 drain_int_test.go。

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// deadlineRecorder 记录 SetReadDeadline 调用；fail 为真时模拟不支持截止
// 的底层连接（如部分 HTTP/2 场景）。
type deadlineRecorder struct {
	http.ResponseWriter
	deadlines []time.Time
	fail      bool
}

func (w *deadlineRecorder) SetReadDeadline(t time.Time) error {
	if w.fail {
		return errors.New("不支持设置读截止")
	}
	w.deadlines = append(w.deadlines, t)
	return nil
}

// countingBody 统计被读取的字节数，用于断言吸收上限。
type countingBody struct {
	r io.Reader
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n += int64(k)
	return k, err
}

func newDrainRequest(method string, body io.Reader, contentLength int64) *http.Request {
	r, err := http.NewRequest(method, "/x", body)
	if err != nil {
		panic(err)
	}
	r.ContentLength = contentLength
	return r
}

func TestDiscardRequestBodyReadsAndCounts(t *testing.T) {
	// 小请求体：全部吸收
	cb := &countingBody{r: stringReader("0123456789")}
	w := &deadlineRecorder{}
	if n := DiscardRequestBody(w, newDrainRequest(http.MethodPost, cb, 10)); n != 10 {
		t.Fatalf("小请求体应全部吸收: %d", n)
	}
	if cb.n != 10 {
		t.Fatalf("应实际读到请求体: %d", cb.n)
	}
	if len(w.deadlines) != 1 || w.deadlines[0].IsZero() {
		t.Fatalf("应设置一次非零读截止: %v", w.deadlines)
	}
	if d := time.Until(w.deadlines[0]); d <= 0 || d > DrainWindow+time.Second {
		t.Fatalf("读截止应约为 now+%v: %v", DrainWindow, w.deadlines[0])
	}

	// 大请求体：读到上限即停，不整读
	big := make([]byte, MaxDrainBytes+4096)
	cb = &countingBody{r: bytes.NewReader(big)}
	w = &deadlineRecorder{}
	if n := DiscardRequestBody(w, newDrainRequest(http.MethodPost, cb, int64(len(big)))); n != MaxDrainBytes {
		t.Fatalf("吸收应在 %d 字节处停止: %d", MaxDrainBytes, n)
	}
	if cb.n != MaxDrainBytes {
		t.Fatalf("底层读取不应超过上限: %d", cb.n)
	}
}

// TestDiscardRequestBodySkipsExpectContinue 带 Expect: 100-continue 的请求
// 不吸收：读了就会先向连接写出 100 Continue，把「等服务端裁决才发体」的
// 客户端拖进上传；net/http 对未读体自然按 closeAfterReply 收尾，响应照样
// 完整送达（真实 TCP 上的端到端断言在 resp 的 drain_int_test.go）。
func TestDiscardRequestBodySkipsExpectContinue(t *testing.T) {
	for _, v := range []string{"100-continue", "100-Continue", "  100-CONTINUE  "} {
		cb := &countingBody{r: stringReader("0123456789")}
		w := &deadlineRecorder{}
		req := newDrainRequest(http.MethodPost, cb, 10)
		req.Header.Set("Expect", v)
		if n := DiscardRequestBody(w, req); n != 0 {
			t.Fatalf("Expect=%q 不该吸收，得到 %d 字节", v, n)
		}
		if cb.n != 0 {
			t.Fatalf("Expect=%q 请求体不应被读取: %d", v, cb.n)
		}
		if len(w.deadlines) != 0 {
			t.Fatalf("Expect=%q 不该设置读截止: %v", v, w.deadlines)
		}
	}
	// 其它 Expect 值不命中，照常吸收
	cb := &countingBody{r: stringReader("0123456789")}
	w := &deadlineRecorder{}
	req := newDrainRequest(http.MethodPost, cb, 10)
	req.Header.Set("Expect", "other-expectation")
	if n := DiscardRequestBody(w, req); n != 10 {
		t.Fatalf("非 100-continue 的 Expect 不该跳过吸收: %d", n)
	}
}

// stringReader 造一个按原样返回字符串字节的 Reader。
func stringReader(s string) io.Reader { return strings.NewReader(s) }

// TestDiscardRequestBodySkips 不该吸收的请求：方法无请求体、Content-Length
// 为 0、请求或请求体为 nil——不设截止、不读字节。
func TestDiscardRequestBodySkips(t *testing.T) {
	cases := []struct {
		name string
		req  *http.Request
	}{
		{"nil请求", nil},
		{"GET带请求体", newDrainRequest(http.MethodGet, stringReader("x"), 1)},
		{"HEAD带请求体", newDrainRequest(http.MethodHead, stringReader("x"), 1)},
		{"OPTIONS带请求体", newDrainRequest(http.MethodOptions, stringReader("x"), 1)},
		{"POST无请求体", newDrainRequest(http.MethodPost, nil, 0)},
		{"POST请求体为nil", func() *http.Request {
			r := newDrainRequest(http.MethodPost, nil, 0)
			r.Body = nil
			return r
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &deadlineRecorder{}
			if n := DiscardRequestBody(w, tc.req); n != 0 {
				t.Fatalf("不该吸收，得到 %d 字节", n)
			}
			if len(w.deadlines) != 0 {
				t.Fatalf("不该设置读截止: %v", w.deadlines)
			}
		})
	}
}

// TestDiscardRequestBodyWithoutDeadlineSupport 底层不支持设置读截止时整体
// 不吸收（避免无截止的读取引入无界阻塞），请求体保持原样。
func TestDiscardRequestBodyWithoutDeadlineSupport(t *testing.T) {
	cb := &countingBody{r: stringReader("0123456789")}
	w := &deadlineRecorder{fail: true}
	if n := DiscardRequestBody(w, newDrainRequest(http.MethodPost, cb, 10)); n != 0 {
		t.Fatalf("不支持截止时不应吸收: %d", n)
	}
	if cb.n != 0 {
		t.Fatalf("请求体不应被读取: %d", cb.n)
	}
}

// deadlineWriter 包住 gin 的测试 writer 并支持读截止：http.NewResponseController
// 按 SetReadDeadline 方法探测，gin 的 ResponseRecorder 没有这个方法。
type deadlineWriter struct {
	gin.ResponseWriter
	deadlines []time.Time
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

// TestDrainRequestBodyOnceIdempotent 同一请求只吸收一次：先到的一方吸收并
// 打标记，后到的一方（DrainAfterResponse 兜底中间件）见标记跳过——每次
// 吸收都会把读截止重设成新的窗口，不幂等时卡住的客户端要等两个窗口、
// 上限内的请求体被读两遍（resp 的 drain_int_test.go 有同款端到端断言）。
func TestDrainRequestBodyOnceIdempotent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	total := int64(MaxDrainBytes + 1024)
	cb := &countingBody{r: bytes.NewReader(make([]byte, total))}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	w := &deadlineWriter{ResponseWriter: c.Writer}
	c.Writer = w
	c.Request = newDrainRequest(http.MethodPost, cb, total)

	if n := DrainRequestBodyOnce(c); n != MaxDrainBytes {
		t.Fatalf("第一次应吸收到上限: %d", n)
	}
	if cb.n != MaxDrainBytes {
		t.Fatalf("第一次应实际读到底层: %d", cb.n)
	}
	if !BodyDrained(c) {
		t.Fatal("吸收后应打上标记")
	}
	if n := DrainRequestBodyOnce(c); n != 0 || cb.n != MaxDrainBytes {
		t.Fatalf("第二次应见标记跳过: n=%d 累计读取=%d", n, cb.n)
	}
	if len(w.deadlines) != 1 {
		t.Fatalf("读截止只应设置一次: %v", w.deadlines)
	}
}
