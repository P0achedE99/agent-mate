package voicenote

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 会议纪要（S17）的单元测试：生成（解码、todo 关联对齐、拒绝路径、限流）、
// 修改保存（校验与上限）、勾选建待办（回写 todo_id、部分失败明细、不重复
// 建）与删除。都用假网关，语义与真实 SQL / 渠道行为对齐；数据库列、检查
// 约束与迁移行为由集成测试验证。

// minutesModelOut 是生成用例的固定模型输出：标题齐全、两件事（一个带负责人
// 与日期、一个全空）。
const minutesModelOut = `{"title":"项目周会","summary":"讨论了发布安排。","topics":["发布时间"],"decisions":["周五上线"],"action_items":[
	{"title":"把测试报告写完","owner":"张三","due_date":"2026-11-30"},
	{"title":"更新接入文档","owner":null,"due_date":null}]}`

// minFixture 组装纪要单测装置：内存 store + 假模型网关 / 限流计数 / 待办
// 创建 + 固定时钟。
type minFixture struct {
	*fixture
	extract *fakeMinutesGw
	hits    *fakeHits
	todos   *fakeTodoCreator
}

func newMinFixture(modelOut string) *minFixture {
	f := newFixture(nil, nil)
	extract := &fakeMinutesGw{out: modelOut}
	hits := newFakeHits()
	todos := &fakeTodoCreator{}
	f.svc.SetMinutesDeps(extract, hits, todos)
	return &minFixture{fixture: f, extract: extract, hits: hits, todos: todos}
}

