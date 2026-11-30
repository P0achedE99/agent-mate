package chat

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// search_test.go：全局搜索窄接口（Service.Search）的单测。数据访问走
// fakes_test.go 里的假仓储（语义与真实 SQL 对齐：只搜本人、标题恒匹配、
// 少于 2 字只匹配标题、正文只取每会话最近一条命中、按最近消息时间降序）；
// 片段的裁剪在服务层，这里一并覆盖。

// searchBase 是用例共用的基准时刻，各会话/消息按分钟递增保证排序可断言。
var searchBase = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// seedSearchConversation 落一条会话，返回会话 ID。
func seedSearchConversation(t *testing.T, st *fakeStore, userID, title string, at time.Time, archived bool) string {
	t.Helper()
	c := Conversation{
		ID:        testID(9000 + st.nextConv + 1),
		UserID:    userID,
		AgentID:   testAgentID,
		Title:     title,
		Archived:  archived,
		Variables: VarMap{},
		CreatedAt: at,
		UpdatedAt: at,
	}
	st.nextConv++
	if err := st.CreateConversation(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

// seedSearchMessage 落一条消息，返回消息 ID。
func seedSearchMessage(t *testing.T, st *fakeStore, userID, convID, content string, at time.Time) string {
	t.Helper()
	m := Message{
		ID:             testID(9500 + st.nextMsg + 1),
		ConversationID: convID,
		UserID:         userID,
		Role:           RoleUser,
		Content:        content,
		Status:         StatusCompleted,
		CreatedAt:      at,
	}
	st.nextMsg++
	if err := st.InsertMessage(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

// newSearchFixture 组装带假依赖的搜索用服务。
func newSearchFixture() (*fakeStore, *Service) {
	st, ag, ch, fl, mq := defaultFakes()
	return st, newTestService(st, ag, ch, fl, mq, nil)
}

func TestChatSearchTitleHit(t *testing.T) {
	st, svc := newSearchFixture()
	seedSearchConversation(t, st, testUserID, "周报讨论", searchBase.Add(time.Minute), false)
	// 查询词不带命中词的会话不应混入
	seedSearchConversation(t, st, testUserID, "随手记", searchBase.Add(2*time.Minute), false)

	got, err := svc.Search(context.Background(), testUserID, "  周报  ", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("标题命中应恰好 1 条（查询词应去首尾空白）: %+v", got)
	}
	if got[0].Title != "周报讨论" {
		t.Fatalf("命中标题应为会话标题: %+v", got[0])
	}
	if got[0].Snippet != "" || got[0].MessageID != "" {
		t.Fatalf("标题命中不应有片段与消息 ID: %+v", got[0])
	}
	if got[0].CreatedAt.IsZero() || got[0].UpdatedAt.IsZero() {
		t.Fatalf("命中应带会话时间: %+v", got[0])
	}
}

func TestChatSearchContentHitSnippetAroundSixty(t *testing.T) {
	st, svc := newSearchFixture()
	conv := seedSearchConversation(t, st, testUserID, "随手记", searchBase.Add(time.Minute), false)
	// 命中处前后各留 100 个中文字（多字节）：片段应裁成 前60 + 命中词 + 后60
	prefix := strings.Repeat("前", 100)
	suffix := strings.Repeat("后", 100)
	msg := seedSearchMessage(t, st, testUserID, conv, prefix+"关键词"+suffix, searchBase.Add(2*time.Minute))

	got, err := svc.Search(context.Background(), testUserID, "关键词", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("正文命中应恰好 1 条: %+v", got)
	}
	if got[0].MessageID != msg {
		t.Fatalf("正文命中应带消息 ID %s: %+v", msg, got[0])
	}
	snippet := []rune(got[0].Snippet)
	if len(snippet) != 60+utf8.RuneCountInString("关键词")+60 {
		t.Fatalf("片段应为命中处前后各 60 字，得到 %d 字: %s", len(snippet), got[0].Snippet)
	}
	if !strings.HasPrefix(got[0].Snippet, strings.Repeat("前", 60)) ||
		!strings.HasSuffix(got[0].Snippet, strings.Repeat("后", 60)) {
		t.Fatalf("片段应以命中处前 60 字开头、后 60 字结尾（多字节不被切断）: %s", got[0].Snippet)
	}
}

func TestChatSearchContentHitShortTextUnclipped(t *testing.T) {
	st, svc := newSearchFixture()
	conv := seedSearchConversation(t, st, testUserID, "随手记", searchBase, false)
	seedSearchMessage(t, st, testUserID, conv, "短文本提到预算", searchBase.Add(time.Minute))

	got, err := svc.Search(context.Background(), testUserID, "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Snippet != "短文本提到预算" {
		t.Fatalf("短文本片段应原样给出: %+v", got)
	}
}

func TestChatSearchBothHitsPreferBody(t *testing.T) {
	st, svc := newSearchFixture()
	conv := seedSearchConversation(t, st, testUserID, "预算讨论", searchBase, false)
	// 会话里更早的消息也含命中词：应取最近的一条
	seedSearchMessage(t, st, testUserID, conv, "预算初稿", searchBase.Add(time.Minute))
	latest := seedSearchMessage(t, st, testUserID, conv, "预算定稿了", searchBase.Add(2*time.Minute))

	got, err := svc.Search(context.Background(), testUserID, "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("两类都命中应合并为 1 条: %+v", got)
	}
	if got[0].MessageID != latest {
		t.Fatalf("应取最近的一条命中消息 %s: %+v", latest, got[0])
	}
	if got[0].Title != "预算讨论" {
		t.Fatalf("正文命中时标题信息不应丢失: %+v", got[0])
	}
	if !strings.Contains(got[0].Snippet, "预算定稿了") {
		t.Fatalf("片段应来自正文命中: %+v", got[0])
	}
}

func TestChatSearchOnlyOwnConversations(t *testing.T) {
	st, svc := newSearchFixture()
	seedSearchConversation(t, st, testUserID, "周报讨论", searchBase, false)
	conv := seedSearchConversation(t, st, testUserID, "随手记", searchBase.Add(time.Minute), false)
	seedSearchMessage(t, st, testUserID, conv, "提到预算", searchBase.Add(2*time.Minute))

	got, err := svc.Search(context.Background(), testOtherID, "预算", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("别人的会话不应被搜到: %+v", got)
	}
}

func TestChatSearchArchivedFound(t *testing.T) {
	st, svc := newSearchFixture()
	seedSearchConversation(t, st, testUserID, "旧会话讨论周报", searchBase, true)

	got, err := svc.Search(context.Background(), testUserID, "周报", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("归档的会话也应被搜到: %+v", got)
	}
}

func TestChatSearchShortQueryTitleOnly(t *testing.T) {
	st, svc := newSearchFixture()
	// 单字「天」：标题命中的应返回；只在正文里出现的不应命中
	seedSearchConversation(t, st, testUserID, "今天天气", searchBase, false)
	onlyBody := seedSearchConversation(t, st, testUserID, "随手记", searchBase.Add(time.Minute), false)
	seedSearchMessage(t, st, testUserID, onlyBody, "今天天气很好", searchBase.Add(2*time.Minute))

	got, err := svc.Search(context.Background(), testUserID, "天", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID == onlyBody {
		t.Fatalf("单字查询只应进标题分支: %+v", got)
	}
}

func TestChatSearchRespectsLimit(t *testing.T) {
	st, svc := newSearchFixture()
	for i := 0; i < 3; i++ {
		seedSearchConversation(t, st, testUserID, "晨会记录"+string(rune('a'+i)), searchBase.Add(time.Duration(i)*time.Minute), false)
	}
	got, err := svc.Search(context.Background(), testUserID, "晨会", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit=2 应只返回 2 条，得到 %d", len(got))
	}
	// 按最近消息时间降序：后建的两条在前
	if got[0].Title != "晨会记录c" || got[1].Title != "晨会记录b" {
		t.Fatalf("应按最近消息时间降序: %+v", got)
	}
}

func TestChatSearchLimitDefaultsAndCaps(t *testing.T) {
	st, svc := newSearchFixture()
	for i := 0; i < 25; i++ {
		seedSearchConversation(t, st, testUserID, "记录"+string(rune('a'+i)), searchBase.Add(time.Duration(i)*time.Minute), false)
	}
	// limit<=0 落默认 20
	got, err := svc.Search(context.Background(), testUserID, "记录", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 20 {
		t.Fatalf("limit=0 应落默认 20 条，得到 %d", len(got))
	}
	// 超过 50 夹到 50：现有 25 条全回
	got, err = svc.Search(context.Background(), testUserID, "记录", 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 25 {
		t.Fatalf("上限夹取不应丢掉既有命中，得到 %d", len(got))
	}
}

func TestChatSearchBlankQueryReturnsEmpty(t *testing.T) {
	_, svc := newSearchFixture()
	got, err := svc.Search(context.Background(), testUserID, "   ", 20)
	if err != nil {
		t.Fatalf("空白查询应返回空而不是报错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("空白查询应返回空: %+v", got)
	}
}
