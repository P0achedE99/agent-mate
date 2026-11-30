package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/module/todo"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// tool_todo_test.go：对话里的待办工具（F7）的装配与执行用例，全部走假网关
//（不连数据库、不连模型）。跨用户隔离在工具层的口径是「网关调用必带会话
// 的 userID」，用例里断言；服务层的隔离由 registry 包的集成用例对真库证明。

// fakeTodoOps 是待办网关的内存实现：记录每次调用的入参（含 userID），
// 按预置的输出与错误返回。
type fakeTodoOps struct {
	mu            sync.Mutex
	createUsers   []string
	creates       []TodoCreateInput
	listUsers     []string
	listStatuses  []string
	listLimits    []int
	listOut       []TodoTaskView
	listTotal     int64
	completeUsers []string
	completeIDs   []string
	completeOut   map[string]TodoTaskView // taskID → 完成结果
	createErr     error
	listErr       error
	completeErr   error
}

func (f *fakeTodoOps) Create(_ context.Context, userID string, in TodoCreateInput) (TodoTaskView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return TodoTaskView{}, f.createErr
	}
	f.createUsers = append(f.createUsers, userID)
	f.creates = append(f.creates, in)
	return TodoTaskView{
		ID:         testID(7001),
		Title:      in.Title,
		Notes:      in.Notes,
		DueAt:      in.DueAt,
		RemindAt:   remindViewOf(in),
		RepeatRule: in.RepeatRule,
		Status:     "pending",
	}, nil
}

// remindViewOf 复刻网关适配器对提醒三态的换算结果（创建结果里的提醒时间）。
func remindViewOf(in TodoCreateInput) *time.Time {
	switch {
	case in.RemindNull:
		return nil
	case in.RemindSet:
		t := in.RemindAt
		return &t
	case in.DueAt != nil:
		return in.DueAt
	default:
		return nil
	}
}

func (f *fakeTodoOps) List(_ context.Context, userID, status string, limit int) ([]TodoTaskView, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	f.listUsers = append(f.listUsers, userID)
	f.listStatuses = append(f.listStatuses, status)
	f.listLimits = append(f.listLimits, limit)
	return f.listOut, f.listTotal, nil
}

func (f *fakeTodoOps) Complete(_ context.Context, userID, taskID string) (TodoTaskView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completeErr != nil {
		return TodoTaskView{}, f.completeErr
	}
	f.completeUsers = append(f.completeUsers, userID)
	f.completeIDs = append(f.completeIDs, taskID)
	if t, ok := f.completeOut[taskID]; ok {
		return t, nil
	}
	return TodoTaskView{ID: taskID, Title: "已完成任务", Status: "done"}, nil
}

// todoToolHarness 构造带假待办网关的服务与本轮参数。
func todoToolHarness(t *testing.T) (*Service, *fakeTodoOps, *genParams) {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeTodoOps{completeOut: map[string]TodoTaskView{}}
	svc.todoOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	return svc, gw, p
}

