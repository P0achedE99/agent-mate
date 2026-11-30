package note

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// service_test.go：service 层单测，仓储与对话来源都用内存假实现
//（不连任何外部服务）。集成路径（真实 PostgreSQL、迁移与 GORM 行为）
// 见 int_test.go。

// fakeStore 内存版 store：按用户隔离，排序口径与 repo 一致
// （updated_at 倒序、同刻按 id 倒序）。
type fakeStore struct {
	notes map[string]Note
}

func newFakeStore() *fakeStore {
	return &fakeStore{notes: map[string]Note{}}
}

func (f *fakeStore) CreateNote(_ context.Context, n *Note) error {
	f.notes[n.ID] = *n
	return nil
}

func (f *fakeStore) GetNote(_ context.Context, userID, id string) (*Note, error) {
	n, ok := f.notes[id]
	if !ok || n.UserID != userID {
		return nil, errRowGone
	}
	return &n, nil
}

func (f *fakeStore) ListNotes(_ context.Context, userID string, fl ListFilter, page, pageSize int) ([]Note, int64, error) {
	rows := f.filterNotes(userID, fl)
	out := make([]Note, 0, pageSize)
	start := (page - 1) * pageSize
	for i := start; i < len(rows) && i < start+pageSize; i++ {
		out = append(out, rows[i])
	}
	return out, int64(len(rows)), nil
}

