package voicenote

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// search_test.go：全局搜索窄接口（Service.Search）的单测。内存假仓储在
// fakeStore 上补 Search 方法（语义与真实 SQL 对齐：只搜本人、标题与转写
// 文本子串匹配、少于 2 字只匹配标题、updated_at 降序）；snippet 的裁剪在
// 服务层，这里一并覆盖。

// searchableStore 在 fakeStore 上补全局搜索，同时满足 store 与 searchStore。
type searchableStore struct {
	*fakeStore
	seq int // seed 时间戳序号：保证 updated_at 随写入顺序递增
}

func (f *searchableStore) seedNextTime() time.Time {
	f.seq++
	return fixedTime.Add(time.Duration(f.seq) * time.Minute)
}

// seedNoteWithText 直接落一篇带标题与转写全文的速记（绕过转写流水线），
// 返回速记 ID。
func (f *searchableStore) seedNoteWithText(t *testing.T, userID, title, text string) string {
	t.Helper()
	now := f.seedNextTime()
	n := &VoiceNote{
		ID:           fmt.Sprintf("search-note-%d", f.seq),
		UserID:       userID,
		Title:        title,
		Status:       StatusReady,
		SegmentCount: 1,
		Text:         text,
		RefineStatus: RefineNone,
		Tags:         TagList{},
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := f.InsertNote(context.Background(), n, nil); err != nil {
		t.Fatal(err)
	}
	return n.ID
}

func (f *searchableStore) Search(_ context.Context, userID, q string, limit int) ([]VoiceNote, error) {
	lower := strings.ToLower(q)
	var all []VoiceNote
	for _, n := range f.notes {
		if n.UserID != userID {
			continue
		}
		// 与真实 SQL 口径对齐：少于 2 个字的查询只匹配标题
		if utf8.RuneCountInString(q) >= searchMinBodyRunes {
			if strings.Contains(strings.ToLower(n.Title), lower) ||
				strings.Contains(strings.ToLower(n.Text), lower) {
				all = append(all, *n)
			}
		} else if strings.Contains(strings.ToLower(n.Title), lower) {
			all = append(all, *n)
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
	svc := NewService(st, newFakeFiles(), newFakeASR(nil), &fakeChat{}, nopLogger()).
		withNow(func() time.Time { return fixedTime })
	return st, svc
}

func TestSearchMatchesTitleAndTranscript(t *testing.T) {
	st, svc := newSearchFixture()
	titleHit := st.seedNoteWithText(t, "u1", "会议速记", "讨论预算安排")
	textHit := st.seedNoteWithText(t, "u1", "随手记", "会上提到会议纪要待整理")

	got, err := svc.Search(context.Background(), "u1", "会议", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("标题与转写都应命中: %+v", got)
	}
	// updated_at 降序：后写入的随手记在前
	if got[0].ID != textHit || got[1].ID != titleHit {
		t.Fatalf("应按 updated_at 降序: %+v", got)
	}
	// 标题命中不给片段；转写命中给片段
	if got[1].Snippet != nil {
		t.Fatalf("标题命中不应有片段: %+v", got[1])
	}
	if got[0].Snippet == nil || !strings.Contains(*got[0].Snippet, "会议") {
		t.Fatalf("转写命中应有片段: %+v", got[0])
	}
}

func TestSearchShortQueryOnlyTitle(t *testing.T) {
	st, svc := newSearchFixture()
	st.seedNoteWithText(t, "u1", "会议速记", "会上提到会议纪要")
	onlyText := st.seedNoteWithText(t, "u1", "随手记", "今天天气很好")

	// 单字「天」：只命中标题类；onlyText 的转写里有「天」但不应命中
	got, err := svc.Search(context.Background(), "u1", "天", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range got {
		if h.ID == onlyText {
			t.Fatalf("单字查询不应命中转写文本: %+v", got)
		}
	}
	if len(got) != 0 {
		t.Fatalf("没有标题含「天」的速记，应返回空: %+v", got)
	}
}

func TestSearchSnippetAroundSixtyChars(t *testing.T) {
	st, svc := newSearchFixture()
	// 命中处前后各留 100 字：片段应裁成 前60 + 命中词 + 后60 = 122 字
	prefix := strings.Repeat("前", 100)
	suffix := strings.Repeat("后", 100)
	st.seedNoteWithText(t, "u1", "随手记", prefix+"关键词"+suffix)

	got, err := svc.Search(context.Background(), "u1", "关键词", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Snippet == nil {
		t.Fatalf("应命中且带片段: %+v", got)
	}
	snippet := []rune(*got[0].Snippet)
	if len(snippet) != 60+utf8.RuneCountInString("关键词")+60 {
		t.Fatalf("片段应为命中处前后各 60 字，得到 %d 字: %s", len(snippet), *got[0].Snippet)
	}
	if !strings.HasPrefix(*got[0].Snippet, strings.Repeat("前", 60)) ||
		!strings.HasSuffix(*got[0].Snippet, strings.Repeat("后", 60)) {
		t.Fatalf("片段应以命中处前 60 字开头、后 60 字结尾: %s", *got[0].Snippet)
	}
}

func TestSearchSnippetShortTextUnclipped(t *testing.T) {
	st, svc := newSearchFixture()
	st.seedNoteWithText(t, "u1", "随手记", "短文本提到预算")

	got, err := svc.Search(context.Background(), "u1", "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Snippet == nil {
		t.Fatalf("应命中且带片段: %+v", got)
	}
	if *got[0].Snippet != "短文本提到预算" {
		t.Fatalf("短文本片段应原样给出: %q", *got[0].Snippet)
	}
}

func TestSearchOnlyOwnNotes(t *testing.T) {
	st, svc := newSearchFixture()
	st.seedNoteWithText(t, "u1", "会议速记", "讨论预算")
	got, err := svc.Search(context.Background(), "u2", "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("别人的速记不应被搜到: %+v", got)
	}
}

func TestSearchRespectsLimit(t *testing.T) {
	st, svc := newSearchFixture()
	for i := 0; i < 3; i++ {
		st.seedNoteWithText(t, "u1", "晨间速记"+string(rune('a'+i)), "")
	}
	got, err := svc.Search(context.Background(), "u1", "晨间", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit=2 应只返回 2 条，得到 %d", len(got))
	}
}

func TestSearchBlankQueryReturnsEmpty(t *testing.T) {
	_, svc := newSearchFixture()
	got, err := svc.Search(context.Background(), "u1", "   ", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("空白查询应返回空: %+v", got)
	}
}

func TestSearchWithoutSearchStoreReturnsEmpty(t *testing.T) {
	// 假仓储没实现 searchStore：不应报错，按空结果处理（老单测兼容）
	svc := NewService(newFakeStore(), newFakeFiles(), newFakeASR(nil), &fakeChat{}, nopLogger())
	got, err := svc.Search(context.Background(), "u1", "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("未接搜索仓储时应返回空: %+v", got)
	}
}
