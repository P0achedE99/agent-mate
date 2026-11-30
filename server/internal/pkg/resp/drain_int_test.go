package resp

// drain_int_test.go：原始 TCP 套接字复现「先发请求头、延迟再发请求体」
// 场景——早退响应（401/429）必须完整送达客户端，而不是被晚到请求体引发
// 的连接重置吞掉。用 httptest 的真实监听套接字（不是内存 Recorder），
// 请求体经服务端计数包装断言大请求体不被整读；keep-alive 复用不被残留
// 的读截止破坏。
//
// 平台前提：这组回归最初只在 Windows 上稳定复现（客户端收到 RST 后丢弃
// 已排队的响应，Linux 的 RST 语义下响应多半能抢在关闭前送达）。也就是说
// 在 Linux 上即使吸收逻辑坏了，这些用例也可能照常通过——它们钉住的是
// 「吸收存在时行为不回退」，不是「吸收缺失时必失败」。

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
)

// countingBody 服务端包装请求体，统计被读取的字节数（原子，测试协程读取）。
type countingBody struct {
	r io.ReadCloser
	n atomic.Int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n.Add(int64(k))
	return k, err
}

func (c *countingBody) Close() error { return c.r.Close() }

// newEarlyExitServer 起一个真实 HTTP 服务：POST /secure 立即以 be 早退
// （模拟鉴权 401 / 限流 429 的早退路径）。countBody 为真时请求体经计数
// 包装，返回的计数器反映服务端累计读取的字节数。
func newEarlyExitServer(t *testing.T, be *errs.Error, countBody bool) (*httptest.Server, *atomic.Int64) {
	return newEarlyExitServerOpts(t, be, countBody, false)
}

// newEarlyExitServerWithDrainMW 与 newEarlyExitServer 相同，但额外挂上
// httpx.DrainAfterResponse 兜底中间件（生产装配的形态）：验证 Fail 与
// 中间件对同一请求只吸收一次。
func newEarlyExitServerWithDrainMW(t *testing.T, be *errs.Error, countBody bool) (*httptest.Server, *atomic.Int64) {
	return newEarlyExitServerOpts(t, be, countBody, true)
}