// TestBuildToolsTodoAndExpenseAssembly 勾选了两个新工具的智能体能拿到工具
// 定义（名称、描述、JSON Schema）；没勾选或网关未接线的不装配。
func TestBuildToolsTodoAndExpenseAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.todoOps = &fakeTodoOps{completeOut: map[string]TodoTaskView{}}
	svc.financeOps = &fakeFinanceOps{}

	profile := ag.profile
	profile.EnabledTools = []string{"todo_manage", "expense_manage", "calculator"}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile}
	tools := explicitToolsOf(svc.buildTools(context.Background(), p))
	if len(tools) != 3 {
		t.Fatalf("应装配 3 个工具，得到 %d", len(tools))
	}
	var todoTool, expenseTool agentkit.Tool
	for _, tl := range tools {
		switch tl.Name() {
		case agentToolTodoManage:
			todoTool = tl
		case agentToolExpenseManage:
			expenseTool = tl
		}
	}
	if todoTool == nil || expenseTool == nil {
		t.Fatalf("todo_manage / expense_manage 未被装配: %v", toolNames(tools))
	}
	// 两个工具都不走敏感确认（只写用户自己的本地数据）
	if todoTool.Sensitive() || expenseTool.Sensitive() {
		t.Fatal("待办与记账工具不应是敏感工具")
	}
	// 描述写清动作与「用户可改删」
	for _, want := range []string{"create", "list", "complete", "待办"} {
		if !strings.Contains(todoTool.Description(), want) {
			t.Fatalf("待办工具描述缺 %q: %q", want, todoTool.Description())
		}
	}
	for _, want := range []string{"add", "list", "stats", "记账"} {
		if !strings.Contains(expenseTool.Description(), want) {
			t.Fatalf("记账工具描述缺 %q: %q", want, expenseTool.Description())
		}
	}
	// 参数 schema：action 必填且带取值枚举，各动作的字段齐全
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum   []string `json:"enum"`
			MaxLen int      `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(todoTool.Parameters(), &schema); err != nil {
		t.Fatalf("待办工具参数应为合法 JSON Schema: %v", err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Fatalf("只有 action 必填: %+v", schema.Required)
	}
	if len(schema.Properties["action"].Enum) != 3 {
		t.Fatalf("action 应带 3 个取值枚举: %v", schema.Properties["action"].Enum)
	}
	for _, name := range []string{"title", "notes", "due_at", "remind_at", "repeat_rule", "status", "limit", "task_id"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Fatalf("待办工具缺 %s 参数", name)
		}
	}
	if schema.Properties["title"].MaxLen != 200 {
		t.Fatalf("title 应带 200 字上限: %d", schema.Properties["title"].MaxLen)
	}
	if err := json.Unmarshal(expenseTool.Parameters(), &schema); err != nil {
		t.Fatalf("记账工具参数应为合法 JSON Schema: %v", err)
	}
	for _, name := range []string{"amount", "direction", "category", "occurred_at", "note", "month", "limit"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Fatalf("记账工具缺 %s 参数", name)
		}
	}

	// 未勾选：两个工具都不出现
	profile2 := ag.profile
	profile2.EnabledTools = []string{"calculator"}
	p2 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile2}
	if got := explicitToolsOf(svc.buildTools(context.Background(), p2)); len(got) != 1 {
		t.Fatalf("未勾选不应装配，得到 %d 个", len(got))
	}
	// 勾选了但网关未接线：同样不装配
	svc2 := newTestService(st, ag, ch, fl, mq, nil)
	profile3 := ag.profile
	profile3.EnabledTools = []string{"todo_manage", "expense_manage"}
	p3 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile3}
	if got := explicitToolsOf(svc2.buildTools(context.Background(), p3)); len(got) != 0 {
		t.Fatalf("网关未接线不应装配，得到 %d 个", len(got))
	}
}

// toolNames 返回装配出的工具名清单（断言辅助）。
func toolNames(tools []agentkit.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tl := range tools {
		out = append(out, tl.Name())
	}
	return out
}

// TestTodoManageCreateExec 创建：入参带 userID 传给网关，提醒三态按参数
// 语义换算，结果文本写清做了什么、怎么撤销。
func TestTodoManageCreateExec(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	tool := svc.todoManageTool(p)

	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"交季度报告","notes":"给老板","due_at":"2026-12-01T09:00:00+08:00"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.createUsers[0] != testUserID {
		t.Fatalf("创建应带会话的 userID: %q", gw.createUsers[0])
	}
	in := gw.creates[0]
	if in.Title != "交季度报告" || in.Notes != "给老板" {
		t.Fatalf("入参不对: %+v", in)
	}
	if in.DueAt == nil || in.RemindSet {
		t.Fatalf("remind_at 缺席时应只带 due_at: %+v", in)
	}
	// 提醒缺席 → 结果里说明提醒在截止时间
	if !strings.Contains(out.Content, "已创建待办「交季度报告」") {
		t.Fatalf("结果应说明创建了什么: %q", out.Content)
	}
	if !strings.Contains(out.Content, "任务 ID：") {
		t.Fatalf("结果应带任务 ID 供后续完成: %q", out.Content)
	}
	if !strings.Contains(out.Content, "可以在待办页面修改或删除") {
		t.Fatalf("结果应说明怎么撤销: %q", out.Content)
	}
	if !strings.Contains(out.Content, "2026-12-01T09:00:00+08:00") {
		t.Fatalf("时间应是带时区的 ISO-8601: %q", out.Content)
	}

	// 显式不提醒：remind_at 传 null（三态里 Set 与 Null 同时为真，与待办
	// 契约的 flexTime 语义一致）
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"随手记","due_at":"2026-12-01T09:00:00+08:00","remind_at":null}`)); err != nil {
		t.Fatal(err)
	}
	if !gw.creates[1].RemindNull {
		t.Fatalf("remind_at=null 应表达显式不提醒: %+v", gw.creates[1])
	}

	// 指定提醒时间 + 重复规则：逐次断言本次结果（不能沿用上一次的 out）
	out3, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"站会","remind_at":"2026-11-30T09:30:00+08:00","repeat_rule":{"freq":"daily","interval":2,"count":10}}`))
	if err != nil {
		t.Fatal(err)
	}
	in3 := gw.creates[2]
	if !in3.RemindSet || in3.RemindNull {
		t.Fatalf("remind_at 有值时应为「在指定时刻提醒」: %+v", in3)
	}
	if in3.RepeatRule == nil || in3.RepeatRule.Freq != "daily" || in3.RepeatRule.Interval != 2 || *in3.RepeatRule.Count != 10 {
		t.Fatalf("重复规则应透传: %+v", in3.RepeatRule)
	}
	// 结果文本写出重复次数，用户与模型才能核对落库是否符合要求
	if !strings.Contains(out3.Content, "重复：每 2 天，共 10 次") {
		t.Fatalf("结果应带重复规则文本: %q", out3.Content)
	}
	if !strings.Contains(out3.Content, "可以在待办页面修改或删除") {
		t.Fatalf("结果应说明怎么撤销: %q", out3.Content)
	}
}

// TestTodoManageCreateValidation 参数不合法时返回让模型能纠正的中文说明，
// 不透传内部错误。
func TestTodoManageCreateValidation(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	tool := svc.todoManageTool(p)

	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create"}`)); err == nil ||
		!strings.Contains(err.Error(), "title") {
		t.Fatalf("缺 title 应给出字段名: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"remove"}`)); err == nil ||
		!strings.Contains(err.Error(), "create") {
		t.Fatalf("未知 action 应列出合法取值: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{bad`)); err == nil {
		t.Fatal("非法 JSON 应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"x","due_at":"明天上午"}`)); err == nil {
		t.Fatal("时间不是 ISO-8601 应失败")
	}
	if len(gw.creates) != 0 {
		t.Fatalf("参数不合法不应触达网关: %d", len(gw.creates))
	}

	// 业务错误透出待办模块的中文说明；未知错误收敛成通用文案
	gw.createErr = errs.New(13701, 422, "title 不能超过 200 个字符")
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create","title":"…超长…"}`))
	if err == nil || !strings.Contains(err.Error(), "200 个字符") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	gw.createErr = context.DeadlineExceeded
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"create","title":"x"}`))
	if err == nil || strings.Contains(err.Error(), "deadline") || strings.Contains(err.Error(), "context") {
		t.Fatalf("未知错误应收敛成通用文案: %v", err)
	}
}

// TestTodoManageListExec 列表：默认查未完成、limit 上限、超长说明总数、
// 结果带任务 ID 与时间。
func TestTodoManageListExec(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	tool := svc.todoManageTool(p)

	doneAt := time.Date(2026, 11, 20, 10, 0, 0, 0, toolTZCN)
	gw.listOut = []TodoTaskView{
		{ID: testID(7101), Title: "交季度报告", Status: "pending", DueAt: &doneAt},
		{ID: testID(7102), Title: "订周会会议室", Status: "pending"},
	}
	gw.listTotal = 3

	out, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.listStatuses[0] != "pending" || gw.listLimits[0] != 20 {
		t.Fatalf("默认应查未完成、取 20 条: %s %d", gw.listStatuses[0], gw.listLimits[0])
	}
	if gw.listUsers[0] != testUserID {
		t.Fatalf("查询应带会话的 userID: %q", gw.listUsers[0])
	}
	for _, want := range []string{"交季度报告", "订周会会议室", testID(7101), "2026-11-20T10:00:00+08:00", "共 3 条", "仅显示前 2 条"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("列表结果缺 %q: %q", want, out.Content)
		}
	}

	// 状态过滤与 limit 透传
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"list","status":"done","limit":50}`)); err != nil {
		t.Fatal(err)
	}
	if gw.listStatuses[1] != "done" || gw.listLimits[1] != 50 {
		t.Fatalf("status/limit 应透传: %s %d", gw.listStatuses[1], gw.listLimits[1])
	}

	// 空列表与参数校验
	gw.listOut, gw.listTotal = nil, 0
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(out.Content, "没有符合条件的待办") {
		t.Fatalf("空列表应有说明: %v %q", err, out.Content)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list","status":"oops"}`)); err == nil {
		t.Fatal("非法 status 应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list","limit":51}`)); err == nil {
		t.Fatal("limit 超上限应失败")
	}
}

// TestTodoManageCompleteExec 完成：不存在的任务与别人的任务按同一口径回复
// （不泄露他人任务的存在性），网关调用必带当前用户的 userID。
func TestTodoManageCompleteExec(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	tool := svc.todoManageTool(p)

	taskID := testID(7201)
	gw.completeOut[taskID] = TodoTaskView{ID: taskID, Title: "交季度报告", Status: "done"}
	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"complete","task_id":"`+taskID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.completeUsers[0] != testUserID {
		t.Fatalf("完成应带会话的 userID: %q", gw.completeUsers[0])
	}
	if !strings.Contains(out.Content, "已完成待办「交季度报告」") || !strings.Contains(out.Content, "重新打开") {
		t.Fatalf("结果应说明完成与撤销方式: %q", out.Content)
	}

	// 另一个用户的上下文完成同一任务：网关仍带那个用户的 ID（隔离在网关
	// 之后的待办模块完成）
	pOther := &genParams{userID: testOtherID, conversationID: testID(301), assistantMsgID: testID(302)}
	toolOther := svc.todoManageTool(pOther)
	if _, err := toolOther.Execute(context.Background(), json.RawMessage(
		`{"action":"complete","task_id":"`+taskID+`"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.completeUsers[1] != testOtherID {
		t.Fatalf("完成应带当前用户的 userID: %q", gw.completeUsers[1])
	}

	// 缺 task_id、非 UUID、不存在（含他人任务 404）三类说明
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"complete"}`)); err == nil ||
		!strings.Contains(err.Error(), "task_id") {
		t.Fatalf("缺 task_id 应说明: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"complete","task_id":"abc"}`)); err == nil ||
		!strings.Contains(err.Error(), "UUID") {
		t.Fatalf("非 UUID 应说明: %v", err)
	}
	gw.completeErr = errs.ErrNotFound
	// 不存在与「别人的任务」在待办模块同为 404，工具层按同一口径回复且文本
	// 一字不差（不泄露他人任务的存在性）：一条用他人的真实任务 ID（借他人
	// 上下文），一条用谁都没有的全新 UUID
	_, errOther := toolOther.Execute(context.Background(), json.RawMessage(
		`{"action":"complete","task_id":"`+taskID+`"}`))
	_, errMissing := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"complete","task_id":"`+testID(7399)+`"}`))
	if errOther == nil || errMissing == nil || errOther.Error() != errMissing.Error() {
		t.Fatalf("不存在与他人的任务应同一口径: %v vs %v", errOther, errMissing)
	}
	if !strings.Contains(errMissing.Error(), "不属于当前用户") || strings.Contains(errMissing.Error(), "10004") {
		t.Fatalf("不存在/他人任务应按同一中文口径回复: %v", errMissing)
	}
}

// TestTodoRepeatText 重复规则的渲染：interval 省略与 interval=1 的基准文案
// 不能吞掉 count/until（用户要求「提醒 5 次」时结果文本必须提次数，否则
// 无法核对落库是否符合要求）。
func TestTodoRepeatText(t *testing.T) {
	if todoRepeatText(nil) != "" {
		t.Fatal("没有重复规则应返回空串")
	}
	count5 := 5
	until := time.Date(2026, 12, 31, 9, 0, 0, 0, toolTZCN)
	cases := []struct {
		name string
		r    TodoRepeatRule
		want string
	}{
		{"interval省略", TodoRepeatRule{Freq: "daily"}, "每天"},
		{"interval1带次数", TodoRepeatRule{Freq: "daily", Count: &count5}, "每天，共 5 次"},
		{"interval2带次数", TodoRepeatRule{Freq: "weekly", Interval: 2, Count: &count5}, "每 2 周，共 5 次"},
		{"interval1带终止", TodoRepeatRule{Freq: "monthly", Until: &until}, "每月，至 2026-12-31T09:00:00+08:00"},
		{"interval2带终止", TodoRepeatRule{Freq: "yearly", Interval: 2, Until: &until}, "每 2 年，至 2026-12-31T09:00:00+08:00"},
	}
	for _, c := range cases {
		if got := todoRepeatText(&c.r); got != c.want {
			t.Fatalf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	// 未知频率原样返回（schema 有枚举，这里兜底）
	if got := todoRepeatText(&TodoRepeatRule{Freq: "hourly"}); got != "hourly" {
		t.Fatalf("未知频率应原样返回: %q", got)
	}
}

// TestTodoManageJSONDecodeHint JSON 解码失败时提示要点名字段（不带值），
// 模型才能针对性纠正，而不是只拿到一句通用的 action/时间格式说明。
func TestTodoManageJSONDecodeHint(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	tool := svc.todoManageTool(p)

	cases := []struct {
		args    string
		want    string
		notWant string // 非空表示错误文本不得包含（不回显用户输入的值）
	}{
		{`{"action":"list","limit":"20"}`, "limit", `"20"`},
		{`{"action":"list","limit":20.5}`, "limit", ""},
		{`{"action":"create","title":"x","notes":123}`, "notes", ""},
		{`{"action":"create","title":"x","repeat_rule":"daily"}`, "repeat_rule", "daily"},
	}
	for _, c := range cases {
		_, err := tool.Execute(context.Background(), json.RawMessage(c.args))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("args=%s 应提示字段 %q: %v", c.args, c.want, err)
		}
		if c.notWant != "" && strings.Contains(err.Error(), c.notWant) {
			t.Fatalf("args=%s 不应回显值 %q: %v", c.args, c.notWant, err)
		}
	}
	// 顶层非法 JSON 仍是通用说明；解码失败不触达网关
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{bad`)); err == nil {
		t.Fatal("非法 JSON 应失败")
	}
	if len(gw.creates) != 0 || len(gw.listUsers) != 0 {
		t.Fatal("解码失败不应触达网关")
	}
}

