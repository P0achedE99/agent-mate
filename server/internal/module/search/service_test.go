package search

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// service_test.go：聚合编排的单测——参数校验、并发调用、types 过滤、单类
// 失败隔离、超时、无会话搜索器时的行为。HTTP 层在 handler_test.go。

// fakeSearcher 是脚本化的搜索器：可配置命中、错误、延迟，并记录调用。
type fakeSearcher struct {
	typ   string
	hits  []Hit
	err   error
	delay time.Duration

	mu       sync.Mutex
	calls    int
	lastQ    string
	lastUser string
	lastLim  int
}

func (f *fakeSearcher) Type() string { return f.typ }

func (f *fakeSearcher) Search(ctx context.Context, userID, q string, limit int) ([]Hit, error) {
	f.mu.Lock()
	f.calls++
	f.lastQ, f.lastUser, f.lastLim = q, userID, limit
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.hits, nil
}

func (f *fakeSearcher) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeSearcher) args() (q, user string, lim int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastQ, f.lastUser, f.lastLim
}

// hit 是测试用的快速构造。
func hit(id, title string, updatedAt time.Time) Hit {
	return Hit{ID: id, Title: title, CreatedAt: updatedAt.Add(-time.Hour), UpdatedAt: updatedAt}
}

// base 是全部用例共用的基准时刻。
var base = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func newTestService(searchers ...Searcher) *Service {
	return NewService(searchers, zerolog.Nop())
}

func TestSearchValidatesBlankQuery(t *testing.T) {
	svc := newTestService(&fakeSearcher{typ: TypeAgent})
	for _, q := range []string{"", "   ", "\t \n"} {
		_, err := svc.Search(context.Background(), "u1", q, nil, 20)
		if err == nil {
			t.Fatalf("空白查询 %q 应报错", q)
		}
		be := errs.From(err)
		if be.Code != 14201 || be.HTTP != 422 {
			t.Fatalf("空白查询应 422/14201，得到 %d/%d", be.HTTP, be.Code)
		}
	}
}

func TestSearchValidatesOverlongQuery(t *testing.T) {
	svc := newTestService(&fakeSearcher{typ: TypeAgent})
	_, err := svc.Search(context.Background(), "u1", strings.Repeat("长", 201), nil, 20)
	if err == nil {
		t.Fatal("超长查询应报错")
	}
	be := errs.From(err)
	if be.Code != 14201 || be.HTTP != 422 {
		t.Fatalf("超长查询应 422/14201，得到 %d/%d", be.HTTP, be.Code)
	}
	// 恰好 200 字合法
	if _, err := svc.Search(context.Background(), "u1", strings.Repeat("长", 200), nil, 20); err != nil {
		t.Fatalf("200 字应合法: %v", err)
	}
}

func TestSearchValidatesLimit(t *testing.T) {
	svc := newTestService(&fakeSearcher{typ: TypeAgent})
	if _, err := svc.Search(context.Background(), "u1", "词", nil, 51); err == nil {
		t.Fatal("limit=51 应报错")
	}
	// 0 与负数按默认值处理（handler 层保证 1–50，这里只兜底不报错）
	if _, err := svc.Search(context.Background(), "u1", "词", nil, 0); err != nil {
		t.Fatalf("limit=0 应落默认值而不是报错: %v", err)
	}
}

func TestSearchValidatesTypes(t *testing.T) {
	svc := newTestService(&fakeSearcher{typ: TypeAgent})
	_, err := svc.Search(context.Background(), "u1", "词", []string{TypeAgent, "bogus"}, 20)
	if err == nil {
		t.Fatal("types 含非法值应报错")
	}
	be := errs.From(err)
	if be.Code != 14201 || be.HTTP != 422 {
		t.Fatalf("非法 types 应 422/14201，得到 %d/%d", be.HTTP, be.Code)
	}
}

