package agents

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeFileGateway 是 FileGateway 的假实现：文件按 ID 记录归属与用途，
// 非本人文件按不存在处理（与文件模块的归属校验口径一致）。
type fakeFileGateway struct {
	files       map[string]ownedFile
	presignFail map[string]bool // 指定文件签名必失败（best-effort 降级用）
}

type ownedFile struct {
	owner   string
	purpose string
}

func (f *fakeFileGateway) Get(_ context.Context, userID, fileID string) (*FileMeta, error) {
	fi, ok := f.files[fileID]
	if !ok || fi.owner != userID {
		return nil, errs.ErrNotFound.WithDetail("文件不存在或不属于当前用户")
	}
	return &FileMeta{Purpose: fi.purpose}, nil
}

func (f *fakeFileGateway) Presign(_ context.Context, userID, fileID string, _ time.Duration) (string, error) {
	fi, ok := f.files[fileID]
	if !ok || fi.owner != userID {
		return "", errs.ErrNotFound.WithDetail("文件不存在或不属于当前用户")
	}
	if f.presignFail[fileID] {
		return "", errs.ErrInternal.WithDetail("签名失败（假实现）")
	}
	return "https://files.test/presign/" + fileID, nil
}

// newAvatarTestEnv 组装带文件网关的测试环境。
func newAvatarTestEnv(files *fakeFileGateway) *testEnv {
	st := newFakeStore()
	ch := &fakeChannels{}
	return &testEnv{
		st:       st,
		channels: ch,
		svc:      NewService(st, ch, files, zerolog.Nop()),
	}
}

// avatarFiles 一套常规文件：A、B 各自的头像文件与 A 的一份文档。
const (
	avatarFileA = "01970000-0000-7000-8000-00000000f001"
	avatarFileB = "01970000-0000-7000-8000-00000000f002"
	docFileA    = "01970000-0000-7000-8000-00000000f003"
	missingFile = "01970000-0000-7000-8000-00000000f0ff"
)

func avatarFiles() *fakeFileGateway {
	return &fakeFileGateway{
		files: map[string]ownedFile{
			avatarFileA: {owner: userA, purpose: FilePurposeAvatar},
			avatarFileB: {owner: userB, purpose: FilePurposeAvatar},
			docFileA:    {owner: userA, purpose: "document"},
		},
		presignFail: map[string]bool{},
	}
}

func strPtrOf(s string) *string { return &s }

func TestCreateAgentAvatarAccepted(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	dto, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "带头像",
		AvatarFileID: strPtrOf(avatarFileA),
	})
	if err != nil {
		t.Fatalf("合法头像不应报错: %v", err)
	}
	if dto.AvatarFileID == nil || *dto.AvatarFileID != avatarFileA {
		t.Fatalf("avatar_file_id 应落库: %v", dto.AvatarFileID)
	}
	if dto.AvatarURL == nil || *dto.AvatarURL != "https://files.test/presign/"+avatarFileA {
		t.Fatalf("avatar_url 应为预签名地址: %v", dto.AvatarURL)
	}
}

func TestCreateAgentAvatarRejected(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	cases := []struct {
		name   string
		fileID string
	}{
		{"别人的头像文件", avatarFileB},
		{"不存在的文件", missingFile},
		{"非头像用途的文件", docFileA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fid := tc.fileID
			_, err := env.svc.Create(context.Background(), userA, CreateRequest{
				Name:         "校验失败",
				AvatarFileID: &fid,
			})
			if err == nil {
				t.Fatalf("%s 应被拒绝", tc.name)
			}
			be := errs.From(err)
			if be.HTTP != 422 || be.Code != errAvatarInvalid.Code {
				t.Fatalf("应返回 422/%d，得到 %v", errAvatarInvalid.Code, err)
			}
		})
	}
}

func TestUpdateAgentAvatarNullClears(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	created, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "先带头像",
		AvatarFileID: strPtrOf(avatarFileA),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 传 null 清除
	dto, err := env.svc.Update(context.Background(), userA, created.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Null: true},
	})
	if err != nil {
		t.Fatalf("传 null 清除不应报错: %v", err)
	}
	if dto.AvatarFileID != nil {
		t.Fatalf("清除后 avatar_file_id 应为 null: %v", dto.AvatarFileID)
	}
	if dto.AvatarURL != nil {
		t.Fatalf("清除后 avatar_url 应为 null: %v", dto.AvatarURL)
	}

	// 再设置一个合法头像，地址跟着更新
	dto, err = env.svc.Update(context.Background(), userA, created.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: avatarFileA},
	})
	if err != nil {
		t.Fatalf("设置合法头像不应报错: %v", err)
	}
	if dto.AvatarFileID == nil || *dto.AvatarFileID != avatarFileA {
		t.Fatalf("avatar_file_id 应更新: %v", dto.AvatarFileID)
	}
	if dto.AvatarURL == nil || *dto.AvatarURL != "https://files.test/presign/"+avatarFileA {
		t.Fatalf("avatar_url 应重新生成: %v", dto.AvatarURL)
	}
}

func TestUpdateAgentAvatarSetValidates(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	created, err := env.svc.Create(context.Background(), userA, CreateRequest{Name: "初始"})
	if err != nil {
		t.Fatal(err)
	}
	// 修改为非头像用途的文件 → 422
	dto, err := env.svc.Update(context.Background(), userA, created.ID, UpdateRequest{
		AvatarFileID: PatchString{Set: true, Value: docFileA},
	})
	if err == nil {
		t.Fatal("修改为非头像用途应被拒绝")
	}
	_ = dto
	if be := errs.From(err); be.HTTP != 422 || be.Code != errAvatarInvalid.Code {
		t.Fatalf("应返回 422/%d，得到 %v", errAvatarInvalid.Code, err)
	}
}