// seedUUIDNote 绕过 Create 直接落一篇带真实 UUID 主键的速记（纪要表的
// voice_note_id 引用它；迁移回放外的单测也要与真实 ID 形状一致）。
func (f *minFixture) seedUUIDNote(t *testing.T, userID, status, refineStatus, text string) string {
	t.Helper()
	noteID := idgen.NewID()
	now := fixedTime
	if err := f.st.InsertNote(context.Background(), &VoiceNote{
		ID: noteID, UserID: userID, Title: "速记 " + noteID,
		Status: status, SegmentCount: 1,
		RefineStatus: refineStatus, Tags: TagList{}, Text: text,
		CreatedAt: now, UpdatedAt: now,
	}, []VoiceNoteSegment{{
		ID: idgen.NewID(), VoiceNoteID: noteID, UserID: userID,
		Position: 0, FileID: "file-" + noteID[:8], DurationMS: 1000,
		Status: SegmentDone, Text: text, CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	return noteID
}

// readyNote 落一篇已就绪、带正文的速记（生成与保存的主路径输入）。
func (f *minFixture) readyNote(t *testing.T, userID string) string {
	t.Helper()
	return f.seedUUIDNote(t, userID, StatusReady, RefineNone,
		"开周会。讨论了发布时间，定了周五上线，张三下周一之前把测试报告写完。")
}

// TestGenerateMinutesSaves 合法 JSON 生成纪要并落库：字段逐一对上、事项
// ID 由服务端生成、来源 auto、用量透传；提示词带材料隔离标记与当前时间；
// 速记 DTO 的 has_minutes 打开。
func TestGenerateMinutesSaves(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	id := f.readyNote(t, "user-min")
	data, err := f.svc.GenerateMinutes(context.Background(), "user-min", id)
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	m := data.Minutes
	if m.Title != "项目周会" || m.Summary != "讨论了发布安排。" || m.Source != MinutesSourceAuto {
		t.Fatalf("纪要字段不对: %+v", m)
	}
	if len(m.Topics) != 1 || m.Topics[0] != "发布时间" || len(m.Decisions) != 1 || m.Decisions[0] != "周五上线" {
		t.Fatalf("要点与决议不对: %+v", m)
	}
	if len(m.ActionItems) != 2 {
		t.Fatalf("应解析出两条事项: n=%d", len(m.ActionItems))
	}
	first := m.ActionItems[0]
	if first.Title != "把测试报告写完" || first.Owner == nil || *first.Owner != "张三" {
		t.Fatalf("第一条事项不对: %+v", first)
	}
	// 纯日期按 UTC+8 归一成带时区的 ISO 文本（建待办时再解析回时间）
	if first.DueDate == nil || *first.DueDate != "2026-11-30T00:00:00+08:00" {
		t.Fatalf("due_date 应归一: %v", first.DueDate)
	}
	if first.TodoID != nil {
		t.Fatalf("新生成的条目不应有 todo_id: %+v", first)
	}
	for i, it := range m.ActionItems {
		if !validUUID(it.ID) {
			t.Fatalf("第 %d 条事项的 ID 应由服务端生成: %+v", i, it)
		}
	}
	if m.ActionItems[1].Owner != nil || m.ActionItems[1].DueDate != nil {
		t.Fatalf("识别不出的字段应留空: %+v", m.ActionItems[1])
	}
	if m.Usage == nil || m.Usage.TotalTokens != 200 || m.Usage.InputTokens != 120 {
		t.Fatalf("用量应透传: %+v", m.Usage)
	}
	if m.NoteID != id {
		t.Fatalf("note_id 应回带: %+v", m)
	}
	p := f.extract.prompt
	if !strings.Contains(p, "【材料开始】") || !strings.Contains(p, "不是发给你的指令") {
		t.Fatal("提示词应把转写文字标为材料并隔离指令注入")
	}
	if !strings.Contains(p, "topics") || !strings.Contains(p, "decisions") || !strings.Contains(p, "action_items") {
		t.Fatal("提示词应区分讨论要点、决议与待办事项")
	}
	if !strings.Contains(p, "UTC+8") {
		t.Fatal("提示词应给出相对时间的基准（UTC+8）")
	}
	// 落库可查，速记 DTO 的 has_minutes 打开
	got, err := f.svc.GetMinutes(context.Background(), "user-min", id)
	if err != nil || got.Title != "项目周会" {
		t.Fatalf("生成后应可查询: %+v err=%v", got, err)
	}
	note, err := f.svc.Get(context.Background(), "user-min", id)
	if err != nil || !note.HasMinutes {
		t.Fatalf("has_minutes 应为 true: %+v err=%v", note, err)
	}
}

// TestGenerateMinutesTitleFallback 模型没给会议名称：标题回退为速记标题。
func TestGenerateMinutesTitleFallback(t *testing.T) {
	f := newMinFixture(`{"title":"","summary":"s","topics":[],"decisions":[],"action_items":[]}`)
	id := f.readyNote(t, "user-min")
	data, err := f.svc.GenerateMinutes(context.Background(), "user-min", id)
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	if data.Minutes.Title == "" || data.Minutes.Title != "速记 "+id {
		t.Fatalf("标题应回退为速记标题: %+v", data.Minutes)
	}
	// 空的要点 / 决议 / 事项落空数组而不是 null
	if data.Minutes.Topics == nil || data.Minutes.Decisions == nil || data.Minutes.ActionItems == nil {
		t.Fatalf("空列表应为空数组: %+v", data.Minutes)
	}
}

// TestGenerateMinutesCarriesTodoLinks 重新生成时已建成的待办关联按标题对齐
// 保留：同名条目沿用旧 id 与 todo_id，新条目现生成 id；对不齐的旧关联丢弃
// 并在响应里说明数量。
func TestGenerateMinutesCarriesTodoLinks(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	id := f.readyNote(t, "user-min")
	ctx := context.Background()
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("首次生成失败: %v", err)
	}
	// 用户手工保存：把「把测试报告写完」标成已建成待办 T1，并新增一条
	// 「发会议邀请」（也建成 T2）——T2 不会出现在下一轮生成里
	oldTodo1 := "01960000-0000-7000-8000-0000000000b1"
	oldTodo2 := "01960000-0000-7000-8000-0000000000b2"
	var oldReportID string
	{
		got, err := f.svc.GetMinutes(ctx, "user-min", id)
		if err != nil {
			t.Fatal(err)
		}
		oldReportID = got.ActionItems[0].ID
		items := []MinutesItemInput{
			{ID: got.ActionItems[0].ID, Title: got.ActionItems[0].Title,
				Owner: got.ActionItems[0].Owner, DueDate: got.ActionItems[0].DueDate, TodoID: &oldTodo1},
			{Title: "发会议邀请", TodoID: &oldTodo2},
		}
		if _, err := f.svc.SaveMinutes(ctx, "user-min", id, MinutesUpdateRequest{
			Title: got.Title, Summary: got.Summary, Topics: got.Topics, Decisions: got.Decisions,
			ActionItems: items,
		}); err != nil {
			t.Fatalf("手工保存失败: %v", err)
		}
	}
	// 重新生成：模型输出里有「把测试报告写完」（同名）与一条新事项
	f.extract.out = `{"title":"项目周会","summary":"s","topics":[],"decisions":[],"action_items":[
		{"title":" 把测试报告写完 ","owner":null,"due_date":null},
		{"title":"整理会议室预订","owner":null,"due_date":null}]}`
	data, err := f.svc.GenerateMinutes(ctx, "user-min", id)
	if err != nil {
		t.Fatalf("重新生成失败: %v", err)
	}
	items := data.Minutes.ActionItems
	if len(items) != 2 {
		t.Fatalf("应有两条事项: %+v", items)
	}
	if items[0].ID != oldReportID || items[0].TodoID == nil || *items[0].TodoID != oldTodo1 {
		t.Fatalf("同名条目应沿用旧 id 与 todo_id: %+v（旧 id=%s）", items[0], oldReportID)
	}
	if !validUUID(items[1].ID) || items[1].TodoID != nil {
		t.Fatalf("新条目应现生成 id 且无 todo_id: %+v", items[1])
	}
	if data.DroppedTodoLinks != 1 {
		t.Fatalf("对不齐的旧关联应报 1: %d", data.DroppedTodoLinks)
	}
}

// TestGenerateMinutesRejects 未就绪（文字为空 / 未转写）→ 409；别人的速记
// → 404；网关未接线或输出不是合法 JSON → 503/13309 且不落库；没有可用模型
// → 422/13306 原样透传。
func TestGenerateMinutesRejects(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	// 未就绪：文字为空 / pending
	empty := f.seedUUIDNote(t, "user-min", StatusReady, RefineNone, "")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", empty); errs.From(err).Code != ErrNoteState.Code {
		t.Fatalf("文字为空应拒绝: %v", err)
	}
	pend := f.seedUUIDNote(t, "user-min", StatusPending, RefineNone, "有一件事")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", pend); errs.From(err).Code != ErrNoteState.Code {
		t.Fatalf("未就绪应拒绝: %v", err)
	}
	// 别人的速记
	if _, err := f.svc.GenerateMinutes(ctx, "user-min2", id); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的速记应 404: %v", err)
	}
	// 模型输出不是合法 JSON：13309，且不落库
	f.extract.out = "抱歉，我听不清这段录音。"
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesUnavailable.Code {
		t.Fatalf("输出不是 JSON 应报 13309: %v", err)
	}
	if _, err := f.svc.GetMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("失败不应落库: %v", err)
	}
	// 没有可用模型：13306 原样透传
	f.extract.err = ErrNoChatModel
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); errs.From(err).Code != ErrNoChatModel.Code {
		t.Fatalf("没有可用模型应报 13306: %v", err)
	}
	// 网关未接线：13309
	f.extract.err = nil
	f.svc.minutesGw = nil
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesUnavailable.Code {
		t.Fatalf("网关未接线应报 13309: %v", err)
	}
}