func TestSearchAggregatesAndSortsByUpdatedAtDesc(t *testing.T) {
	agent := &fakeSearcher{typ: TypeAgent, hits: []Hit{
		hit("a-old", "旧智能体", base),
		hit("a-new", "新智能体", base.Add(2*time.Hour)),
	}}
	note := &fakeSearcher{typ: TypeVoiceNote, hits: []Hit{
		hit("n-mid", "中间速记", base.Add(time.Hour)),
	}}
	svc := newTestService(agent, note)

	res, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	// 混合扁平列表按 updated_at 降序，与搜索器注册顺序无关
	wantIDs := []string{"a-new", "n-mid", "a-old"}
	if len(res.Results) != len(wantIDs) {
		t.Fatalf("应聚合 3 条，得到 %d: %+v", len(res.Results), res.Results)
	}
	for i, want := range wantIDs {
		if res.Results[i].ID != want {
			t.Fatalf("第 %d 条应为 %s，得到 %s: %+v", i, want, res.Results[i].ID, res.Results)
		}
	}
	if res.Query != "词" {
		t.Fatalf("query 应回显规整后的关键词: %+v", res)
	}
}

func TestSearchTrimsAndEchoesQuery(t *testing.T) {
	svc := newTestService()
	res, err := svc.Search(context.Background(), "u1", "  关键词  ", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Query != "关键词" {
		t.Fatalf("query 应去首尾空白: %q", res.Query)
	}
}

func TestSearchPassesLimitToSearchers(t *testing.T) {
	agent := &fakeSearcher{typ: TypeAgent}
	note := &fakeSearcher{typ: TypeVoiceNote}
	svc := newTestService(agent, note)
	if _, err := svc.Search(context.Background(), "u1", "词", nil, 7); err != nil {
		t.Fatal(err)
	}
	for _, se := range []*fakeSearcher{agent, note} {
		if _, _, lim := se.args(); lim != 7 {
			t.Fatalf("每类 limit 应透传 7，得到 %d", lim)
		}
	}
}

func TestSearchTypesFilterOnlyCallsRequested(t *testing.T) {
	agent := &fakeSearcher{typ: TypeAgent, hits: []Hit{hit("a1", "智能体", base)}}
	note := &fakeSearcher{typ: TypeVoiceNote, hits: []Hit{hit("n1", "速记", base)}}
	svc := newTestService(agent, note)

	res, err := svc.Search(context.Background(), "u1", "词", []string{TypeVoiceNote}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if agent.callCount() != 0 {
		t.Fatalf("未指定的类型不应被调用")
	}
	if note.callCount() != 1 {
		t.Fatalf("指定类型应恰好调用一次，得到 %d", note.callCount())
	}
	if len(res.Results) != 1 || res.Results[0].Type != TypeVoiceNote {
		t.Fatalf("结果应只含速记: %+v", res.Results)
	}
}

func TestSearchTypesDeduplicated(t *testing.T) {
	note := &fakeSearcher{typ: TypeVoiceNote}
	svc := newTestService(note)
	if _, err := svc.Search(context.Background(), "u1", "词", []string{TypeVoiceNote, TypeVoiceNote}, 20); err != nil {
		t.Fatal(err)
	}
	// 去重后只调用一次
	if note.callCount() != 1 {
		t.Fatalf("重复 types 应去重，调用次数 %d", note.callCount())
	}
}

func TestSearchSingleFailureIsolated(t *testing.T) {
	agent := &fakeSearcher{typ: TypeAgent, err: errors.New("数据库不可用")}
	note := &fakeSearcher{typ: TypeVoiceNote, hits: []Hit{hit("n1", "速记", base)}}
	svc := newTestService(agent, note)

	res, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatalf("单类失败不应让整体失败: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].Type != TypeVoiceNote {
		t.Fatalf("成功的类型应照常返回: %+v", res.Results)
	}
	if agent.callCount() != 1 {
		t.Fatalf("失败的类型应被调用过一次: %d", agent.callCount())
	}
}

func TestSearchSlowSearcherTimesOut(t *testing.T) {
	slow := &fakeSearcher{typ: TypeAgent, delay: 200 * time.Millisecond, hits: []Hit{hit("a1", "智能体", base)}}
	fast := &fakeSearcher{typ: TypeVoiceNote, hits: []Hit{hit("n1", "速记", base)}}
	svc := newTestService(slow, fast)
	svc.timeout = 20 * time.Millisecond

	start := time.Now()
	res, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatalf("超时不该让整体失败: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
		t.Fatalf("超时应尽快返回（实际 %v）", elapsed)
	}
	if len(res.Results) != 1 || res.Results[0].Type != TypeVoiceNote {
		t.Fatalf("未超时的类型应照常返回: %+v", res.Results)
	}
}

func TestSearchNoConversationSearcherSkipsQuietly(t *testing.T) {
	// 没有会话搜索器：types 里带 conversation 应返回空而不是报错
	note := &fakeSearcher{typ: TypeVoiceNote}
	svc := newTestService(note)
	res, err := svc.Search(context.Background(), "u1", "词", []string{TypeConversation}, 20)
	if err != nil {
		t.Fatalf("无会话搜索器时不应报错: %v", err)
	}
	if len(res.Results) != 0 {
		t.Fatalf("无会话搜索器时应返回空: %+v", res.Results)
	}
	if note.callCount() != 0 {
		t.Fatalf("types 只含 conversation 时不应调其他搜索器")
	}

	// 混合请求：会话为空、其余类型照常
	agent := &fakeSearcher{typ: TypeAgent, hits: []Hit{hit("a1", "智能体", base)}}
	svc = newTestService(agent, note)
	res, err = svc.Search(context.Background(), "u1", "词", []string{TypeConversation, TypeAgent}, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].Type != TypeAgent {
		t.Fatalf("有搜索器的类型应照常返回: %+v", res.Results)
	}
}

func TestSearchHitToItemNullableFields(t *testing.T) {
	// snippet/kb_id/message_id 为空 → 输出 null；非空 → 输出值
	agent := &fakeSearcher{typ: TypeAgent, hits: []Hit{hit("a1", "智能体", base)}}
	doc := &fakeSearcher{typ: TypeDocument, hits: []Hit{{
		ID:              "d1",
		Title:           "文档",
		Snippet:         "命中片段",
		KnowledgeBaseID: "kb1",
		CreatedAt:       base,
		UpdatedAt:       base,
	}}}
	note := &fakeSearcher{typ: TypeVoiceNote, hits: []Hit{{
		ID: "n1", Title: "速记", Snippet: "", CreatedAt: time.Time{}, UpdatedAt: base,
	}}}
	svc := newTestService(agent, doc, note)

	res, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 3 {
		t.Fatalf("应聚合 3 条: %+v", res.Results)
	}
	byType := map[string]Item{}
	for _, it := range res.Results {
		byType[it.Type] = it
	}
	a := byType[TypeAgent]
	if a.Snippet != nil || a.KnowledgeBaseID != nil || a.MessageID != nil || a.CreatedAt == nil {
		t.Fatalf("智能体命中的可空字段应全为 null、created_at 应有值: %+v", a)
	}
	d := byType[TypeDocument]
	if d.Snippet == nil || *d.Snippet != "命中片段" || d.KnowledgeBaseID == nil || *d.KnowledgeBaseID != "kb1" {
		t.Fatalf("文档命中的 snippet 与 knowledge_base_id 应有值: %+v", d)
	}
	if d.MessageID != nil {
		t.Fatalf("文档命中的 message_id 应为 null: %+v", d)
	}
	n := byType[TypeVoiceNote]
	if n.Snippet != nil || n.CreatedAt != nil {
		t.Fatalf("速记命中（无正文）snippet/created_at 应为 null: %+v", n)
	}
}

func TestSearchSameTimestampStableOrder(t *testing.T) {
	// 同一 updated_at：按类型名再按 ID 稳定排序，两次请求顺序一致
	doc := &fakeSearcher{typ: TypeDocument, hits: []Hit{hit("d2", "文档2", base), hit("d1", "文档1", base)}}
	agent := &fakeSearcher{typ: TypeAgent, hits: []Hit{hit("a1", "智能体", base)}}
	svc := newTestService(doc, agent)

	first, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Search(context.Background(), "u1", "词", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{TypeAgent, TypeDocument, TypeDocument}
	for i, w := range want {
		if first.Results[i].Type != w {
			t.Fatalf("第 %d 条类型应为 %s: %+v", i, w, first.Results)
		}
		if first.Results[i].ID != second.Results[i].ID {
			t.Fatalf("两次请求顺序应一致: %+v vs %+v", first.Results, second.Results)
		}
	}
}
