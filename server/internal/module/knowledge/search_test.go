package knowledge

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// search_test.go：全局搜索窄接口（SearchKBs / SearchDocuments）的单测。
// 内存假仓储在 fakeStore 上补 SearchKBs / SearchDocs（语义与真实 SQL 对齐：
// 库只搜本人的+共享的，文档只搜可访问库里的，子串匹配、updated_at 降序）。

// searchableStore 在 fakeStore 上补全局搜索，同时满足 store 与 searchStore。
type searchableStore struct {
	*fakeStore
	seq int // seed 时间戳序号：保证 updated_at 随写入顺序递增
}

// seedNextTime 取下一个 seed 时间戳（逐分钟递增，与 fakeStore.List 的排序
// 口径一致，让 updated_at 降序可断言）。
func (f *searchableStore) seedNextTime() time.Time {
	f.seq++
	return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC).Add(time.Duration(f.seq) * time.Minute)
}

// accessible 判断库对该用户是否可访问（自己的或共享的，与 repo 口径一致）。
func (f *searchableStore) accessible(kb *KnowledgeBase, userID string) bool {
	return kb.UserID == userID || kb.Visibility == VisibilityShared
}

func (f *searchableStore) SearchKBs(_ context.Context, userID, like string, limit int) ([]KnowledgeBase, error) {
	q := strings.ToLower(strings.Trim(like, "%"))
	var all []KnowledgeBase
	for _, kb := range f.kbs {
		if !f.accessible(kb, userID) {
			continue
		}
		if strings.Contains(strings.ToLower(kb.Name), q) ||
			strings.Contains(strings.ToLower(kb.Description), q) {
			all = append(all, *kb)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		}
		return all[i].ID < all[j].ID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

func (f *searchableStore) SearchDocs(_ context.Context, userID, like string, limit int) ([]KnowledgeDocument, error) {
	q := strings.ToLower(strings.Trim(like, "%"))
	var all []KnowledgeDocument
	for _, d := range f.docs {
		kb, ok := f.kbs[d.KnowledgeBaseID]
		if !ok || !f.accessible(kb, userID) {
			continue
		}
		if strings.Contains(strings.ToLower(d.Title), q) {
			all = append(all, *d)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].UpdatedAt.After(all[j].UpdatedAt)
		}
		return all[i].ID < all[j].ID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// seedKB 直接落一个库（绕过建库的渠道探测），返回 KB ID。
func (f *searchableStore) seedKB(t *testing.T, userID, name, desc, visibility string) string {
	t.Helper()
	now := f.seedNextTime()
	kb := &KnowledgeBase{
		ID:          idgen.NewID(),
		UserID:      userID,
		Name:        name,
		Description: desc,
		Visibility:  visibility,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := f.CreateKB(context.Background(), kb); err != nil {
		t.Fatal(err)
	}
	return kb.ID
}

// seedDoc 直接落一篇文档，返回文档 ID。
func (f *searchableStore) seedDoc(t *testing.T, kbID, userID, title string) string {
	t.Helper()
	now := f.seedNextTime()
	d := &KnowledgeDocument{
		ID:              idgen.NewID(),
		KnowledgeBaseID: kbID,
		UserID:          userID,
		Title:           title,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := f.CreateDoc(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d.ID
}

// newSearchService 组装只带可搜索假仓储的服务（其余依赖传 nil，搜索不走）。
func newSearchService(st store) *Service {
	return newTestService(st, nil, nil, nil, nil, nil, nil, nil, nil, nil)
}

func TestSearchKBsVisibleScope(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	st.seedKB(t, "u1", "产品资料库", "", VisibilityPrivate)
	st.seedKB(t, "u1", "团队共享库", "", VisibilityShared)
	st.seedKB(t, "u2", "u2的私密空间", "", VisibilityPrivate)
	svc := newSearchService(st)

	// u2 只能看到共享库；u1 的私有库与 u2 自己的不含关键词的库都不命中
	got, err := svc.SearchKBs(context.Background(), "u2", "库", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "团队共享库" {
		t.Fatalf("u2 应只命中共享库: %+v", got)
	}
	// u1 能看到自己的两个
	got, err = svc.SearchKBs(context.Background(), "u1", "库", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("u1 应命中自己的两个库: %+v", got)
	}
}

func TestSearchKBsMatchesNameAndDescription(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	byName := st.seedKB(t, "u1", "新员工入职", "", VisibilityPrivate)
	byDesc := st.seedKB(t, "u1", "HR 台账", "入职流程与材料清单", VisibilityPrivate)
	svc := newSearchService(st)

	got, err := svc.SearchKBs(context.Background(), "u1", "入职", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("名称与描述都应命中: %+v", got)
	}
	// updated_at 降序：后写入的 HR 台账在前
	if got[0].ID != byDesc || got[1].ID != byName {
		t.Fatalf("应按 updated_at 降序: %+v", got)
	}
}

func TestSearchDocumentsOnlyAccessibleKBs(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	sharedKB := st.seedKB(t, "u1", "共享产品库", "", VisibilityShared)
	privateKB := st.seedKB(t, "u1", "私有库", "", VisibilityPrivate)
	st.seedDoc(t, sharedKB, "u1", "接入指南")
	st.seedDoc(t, privateKB, "u1", "内部定价表")
	svc := newSearchService(st)

	// u2 只能搜到共享库里的文档，且带所属库 ID
	got, err := svc.SearchDocuments(context.Background(), "u2", "指南", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("u2 应只命中共享库的文档: %+v", got)
	}
	if got[0].KnowledgeBaseID != sharedKB || got[0].Title != "接入指南" {
		t.Fatalf("命中字段不对: %+v", got[0])
	}
	// 私有库的文档按标题也搜不到
	got, err = svc.SearchDocuments(context.Background(), "u2", "定价", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("私有库的文档不应被他人搜到: %+v", got)
	}
}

func TestSearchDocumentsAcrossKBs(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	kb1 := st.seedKB(t, "u1", "库一", "", VisibilityPrivate)
	kb2 := st.seedKB(t, "u1", "库二", "", VisibilityPrivate)
	id1 := st.seedDoc(t, kb1, "u1", "评审纪要-附录")
	id2 := st.seedDoc(t, kb2, "u1", "评审纪要")
	svc := newSearchService(st)

	got, err := svc.SearchDocuments(context.Background(), "u1", "评审", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("跨库都应命中: %+v", got)
	}
	// 混合扁平口径：后写入的库二文档在前，各带自己的所属库 ID
	if got[0].ID != id2 || got[0].KnowledgeBaseID != kb2 {
		t.Fatalf("第一条应是库二的新文档: %+v", got[0])
	}
	if got[1].ID != id1 || got[1].KnowledgeBaseID != kb1 {
		t.Fatalf("第二条应是库一的文档: %+v", got[1])
	}
}

func TestSearchRespectsLimit(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	for i := 0; i < 4; i++ {
		st.seedKB(t, "u1", "周报归档"+string(rune('a'+i)), "", VisibilityPrivate)
	}
	svc := newSearchService(st)
	got, err := svc.SearchKBs(context.Background(), "u1", "周报", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("limit=3 应只返回 3 条，得到 %d", len(got))
	}
}

func TestSearchBlankQueryReturnsEmpty(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	st.seedKB(t, "u1", "随便什么库", "", VisibilityPrivate)
	svc := newSearchService(st)
	got, err := svc.SearchKBs(context.Background(), "u1", "  ", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("空白查询应返回空: %+v", got)
	}
	docs, err := svc.SearchDocuments(context.Background(), "u1", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("空查询应返回空: %+v", docs)
	}
}

func TestSearchWithoutSearchStoreReturnsEmpty(t *testing.T) {
	// 假仓储没实现 searchStore：不应报错，按空结果处理（老单测兼容）
	svc := newSearchService(newFakeStore())
	got, err := svc.SearchKBs(context.Background(), "u1", "库", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("未接搜索仓储时应返回空: %+v", got)
	}
	docs, err := svc.SearchDocuments(context.Background(), "u1", "指南", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 0 {
		t.Fatalf("未接搜索仓储时应返回空: %+v", docs)
	}
}

func TestSearchHitHasTimestamps(t *testing.T) {
	st := &searchableStore{fakeStore: newFakeStore()}
	st.seedKB(t, "u1", "部署手册", "", VisibilityPrivate)
	svc := newSearchService(st)
	got, err := svc.SearchKBs(context.Background(), "u1", "部署", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("应命中 1 个: %+v", got)
	}
	if got[0].CreatedAt.IsZero() || got[0].UpdatedAt.IsZero() {
		t.Fatalf("时间字段不应为零值: %+v", got[0])
	}
}