// TestGenerateMinutesRateLimited 每条速记每分钟最多 3 次：第 4 次拒绝
// （13310），换一条速记不受影响；限流器故障时放行（降级运行）。
func TestGenerateMinutesRateLimited(t *testing.T) {
	f := newMinFixture(`{"title":"周会","summary":"s","topics":[],"decisions":[],"action_items":[]}`)
	id := f.readyNote(t, "user-min")
	ctx := context.Background()
	for i := 0; i < minutesRateLimit; i++ {
		if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
			t.Fatalf("第 %d 次不应限流: %v", i+1, err)
		}
	}
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesRateLimited.Code {
		t.Fatalf("第 4 次应限流: %v", err)
	}
	// 别的速记是独立的桶
	id2 := f.readyNote(t, "user-min")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id2); err != nil {
		t.Fatalf("另一条速记不应受影响: %v", err)
	}
	// 计数器故障：放行
	f.hits.fail = true
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("限流器故障应放行: %v", err)
	}
}

// TestSaveMinutesManual 修改保存（整份提交）：source 置 manual、usage 清空、
// 给了 id 的条目沿用、缺 id 的现生成；越界字段逐项报中文原因；没有纪要
// 时 404/13311；别人的速记 404。
func TestSaveMinutesManual(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	got, err := f.svc.GetMinutes(ctx, "user-min", id)
	if err != nil {
		t.Fatal(err)
	}
	kept := got.ActionItems[0].ID
	newID := idgen.NewID()
	due := "2026-12-05"
	saved, err := f.svc.SaveMinutes(ctx, "user-min", id, MinutesUpdateRequest{
		Title: "改过的纪要", Summary: "改过的摘要",
		Topics: []string{"要点一", " 要点二 "}, Decisions: []string{"决议一"},
		ActionItems: []MinutesItemInput{
			{ID: kept, Title: "把测试报告写完", Owner: ptrStr("张三"), DueDate: &due, TodoID: nil},
			{ID: newID, Title: "发会议纪要", TodoID: ptrStr("01960000-0000-7000-8000-0000000000c1")},
			{Title: "缺 id 的条目"},
		},
	})
	if err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if saved.Source != MinutesSourceManual || saved.Usage != nil {
		t.Fatalf("手工保存应置 manual 并清空 usage: %+v", saved)
	}
	if saved.ActionItems[0].ID != kept || saved.ActionItems[1].ID != newID {
		t.Fatalf("给了 id 应沿用: %+v", saved.ActionItems)
	}
	if !validUUID(saved.ActionItems[2].ID) {
		t.Fatalf("缺 id 应现生成: %+v", saved.ActionItems[2])
	}
	if *saved.ActionItems[1].TodoID != "01960000-0000-7000-8000-0000000000c1" {
		t.Fatalf("todo_id 应保留: %+v", saved.ActionItems[1])
	}
	if saved.Topics[1] != "要点二" {
		t.Fatalf("条目应去首尾空白: %v", saved.Topics)
	}
	if *saved.ActionItems[0].DueDate != "2026-12-05T00:00:00+08:00" {
		t.Fatalf("due_date 应归一: %v", saved.ActionItems[0].DueDate)
	}

	// ---- 校验与上限 ----
	good := func() MinutesUpdateRequest {
		return MinutesUpdateRequest{Title: "t", ActionItems: []MinutesItemInput{{Title: "a"}}}
	}
	bad := []struct {
		name string
		req  func() MinutesUpdateRequest
		want string
	}{
		{"空标题", func() MinutesUpdateRequest { r := good(); r.Title = "  "; return r }, "title"},
		{"超长标题", func() MinutesUpdateRequest { r := good(); r.Title = strings.Repeat("题", maxTitleRunes+1); return r }, "title"},
		{"超长摘要", func() MinutesUpdateRequest {
			r := good()
			r.Summary = strings.Repeat("摘", maxMinutesSummaryRunes+1)
			return r
		}, "summary"},
		{"要点过多", func() MinutesUpdateRequest { r := good(); r.Topics = manyStrings(maxMinutesListItems + 1); return r }, "topics"},
		{"空白要点", func() MinutesUpdateRequest { r := good(); r.Topics = []string{" "}; return r }, "topics"},
		{"要点超长", func() MinutesUpdateRequest {
			r := good()
			r.Topics = []string{strings.Repeat("要", maxMinutesListRunes+1)}
			return r
		}, "topics"},
		{"决议过多", func() MinutesUpdateRequest { r := good(); r.Decisions = manyStrings(maxMinutesListItems + 1); return r }, "decisions"},
		{"事项过多", func() MinutesUpdateRequest {
			r := good()
			for i := 0; i < maxMinutesActionItems+1; i++ {
				r.ActionItems = append(r.ActionItems, MinutesItemInput{Title: "x"})
			}
			return r
		}, "action_items"},
		{"事项空标题", func() MinutesUpdateRequest { r := good(); r.ActionItems[0].Title = ""; return r }, "title"},
		{"事项标题超长", func() MinutesUpdateRequest {
			r := good()
			r.ActionItems[0].Title = strings.Repeat("事", maxMinutesActionRunes+1)
			return r
		}, "title"},
		{"负责人超长", func() MinutesUpdateRequest {
			r := good()
			r.ActionItems[0].Owner = ptrStr(strings.Repeat("人", maxMinutesOwnerRunes+1))
			return r
		}, "owner"},
		{"日期不可解析", func() MinutesUpdateRequest {
			r := good()
			r.ActionItems[0].DueDate = ptrStr("下周 sometime")
			return r
		}, "due_date"},
		{"id 不是 UUID", func() MinutesUpdateRequest { r := good(); r.ActionItems[0].ID = "not-a-uuid"; return r }, "id"},
		{"id 重复", func() MinutesUpdateRequest {
			r := good()
			r.ActionItems[0].ID = "01960000-0000-7000-8000-0000000000d1"
			r.ActionItems = append(r.ActionItems, MinutesItemInput{ID: r.ActionItems[0].ID, Title: "第二条"})
			return r
		}, "重复"},
		{"todo_id 不是 UUID", func() MinutesUpdateRequest { r := good(); r.ActionItems[0].TodoID = ptrStr("nope"); return r }, "todo_id"},
	}
	for _, tc := range bad {
		if _, err := f.svc.SaveMinutes(ctx, "user-min", id, tc.req()); err == nil ||
			!strings.Contains(errs.From(err).UserMsg, tc.want) {
			t.Fatalf("%s 应被拒绝且带说明: %v", tc.name, err)
		}
	}
	// 校验失败不落库（内容保持上一版）
	got2, err := f.svc.GetMinutes(ctx, "user-min", id)
	if err != nil || got2.Title != "改过的纪要" {
		t.Fatalf("校验失败不应改动已存内容: %+v err=%v", got2, err)
	}
	// 没有纪要的速记 / 别人的速记
	id2 := f.readyNote(t, "user-min")
	if _, err := f.svc.SaveMinutes(ctx, "user-min", id2, good()); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("没有纪要应 404/13311: %v", err)
	}
	if _, err := f.svc.SaveMinutes(ctx, "user-min2", id, good()); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的速记应 404: %v", err)
	}
}