func newEarlyExitServerOpts(t *testing.T, be *errs.Error, countBody, drainMW bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if drainMW {
		r.Use(httpx.DrainAfterResponse())
	}
	var counter *atomic.Int64
	if countBody {
		counter = &atomic.Int64{}
		r.Use(func(c *gin.Context) {
			if c.Request.Body != nil {
				cb := &countingBody{r: c.Request.Body}
				c.Request.Body = cb
				defer func() { counter.Store(cb.n.Load()) }()
			}
			c.Next()
		})
	}
	r.POST("/secure", func(c *gin.Context) {
		AbortErr(c, be)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, counter
}

// dialRaw 用原始 TCP 套接字发送现成的请求头，返回连接供调用方继续发请求
// 体或直接读响应。
func dialRaw(t *testing.T, addr, head string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatalf("写请求头失败: %v", err)
	}
	return conn
}

// rawConnect 用原始 TCP 套接字发请求头（声明 declaredLen 的请求体长度），
// 返回连接供调用方继续发请求体或直接读响应。
func rawConnect(t *testing.T, addr string, declaredLen int) net.Conn {
	t.Helper()
	head := fmt.Sprintf("POST /secure HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"+
		"Content-Length: %d\r\nConnection: close\r\n\r\n", addr, declaredLen)
	return dialRaw(t, addr, head)
}

// rawConnectExpect 与 rawConnect 相同，但多带 Expect: 100-continue：
// curl（体大于 1 KiB 时）与 .NET HttpClient / PowerShell 默认的行为，
// 客户端在收到服务端裁决前不发请求体。
func rawConnectExpect(t *testing.T, addr string, declaredLen int) net.Conn {
	t.Helper()
	head := fmt.Sprintf("POST /secure HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"+
		"Expect: 100-continue\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", addr, declaredLen)
	return dialRaw(t, addr, head)
}

// rawDelayedBody 用原始 TCP 套接字发请求：先发请求头，delay 后发请求体
// （body 为 nil 时声明 0 长度、不发体），然后把响应读到连接结束
// （Connection: close 保证服务器回完就关）。返回读到的原始响应；读失败
// （如被重置）返回错误。
func rawDelayedBody(t *testing.T, addr string, body []byte, delay time.Duration) ([]byte, error) {
	t.Helper()
	declaredLen := 0
	if body != nil {
		declaredLen = len(body)
	}
	conn := rawConnect(t, addr, declaredLen)
	if body != nil {
		time.Sleep(delay)
		if _, err := conn.Write(body); err != nil {
			t.Logf("写请求体失败（可能被重置）: %v", err)
		}
	}
	return io.ReadAll(conn)
}

// assertEnvelope 断言原始响应是完整的统一错误包：状态行、分隔符、JSON 体
// 逐段齐备（连接重置丢响应时 ReadAll 会报错，到不了这里）。
func assertEnvelope(t *testing.T, raw []byte, wantStatus string, wantCode float64) {
	t.Helper()
	s := string(raw)
	head, body, ok := strings.Cut(s, "\r\n\r\n")
	if !ok {
		t.Fatalf("响应缺分隔符: %q", s)
	}
	if !strings.HasPrefix(head, wantStatus) {
		t.Fatalf("状态行应为 %s: %q", wantStatus, head)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("响应体不是合法 JSON: %v, body=%q", err, body)
	}
	if m["code"] != wantCode {
		t.Fatalf("业务码应为 %v: %v", wantCode, m["code"])
	}
}

func TestFailDelayedBodyStillReceives401(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	body := strings.Repeat("a", 64<<10) // 64 KiB：超一次写缓冲，模拟仍在途的请求体
	raw, err := rawDelayedBody(t, srv.Listener.Addr().String(), []byte(body), 80*time.Millisecond)
	if err != nil {
		t.Fatalf("应读到完整 401 响应（连接被重置说明早退路径没吸收请求体）: %v", err)
	}
	assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
}

func TestFailDelayedBodyStillReceives429(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrRateLimited, false)
	body := strings.Repeat("b", 32<<10)
	raw, err := rawDelayedBody(t, srv.Listener.Addr().String(), []byte(body), 80*time.Millisecond)
	if err != nil {
		t.Fatalf("应读到完整 429 响应: %v", err)
	}
	assertEnvelope(t, raw, "HTTP/1.1 429 Too Many Requests", float64(errs.CodeRateLimited))
}

// TestFailStalledClientStillReceivesResponse 客户端声明了请求体但迟迟不发：
// 吸收的读取截止（DrainWindow）保证响应不被无限拖住（httptest 服务器没有
// 全局 ReadTimeout，没有截止时本用例会一直挂到客户端读超时）。用例耗时
// 至少一个 DrainWindow——这是截止在真实连接上生效的证据；同时有上限断言：
// 只允许一个吸收窗口，同一请求被吸收两次（每次都重设读截止）会拖到约
// 两个窗口，上限断言会抓到。
func TestFailStalledClientStillReceivesResponse(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	// 只发请求头（声明 1 KiB 请求体），永不发请求体
	conn := rawConnect(t, srv.Listener.Addr().String(), 1024)
	start := time.Now()
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("卡住的客户端也应在截止后收到响应: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < httpx.DrainWindow {
		t.Fatalf("响应来得太快（%v），截止没有真实生效", elapsed)
	}
	if elapsed > httpx.DrainWindow+time.Second {
		t.Fatalf("响应拖了 %v，超过单个吸收窗口 + 1s（疑似被吸收了两次）", elapsed)
	}
	assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
}