// filterNotes 按 user + 过滤条件筛出笔记，updated_at 倒序、同刻按 id 倒序。
func (f *fakeStore) filterNotes(userID string, fl ListFilter) []Note {
	var rows []Note
	for _, n := range f.notes {
		if n.UserID != userID {
			continue
		}
		if fl.Tag != "" {
			found := false
			for _, t := range n.Tags {
				if t == fl.Tag {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if fl.Q != "" && !strings.Contains(n.Title, fl.Q) && !strings.Contains(n.Content, fl.Q) {
			continue
		}
		rows = append(rows, n)
	}
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0; j-- {
			a, b := rows[j-1], rows[j]
			if !a.UpdatedAt.Before(b.UpdatedAt) {
				continue
			}
			rows[j-1], rows[j] = rows[j], rows[j-1]
		}
	}
	return rows
}

func (f *fakeStore) UpdateNoteFields(_ context.Context, userID, id string, fields map[string]any) error {
	n, ok := f.notes[id]
	if !ok || n.UserID != userID {
		return errRowGone
	}
	applyFields(&n, fields)
	f.notes[id] = n
	return nil
}

func (f *fakeStore) DeleteNote(_ context.Context, userID, id string) error {
	n, ok := f.notes[id]
	if !ok || n.UserID != userID {
		return errRowGone
	}
	delete(f.notes, id)
	return nil
}

func (f *fakeStore) CountNotes(_ context.Context, userID string) (int64, error) {
	var n int64
	for _, v := range f.notes {
		if v.UserID == userID {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListTags(_ context.Context, userID string) ([]TagCount, error) {
	counts := map[string]int64{}
	for _, n := range f.notes {
		if n.UserID != userID {
			continue
		}
		for _, t := range n.Tags {
			counts[t]++
		}
	}
	var out []TagCount
	for t, c := range counts {
		out = append(out, TagCount{Tag: t, NoteCount: c})
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a, b := out[j-1], out[j]
			if a.NoteCount > b.NoteCount || (a.NoteCount == b.NoteCount && a.Tag <= b.Tag) {
				continue
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out, nil
}

func (f *fakeStore) SearchNotes(_ context.Context, userID, q string, limit int) ([]Note, error) {
	rows := f.filterNotes(userID, ListFilter{Q: q})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// applyFields 把 map 形状的列更新贴回结构体（只覆盖出现的键，与 GORM
// Updates 语义一致）。
func applyFields(n *Note, fields map[string]any) {
	if v, ok := fields["title"]; ok {
		n.Title = v.(string)
	}
	if v, ok := fields["content"]; ok {
		n.Content = v.(string)
	}
	if v, ok := fields["tags"]; ok {
		n.Tags = v.(TagList)
	}
	if v, ok := fields["updated_at"]; ok {
		n.UpdatedAt = v.(time.Time)
	}
}

// fakeConvSource 内存版 ConversationSource：固定返回一条助手消息。
type fakeConvSource struct {
	content string
	ok      bool
	err     error
}

func (s fakeConvSource) AssistantMessageContent(_ context.Context, _, _, _ string) (string, bool, error) {
	return s.content, s.ok, s.err
}

// ---- 测试环境 ----

const (
	userA = "01960000-0000-7000-8000-00000000001a"
	userB = "01960000-0000-7000-8000-00000000001b"
	convX = "01960000-0000-7000-8000-0000000000e1"
	msgX  = "01960000-0000-7000-8000-0000000000f1"
)

var testNow = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// newTestService 构造带假仓储、假对话来源与固定时钟的服务。
func newTestService() (*Service, *fakeStore) {
	st := newFakeStore()
	svc := NewService(st, zerolog.Nop()).withNow(func() time.Time { return testNow })
	svc.SetConversationSource(fakeConvSource{
		content: "第一段回答。\n\n第二段包含关键结论：PostgreSQL 数组很有用。",
		ok:      true,
	})
	return svc, st
}

// seedNote 直插一条笔记（排序、标签清单等批量预置用）。
func seedNote(st *fakeStore, id, userID, title, content string, tags []string, mins int) {
	up := testNow.Add(time.Duration(mins) * time.Minute)
	st.notes[id] = Note{
		ID: id, UserID: userID, Title: title, Content: content,
		Tags: TagList(tags), CreatedAt: testNow, UpdatedAt: up,
	}
}

// seedID 由序号拼一个合法 uuid 形状的 ID（测试预置用）。
func seedID(i int) string { return fmt.Sprintf("01960000-0000-7000-8000-%012d", i) }

// codeOf 取业务错误码（非业务错误视为测试失败）。
func codeOf(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		t.Fatal("应返回业务错误")
	}
	return errs.From(err).Code
}

func isNotFound(t *testing.T, err error) bool {
	t.Helper()
	e := errs.From(err)
	return e != nil && e.HTTP == 404
}

func ptr[T any](v T) *T { return &v }

// ---- 创建 ----

func TestCreateNormalizesTags(t *testing.T) {
	svc, st := newTestService()
	dto, err := svc.Create(context.Background(), userA, CreateRequest{
		Title:   " 周报要点 ",
		Content: "  # 周报\n\n本周完成了数组标签功能  ",
		Tags:    []string{" 工作 ", "工作", "AI", " ai ", "工作", strings.Repeat("标", 20)},
	})
	if err != nil {
		t.Fatalf("创建应成功: %v", err)
	}
	if dto.Title != "周报要点" || !strings.HasPrefix(dto.Content, "# 周报") {
		t.Fatalf("标题与正文应去首尾空白: %q %q", dto.Title, dto.Content)
	}
	// 去首尾空白、去重；大小写不同的算不同标签；恰好 20 字的放行
	if len(dto.Tags) != 4 || dto.Tags[0] != "工作" || dto.Tags[1] != "AI" || dto.Tags[2] != "ai" || dto.Tags[3] != strings.Repeat("标", 20) {
		t.Fatalf("标签应规整为去重后的清单，得到 %v", dto.Tags)
	}
	if dto.Source != nil {
		t.Fatalf("手工创建不应有来源: %+v", dto.Source)
	}
	if _, ok := st.notes[dto.ID]; !ok {
		t.Fatal("笔记应已落库")
	}
}

func TestCreateValidation(t *testing.T) {
	svc, _ := newTestService()
	cases := []struct {
		name    string
		title   string
		content string
		tags    []string
	}{
		{"标题纯空白", "   ", "正文", nil},
		{"正文纯空白", "标题", "   ", nil},
		{"标题超长", strings.Repeat("标", 201), "正文", nil},
		{"正文超长", "标题", strings.Repeat("字", 100001), nil},
		{"标签超个数", "标题", "正文", []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}},
		{"标签空白", "标题", "正文", []string{"  "}},
		{"标签超长", "标题", "正文", []string{strings.Repeat("长", 21)}},
	}
	for _, c := range cases {
		_, err := svc.Create(context.Background(), userA, CreateRequest{Title: c.title, Content: c.content, Tags: c.tags})
		if codeOf(t, err) != 15000 {
			t.Fatalf("%s 应 422/15000，得到 %v", c.name, err)
		}
	}
}

func TestCreateLimit2000(t *testing.T) {
	svc, st := newTestService()
	for i := 0; i < 2000; i++ {
		seedNote(st, seedID(i), userA, "t", "c", nil, 0)
	}
	_, err := svc.Create(context.Background(), userA, CreateRequest{Title: "x", Content: "y"})
	if codeOf(t, err) != 15001 {
		t.Fatalf("第 2001 条应 422/15001，得到 %v", err)
	}
	// 别的用户不受影响
	if _, err := svc.Create(context.Background(), userB, CreateRequest{Title: "x", Content: "y"}); err != nil {
		t.Fatalf("用户 B 不应受 A 的上限影响: %v", err)
	}
}

// ---- 列表 ----

func TestListOrderAndFilters(t *testing.T) {
	svc, st := newTestService()
	seedNote(st, seedID(101), userA, "新的", "正文一", []string{"工作"}, 30)
	seedNote(st, seedID(102), userA, "旧的", "正文二", []string{"生活"}, 10)
	seedNote(st, seedID(103), userA, "更旧", "工作相关的内容", []string{"工作", "AI"}, 5)
	seedNote(st, seedID(104), userB, "别人的", "不见", nil, 60)

	list, total, err := svc.List(context.Background(), userA, ListFilter{}, 1, 20)
	if err != nil {
		t.Fatalf("列表应成功: %v", err)
	}
	if total != 3 {
		t.Fatalf("total 应为 3，得到 %d", total)
	}
	if list[0].Title != "新的" || list[1].Title != "旧的" || list[2].Title != "更旧" {
		t.Fatalf("应按 updated_at 倒序: %v, %v, %v", list[0].Title, list[1].Title, list[2].Title)
	}

	// tag 精确匹配（区分大小写）
	list, total, _ = svc.List(context.Background(), userA, ListFilter{Tag: "工作"}, 1, 20)
	if total != 2 {
		t.Fatalf("按标签应剩 2 条: %d %v", total, list)
	}
	list, total, _ = svc.List(context.Background(), userA, ListFilter{Tag: "工作 "}, 1, 20)
	if total != 0 {
		t.Fatalf("带空格的 tag 是不同的标签，应剩 0 条: %d", total)
	}
	// q 匹配标题与正文
	list, total, _ = svc.List(context.Background(), userA, ListFilter{Q: "正文二"}, 1, 20)
	if total != 1 || list[0].Title != "旧的" {
		t.Fatalf("q 应匹配正文: %d %v", total, list)
	}
	// 用户隔离
	_, total, _ = svc.List(context.Background(), userB, ListFilter{}, 1, 20)
	if total != 1 {
		t.Fatalf("用户 B 应只看到自己的 1 条: %d", total)
	}
}

func TestListInvalidFilters(t *testing.T) {
	svc, _ := newTestService()
	_, _, err := svc.List(context.Background(), userA, ListFilter{Q: strings.Repeat("q", 101)}, 1, 20)
	if codeOf(t, err) != 15000 {
		t.Fatalf("q 超长应 422/15000，得到 %v", err)
	}
	_, _, err = svc.List(context.Background(), userA, ListFilter{Tag: strings.Repeat("长", 21)}, 1, 20)
	if codeOf(t, err) != 15000 {
		t.Fatalf("tag 超长应 422/15000，得到 %v", err)
	}
	_, _, err = svc.List(context.Background(), userA, ListFilter{Tag: "   "}, 1, 20)
	if codeOf(t, err) != 15000 {
		t.Fatalf("tag 纯空白应 422/15000，得到 %v", err)
	}
}

// ---- 详情、修改与删除 ----

func TestGetAndIsolation(t *testing.T) {
	svc, st := newTestService()
	dto, _ := svc.Create(context.Background(), userA, CreateRequest{Title: "一条", Content: "正文"})
	seedNote(st, seedID(201), userA, "带来源", "正文", nil, 0)

	got, err := svc.Get(context.Background(), userA, dto.ID)
	if err != nil || got.Title != "一条" {
		t.Fatalf("本人详情应成功: %v %v", err, got)
	}
	// 别人的 → 404
	_, err = svc.Get(context.Background(), userB, dto.ID)
	if !isNotFound(t, err) {
		t.Fatalf("别人的应 404，得到 %v", err)
	}
	// 不存在的 → 404
	_, err = svc.Get(context.Background(), userA, seedID(999))
	if !isNotFound(t, err) {
		t.Fatalf("不存在的应 404，得到 %v", err)
	}
	// 非法 ID → 404
	if _, err = svc.Get(context.Background(), userA, "short"); !isNotFound(t, err) {
		t.Fatalf("非法 ID 应 404，得到 %v", err)
	}
}

func TestUpdatePartialAndTags(t *testing.T) {
	svc, _ := newTestService()
	dto, _ := svc.Create(context.Background(), userA, CreateRequest{Title: "原题", Content: "原文", Tags: []string{"旧"}})

	// 只改标题
	updated, err := svc.Update(context.Background(), userA, dto.ID, UpdateRequest{Title: ptr("新题")})
	if err != nil {
		t.Fatalf("修改应成功: %v", err)
	}
	if updated.Title != "新题" || updated.Content != "原文" || len(updated.Tags) != 1 || updated.Tags[0] != "旧" {
		t.Fatalf("只应更新出现的字段: %+v", updated)
	}

	// tags 整组替换
	updated, _ = svc.Update(context.Background(), userA, dto.ID, UpdateRequest{Tags: ptr([]string{"新一", "新一", " 新二 "})})
	if len(updated.Tags) != 2 || updated.Tags[0] != "新一" || updated.Tags[1] != "新二" {
		t.Fatalf("tags 应整组替换并去重: %v", updated.Tags)
	}

	// tags 显式 null → 清空
	updated, err = svc.Update(context.Background(), userA, dto.ID, UpdateRequest{Tags: ptr([]string(nil))})
	if err != nil {
		t.Fatalf("清空标签应成功: %v", err)
	}
	if len(updated.Tags) != 0 {
		t.Fatalf("tags 应清空: %v", updated.Tags)
	}

	// 空请求体 → 422
	_, err = svc.Update(context.Background(), userA, dto.ID, UpdateRequest{})
	if codeOf(t, err) != 15000 {
		t.Fatalf("空修改应 422/15000，得到 %v", err)
	}
	// 校验失败 → 422
	_, err = svc.Update(context.Background(), userA, dto.ID, UpdateRequest{Content: ptr(strings.Repeat("字", 100001))})
	if codeOf(t, err) != 15000 {
		t.Fatalf("正文超长应 422/15000，得到 %v", err)
	}
	// 别人的 → 404
	if _, err = svc.Update(context.Background(), userB, dto.ID, UpdateRequest{Title: ptr("偷改")}); !isNotFound(t, err) {
		t.Fatalf("别人的应 404，得到 %v", err)
	}
}

func TestDeleteAndIsolation(t *testing.T) {
	svc, _ := newTestService()
	dto, _ := svc.Create(context.Background(), userA, CreateRequest{Title: "待删", Content: "正文"})
	// 别人删 → 404
	if err := svc.Delete(context.Background(), userB, dto.ID); !isNotFound(t, err) {
		t.Fatalf("别人的删除应 404，得到 %v", err)
	}
	if err := svc.Delete(context.Background(), userA, dto.ID); err != nil {
		t.Fatalf("本人删除应成功: %v", err)
	}
	// 再删 → 404
	if err := svc.Delete(context.Background(), userA, dto.ID); !isNotFound(t, err) {
		t.Fatalf("重复删除应 404，得到 %v", err)
	}
}

// ---- 标签清单 ----

func TestListTagsOrderAndIsolation(t *testing.T) {
	svc, st := newTestService()
	seedNote(st, seedID(301), userA, "一", "正文", []string{"工作", "AI"}, 3)
	seedNote(st, seedID(302), userA, "二", "正文", []string{"工作"}, 2)
	seedNote(st, seedID(303), userA, "三", "正文", []string{"生活"}, 1)
	seedNote(st, seedID(304), userB, "别人的", "正文", []string{"工作"}, 1)

	tags, err := svc.ListTags(context.Background(), userA)
	if err != nil {
		t.Fatalf("标签清单应成功: %v", err)
	}
	if len(tags) != 3 {
		t.Fatalf("应有 3 个标签: %+v", tags)
	}
	if tags[0].Tag != "工作" || tags[0].NoteCount != 2 {
		t.Fatalf("笔记数最多的标签应在最前: %+v", tags[0])
	}
	// 同数按标签名升序：AI 与生活各 1 条
	if tags[1].Tag != "AI" || tags[2].Tag != "生活" {
		t.Fatalf("同数标签应按名升序: %+v", tags[1:])
	}
	// B 只看到自己的
	tags, _ = svc.ListTags(context.Background(), userB)
	if len(tags) != 1 || tags[0].Tag != "工作" || tags[0].NoteCount != 1 {
		t.Fatalf("B 只应看到自己的标签: %+v", tags)
	}
}

// ---- 从消息收藏 ----

func TestFromMessageWholeAndExcerpt(t *testing.T) {
	svc, _ := newTestService()

	// 整条回答：无标题 → 取内容前 40 字
	dto, err := svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX,
		MessageID:      msgX,
		Tags:           []string{"工作"},
	})
	if err != nil {
		t.Fatalf("整条收藏应成功: %v", err)
	}
	if dto.Content != "第一段回答。\n\n第二段包含关键结论：PostgreSQL 数组很有用。" {
		t.Fatalf("整条收藏的正文应是消息全文: %q", dto.Content)
	}
	if dto.Source == nil || dto.Source.ConversationID != convX || dto.Source.MessageID != msgX {
		t.Fatalf("来源应对上: %+v", dto.Source)
	}
	if len(dto.Tags) != 1 || dto.Tags[0] != "工作" {
		t.Fatalf("标签应落库: %v", dto.Tags)
	}
	if got, _ := svc.Get(context.Background(), userA, dto.ID); got == nil {
		t.Fatal("应可按 ID 取回")
	}

	// 片段：excerpt 是子串 → 存片段
	dto, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX,
		MessageID:      msgX,
		Excerpt:        ptr("第二段包含关键结论：PostgreSQL 数组很有用。"),
		Title:          ptr("手动标题"),
	})
	if err != nil {
		t.Fatalf("片段收藏应成功: %v", err)
	}
	if dto.Content != "第二段包含关键结论：PostgreSQL 数组很有用。" || dto.Title != "手动标题" {
		t.Fatalf("片段收藏的正文与标题不对: %q %q", dto.Title, dto.Content)
	}

	// 标题不给时取内容前 40 字
	long := strings.Repeat("长", 50)
	svc2, _ := newTestService()
	svc2.SetConversationSource(fakeConvSource{content: long, ok: true})
	dto, err = svc2.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if err != nil {
		t.Fatalf("无标题收藏应成功: %v", err)
	}
	if len([]rune(dto.Title)) != 40 {
		t.Fatalf("自动标题应取内容前 40 字，得到 %d 字: %q", len([]rune(dto.Title)), dto.Title)
	}
}

func TestFromMessageRejections(t *testing.T) {
	svc, _ := newTestService()

	// ID 形状不对 → 15000
	_, err := svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: "abc", MessageID: msgX})
	if codeOf(t, err) != 15000 {
		t.Fatalf("conversation_id 非法应 15000，得到 %v", err)
	}
	// excerpt 空白 / 超长 → 15000
	_, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX, MessageID: msgX, Excerpt: ptr("   ")})
	if codeOf(t, err) != 15000 {
		t.Fatalf("excerpt 空白应 15000，得到 %v", err)
	}
	_, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX, MessageID: msgX, Excerpt: ptr(strings.Repeat("长", 2001))})
	if codeOf(t, err) != 15000 {
		t.Fatalf("excerpt 超长应 15000，得到 %v", err)
	}
	// excerpt 不是子串 → 15002
	_, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX, MessageID: msgX, Excerpt: ptr("不存在的一段话")})
	if codeOf(t, err) != 15002 {
		t.Fatalf("excerpt 非子串应 15002，得到 %v", err)
	}
	// 标题 / 标签不合法 → 15000
	_, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX, MessageID: msgX, Title: ptr("  ")})
	if codeOf(t, err) != 15000 {
		t.Fatalf("标题空白应 15000，得到 %v", err)
	}
	_, err = svc.CreateFromMessage(context.Background(), userA, FromMessageRequest{
		ConversationID: convX, MessageID: msgX, Tags: []string{strings.Repeat("长", 21)}})
	if codeOf(t, err) != 15000 {
		t.Fatalf("标签超长应 15000，得到 %v", err)
	}

	// 源消息正文为空 → 15002
	svc2, _ := newTestService()
	svc2.SetConversationSource(fakeConvSource{content: "   ", ok: true})
	_, err = svc2.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if codeOf(t, err) != 15002 {
		t.Fatalf("源消息正文为空应 15002，得到 %v", err)
	}

	// 归属对不上（别人的会话 / 消息不存在 / 非助手消息）→ 404，不区分原因
	svc3, _ := newTestService()
	svc3.SetConversationSource(fakeConvSource{content: "正文", ok: false})
	_, err = svc3.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if !isNotFound(t, err) {
		t.Fatalf("归属对不上应 404，得到 %v", err)
	}
	// 网关故障 → 内部错误（不是 404，不吞基础设施故障）
	svc4, _ := newTestService()
	svc4.SetConversationSource(fakeConvSource{err: context.DeadlineExceeded})
	_, err = svc4.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if errs.From(err).HTTP != 500 {
		t.Fatalf("网关故障应 500，得到 %v", err)
	}
	// 网关未注入 → 15002
	svc5, st5 := newTestService()
	svc5.convs = nil
	_, err = svc5.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if codeOf(t, err) != 15002 {
		t.Fatalf("网关未注入应 15002，得到 %v", err)
	}
	// 数量上限照常生效
	for i := 0; i < 2000; i++ {
		seedNote(st5, seedID(1000+i), userA, "t", "c", nil, 0)
	}
	svc5.SetConversationSource(fakeConvSource{content: "正文", ok: true})
	_, err = svc5.CreateFromMessage(context.Background(), userA, FromMessageRequest{ConversationID: convX, MessageID: msgX})
	if codeOf(t, err) != 15001 {
		t.Fatalf("第 2001 条收藏应 15001，得到 %v", err)
	}
}