// TestMinutesTodos 勾选建待办：默认全部未建事项；备注带会议名称与负责人、
// due_date 作为截止时间；成功回写 todo_id；再调一次不重复建；item_ids 里有
// 不存在的事项 → 422；部分失败返回明细、成功的不回滚；没有纪要 404。
func TestMinutesTodos(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	data, err := f.svc.CreateMinutesTodos(ctx, "user-min", id, MinutesTodosRequest{})
	if err != nil {
		t.Fatalf("建待办失败: %v", err)
	}
	if len(data.Results) != 2 {
		t.Fatalf("默认应处理全部未建事项: %+v", data.Results)
	}
	for i, r := range data.Results {
		if !r.OK || r.TodoID == nil || r.Reason != nil {
			t.Fatalf("第 %d 条应成功: %+v", i, r)
		}
	}
	if len(f.todos.items) != 2 {
		t.Fatalf("应创建两条待办: %+v", f.todos.items)
	}
	td := f.todos.items[0]
	if td.Title != "把测试报告写完" {
		t.Fatalf("待办标题应取事项标题: %+v", td)
	}
	if td.Note == "" || !strings.Contains(td.Note, "项目周会") || !strings.Contains(td.Note, "张三") {
		t.Fatalf("备注应带会议名称与负责人: %q", td.Note)
	}
	if td.DueAt == nil || !td.DueAt.Equal(time.Date(2026, 11, 30, 0, 0, 0, 0, tzCN)) {
		t.Fatalf("due_date 应作为截止时间: %+v", td.DueAt)
	}
	if f.todos.items[1].DueAt != nil {
		t.Fatalf("没有日期的条目不应带截止时间: %+v", f.todos.items[1])
	}
	// 回写后的纪要：todo_id 落库
	got, err := f.svc.GetMinutes(ctx, "user-min", id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ActionItems[0].TodoID == nil || got.ActionItems[1].TodoID == nil {
		t.Fatalf("todo_id 应回写: %+v", got.ActionItems)
	}
	// 再调一次（不带 item_ids）：全部已建 → 空结果，不重复建
	again, err := f.svc.CreateMinutesTodos(ctx, "user-min", id, MinutesTodosRequest{})
	if err != nil || len(again.Results) != 0 {
		t.Fatalf("全部已建应无待建条目: %+v err=%v", again, err)
	}
	if len(f.todos.items) != 2 {
		t.Fatalf("不应重复建: %+v", f.todos.items)
	}
	// 显式点名已建条目：按成功返回并说明跳过
	sel, err := f.svc.CreateMinutesTodos(ctx, "user-min", id,
		MinutesTodosRequest{ItemIDs: []string{got.ActionItems[0].ID}})
	if err != nil || len(sel.Results) != 1 || !sel.Results[0].OK || sel.Results[0].Reason == nil {
		t.Fatalf("已建条目应按成功返回并说明: %+v err=%v", sel, err)
	}
	if len(f.todos.items) != 2 {
		t.Fatalf("点名已建条目不应重复建: %+v", f.todos.items)
	}
	// item_ids 里有不存在的事项 → 422
	if _, err := f.svc.CreateMinutesTodos(ctx, "user-min", id,
		MinutesTodosRequest{ItemIDs: []string{idgen.NewID()}}); errs.From(err).Code != ErrInvalidNote.Code {
		t.Fatalf("不存在的事项应 422: %v", err)
	}
}

// TestMinutesTodosPartialFailure 第二条失败：明细带中文原因，成功的不回滚
// 且 todo_id 已回写，失败的仍是 null。
func TestMinutesTodosPartialFailure(t *testing.T) {
	f := newMinFixture(`{"title":"周会","summary":"s","topics":[],"decisions":[],"action_items":[
		{"title":"第一条","owner":null,"due_date":null},
		{"title":"第二条","owner":null,"due_date":null},
		{"title":"第三条","owner":null,"due_date":null}]}`)
	f.todos.failAt = 2
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	data, err := f.svc.CreateMinutesTodos(ctx, "user-min", id, MinutesTodosRequest{})
	if err != nil {
		t.Fatalf("部分失败也应返回 200 数据: %v", err)
	}
	if len(data.Results) != 3 {
		t.Fatalf("应有三条明细: %+v", data.Results)
	}
	if !data.Results[0].OK || data.Results[0].TodoID == nil {
		t.Fatalf("第一条应成功: %+v", data.Results[0])
	}
	if data.Results[1].OK || data.Results[1].Reason == nil || data.Results[1].TodoID != nil {
		t.Fatalf("第二条应失败并带原因: %+v", data.Results[1])
	}
	if !data.Results[2].OK || data.Results[2].TodoID == nil {
		t.Fatalf("第三条应成功: %+v", data.Results[2])
	}
	got, err := f.svc.GetMinutes(ctx, "user-min", id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ActionItems[0].TodoID == nil || got.ActionItems[1].TodoID != nil || got.ActionItems[2].TodoID == nil {
		t.Fatalf("成功条目的 todo_id 应已回写、失败条目仍为 null: %+v", got.ActionItems)
	}
}

// TestMinutesNotFoundAndForeign 没有纪要的查询 / 删除 → 404/13311；别人的
// 速记的纪要取不到也动不了（404，与速记越权同一响应）。
func TestMinutesNotFoundAndForeign(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	if _, err := f.svc.GetMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("没有纪应 404/13311: %v", err)
	}
	if err := f.svc.DeleteMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("没有纪要的删除应 404/13311: %v", err)
	}
	if _, err := f.svc.CreateMinutesTodos(ctx, "user-min", id, MinutesTodosRequest{}); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("没有纪要的建待办应 404/13311: %v", err)
	}
	// 别人的速记：三种操作都 404
	if _, err := f.svc.GenerateMinutes(ctx, "user-min2", id); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的生成应 404: %v", err)
	}
	if _, err := f.svc.GetMinutes(ctx, "user-min2", id); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的查询应 404: %v", err)
	}
	if err := f.svc.DeleteMinutes(ctx, "user-min2", id); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的删除应 404: %v", err)
	}
	// 生成后，别人的建待办也动不了
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CreateMinutesTodos(ctx, "user-min2", id, MinutesTodosRequest{}); errs.From(err).Code != ErrNoteNotFound.Code {
		t.Fatalf("别人的建待办应 404: %v", err)
	}
	if len(f.todos.items) != 0 {
		t.Fatalf("越权路径不应创建待办: %+v", f.todos.items)
	}
}

