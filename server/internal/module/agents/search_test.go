package agents

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// search_test.go：全局搜索窄接口（Service.Search）的单测。内存假仓储在
// fakeStore 上补 Search 方法（语义与真实 SQL 对齐：只搜本人、名称/描述
// 子串匹配、updated_at 降序）；内置智能体不落库，走服务层的内存匹配路径。

// searchableStore 在 fakeStore 上补全局搜索，构造出同时满足 store 与
// searchStore 的假仓储。
type searchableStore struct {
	*fakeStore
}

func (f *searchableStore) Search(_ context.Context, userID, q string, limit int) ([]Agent, error) {
	var all []Agent
	for _, a := range f.items {
		if a.UserID != userID {
			continue
		}
		if strings.Contains(strings.ToLower(a.Name), strings.ToLower(q)) ||
			strings.Contains(strings.ToLower(a.Description), strings.ToLower(q)) {
			all = append(all, *a)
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

// newSearchFixture 组装带可搜索假仓储的服务。
func newSearchFixture() (*searchableStore, *Service) {
	st := &searchableStore{fakeStore: newFakeStore()}
	// channels/files 不参与搜索路径，传最小假实现与 nil
	return st, NewService(st, &fakeChannels{}, nil, zerolog.Nop())
}

// seedOwnAgent 绕过渠道校验直接落一个本人智能体（名称与描述自定）。
func (f *searchableStore) seedOwnAgent(t *testing.T, userID, name, desc string) string {
	t.Helper()
	a := &Agent{UserID: userID, Name: name, Description: desc}
	if err := f.Create(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func TestSearchMatchesNameOrDescription(t *testing.T) {
	st, svc := newSearchFixture()
	// 一个按名称命中、一个按描述命中；另有不相关的一个
	byName := st.seedOwnAgent(t, "u1", "旅行规划师", "制定行程安排")
	byDesc := st.seedOwnAgent(t, "u1", "菜谱助手", "旅行美食推荐")
	st.seedOwnAgent(t, "u1", "记账助手", "记录收支")

	hits, err := svc.Search(context.Background(), "u1", "旅行", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("应命中 2 个（名称+描述），得到 %d: %+v", len(hits), hits)
	}
	// updated_at 降序：后创建的菜谱助手在前
	if hits[0].ID != byDesc || hits[1].ID != byName {
		t.Fatalf("应按 updated_at 降序: %+v", hits)
	}
	if hits[0].Title != "菜谱助手" {
		t.Fatalf("标题应为名称: %+v", hits[0])
	}
}

func TestSearchOnlyOwnAgents(t *testing.T) {
	st, svc := newSearchFixture()
	st.seedOwnAgent(t, "u1", "会议纪要助手", "")
	hits, err := svc.Search(context.Background(), "u2", "会议", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Title == "会议纪要助手" {
			t.Fatalf("别人的自建智能体不应被搜到: %+v", hits)
		}
	}
}

func TestSearchIncludesBuiltins(t *testing.T) {
	_, svc := newSearchFixture()
	got, err := svc.Search(context.Background(), "u1", "代笔", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != BuiltinGhostwriterID {
		t.Fatalf("内置智能体应按名称命中: %+v", got)
	}
	// 描述也能命中内置（内置不落库，纯内存匹配路径）
	got, err = svc.Search(context.Background(), "u1", "起草邮件", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != BuiltinGhostwriterID {
		t.Fatalf("内置智能体应按描述命中: %+v", got)
	}
}

func TestSearchRespectsLimit(t *testing.T) {
	st, svc := newSearchFixture()
	for i := 0; i < 5; i++ {
		st.seedOwnAgent(t, "u1", "同名单"+string(rune('a'+i)), "")
	}
	hits, err := svc.Search(context.Background(), "u1", "同名", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("limit=2 应只返回 2 条，得到 %d", len(hits))
	}
	// 内置也在配额内：命中的自建 5 个 + 无内置，截前 2 个是 updated_at 最新的
	if hits[0].UpdatedAt.Before(hits[1].UpdatedAt) {
		t.Fatalf("应按 updated_at 降序: %+v", hits)
	}
}

func TestSearchBlankQueryReturnsEmpty(t *testing.T) {
	_, svc := newSearchFixture()
	for _, q := range []string{"", "   ", "\t\n"} {
		hits, err := svc.Search(context.Background(), "u1", q, 20)
		if err != nil {
			t.Fatalf("空白查询 %q 不应报错: %v", q, err)
		}
		if len(hits) != 0 {
			t.Fatalf("空白查询 %q 应返回空: %+v", q, hits)
		}
	}
}

func TestSearchOverlongQueryTruncated(t *testing.T) {
	st, svc := newSearchFixture()
	// 描述里放 250 个「长」（seed 绕过 200 字上限的校验）
	st.seedOwnAgent(t, "u1", "记账助手", strings.Repeat("长", 250))
	// 201 个字的查询：超出部分被截到 200，仍应命中 250 字的描述
	q := strings.Repeat("长", 201)
	hits, err := svc.Search(context.Background(), "u1", q, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("超长查询截断后应仍命中: %+v", hits)
	}
}

func TestSearchWithoutSearchStoreFallsBackToBuiltins(t *testing.T) {
	// 普通 fakeStore 没实现 searchStore：搜索不应报错，只覆盖内置
	svc := NewService(newFakeStore(), &fakeChannels{}, nil, zerolog.Nop())
	got, err := svc.Search(context.Background(), "u1", "代笔", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != BuiltinGhostwriterID {
		t.Fatalf("未接搜索仓储时应仍覆盖内置: %+v", got)
	}
}

func TestSearchHitShape(t *testing.T) {
	st, svc := newSearchFixture()
	id := st.seedOwnAgent(t, "u1", "提示词工程师", "")
	hits, err := svc.Search(context.Background(), "u1", "提示词", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("应命中 1 个: %+v", hits)
	}
	h := hits[0]
	if h.ID != id || h.Title != "提示词工程师" {
		t.Fatalf("命中字段不对: %+v", h)
	}
	if h.CreatedAt.IsZero() || h.UpdatedAt.IsZero() {
		t.Fatalf("时间字段不应为零值: %+v", h)
	}
}
