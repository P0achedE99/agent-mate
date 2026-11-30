package sse

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newWriter(t *testing.T) (*gin.Context, *httptest.ResponseRecorder, *Writer) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	return c, w, New(c)
}

func TestHeaders(t *testing.T) {
	c, w, _ := newWriter(t)
	h := w.Header()
	if got := h.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("Content-Type=%q", got)
	}
	if h.Get("Cache-Control") != "no-cache" || h.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("SSE 响应头不对: %v", h)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("应立即写出 200，得到 %d", w.Code)
	}
	_ = c
}

func TestEventAndHeartbeat(t *testing.T) {
	_, w, sw := newWriter(t)
	if err := sw.Event("message.delta", gin.H{"text": "你好"}); err != nil {
		t.Fatalf("写事件失败: %v", err)
	}
	if err := sw.Heartbeat(); err != nil {
		t.Fatalf("写心跳失败: %v", err)
	}
	body := w.Body.String()
	if !strings.Contains(body, "event: message.delta\ndata: {\"text\":\"你好\"}\n\n") {
		t.Fatalf("事件帧格式不对: %q", body)
	}
	if !strings.Contains(body, ": heartbeat\n\n") {
		t.Fatalf("心跳帧缺失: %q", body)
	}
}

func TestClientDisconnect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/stream", nil)
	ctx, cancel := context.WithCancel(req.Context())
	c.Request = req.WithContext(ctx)
	sw := New(c)

	if sw.ClientGoneErr() != nil {
		t.Fatal("未断开时不应报错")
	}
	cancel()
	select {
	case <-sw.ClientGone():
	default:
		t.Fatal("取消后 ClientGone 应可读")
	}
	if err := sw.Event("x", 1); err == nil {
		t.Fatal("断开后写事件应返回错误")
	}
}

func TestMarshalFailure(t *testing.T) {
	_, _, sw := newWriter(t)
	if err := sw.Event("bad", make(chan int)); err == nil {
		t.Fatal("不可序列化数据应报错")
	}
}

func TestEventWithID(t *testing.T) {
	_, w, sw := newWriter(t)
	if err := sw.EventWithID(42, "message.delta", gin.H{"delta": "你好"}); err != nil {
		t.Fatalf("写带 ID 事件失败: %v", err)
	}
	body := w.Body.String()
	want := "id: 42\nevent: message.delta\ndata: {\"delta\":\"你好\"}\n\n"
	if !strings.Contains(body, want) {
		t.Fatalf("带 ID 的事件帧格式不对: %q", body)
	}
	// id 行必须在 event 行之前（标准 SSE 顺序）
	if strings.Index(body, "id: 42") > strings.Index(body, "event: message.delta") {
		t.Fatalf("id 行应先于 event 行: %q", body)
	}
	// ID 递增的多条事件各自成帧
	if err := sw.EventWithID(43, "ping", gin.H{}); err != nil {
		t.Fatalf("写第二条失败: %v", err)
	}
	if !strings.Contains(w.Body.String(), "id: 43\nevent: ping\ndata: {}\n\n") {
		t.Fatalf("第二条帧格式不对: %q", w.Body.String())
	}
	if _, _, sw2 := newWriter(t); sw2 == nil {
		t.Fatal("writer 构造不应失败")
	}
}
