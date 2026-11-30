// Package sse 提供 Gin 下的 SSE 写入器：事件名 + JSON 数据、心跳、客户端断开感知。
package sse

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

// Writer 封装一条 SSE 响应。并发安全：流式回复与心跳可能来自不同 goroutine。
type Writer struct {
	ctx *gin.Context
	mu  sync.Mutex
}

// New 设置 SSE 必需的响应头并立即刷出头。
// X-Accel-Buffering: no 让 nginx 对本响应关闭缓冲，流式输出逐块到达。
func New(c *gin.Context) *Writer {
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	return &Writer{ctx: c}
}

// ClientGone 返回客户端断开通知的 channel，可放进 select 监听。
func (w *Writer) ClientGone() <-chan struct{} {
	return w.ctx.Request.Context().Done()
}

// ClientGoneErr 客户端断开时返回非 nil error。
func (w *Writer) ClientGoneErr() error {
	return w.ctx.Request.Context().Err()
}

// Event 写一条带事件名的 JSON 数据帧。
func (w *Writer) Event(name string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("SSE 数据序列化失败: %w", err)
	}
	return w.frame("event: " + name + "\ndata: " + string(data) + "\n\n")
}

// EventWithID 写一条带 id 行的事件帧（标准 SSE 格式：id、event、data 各占一行）。
// id 供客户端作为 Last-Event-ID 回传，实现断线续传。
func (w *Writer) EventWithID(id uint64, name string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("SSE 数据序列化失败: %w", err)
	}
	return w.frame(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", id, name, data))
}

// Heartbeat 写一条注释帧，用于保活中间层连接。
func (w *Writer) Heartbeat() error {
	return w.frame(": heartbeat\n\n")
}

// frame 原子写入一帧并 flush。
func (w *Writer) frame(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ClientGoneErr(); err != nil {
		return fmt.Errorf("客户端已断开: %w", err)
	}
	if _, err := w.ctx.Writer.WriteString(s); err != nil {
		return err
	}
	flusher, ok := w.ctx.Writer.(http.Flusher)
	if !ok {
		return fmt.Errorf("响应写入器不支持 flush")
	}
	flusher.Flush()
	return nil
}
