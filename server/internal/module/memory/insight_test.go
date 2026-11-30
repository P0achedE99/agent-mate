// insight_test.go 覆盖熟悉度的只读统计：PoolCounts 按池分离计数、
// ProfileReady 的「存在且非空」判定。
package memory

import (
	"context"
	"testing"
)

// TestPoolCounts 分池计数：独立池只数该智能体的，全局池只数 agent_id 为空
// 的；归档与禁用的条目不计（CountsByType 同一口径）。
func TestPoolCounts(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	ctx := context.Background()
	userID := "01960000-0000-7000-8000-0000000000a1"
	agentID := "01960000-0000-7000-8000-0000000000b1"

	mk := func(id string, agent *string, status string) {
		// ContentHash 必须互不相同：假仓储按 (用户, 池, 内容哈希) 拦重
		_ = st.Create(ctx, &Memory{ID: id, UserID: userID, AgentID: agent, Type: TypePreference, Content: "内容 " + id, ContentHash: "hash-" + id, Status: status})
	}
	mk("m-own-1", &agentID, StatusActive)
	mk("m-own-2", &agentID, StatusActive)
	mk("m-own-archived", &agentID, StatusArchived)
	mk("m-global-1", nil, StatusActive)
	mk("m-global-2", nil, StatusActive)
	mk("m-global-3", nil, StatusActive)

	own, shared, err := svc.PoolCounts(ctx, userID, agentID)
	if err != nil {
		t.Fatalf("PoolCounts 失败: %v", err)
	}
	if own != 2 {
		t.Fatalf("独立池应计 2 条（归档不计），得到 %d", own)
	}
	if shared != 3 {
		t.Fatalf("全局池应计 3 条，得到 %d", shared)
	}

	// 换个智能体：独立池为 0，全局池不受影响
	other := "01960000-0000-7000-8000-0000000000b2"
	own, shared, err = svc.PoolCounts(ctx, userID, other)
	if err != nil {
		t.Fatalf("PoolCounts 失败: %v", err)
	}
	if own != 0 || shared != 3 {
		t.Fatalf("其他智能体应 own=0 shared=3，得到 %d/%d", own, shared)
	}
}

// TestProfileReady 「存在且非空」判定：无画像、空正文、纯空白都算没有；
// 有正文才算就绪。
func TestProfileReady(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	ctx := context.Background()
	userID := "01960000-0000-7000-8000-0000000000a2"

	// 无画像
	ready, err := svc.ProfileReady(ctx, userID)
	if err != nil || ready {
		t.Fatalf("无画像应 (false, nil)，得到 (%v, %v)", ready, err)
	}

	// 空正文与纯空白都不算就绪
	for _, content := range []string{"", "   \n  "} {
		_ = st.UpsertProfile(ctx, &UserProfile{UserID: userID, Content: content})
		ready, err = svc.ProfileReady(ctx, userID)
		if err != nil || ready {
			t.Fatalf("空白画像 %q 应不算就绪，得到 (%v, %v)", content, ready, err)
		}
	}

	// 有正文才算就绪
	_ = st.UpsertProfile(ctx, &UserProfile{UserID: userID, Content: "用户是后端工程师，偏好简洁回复"})
	ready, err = svc.ProfileReady(ctx, userID)
	if err != nil || !ready {
		t.Fatalf("有正文应就绪，得到 (%v, %v)", ready, err)
	}
}