// TestFailExpectContinueLargeBodyNo100 带 Expect: 100-continue、声明 2 MiB
// 请求体的未登录 POST：客户端按协议等裁决、不发体。服务端不得为吸收而读
// 体（读了会先写 100 Continue，主动把客户端拖进上传，读完再关连接只给
// 客户端留下一次重置），应直接给出完整 401 信封，且全程不出现 100。
func TestFailExpectContinueLargeBodyNo100(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	conn := rawConnectExpect(t, srv.Listener.Addr().String(), 2<<20)
	start := time.Now()
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("应读到完整 401 响应（被要求上传或连接重置都算回归）: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= httpx.DrainWindow {
		t.Fatalf("Expect 请求不应等待吸收窗口: %v", elapsed)
	}
	if strings.Contains(string(raw), "100 Continue") || strings.Contains(string(raw), "HTTP/1.1 100") {
		t.Fatalf("不得发送 100 Continue: %q", string(raw[:min(len(raw), 200)]))
	}
	assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
}

// TestFailExpectContinueSmallBodyNo100 小请求体 + Expect: 100-continue：
// 同样不得触发 100（吸收对 Expect 请求整体禁用，与体大小无关）。
func TestFailExpectContinueSmallBodyNo100(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	conn := rawConnectExpect(t, srv.Listener.Addr().String(), 256)
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("小请求体的 Expect 请求也应直接收到 401: %v", err)
	}
	if strings.Contains(string(raw), "100 Continue") || strings.Contains(string(raw), "HTTP/1.1 100") {
		t.Fatalf("不得发送 100 Continue: %q", string(raw[:min(len(raw), 200)]))
	}
	assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
}

