package agentkit

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 错误类别，同时也是 error 事件里的 code。
const (
	ErrCatModel       = "model"        // 模型服务错误（网络、上游异常、流中断）
	ErrCatCanceled    = "canceled"     // 上下文取消
	ErrCatTimeout     = "timeout"      // 模型服务响应超时
	ErrCatToolTimeout = "tool_timeout" // 工具执行超时
)

// RunError 是带类别与用户可读中文说明的错误。Category 供上层归类与发
// error 事件使用；Message 不含密钥与上游原始报文，可以直接展示给用户。
type RunError struct {
	Category string
	Message  string
	err      error // 底层原因，只用于日志排查，不出现在 Message 里
}

// Error 只返回用户可读的中文说明。底层原因经 Unwrap / Detail 获取，
// 拼进 Error() 会随日志与外发事件泄露上游原始报文。
func (e *RunError) Error() string { return e.Message }

// Detail 返回底层原因的文本，仅供日志排查。
func (e *RunError) Detail() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

// Unwrap 暴露底层原因，供 errors.Is / errors.As 链式判断。
func (e *RunError) Unwrap() error { return e.err }

// Is 让同类别的 RunError 互相匹配，哨兵错误可以用 errors.Is 判断类别。
func (e *RunError) Is(target error) bool {
	t, ok := target.(*RunError)
	return ok && t != nil && t.Category == e.Category
}

// 哨兵错误：按类别匹配，不携带具体原因。
var (
	ErrModelService = &RunError{Category: ErrCatModel, Message: "模型服务出现错误，请稍后再试"}
	ErrCanceled     = &RunError{Category: ErrCatCanceled, Message: "生成已取消"}
	ErrTimeout      = &RunError{Category: ErrCatTimeout, Message: "模型服务响应超时，请稍后再试"}
	ErrToolTimeout  = &RunError{Category: ErrCatToolTimeout, Message: "工具执行超时，请稍后再试"}
)

// classifyModelError 把一次模型调用的失败归入类别，并生成用户可读的中文说明。
// 流内错误事件的 Message 来自网关的固定中文说明（上游原文只进网关日志细节），
// 这里按类别归类后透传，不再把任何上游原文放进 Message。
func classifyModelError(err error, se *llmtypes.StreamError) *RunError {
	if se != nil {
		cat := se.Code
		if cat == "" {
			cat = ErrCatModel
		}
		msg := se.Message
		if msg == "" {
			msg = ErrModelService.Message
		}
		return &RunError{Category: cat, Message: msg, err: errors.New("模型流返回错误事件")}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return &RunError{Category: ErrCatCanceled, Message: ErrCanceled.Message, err: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &RunError{Category: ErrCatTimeout, Message: ErrTimeout.Message, err: err}
	default:
		return &RunError{Category: ErrCatModel, Message: ErrModelService.Message, err: err}
	}
}