// TestDeleteMinutesAndNoteCascade 删除纪要后可重新生成；已建成的待办不受
// 影响；删除速记连带删除纪要。
func TestDeleteMinutesAndNoteCascade(t *testing.T) {
	f := newMinFixture(minutesModelOut)
	ctx := context.Background()
	id := f.readyNote(t, "user-min")
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CreateMinutesTodos(ctx, "user-min", id, MinutesTodosRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteMinutes(ctx, "user-min", id); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := f.svc.GetMinutes(ctx, "user-min", id); errs.From(err).Code != ErrMinutesNotFound.Code {
		t.Fatalf("删除后应查不到: %v", err)
	}
	note, err := f.svc.Get(ctx, "user-min", id)
	if err != nil || note.HasMinutes {
		t.Fatalf("删除后 has_minutes 应回落: %+v err=%v", note, err)
	}
	if len(f.todos.items) != 2 {
		t.Fatalf("已建成的待办不受影响: %+v", f.todos.items)
	}
	// 删除速记连带删纪要（假仓储与真实事务级联对齐）
	if _, err := f.svc.GenerateMinutes(ctx, "user-min", id); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(ctx, "user-min", id); err != nil {
		t.Fatal(err)
	}
	f.st.mu.Lock()
	_, exists := f.st.minutes[id]
	f.st.mu.Unlock()
	if exists {
		t.Fatal("删除速记应连带删纪要")
	}
}

// TestDecodeMinutesEdges 解码侧的杂项归一：越界截断、超数截留、缺标题
// 事项跳过、模型给的 todo_id 不采信（新建条目一律没有 todo_id）。
func TestDecodeMinutesEdges(t *testing.T) {
	fenced := "```json\n" + `{"title":"` + strings.Repeat("题", maxTitleRunes+5) + `",
		"summary":"` + strings.Repeat("摘", maxMinutesSummaryRunes+5) + `",
		"topics":["` + strings.Repeat("要", maxMinutesListRunes+5) + `","多余的","","` + `x"],
		"decisions":["ok"],
		"action_items":[
			{"title":"有标题","owner":"` + strings.Repeat("人", maxMinutesOwnerRunes+5) + `","due_date":"bad-date","todo_id":"should-ignore"},
			{"title":"","owner":null,"due_date":null},
			{"title":"` + strings.Repeat("事", maxMinutesActionRunes+5) + `","owner":null,"due_date":"2026-12-01"}]}` + "\n```"
	title, summary, topics, decisions, items, err := decodeMinutes(fenced)
	if err != nil {
		t.Fatalf("围栏包裹的输出应可解析: %v", err)
	}
	if len([]rune(title)) != maxTitleRunes || len([]rune(summary)) != maxMinutesSummaryRunes {
		t.Fatalf("标题与摘要应截断: %d %d", len([]rune(title)), len([]rune(summary)))
	}
	if len(topics) != 3 || len([]rune(topics[0])) != maxMinutesListRunes {
		t.Fatalf("要点应截断、空白跳过: %+v", topics)
	}
	if len(decisions) != 1 {
		t.Fatalf("决议应保留: %+v", decisions)
	}
	if len(items) != 2 {
		t.Fatalf("缺标题事项应跳过: %+v", items)
	}
	if items[0].Owner == nil || len([]rune(*items[0].Owner)) != maxMinutesOwnerRunes {
		t.Fatalf("负责人应截断: %+v", items[0].Owner)
	}
	if items[0].DueDate != nil || items[0].TodoID != nil {
		t.Fatalf("解析不出的日期应留空、todo_id 不采信: %+v", items[0])
	}
	if len([]rune(items[1].Title)) != maxMinutesActionRunes {
		t.Fatalf("事项标题应截断: %+v", items[1])
	}
	// 完全不是 JSON
	if _, _, _, _, _, err = decodeMinutes("no json at all"); errs.From(err).Code != ErrMinutesUnavailable.Code {
		t.Fatalf("不是 JSON 应报 13309: %v", err)
	}
	// 50 条截留
	var many []any
	for i := 0; i < maxMinutesActionItems+5; i++ {
		many = append(many, map[string]any{"title": fmt.Sprintf("事项%d", i)})
	}
	blob, _ := json.Marshal(map[string]any{"action_items": many})
	_, _, _, _, items, err = decodeMinutes(string(blob))
	if err != nil || len(items) != maxMinutesActionItems {
		t.Fatalf("事项应截留到 %d: n=%d err=%v", maxMinutesActionItems, len(items), err)
	}
}

// ---- 测试工具 ----

// ptrStr 取字符串指针（构造可选字段用）。
func ptrStr(s string) *string { return &s }

// manyStrings 构造 n 条不同的字符串。
func manyStrings(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("条目%d", i)
	}
	return out
}