// TestFailWithDrainMiddlewareSingleDrain 生产装配的形态（resp.Fail 之外还
// 挂了 httpx.DrainAfterResponse 兜底中间件）：同一请求只吸收一次——只等
// 一个窗口、只读一份上限。双重吸收时每次都会把读截止重设成新窗口，卡住
// 的客户端要等约两个窗口；上限内的请求体会被读两遍。
func TestFailWithDrainMiddlewareSingleDrain(t *testing.T) {
	t.Run("只等一个窗口", func(t *testing.T) {
		srv, _ := newEarlyExitServerWithDrainMW(t, errs.ErrUnauthorized, false)
		conn := rawConnect(t, srv.Listener.Addr().String(), 1024) // 只发头，永不发体
		start := time.Now()
		raw, err := io.ReadAll(conn)
		if err != nil {
			t.Fatalf("卡住的客户端也应在截止后收到响应: %v", err)
		}
		elapsed := time.Since(start)
		if elapsed < httpx.DrainWindow {
			t.Fatalf("响应来得太快（%v），截止没有真实生效", elapsed)
		}
		if elapsed > httpx.DrainWindow+time.Second {
			t.Fatalf("挂了兜底中间件后响应拖了 %v（单窗口应 ≤ %v + 1s）", elapsed, httpx.DrainWindow)
		}
		assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
	})

	t.Run("只读一份上限", func(t *testing.T) {
		srv, counter := newEarlyExitServerWithDrainMW(t, errs.ErrUnauthorized, true)
		body := make([]byte, 600<<10) // 600 KiB：上限（256 KiB）之上、两份上限（512 KiB）之下
		raw, err := rawDelayedBody(t, srv.Listener.Addr().String(), body, 80*time.Millisecond)
		if err == nil {
			assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
		} else {
			t.Logf("尾部请求体引发的重置（预期内），响应可能已送达: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && counter.Load() == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		got := counter.Load()
		// 一份上限 + 缓冲余量；双重吸收会读约两份上限（512 KiB），必超此界
		if got > int64(httpx.MaxDrainBytes)+64<<10 {
			t.Fatalf("同一请求不应被吸收两次: 读取 %d / 上限 %d", got, httpx.MaxDrainBytes)
		}
	})
}

// TestFailOversizeBodyNotFullyRead 超过吸收上限的大请求体：读够上限就停、
// 照常响应——服务端累计读取量必须远小于请求体体积（不整读），大文件
// 上传不会被全部吞进来。本用例只钉住「不整读」这一条；响应能否完整送达
// 由上面的延迟请求体用例覆盖（这里停止读取后的关闭在部分平台会产生重置）。
func TestFailOversizeBodyNotFullyRead(t *testing.T) {
	srv, counter := newEarlyExitServer(t, errs.ErrUnauthorized, true)
	body := make([]byte, 2<<20) // 2 MiB，远超 MaxDrainBytes（256 KiB）
	raw, err := rawDelayedBody(t, srv.Listener.Addr().String(), body, 80*time.Millisecond)
	// 响应可能因服务器在远超上限处停止读取、关闭连接产生重置而读不到——
	// 这是「不整读」的预期代价；能读到就必须是完整的 401。
	if err == nil {
		assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
	} else {
		t.Logf("超限请求体下响应读取失败（预期内的连接重置）: %v", err)
	}
	// 等服务器侧收尾吸收结束后再核对计数
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && counter.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	got := counter.Load()
	if got >= int64(len(body)) {
		t.Fatalf("大请求体不应被整读: 读取 %d / 总量 %d", got, len(body))
	}
	// 上限之内：吸收上限 + 服务器自身收尾吸收（256 KiB）+ 缓冲余量
	if got > int64(httpx.MaxDrainBytes)+256<<10+64<<10 {
		t.Fatalf("读取量应止步于吸收上限附近: %d", got)
	}
}

// TestFailNoBodyImmediateResponse 无请求体（Content-Length: 0）：行为不变，
// 立即收到完整 401。
func TestFailNoBodyImmediateResponse(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	raw, err := rawDelayedBody(t, srv.Listener.Addr().String(), nil, 0)
	if err != nil {
		t.Fatalf("无请求体应立即收到响应: %v", err)
	}
	assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
}

// TestKeepAliveReusableAfterDrain 吸收设置了读截止后，keep-alive 连接的
// 下一个请求必须照常工作（服务器在每个请求开始时会重设读截止，残留值
// 不掐断复用）。
func TestKeepAliveReusableAfterDrain(t *testing.T) {
	srv, _ := newEarlyExitServer(t, errs.ErrUnauthorized, false)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	readResponse := func(t *testing.T) []byte {
		t.Helper()
		// 读到响应头结束，再按 Content-Length 补齐响应体
		raw := make([]byte, 0, 4096)
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			raw = append(raw, buf[:n]...)
			if err != nil {
				t.Fatalf("读响应失败: %v", err)
			}
			if i := strings.Index(string(raw), "\r\n\r\n"); i >= 0 {
				bodyLen := 0
				for _, line := range strings.Split(string(raw[:i]), "\r\n") {
					if kv := strings.SplitN(line, ":", 2); len(kv) == 2 &&
						strings.EqualFold(strings.TrimSpace(kv[0]), "Content-Length") {
						_, _ = fmt.Sscanf(strings.TrimSpace(kv[1]), "%d", &bodyLen)
					}
				}
				total := i + 4 + bodyLen
				if len(raw) >= total {
					return raw[:total]
				}
			}
		}
	}

	for i := 0; i < 2; i++ {
		// 两次请求都带延迟请求体（走吸收路径）；第一次响应后原连接复用
		head := fmt.Sprintf("POST /secure HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\n"+
			"Content-Length: %d\r\n\r\n", 1024)
		if _, err := conn.Write([]byte(head)); err != nil {
			t.Fatalf("第 %d 次写请求头失败: %v", i+1, err)
		}
		time.Sleep(80 * time.Millisecond)
		if _, err := conn.Write(make([]byte, 1024)); err != nil {
			t.Fatalf("第 %d 次写请求体失败: %v", i+1, err)
		}
		raw := readResponse(t)
		assertEnvelope(t, raw, "HTTP/1.1 401 Unauthorized", float64(errs.CodeUnauthorized))
		// 两次请求之间停顿超过吸收截止（DrainWindow）：残留的过期截止
		// 不得影响复用连接上的下一个请求
		if i == 0 {
			time.Sleep(httpx.DrainWindow + 300*time.Millisecond)
		}
	}
}
