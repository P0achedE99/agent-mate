package auth

import (
	"context"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeAvatarScheduler 记录 ScheduleAvatarExpiry 的调用（AvatarExpiryScheduler 假实现）。
type fakeAvatarScheduler struct {
	called    []string
	failForID string // 非空时对该文件返回内部错误（尽力而为路径用）
}

func (f *fakeAvatarScheduler) ScheduleAvatarExpiry(_ context.Context, _, fileID string) error {
	if f.failForID == fileID {
		return errs.ErrInternal.WithDetail("安排失败（假实现）")
	}
	f.called = append(f.called, fileID)
	return nil
}

// strPtr 去重辅助：UpdateProfile 的入参构造用。
func avatarPtr(s string) *string { return &s }

// avatarFixture 组装「已有头像 oldAvatar 的用户 + 记录式调度器」的被测环境。
func avatarFixture(t *testing.T, sched *fakeAvatarScheduler) (*service, *fakeRepo, *User, string) {
	t.Helper()
	f := newFakeRepo()
	s := newTestService(f, nil)
	s.SetAvatarChecker(fakeAvatarChecker{ok: true})
	s.SetAvatarExpiryScheduler(sched)
	u := seedUser(t, f, "avatar@example.com", "password-123", statusActive)
	u.AvatarFileID = avatarPtr("01970000-0000-7000-8000-00000000b001")
	return s, f, u, u.ID
}

// TestReplaceAvatarSchedulesOldAvatar 更换头像（A → B）成功后，只有被换下的
// 旧头像 A 被安排进保留期，新头像 B 不受影响。
func TestReplaceAvatarSchedulesOldAvatar(t *testing.T) {
	sched := &fakeAvatarScheduler{}
	s, f, _, uid := avatarFixture(t, sched)
	oldID := *f.byID[uid].AvatarFileID
	newID := "01970000-0000-7000-8000-00000000b002"

	if _, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Avatar: &newID, AvatarSet: true}); err != nil {
		t.Fatalf("换头像不应报错: %v", err)
	}
	if len(sched.called) != 1 || sched.called[0] != oldID {
		t.Fatalf("应只对旧头像 %s 安排过期，实际 %v", oldID, sched.called)
	}
	if *f.byID[uid].AvatarFileID != newID {
		t.Fatalf("新头像应已写入: %v", *f.byID[uid].AvatarFileID)
	}
}

// TestClearAvatarSchedulesOldAvatar 清除头像（B → null）同样换下了旧头像：
// 交给文件模块安排保留期（此后是否真的过期由引用核对决定）。
func TestClearAvatarSchedulesOldAvatar(t *testing.T) {
	sched := &fakeAvatarScheduler{}
	s, f, _, uid := avatarFixture(t, sched)
	oldID := *f.byID[uid].AvatarFileID

	if _, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Avatar: nil, AvatarSet: true}); err != nil {
		t.Fatalf("清除头像不应报错: %v", err)
	}
	if len(sched.called) != 1 || sched.called[0] != oldID {
		t.Fatalf("清除头像应安排旧头像过期，实际 %v", sched.called)
	}
}

// TestSetSameAvatarKeepsSilent 重复设置同一文件：没有「被换下」的头像，
// 不触发安排。
func TestSetSameAvatarKeepsSilent(t *testing.T) {
	sched := &fakeAvatarScheduler{}
	s, _, u, uid := avatarFixture(t, sched)

	if _, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Avatar: u.AvatarFileID, AvatarSet: true}); err != nil {
		t.Fatalf("重复设置同一头像不应报错: %v", err)
	}
	if len(sched.called) != 0 {
		t.Fatalf("同一文件重复设置不应安排过期，实际 %v", sched.called)
	}
}

// TestSetFirstAvatarKeepsSilent 原来没有头像（nil → A）：没有旧头像被换下。
func TestSetFirstAvatarKeepsSilent(t *testing.T) {
	sched := &fakeAvatarScheduler{}
	s, f, _, uid := avatarFixture(t, sched)
	f.byID[uid].AvatarFileID = nil
	first := "01970000-0000-7000-8000-00000000b003"

	if _, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Avatar: &first, AvatarSet: true}); err != nil {
		t.Fatalf("首次设置头像不应报错: %v", err)
	}
	if len(sched.called) != 0 {
		t.Fatalf("首次设置头像不应安排过期，实际 %v", sched.called)
	}
}

// TestNicknameOnlyKeepsSilent 只改昵称：不触碰头像，也不触发安排。
func TestNicknameOnlyKeepsSilent(t *testing.T) {
	sched := &fakeAvatarScheduler{}
	s, _, _, uid := avatarFixture(t, sched)
	nick := "新昵称"

	if _, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Nickname: &nick}); err != nil {
		t.Fatalf("只改昵称不应报错: %v", err)
	}
	if len(sched.called) != 0 {
		t.Fatalf("只改昵称不应安排过期，实际 %v", sched.called)
	}
}

// TestScheduleFailureDoesNotFailRequest 安排失败（装配缺陷或基础设施故障）
// 不影响换头像主流程：头像写入已生效，回收由孤儿清理兜底。
func TestScheduleFailureDoesNotFailRequest(t *testing.T) {
	sched := &fakeAvatarScheduler{failForID: "01970000-0000-7000-8000-00000000b001"}
	s, _, _, uid := avatarFixture(t, sched)
	newID := "01970000-0000-7000-8000-00000000b004"

	dto, err := s.UpdateProfile(context.Background(), uid, ProfileUpdate{Avatar: &newID, AvatarSet: true})
	if err != nil {
		t.Fatalf("安排失败不应让换头像失败: %v", err)
	}
	if dto.AvatarFileID == nil || *dto.AvatarFileID != newID {
		t.Fatalf("新头像应已生效: %+v", dto)
	}
}

// TestUnwiredSchedulerKeepsSilent 未接线（部分测试环境）：主流程照常，
// 不安排、不报错。
func TestUnwiredSchedulerKeepsSilent(t *testing.T) {
	f := newFakeRepo()
	s := newTestService(f, nil)
	s.SetAvatarChecker(fakeAvatarChecker{ok: true})
	u := seedUser(t, f, "avatar-unwired@example.com", "password-123", statusActive)
	u.AvatarFileID = avatarPtr("01970000-0000-7000-8000-00000000b005")
	newID := "01970000-0000-7000-8000-00000000b006"

	if _, err := s.UpdateProfile(context.Background(), u.ID, ProfileUpdate{Avatar: &newID, AvatarSet: true}); err != nil {
		t.Fatalf("未接线时换头像不应报错: %v", err)
	}
}