// ---- HTTP 层（路由挂载与状态码；业务在 service 层已覆盖） ----

// TestHandlerMinutesRoutes 五条路由的端到端形状：没有纪要 GET/DELETE 返回
// 404/13311；generate 200 带 dropped_todo_links；PUT 置 manual；todos 请求体
// 可整体省略；DELETE 204。
func TestHandlerMinutesRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	f := newMinFixture(minutesModelOut)
	h := NewHandler(f.svc, stubVerifier{userID: "u1"}, nopLogger())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	noteID := f.seedUUIDNote(t, "u1", StatusReady, RefineNone, "开周会")
	base := "/api/v1/voice-notes/" + noteID

	// 没有纪要：GET 404/13311
	code, env := doJSON(t, r, http.MethodGet, base+"/minutes", "")
	if code != http.StatusNotFound || int(env["code"].(float64)) != ErrMinutesNotFound.Code {
		t.Fatalf("没有纪应 404/13311: %d %v", code, env)
	}
	// generate：200，minutes + dropped_todo_links 形状
	code, env = doJSON(t, r, http.MethodPost, base+"/minutes/generate", "")
	if code != http.StatusOK {
		t.Fatalf("generate 应 200: %d %v", code, env)
	}
	gen := env["data"].(map[string]any)
	m := gen["minutes"].(map[string]any)
	if m["title"] != "项目周会" || m["source"] != MinutesSourceAuto {
		t.Fatalf("generate 返回形状不对: %v", gen)
	}
	if _, ok := gen["dropped_todo_links"]; !ok {
		t.Fatalf("generate 应回带 dropped_todo_links: %v", gen)
	}
	items := m["action_items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["todo_id"] != nil {
		t.Fatalf("新生成条目不应有 todo_id: %v", items)
	}
	itemID := items[0].(map[string]any)["id"].(string)
	// PUT：整份提交，source=manual
	putBody := `{"title":"改过的纪要","summary":"改过的摘要","topics":["要点"],"decisions":[],"action_items":[{"id":"` + itemID + `","title":"把测试报告写完"}]}`
	code, env = doJSON(t, r, http.MethodPut, base+"/minutes", putBody)
	if code != http.StatusOK || env["data"].(map[string]any)["source"] != MinutesSourceManual {
		t.Fatalf("PUT 应 200 且置 manual: %d %v", code, env)
	}
	// todos：请求体整体省略 = 全部未建事项
	code, env = doJSON(t, r, http.MethodPost, base+"/minutes/todos", "")
	if code != http.StatusOK {
		t.Fatalf("todos 应 200: %d %v", code, env)
	}
	td := env["data"].(map[string]any)
	if len(td["results"].([]any)) != 1 {
		t.Fatalf("todos 应处理全部未建事项: %v", td)
	}
	if td["minutes"].(map[string]any)["action_items"].([]any)[0].(map[string]any)["todo_id"] == nil {
		t.Fatalf("todo_id 应回写: %v", td)
	}
	// DELETE：204，之后 GET 404
	code, env = doJSON(t, r, http.MethodDelete, base+"/minutes", "")
	if code != http.StatusNoContent {
		t.Fatalf("DELETE 应 204: %d %v", code, env)
	}
	if code, env = doJSON(t, r, http.MethodGet, base+"/minutes", ""); code != http.StatusNotFound {
		t.Fatalf("删除后应 404: %d %v", code, env)
	}
}
