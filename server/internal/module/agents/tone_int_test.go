package agents

import (
	"context"
	"testing"
)

// TestIntToneRoundtrip 回复语气两列的真库往返：创建落 NULL（跟随）、
// 更新写枚举值与 custom 描述、再改回 NULL；Save 的列清单覆盖两列。
// 与同包其他集成测试同一开关：AGENTMATE_TEST_PG_DSN_AGENTS 未设置时跳过。
func TestIntToneRoundtrip(t *testing.T) {
	e := newIntEnv(t)
	ctx := context.Background()

	// 创建省略语气：库里 tone 为 NULL、tone_custom 为默认空串
	follow, err := e.svc.Create(ctx, intUserIDA, CreateRequest{Name: "语气往返-跟随"})
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	var tone any
	var custom string
	if err := e.db.Raw(`SELECT tone, tone_custom FROM agents WHERE id = ?`, follow.ID).
		Row().Scan(&tone, &custom); err != nil {
		t.Fatalf("查询语气两列失败: %v", err)
	}
	if tone != nil || custom != "" {
		t.Fatalf("缺省应落 NULL/空串，got tone=%v custom=%q", tone, custom)
	}

	// 更新为 custom + 描述：值与描述都落库
	desc := "像老朋友一样说话"
	updated, err := e.svc.Update(ctx, intUserIDA, follow.ID, UpdateRequest{
		Tone:       PatchString{Set: true, Value: ToneCustom},
		ToneCustom: &desc,
	})
	if err != nil {
		t.Fatalf("更新为 custom 失败: %v", err)
	}
	if updated.Tone == nil || *updated.Tone != ToneCustom || updated.ToneCustom != desc {
		t.Fatalf("更新结果不对，got %+v", updated)
	}
	if err := e.db.Raw(`SELECT tone, tone_custom FROM agents WHERE id = ?`, follow.ID).
		Row().Scan(&tone, &custom); err != nil {
		t.Fatalf("查询语气两列失败: %v", err)
	}
	if tone != ToneCustom || custom != desc {
		t.Fatalf("custom 应落库，got tone=%v custom=%q", tone, custom)
	}

	// 改回固定语气：描述归一空串
	warm, err := e.svc.Update(ctx, intUserIDA, follow.ID, UpdateRequest{
		Tone: PatchString{Set: true, Value: ToneWarm},
	})
	if err != nil {
		t.Fatalf("更新为 warm 失败: %v", err)
	}
	if warm.Tone == nil || *warm.Tone != ToneWarm || warm.ToneCustom != "" {
		t.Fatalf("固定语气应落库且描述归一，got %+v", warm)
	}

	// 改回跟随（null）：tone 列回到 NULL
	cleared, err := e.svc.Update(ctx, intUserIDA, follow.ID, UpdateRequest{
		Tone: PatchString{Set: true, Null: true},
	})
	if err != nil || cleared.Tone != nil || cleared.ToneCustom != "" {
		t.Fatalf("改回跟随失败，got %+v err=%v", cleared, err)
	}
	if err := e.db.Raw(`SELECT tone, tone_custom FROM agents WHERE id = ?`, follow.ID).
		Row().Scan(&tone, &custom); err != nil {
		t.Fatalf("查询语气两列失败: %v", err)
	}
	if tone != nil {
		t.Fatalf("改回跟随应落 NULL，got %v", tone)
	}
}
