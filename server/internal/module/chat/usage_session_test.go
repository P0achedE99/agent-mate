package chat

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/ctxx"
)

// usage_session_test.go：用量带会话 ID（主对话第二棒的顺手项）——运行
// context 的形状用例。会话 ID 随 runCtx 传给模型网关的用量观察者，观察者
// 落 usage_logs.session_id 后，会话费用摘要对普通对话才能聚合出 token 数；
// 观察者侧的落库在 providers 包的集成用例里对真库证明。

// TestGenRunContextCarriesSessionID 运行 context 带（按序的）用户 ID、请求
// ID 与会话 ID：会话 ID 即 conversationID（无头运行是归档会话 ID）。
func TestGenRunContextCarriesSessionID(t *testing.T) {
	ctx, cancel := genRunContext(context.Background(), time.Minute, testUserID, "req-1", testID(301))
	defer cancel()
	if got, ok := ctxx.UserID(ctx); !ok || got != testUserID {
		t.Fatalf("用户 ID 应在 context: %q %v", got, ok)
	}
	if got := ctxx.RequestID(ctx); got != "req-1" {
		t.Fatalf("请求 ID 应在 context: %q", got)
	}
	if got := ctxx.SessionID(ctx); got != testID(301) {
		t.Fatalf("会话 ID 应在 context: %q", got)
	}

	// 无请求 ID（老路径）：SessionID 照常带
	ctx2, cancel2 := genRunContext(context.Background(), time.Minute, testUserID, "", testID(302))
	defer cancel2()
	if got := ctxx.SessionID(ctx2); got != testID(302) {
		t.Fatalf("无请求 ID 时会话 ID 照常: %q", got)
	}
}