// TestTodoToolInternalErrorWarnLogged 网关的内部错误要落一条 Warn（带会话
// ID 与动作、不含用户输入全文），模型侧只收到通用文案；业务校验类错误不落
// 日志、原样透出中文说明。数据库故障此前在服务端没有任何记录。
func TestTodoToolInternalErrorWarnLogged(t *testing.T) {
	svc, gw, p := todoToolHarness(t)
	var buf bytes.Buffer
	svc.log = zerolog.New(&buf)
	tool := svc.todoManageTool(p)

	// 业务校验错误：不落日志，透出中文说明
	gw.createErr = errs.New(13701, 422, "title 不能超过 200 个字符")
	_, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"x","notes":"机密备注内容ABC"}`))
	if err == nil || !strings.Contains(err.Error(), "200 个字符") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("业务校验错误不应落日志: %s", buf.String())
	}

	// 内部错误（未知错误经 errs.From 归一为内部错误）：落 Warn，带会话 ID
	// 与动作，不含用户输入全文；给模型的只有通用文案
	gw.createErr = errors.New("pq: could not connect to server: Connection refused")
	_, err = tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"x","notes":"机密备注内容ABC"}`))
	if err == nil || err.Error() != "待办操作失败，请稍后重试" {
		t.Fatalf("内部错误应只回通用文案: %v", err)
	}
	line := buf.String()
	if !strings.Contains(line, `"level":"warn"`) ||
		!strings.Contains(line, `"action":"create"`) ||
		!strings.Contains(line, p.conversationID) {
		t.Fatalf("内部错误应落带会话 ID 与动作的 Warn: %s", line)
	}
	if strings.Contains(line, "机密备注内容ABC") {
		t.Fatalf("日志不得包含用户输入全文: %s", line)
	}
}

