package app

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/httpx"
)

// upload_deadline_test.go：上传路由放宽读截止的行为测试（P2-1 回归钉）。
// 全局 http.Server.ReadTimeout 从请求开始计到请求体读完，慢速上传在 60 秒
// 内传不完 64 MiB 会被掐断；handler 入口经 httpx.ExtendReadDeadline 放宽后
// 同样的慢速请求应完整送达。用压缩的时间尺度（ReadTimeout 300ms、块间
// 150ms）保持测试快速，机制与生产一致：按请求延长连接读截止。
//
// 断言口径：掐断发生时服务端请求体被截断（客户端可能因先收到响应而不报
// 错，所以看服务端收到的字节数），放宽后收满全部字节。

// pacedBody 是分块慢放的请求体：每步放 step 字节、步间睡 delay，模拟慢速
// 上行链路。只实现 io.Reader（不带 ContentLength），走 chunked 传输——正是
// 没有网关整包缓冲兜底、会被全局 ReadTimeout 掐断的场景。
type pacedBody struct {
	data  []byte
	step  int
	delay time.Duration
	off   int
}

func (p *pacedBody) Read(b []byte) (int, error) {
	if p.off >= len(p.data) {
		return 0, io.EOF
	}
	if p.off > 0 {
		time.Sleep(p.delay)
	}
	end := p.off + p.step
	if end > len(p.data) {
		end = len(p.data)
	}
	n := copy(b, p.data[p.off:end])
	p.off += n
	return n, nil
}

const uploadTestBodyBytes = 320 << 10

func newUploadServer(t *testing.T, relax bool) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(bodyLimitMiddleware())
	r.POST("/api/v1/files", func(c *gin.Context) {
		if relax {
			_ = httpx.ExtendReadDeadline(c.Writer, 5*time.Second)
		}
		// 服务端报告实收字节数与读取是否完整：截断发生时实收 < 全量
		n, err := io.Copy(io.Discard, c.Request.Body)
		c.String(http.StatusOK, "%d %t", n, err == nil)
	})
	s := httptest.NewUnstartedServer(r)
	// 时间尺度：320 KB 分块慢放全程约 0.7-1.5s，大于 300ms 的 ReadTimeout；
	// 放宽窗口 5s 远大于全程，正反两向余量都充足
	s.Config.ReadTimeout = 300 * time.Millisecond
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func TestUploadReadDeadlineExtended(t *testing.T) {
	slowBody := func() *pacedBody {
		return &pacedBody{data: bytes.Repeat([]byte("x"), uploadTestBodyBytes), step: 64 << 10, delay: 150 * time.Millisecond}
	}
	parse := func(body string) (int64, bool) {
		parts := strings.Fields(body)
		if len(parts) != 2 {
			t.Fatalf("响应格式不对: %q", body)
		}
		n, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			t.Fatalf("实收字节数解析失败: %q", body)
		}
		return n, parts[1] == "true"
	}

	// 未放宽：请求体在 ReadTimeout 处被截断，服务端收不满全量
	noRelax := newUploadServer(t, false)
	resp, err := http.Post(noRelax.URL+"/api/v1/files", "application/octet-stream", slowBody())
	if err != nil {
		t.Fatalf("请求失败（应看到截断而非传输层失败）: %v", err)
	}
	var b strings.Builder
	_, _ = io.Copy(&b, resp.Body)
	_ = resp.Body.Close()
	n, complete := parse(b.String())
	if complete || n >= uploadTestBodyBytes {
		t.Fatalf("未放宽读截止时慢速上传应被截断，实收 %d 字节 complete=%v", n, complete)
	}

	// 放宽后：同样的慢速上传完整送达
	relax := newUploadServer(t, true)
	resp, err = http.Post(relax.URL+"/api/v1/files", "application/octet-stream", slowBody())
	if err != nil {
		t.Fatalf("放宽读截止后慢速上传应成功: %v", err)
	}
	b.Reset()
	_, _ = io.Copy(&b, resp.Body)
	_ = resp.Body.Close()
	n, complete = parse(b.String())
	if !complete || n != uploadTestBodyBytes {
		t.Fatalf("放宽读截止后慢速上传应完整送达，实收 %d/%d complete=%v", n, uploadTestBodyBytes, complete)
	}
}
