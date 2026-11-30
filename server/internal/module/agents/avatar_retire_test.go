package agents

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// retiringFileGateway 在 fakeFileGateway 之上补齐可选扩展 AvatarRetirement：
// 记录 ScheduleAvatarExpiry 的调用（与 registry 的 agentsFileGateway 同构——
// 同一个文件 service 同时实现两个扩展接口）。
type retiringFileGateway struct {
	inner      *fakeFileGateway
	called     []string
	failForIDs map[string]bool
}

func (g *retiringFileGateway) Get(ctx context.Context, userID, fileID string) (*FileMeta, error) {
	return g.inner.Get(ctx, userID, fileID)
}

func (g *retiringFileGateway) Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error) {
	return g.inner.Presign(ctx, userID, fileID, expiresIn)
}

func (g *retiringFileGateway) ScheduleAvatarExpiry(_ context.Context, _, fileID string) error {
	if g.failForIDs[fileID] {
		return errs.ErrInternal.WithDetail("安排失败（假实现）")
	}
	g.called = append(g.called, fileID)
	return nil
}

// strPtrOf 在 avatar_test.go 已有定义，这里不再重复。

// newRetireTestEnv 组装带保留期安排扩展的测试环境。
func newRetireTestEnv(files *retiringFileGateway) *testEnv {
	st := newFakeStore()
	ch := &fakeChannels{}
	return &testEnv{
		st:       st,
		channels: ch,
		svc:      NewService(st, ch, files, zerolog.Nop()),
	}
}

// seedAgentWithAvatar 落一个带头像的自建智能体。
func seedAgentWithAvatar(t *testing.T, env *testEnv, name string, fileID string) AgentDTO {
	t.Helper()
	dto, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         name,
		AvatarFileID: strPtrOf(fileID),
	})
	if err != nil {
		t.Fatalf("创建带头像的智能体失败: %v", err)
	}
	return dto
}

// TestUpdateAvatarSchedulesPrevious 更换头像成功后，被换下的旧头像被安排进
// 保留期，新头像不受影响。
func TestUpdateAvatarSchedulesPrevious(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f011"
	newFile := "01970000-0000-7000-8000-00000000f012"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	files.files[newFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	gw := &retiringFileGateway{inner: files, failForIDs: map[string]bool{}}
	env := newRetireTestEnv(gw)
	dto := seedAgentWithAvatar(t, env, "换头像", oldFile)

	if _, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: newFile},
	}); err != nil {
		t.Fatalf("换头像不应报错: %v", err)
	}
	if len(gw.called) != 1 || gw.called[0] != oldFile {
		t.Fatalf("应只对被换下的旧头像 %s 安排过期，实际 %v", oldFile, gw.called)
	}
}

// TestClearAvatarSchedulesPrevious 清空头像（avatar_file_id 传 null）同样换下
// 了旧头像，交给文件模块安排保留期。
func TestClearAvatarSchedulesPrevious(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f013"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	gw := &retiringFileGateway{inner: files, failForIDs: map[string]bool{}}
	env := newRetireTestEnv(gw)
	dto := seedAgentWithAvatar(t, env, "清头像", oldFile)

	if _, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Null: true},
	}); err != nil {
		t.Fatalf("清空头像不应报错: %v", err)
	}
	if len(gw.called) != 1 || gw.called[0] != oldFile {
		t.Fatalf("清空头像应安排旧头像过期，实际 %v", gw.called)
	}
}

// TestSetSameAvatarKeepsSilent 重复设置同一文件：没有「被换下」的头像。
func TestSetSameAvatarKeepsSilent(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f014"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	gw := &retiringFileGateway{inner: files, failForIDs: map[string]bool{}}
	env := newRetireTestEnv(gw)
	dto := seedAgentWithAvatar(t, env, "同头像", oldFile)

	if _, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: oldFile},
	}); err != nil {
		t.Fatalf("重复设置同一头像不应报错: %v", err)
	}
	if len(gw.called) != 0 {
		t.Fatalf("同一文件重复设置不应安排过期，实际 %v", gw.called)
	}
}

// TestUpdateOtherFieldsKeepsSilent 只改名称等其它字段：头像没变，不安排。
func TestUpdateOtherFieldsKeepsSilent(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f015"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	gw := &retiringFileGateway{inner: files, failForIDs: map[string]bool{}}
	env := newRetireTestEnv(gw)
	dto := seedAgentWithAvatar(t, env, "改名", oldFile)

	name := "改名后的智能体"
	if _, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{Name: &name}); err != nil {
		t.Fatalf("改名不应报错: %v", err)
	}
	if len(gw.called) != 0 {
		t.Fatalf("头像没变不应安排过期，实际 %v", gw.called)
	}
}

// TestScheduleFailureDoesNotFailUpdate 安排失败（装配缺陷或基础设施故障）
// 不影响换头像主流程：回收由文件模块的孤儿清理任务兜底。
func TestScheduleFailureDoesNotFailUpdate(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f016"
	newFile := "01970000-0000-7000-8000-00000000f017"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	files.files[newFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	gw := &retiringFileGateway{inner: files, failForIDs: map[string]bool{oldFile: true}}
	env := newRetireTestEnv(gw)
	dto := seedAgentWithAvatar(t, env, "安排失败", oldFile)

	updated, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: newFile},
	})
	if err != nil {
		t.Fatalf("安排失败不应让换头像失败: %v", err)
	}
	if updated.AvatarFileID == nil || *updated.AvatarFileID != newFile {
		t.Fatalf("新头像应已生效: %+v", updated)
	}
}

// TestUnwiredRetirementKeepsSilent 文件网关未实现保留期扩展（部分单测的假
// 网关）：换头像照常成功，只是不安排（孤儿清理兜底）。
func TestUnwiredRetirementKeepsSilent(t *testing.T) {
	oldFile := "01970000-0000-7000-8000-00000000f018"
	newFile := "01970000-0000-7000-8000-00000000f019"
	files := avatarFiles()
	files.files[oldFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	files.files[newFile] = ownedFile{owner: userA, purpose: FilePurposeAvatar}
	env := newAvatarTestEnv(files) // fakeFileGateway 未实现 AvatarRetirement
	dto := seedAgentWithAvatar(t, env, "未接线", oldFile)

	if _, err := env.svc.Update(context.Background(), userA, dto.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: newFile},
	}); err != nil {
		t.Fatalf("未接线时换头像不应报错: %v", err)
	}
}