// TestTodoToolCapsAlignedWithTodoModule 工具 schema 里的长度上限与待办模块
// 创建请求的绑定校验各自维护：一侧调大另一侧没跟上，超长入参就会在工具层
// 放行、服务层报错，模型拿到两条互相矛盾的口径。以绑定标签为基准钉死。
func TestTodoToolCapsAlignedWithTodoModule(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			MaxLen int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(todoToolParams), &schema); err != nil {
		t.Fatalf("工具参数应为合法 JSON Schema: %v", err)
	}
	req := reflect.TypeOf(todo.TaskCreateRequest{})
	for _, c := range []struct {
		schemaKey string
		field     string
	}{
		{"title", "Title"},
		{"notes", "Notes"},
	} {
		want := bindingTagMax(t, req, c.field)
		got := schema.Properties[c.schemaKey].MaxLen
		if got == 0 || got != want {
			t.Fatalf("%s 的上限不一致: 工具 schema maxLength=%d, 待办绑定 max=%d", c.field, got, want)
		}
	}
}

// bindingTagMax 从结构体字段 binding 标签里取 max 值；没有则测试失败。
func bindingTagMax(t *testing.T, typ reflect.Type, field string) int {
	t.Helper()
	f, ok := typ.FieldByName(field)
	if !ok {
		t.Fatalf("结构体缺字段 %s", field)
	}
	for _, part := range strings.Split(f.Tag.Get("binding"), ",") {
		if v, found := strings.CutPrefix(part, "max="); found {
			n, err := strconv.Atoi(v)
			if err == nil {
				return n
			}
		}
	}
	t.Fatalf("字段 %s 的 binding 标签没有 max: %q", field, f.Tag.Get("binding"))
	return 0
}