// ---- 全局搜索 ----

func TestSearchHits(t *testing.T) {
	svc, _ := newTestService()
	svc.Create(context.Background(), userA, CreateRequest{
		Title: "数组笔记", Content: "PostgreSQL 的 text[] 数组与 GIN 索引用法",
	})
	svc.Create(context.Background(), userA, CreateRequest{Title: "另一篇", Content: "完全无关的内容"})
	svc.Create(context.Background(), userB, CreateRequest{Title: "别人的数组笔记", Content: "别人的内容"})

	// 标题命中：无片段
	hits, err := svc.Search(context.Background(), userA, "数组笔记", 20)
	if err != nil || len(hits) != 1 {
		t.Fatalf("标题命中应有 1 条: %v %v", err, hits)
	}
	if hits[0].Snippet != nil {
		t.Fatalf("标题命中不应有片段: %v", *hits[0].Snippet)
	}
	// 正文命中：带片段
	hits, err = svc.Search(context.Background(), userA, "GIN 索引", 20)
	if err != nil || len(hits) != 1 {
		t.Fatalf("正文命中应有 1 条: %v %v", err, hits)
	}
	if hits[0].Snippet == nil || !strings.Contains(*hits[0].Snippet, "GIN 索引") {
		t.Fatalf("正文命中应带片段: %v", hits[0].Snippet)
	}
	// 用户隔离
	hits, _ = svc.Search(context.Background(), userB, "数组", 20)
	if len(hits) != 1 || hits[0].Title != "别人的数组笔记" {
		t.Fatalf("用户 B 只应看到自己的: %+v", hits)
	}
}
