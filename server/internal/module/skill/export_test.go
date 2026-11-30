package skill

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 数据自主权（导出 / 注销清理）：ExportUserData 带全量字段与挂载关系；
// PurgeUserData 先清挂载再删技能包且幂等。
func TestSkillExportAndPurgeUserData(t *testing.T) {
	st := newFakeStore()
	svc := newTestService(st, &fakeOwnership{owned: map[string]string{testAgentID: testUserID}}, nil)
	ctx := context.Background()

	dto, err := svc.Create(ctx, testUserID, CreateRequest{
		Name: "路由器配置", Content: "重启即可。", Description: strPtr("d"), Triggers: []string{"路由器"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{dto.ID}); err != nil {
		t.Fatal(err)
	}
	// 别人的技能包与挂载不在导出/清理范围内；他人的技能包也挂不到本人
	// 智能体（技能包归属校验 404）
	other, err := svc.Create(ctx, testOtherID, CreateRequest{Name: "别人的", Content: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PutMounts(ctx, testUserID, testAgentID, []string{other.ID}); err == nil || errs.From(err).Code != 10004 {
		t.Fatalf("他人的技能包应 404 拒挂，得到 %v", err)
	}

	doc, err := svc.ExportUserData(ctx, testUserID)
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	exported := doc.(exportedUserData)
	if len(exported.Skills) != 1 || exported.Skills[0].Name != "路由器配置" ||
		exported.Skills[0].Content != "重启即可。" || len(exported.Skills[0].Triggers) != 1 ||
		!exported.Skills[0].Enabled {
		t.Fatalf("导出的技能包不全: %+v", exported.Skills)
	}
	if exported.Skills[0].CreatedAt.IsZero() || exported.Skills[0].UpdatedAt.IsZero() {
		t.Fatal("导出应带创建与更新时间")
	}
	if len(exported.Mounts) != 1 || exported.Mounts[0].AgentID != testAgentID ||
		exported.Mounts[0].SkillID != dto.ID || exported.Mounts[0].Position != 0 {
		t.Fatalf("导出的挂载关系不对: %+v", exported.Mounts)
	}

	if err := svc.PurgeUserData(ctx, testUserID); err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if len(st.skills) != 1 { // 只剩别人的
		t.Fatalf("清理后应只剩他人的技能包: %d", len(st.skills))
	}
	if ids, _ := svc.MountIDs(ctx, testUserID, testAgentID); len(ids) != 0 {
		t.Fatalf("清理后挂载应为空（本人的）: %v", ids)
	}
	// 幂等：再清一次不报错
	if err := svc.PurgeUserData(ctx, testUserID); err != nil {
		t.Fatalf("重复清理应幂等成功: %v", err)
	}
}