func TestAvatarURLNilWithoutAvatar(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	created, err := env.svc.Create(context.Background(), userA, CreateRequest{Name: "无头像"})
	if err != nil {
		t.Fatal(err)
	}
	if created.AvatarURL != nil {
		t.Fatalf("无头像时 avatar_url 应为 null: %v", created.AvatarURL)
	}
	// 列表同样为 null
	list, _, err := env.svc.List(context.Background(), userA, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, dto := range list {
		if dto.ID == created.ID && dto.AvatarURL != nil {
			t.Fatalf("列表里无头像智能体的 avatar_url 应为 null: %v", dto.AvatarURL)
		}
	}
	// 详情同样为 null
	got, err := env.svc.GetDTO(context.Background(), userA, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AvatarURL != nil {
		t.Fatalf("详情里无头像智能体的 avatar_url 应为 null: %v", got.AvatarURL)
	}
}

func TestAvatarURLNilWhenPresignFails(t *testing.T) {
	files := avatarFiles()
	files.presignFail[avatarFileA] = true
	env := newAvatarTestEnv(files)
	dto, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "签名失败",
		AvatarFileID: strPtrOf(avatarFileA),
	})
	if err != nil {
		t.Fatalf("头像合法时创建不应失败: %v", err)
	}
	if dto.AvatarFileID == nil {
		t.Fatal("avatar_file_id 应保留")
	}
	if dto.AvatarURL != nil {
		t.Fatalf("签名失败时 avatar_url 应降级为 null: %v", dto.AvatarURL)
	}
}

func TestCloneDropsMissingAvatar(t *testing.T) {
	files := avatarFiles()
	env := newAvatarTestEnv(files)
	// userA 建一个带头像的智能体
	src, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "带头像",
		AvatarFileID: strPtrOf(avatarFileA),
	})
	if err != nil {
		t.Fatal(err)
	}
	// 头像文件随后被删除（克隆时校验不通过）：克隆体不带过来
	delete(files.files, avatarFileA)
	cloned, err := env.svc.Clone(context.Background(), userA, src.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆不应失败: %v", err)
	}
	if cloned.AvatarFileID != nil {
		t.Fatalf("头像文件已不存在时克隆不应带走头像: %v", cloned.AvatarFileID)
	}
	if cloned.AvatarURL != nil {
		t.Fatalf("克隆体无头像时 avatar_url 应为 null: %v", cloned.AvatarURL)
	}
}

func TestCloneKeepsOwnAvatar(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	src, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "带头像",
		AvatarFileID: strPtrOf(avatarFileA),
	})
	if err != nil {
		t.Fatal(err)
	}
	cloned, err := env.svc.Clone(context.Background(), userA, src.ID, CloneRequest{})
	if err != nil {
		t.Fatalf("克隆不应失败: %v", err)
	}
	if cloned.AvatarFileID == nil || *cloned.AvatarFileID != avatarFileA {
		t.Fatalf("克隆自己的智能体应保留头像: %v", cloned.AvatarFileID)
	}
	if cloned.AvatarURL == nil || *cloned.AvatarURL != "https://files.test/presign/"+avatarFileA {
		t.Fatalf("克隆体的 avatar_url 应可签名: %v", cloned.AvatarURL)
	}
}

// ---- 变量：DTO 解析与写路径校验 ----

func TestAgentVariablesInDTO(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	created, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "变量助手",
		SystemPrompt: "把 {{topic}} 翻译成{{目标语言}}，主题重复时仍是 {{topic}}。",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"topic", "目标语言"}
	if len(created.Variables) != len(want) {
		t.Fatalf("variables 应为 %v，得到 %v", want, created.Variables)
	}
	for i := range want {
		if created.Variables[i] != want[i] {
			t.Fatalf("variables 应为 %v，得到 %v", want, created.Variables)
		}
	}

	// 修改提示词后按新提示词重算
	dto, err := env.svc.Update(context.Background(), userA, created.ID, UpdateRequest{
		SystemPrompt: strPtrOf("只剩 {{only}} 一个"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dto.Variables) != 1 || dto.Variables[0] != "only" {
		t.Fatalf("修改后 variables 应重算: %v", dto.Variables)
	}
}

func TestAgentInvalidPlaceholderRejected(t *testing.T) {
	env := newAvatarTestEnv(avatarFiles())
	_, err := env.svc.Create(context.Background(), userA, CreateRequest{
		Name:         "坏的占位符",
		SystemPrompt: "写 {{a b}} 看看",
	})
	if err == nil {
		t.Fatal("非法占位符应 422")
	}
	be := errs.From(err)
	if be.HTTP != 422 || be.Code != errInvalidPlaceholder.Code {
		t.Fatalf("应返回 422/%d，得到 %v", errInvalidPlaceholder.Code, err)
	}
	if !strings.Contains(be.UserMsg, "{{a b}}") {
		t.Fatalf("说明应指出是哪一段: %s", be.UserMsg)
	}

	// 修改路径同样校验
	created, err := env.svc.Create(context.Background(), userA, CreateRequest{Name: "普通"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.Update(context.Background(), userA, created.ID, UpdateRequest{
		SystemPrompt: strPtrOf("没有闭合 {{oops"),
	})
	if err == nil {
		t.Fatal("修改为非法占位符应 422")
	}
	if be := errs.From(err); be.HTTP != 422 || be.Code != errInvalidPlaceholder.Code {
		t.Fatalf("应返回 422/%d，得到 %v", errInvalidPlaceholder.Code, err)
	}
}
