// Package errs 定义业务错误：业务码、给用户看的中文信息、HTTP 状态映射。
// 内部日志可以带细节，但返回给用户的信息里不允许出现密钥或堆栈。
package errs

import (
	"errors"
	"fmt"
	"net/http"
)

// 业务码约定：0 成功；10000 起为通用错误段，业务模块从 11xxx 起自行分段。
const (
	CodeOK            = 0
	CodeInternal      = 10000
	CodeInvalidParams = 10001
	CodeUnauthorized  = 10002
	CodeForbidden     = 10003
	CodeNotFound      = 10004
	CodeConflict      = 10005
	CodeRateLimited   = 10006
	CodeServiceDirty  = 10007 // 依赖服务不可用
)

// Error 是唯一的业务错误类型。
type Error struct {
	Code    int    // 业务码
	HTTP    int    // HTTP 状态码
	UserMsg string // 给用户看的中文信息
	detail  string // 仅供日志的内部细节，不外发
	data    any    // 随响应包返回的附加数据（如 409 的引用计数），可空
}

func (e *Error) Error() string {
	// 内部细节不拼进 Error()：业务错误会被上层转成响应、回填给模型或当工具
	// 结果外发，带着细节就等于把内部信息外发了；细节只经 Detail() 进日志。
	return fmt.Sprintf("[%d] %s", e.Code, e.UserMsg)
}

// New 构造业务错误。
func New(code, httpStatus int, userMsg string) *Error {
	return &Error{Code: code, HTTP: httpStatus, UserMsg: userMsg}
}

// WithDetail 附带内部细节（只进日志，不返回给用户），返回新错误不影响原值。
func (e *Error) WithDetail(detail string) *Error {
	cp := *e
	cp.detail = detail
	return &cp
}

// Detail 返回内部细节（仅供日志），未设置时返回空串。
func (e *Error) Detail() string {
	return e.detail
}

// WithData 附带随响应包返回的附加数据（如 409 的引用计数、原因清单），
// 返回新错误不影响原值。resp 组装响应包时会把它放进统一结构的 data 字段。
func (e *Error) WithData(data any) *Error {
	cp := *e
	cp.data = data
	return &cp
}

// WithUserMsg 覆盖对外说明（UserMsg），返回新错误不影响原值。
// 用于把可对用户展示的原因（如字段级校验提示）提升为正式说明——
// 这类信息走 UserMsg 随响应外发；真正的内部细节照旧经 WithDetail 只进日志。
// 副本语义：哨兵错误不被污染（并发安全）。
func (e *Error) WithUserMsg(userMsg string) *Error {
	cp := *e
	cp.UserMsg = userMsg
	return &cp
}

// NewInvalidParams 构造带自定义对外说明的参数错误（业务码 10001、422）：
// 说明面向用户，应指明字段或原因、用中文、不含用户提交的值；
// 共享哨兵 ErrInvalidParams 不被污染。内部细节照旧经 WithDetail 只进日志。
func NewInvalidParams(userMsg string) *Error {
	return ErrInvalidParams.WithUserMsg(userMsg)
}

// Payload 返回错误携带的附加数据，无数据为 nil（resp 组装响应包用）。
func (e *Error) Payload() any { return e.data }

// NewConflict 构造携带附加数据的 409 冲突错误：资源被其他业务引用等场景，
// data 会按统一响应包结构原样返回给客户端（引用计数、原因清单等）。
func NewConflict(code int, userMsg string, data any) *Error {
	return &Error{Code: code, HTTP: http.StatusConflict, UserMsg: userMsg, data: data}
}

// 预定义的常用错误。调用方可用 WithDetail 补充内部细节。
var (
	ErrInternal      = New(CodeInternal, http.StatusInternalServerError, "服务开小差了，请稍后再试")
	ErrInvalidParams = New(CodeInvalidParams, http.StatusBadRequest, "请求参数不合法")
	ErrUnauthorized  = New(CodeUnauthorized, http.StatusUnauthorized, "请先登录")
	ErrForbidden     = New(CodeForbidden, http.StatusForbidden, "没有权限执行此操作")
	ErrNotFound      = New(CodeNotFound, http.StatusNotFound, "资源不存在")
	ErrConflict      = New(CodeConflict, http.StatusConflict, "资源状态冲突")
	ErrRateLimited   = New(CodeRateLimited, http.StatusTooManyRequests, "请求太频繁了，请稍后再试")
	ErrServiceDirty  = New(CodeServiceDirty, http.StatusServiceUnavailable, "服务暂时不可用，请稍后再试")
)

// From 把任意 error 归一为 *Error：已是业务错误则原样返回，未知错误按内部错误处理。
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var be *Error
	if errors.As(err, &be) {
		return be
	}
	return ErrInternal.WithDetail(err.Error())
}

// HTTPStatus 返回错误对应的 HTTP 状态码，未知错误按 500；nil 不是错误，
// 返回 0（与 From(nil) = nil 一致，调用方判 0 即知「没有错误」）。
func HTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	return From(err).HTTP
}
