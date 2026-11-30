// 提醒落点解析的归属过滤单元测试（安全修复配套）：ResolveReminderTarget
// 用带用户的查询，「别人的会话」与「不存在的会话」必须同按不存在处理、
// 一致回落主对话——不泄露他人会话的存在性。全部用假仓储，不连外部服务。
package chat

import (
	"context"
	"testing"
)

// TestResolveReminderTargetOwnership 落点解析的归属过滤：别人的会话 ID 与
// 不存在的 ID 行为完全一致（同一主对话、同一错误形态），本人的可用会话仍
// 回原会话。
func TestResolveReminderTargetOwnership(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()

	// 他人的未归档会话：修复前会命中 GetConversationAny 的无归属查询（存在
	// 性探针），修复后必须与「不存在」同口径
	others := seedConversation(t, st, testOtherID, testID(601), false)

	// 本人的可用会话：回原会话（归属过滤不能误伤正常路径）
	own := seedConversation(t, st, testUserID, testID(602), false)
	if id, err := svc.ResolveReminderTarget(ctx, testUserID, own.ID); err != nil || id != own.ID {
		t.Fatalf("本人的来源会话应回原会话: %s %v", id, err)
	}

	// 别人的会话：回落主对话（顺手建主对话）
	byOthers, err := svc.ResolveReminderTarget(ctx, testUserID, others.ID)
	if err != nil {
		t.Fatalf("别人的来源会话应回落主对话而不是报错: %v", err)
	}
	// 不存在的会话：回落到同一个主对话，与上一条完全一致
	byMissing, err := svc.ResolveReminderTarget(ctx, testUserID, testID(699))
	if err != nil {
		t.Fatalf("不存在的来源会话应回落主对话而不是报错: %v", err)
	}
	if byOthers != byMissing {
		t.Fatalf("别人的会话与不存在的会话行为应完全一致: %s vs %s", byOthers, byMissing)
	}
	// 落点确实是本人的主对话，不是他人的会话
	if byOthers == others.ID {
		t.Fatal("他人的会话不能被选为落点")
	}
	main, err := svc.MainConversation(ctx, testUserID)
	if err != nil {
		t.Fatalf("取主对话失败: %v", err)
	}
	if byOthers != main.ID {
		t.Fatalf("应落到本人的主对话: %s vs %s", byOthers, main.ID)
	}
	// 他人会话原样还在，且对该用户仍按不存在处理（多次解析结果稳定）
	if _, ok := st.convs[others.ID]; !ok {
		t.Fatal("他人的会话不应被改动或删除")
	}
	again, err := svc.ResolveReminderTarget(ctx, testUserID, others.ID)
	if err != nil || again != byOthers {
		t.Fatalf("重复解析应稳定落同一主对话: %s %v", again, err)
	}
}
