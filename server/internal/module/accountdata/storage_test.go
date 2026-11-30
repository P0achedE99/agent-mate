package accountdata

import (
	"context"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeStorage 是 StorageManager 的假实现：记录清除调用与传入的类别。
type fakeStorage struct {
	summary  StorageSummary
	calls    [][]string
	clearRes StorageClearResult
	clearErr error
}

func (f *fakeStorage) StorageOverview(context.Context, string) (StorageSummary, error) {
	return f.summary, nil
}

func (f *fakeStorage) ClearStorageCategories(_ context.Context, _ string, categories []string) (StorageClearResult, error) {
	if f.clearErr != nil {
		return StorageClearResult{}, f.clearErr
	}
	f.calls = append(f.calls, categories)
	return f.clearRes, nil
}

// TestClearStorageGuard 一键清除的门面：密码确认、注销拦截、不可清除类别
// 的 422、缺省类别（对话文件与语音）。
func TestClearStorageGuard(t *testing.T) {
	const uid = "01990000-0000-7000-8000-00000000f501"
	v := &fakeVerifier{passwords: map[string]string{uid: "unit-test-pass"}}
	store := &fakeStorage{
		clearRes: StorageClearResult{ReleasedBytes: 10, ReleasedCount: 1},
	}
	s := newTestService(&memRepo{}, v, nil)
	s.SetStorageManager(store)
	ctx := context.Background()

	// 密码错误拒绝且不触达清除
	if _, err := s.ClearStorage(ctx, uid, "wrong-pass", nil); errs.From(err).Code != 15200 {
		t.Fatalf("密码错误应为 15200，得到 %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatal("密码错误不应触达清除")
	}

	// 缺省类别 = conversation + voice
	res, err := s.ClearStorage(ctx, uid, "unit-test-pass", nil)
	if err != nil {
		t.Fatalf("清除失败: %v", err)
	}
	if res.ReleasedCount != 1 || res.ReleasedBytes != 10 {
		t.Fatalf("清除结果不符: %+v", res)
	}
	if len(store.calls) != 1 || len(store.calls[0]) != 2 ||
		store.calls[0][0] != StorageCategoryConversation || store.calls[0][1] != StorageCategoryVoice {
		t.Fatalf("缺省类别应为对话文件与语音: %v", store.calls)
	}

	// knowledge_base / avatar 不允许清除（422），且不触达清除
	for _, banned := range []string{StorageCategoryKnowledgeBase, StorageCategoryAvatar} {
		_, err := s.ClearStorage(ctx, uid, "unit-test-pass", []string{banned})
		be := errs.From(err)
		if be.HTTP != 422 || be.Code != 15206 {
			t.Fatalf("类别 %s 应 422/15206，得到 %v", banned, err)
		}
		if !strings.Contains(be.UserMsg, "知识库") {
			t.Fatalf("错误说明应指出知识库文件的处理方式: %s", be.UserMsg)
		}
	}
	if len(store.calls) != 1 {
		t.Fatal("不可清除类别不应触达清除")
	}
}

// TestStorageOverviewFacade 概览的门面：透传网关结果；未接线时 errNotConfigured。
func TestStorageOverviewFacade(t *testing.T) {
	const uid = "01990000-0000-7000-8000-00000000f502"
	v := &fakeVerifier{passwords: map[string]string{uid: "unit-test-pass"}}
	s := newTestService(&memRepo{}, v, nil)

	if _, err := s.StorageOverview(context.Background(), uid); errs.From(err).Code != 15204 {
		t.Fatalf("未接线应为 15204，得到 %v", err)
	}

	store := &fakeStorage{summary: StorageSummary{
		LimitBytes: 500 << 20, UsedBytes: 10,
		Categories: map[string]StorageBucket{StorageCategoryConversation: {Bytes: 10, Count: 1}},
	}}
	s.SetStorageManager(store)
	got, err := s.StorageOverview(context.Background(), uid)
	if err != nil {
		t.Fatalf("概览失败: %v", err)
	}
	if got.LimitBytes != 500<<20 || got.Categories[StorageCategoryConversation].Count != 1 {
		t.Fatalf("概览透传不符: %+v", got)
	}
}
