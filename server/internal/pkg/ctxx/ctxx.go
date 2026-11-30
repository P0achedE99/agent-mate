// Package ctxx 从 context 取用户 ID、设备 ID 与请求 ID，避免各处手写魔法 key。
// ID 一律是字符串形式的 UUID（见 internal/pkg/idgen）。
package ctxx

import "context"

type key int

const (
	keyUserID key = iota
	keyDeviceID
	keyRequestID
	keySessionID
)

// WithUserID 把用户 ID 放进 context。
func WithUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, keyUserID, userID)
}

// UserID 取用户 ID；不存在返回 false。
func UserID(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(keyUserID).(string)
	return v, ok
}

// MustUserID 取用户 ID，取不到返回空串（用于日志等不强依赖场景）。
func MustUserID(ctx context.Context) string {
	v, _ := UserID(ctx)
	return v
}

// WithDeviceID 把设备 ID 放进 context。设备对应一次登录会话，
// 由认证中间件从访问令牌解析后注入。
func WithDeviceID(ctx context.Context, deviceID string) context.Context {
	return context.WithValue(ctx, keyDeviceID, deviceID)
}

// DeviceID 取设备 ID；不存在返回 false。
func DeviceID(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(keyDeviceID).(string)
	return v, ok
}

// MustDeviceID 取设备 ID，取不到返回空串。
func MustDeviceID(ctx context.Context) string {
	v, _ := DeviceID(ctx)
	return v
}

// WithRequestID 把请求 ID 放进 context。
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, keyRequestID, requestID)
}

// RequestID 取请求 ID；不存在返回空串。
func RequestID(ctx context.Context) string {
	v, _ := ctx.Value(keyRequestID).(string)
	return v
}

// WithSessionID 把会话 ID 放进 context（用量归属用）：对话主链路把会话
// ID 放进生成的运行 context，网关的用量观察者沿它把 session_id 落到
// usage_logs，会话费用摘要才能对普通对话聚合出数据。非对话场景不带。
func WithSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, keySessionID, sessionID)
}

// SessionID 取会话 ID；不存在返回空串。
func SessionID(ctx context.Context) string {
	v, _ := ctx.Value(keySessionID).(string)
	return v
}
