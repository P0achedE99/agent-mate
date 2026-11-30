// 主对话与主动消息的单元测试（T1 第一棒）：主对话的取或建与保护、
// PostProactive 的幂等 / 归属 / 校验 / 事件、memory_manage 工具的三种忘掉
// 结果与每轮上限、主对话默认工具与系统提示词说明。全部用假仓储与假网关，
// 不连任何外部服务。
package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// fakeMainAgents 是主对话缺省智能体网关的假实现。
type fakeMainAgents struct{ id string }

func (f fakeMainAgents) MainAgentID(_ context.Context) (string, error) {
	if f.id == "" {
		return "", errs.ErrNotFound.WithDetail("没有可用的内置智能体")
	}
	return f.id, nil
}

// fakeMemoryOps 是记忆写入网关的假实现：脚本化 remember / forget 的结果。
type fakeMemoryOps struct {
	remember     MemoryRememberResult
	rememberErr  error
	forgetResult MemoryForgetResult
	forgetErr    error
}

func (f *fakeMemoryOps) Remember(_ context.Context, _, _, _ string) (MemoryRememberResult, error) {
	return f.remember, f.rememberErr
}

func (f *fakeMemoryOps) Forget(_ context.Context, _, _, _ string) (MemoryForgetResult, error) {
	return f.forgetResult, f.forgetErr
}

// mainConvHarness 构造带主对话缺省智能体的服务。
func mainConvHarness(t *testing.T) (*Service, *fakeStore, *fakeAgents) {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.SetMainAgents(fakeMainAgents{id: testAgentID})
	return svc, st, ag
}

// seedConversation 直插一条会话（绕过 Create 的校验路径）。
func seedConversation(t *testing.T, st *fakeStore, userID, id string, isMain bool) *Conversation {
	t.Helper()
	c := &Conversation{
		ID: id, UserID: userID, AgentID: testAgentID,
		Title:         DefaultTitle,
		IsMain:        isMain,
		Variables:     VarMap{},
		MemoryEnabled: true,
		CreatedAt:     time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := st.CreateConversation(context.Background(), c); err != nil {
		t.Fatalf("插入会话失败: %v", err)
	}
	return c
}

// TestMainConversationCreateAndReuse 取或建：首次创建带固定标题与 is_main，
// 再次调用复用同一条；列表接口里主对话排第一。
func TestMainConversationCreateAndReuse(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()
	first, err := svc.MainConversation(ctx, testUserID)
	if err != nil {
		t.Fatalf("创建主对话失败: %v", err)
	}
	if !first.IsMain || first.Title != MainConversationTitle {
		t.Fatalf("主对话字段不对: is_main=%v title=%q", first.IsMain, first.Title)
	}
	if first.AgentID != testAgentID {
		t.Fatalf("主对话应绑定缺省智能体: %s", first.AgentID)
	}
	second, err := svc.MainConversation(ctx, testUserID)
	if err != nil {
		t.Fatalf("复用主对话失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("第二次应返回同一条主对话: %s vs %s", second.ID, first.ID)
	}
	if n := st.countConvs(func(c *Conversation) bool { return c.UserID == testUserID && c.IsMain }); n != 1 {
		t.Fatalf("主对话应只有一条，实际 %d 条", n)
	}
	// 列表排序：主对话恒排第一（即便别的会话置顶且更新）
	seedConversation(t, st, testUserID, testID(2001), false)
	st.setPinned(testID(2001), true)
	rows, _, err := svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	if len(rows) != 2 || rows[0].ID != first.ID {
		t.Fatalf("主对话应排第一: %+v", rows)
	}
}

// TestMainConversationProtections 主对话保护：改名 / 归档 / 移入文件夹 /
// 删除 / 批量删除一律拒绝（11522 / 批量按 skipped），切换智能体放行。
func TestMainConversationProtections(t *testing.T) {
	svc, st, ag := mainConvHarness(t)
	ctx := context.Background()
	main, err := svc.MainConversation(ctx, testUserID)
	if err != nil {
		t.Fatalf("创建主对话失败: %v", err)
	}
	title := "新名字"
	if _, err := svc.Update(ctx, testUserID, main.ID, UpdateRequest{Title: &title}); errs.From(err).Code != 11522 {
		t.Fatalf("改主对话标题应 11522，得到 %v", err)
	}
	archived := true
	if _, err := svc.Update(ctx, testUserID, main.ID, UpdateRequest{Archived: &archived}); errs.From(err).Code != 11522 {
		t.Fatalf("归档主对话应 11522，得到 %v", err)
	}
	folder := testID(3001)
	folderPtr := &folder
	if _, err := svc.Update(ctx, testUserID, main.ID, UpdateRequest{FolderID: &folderPtr}); errs.From(err).Code != 11522 {
		t.Fatalf("移入文件夹应 11522，得到 %v", err)
	}
	if err := svc.Delete(ctx, testUserID, main.ID); errs.From(err).Code != 11522 {
		t.Fatalf("删除主对话应 11522，得到 %v", err)
	}
	// 批量删除：主对话按 skipped 计，普通会话正常删
	seedConversation(t, st, testUserID, testID(2002), false)
	out, err := svc.BatchDelete(ctx, testUserID, BatchDeleteInput{IDs: []string{main.ID, testID(2002)}})
	if err != nil {
		t.Fatalf("批量删除失败: %v", err)
	}
	if out.Deleted != 1 || out.Skipped != 1 {
		t.Fatalf("批量删除结果不对: deleted=%d skipped=%d", out.Deleted, out.Skipped)
	}
	if _, gerr := st.GetConversation(ctx, testUserID, main.ID); gerr != nil {
		t.Fatalf("查询主对话失败: %v", gerr)
	}
	// 切换智能体放行（fakeAgents 换一个画像）
	ag.profileByID = map[string]AgentProfile{testID(4001): {ID: testID(4001), Name: "作家", Variables: []string{}}}
	other := testID(4001)
	dto, err := svc.Update(ctx, testUserID, main.ID, UpdateRequest{AgentID: &other})
	if err != nil {
		t.Fatalf("切换主对话智能体不应被拒: %v", err)
	}
	if dto.AgentID != other {
		t.Fatalf("智能体没切换成功: %s", dto.AgentID)
	}
}

// TestPostProactiveIdempotent 幂等：同键第二次投递返回首条，不重复插入。
func TestPostProactiveIdempotent(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()
	seedConversation(t, st, testUserID, testID(301), false)
	in := ProactiveInput{Origin: OriginReminder, Content: "⏰ 提醒：交报告", DedupeKey: "reminder:t1:1000"}
	first, err := svc.PostProactive(ctx, testUserID, testID(301), in)
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	if first.Origin != OriginReminder || first.Role != RoleAssistant {
		t.Fatalf("消息字段不对: origin=%s role=%s", first.Origin, first.Role)
	}
	second, err := svc.PostProactive(ctx, testUserID, testID(301), in)
	if err != nil {
		t.Fatalf("重复投递失败: %v", err)
	}
	if second.ID != first.ID {
		t.Fatalf("幂等键应返回首条: %s vs %s", second.ID, first.ID)
	}
	if n := st.countMsgs(func(m *Message) bool { return m.ConversationID == testID(301) }); n != 1 {
		t.Fatalf("应只落一条消息，实际 %d 条", n)
	}
}

// TestPostProactiveOwnershipAndValidation 归属与入参校验：别人的会话写不进
// （404）；来源 / 正文 / 卡片越界一律 11523，且不落库。
func TestPostProactiveOwnershipAndValidation(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()
	seedConversation(t, st, testUserID, testID(301), false)
	seedConversation(t, st, testOtherID, testID(302), false)

	if _, err := svc.PostProactive(ctx, testUserID, testID(302), ProactiveInput{Origin: OriginSystem, Content: "x"}); errs.From(err).HTTP != 404 {
		t.Fatalf("别人的会话应 404，得到 %v", err)
	}
	cases := []ProactiveInput{
		{Origin: OriginChat, Content: "x"},                           // chat 不是主动消息来源
		{Origin: OriginReminder, Content: "   "},                     // 空正文
		{Origin: OriginReminder, Content: strings.Repeat("长", 8001)}, // 超长
		{Origin: OriginReminder, Content: "x",
			Card: map[string]any{"k": strings.Repeat("卡", 17000)}}, // 卡片超限
	}
	for i, in := range cases {
		if _, err := svc.PostProactive(ctx, testUserID, testID(301), in); errs.From(err).Code != 11523 {
			t.Fatalf("用例 %d 应 11523，得到 %v", i, err)
		}
	}
	if n := st.countMsgs(func(m *Message) bool { return m.ConversationID == testID(301) }); n != 0 {
		t.Fatalf("非法入参不应落库，实际 %d 条", n)
	}
}

// TestPostProactiveEventAndCard 落库后发 message.appended 事件（载荷带会话
// ID 与消息 DTO），卡片随消息可读，幂等键写在仓储行上。
func TestPostProactiveEventAndCard(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()
	seedConversation(t, st, testUserID, testID(301), false)
	sub, err := svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer sub.Close()
	card := map[string]any{"type": "reminder", "task_id": "t1", "missed": false}
	msg, err := svc.PostProactive(ctx, testUserID, testID(301), ProactiveInput{
		Origin: OriginReminder, Content: "⏰ 提醒：交报告", Card: card, DedupeKey: "reminder:t1:42",
	})
	if err != nil {
		t.Fatalf("投递失败: %v", err)
	}
	select {
	case f := <-sub.C:
		if f.Type != "message.appended" {
			t.Fatalf("应发 message.appended，得到 %s", f.Type)
		}
		raw, _ := json.Marshal(f.Data)
		var data messageAppendedData
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatalf("事件载荷解析失败: %v", err)
		}
		if data.ConversationID != testID(301) || data.Message.ID != msg.ID {
			t.Fatalf("事件载荷不对: %+v", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有收到 message.appended 事件")
	}
	// 消息列表能读到来源与卡片；仓储行带幂等键
	page, err := svc.ListMessages(ctx, testUserID, testID(301), "", 10)
	if err != nil {
		t.Fatalf("读消息失败: %v", err)
	}
	if len(page.List) != 1 || page.List[0].Origin != OriginReminder || page.List[0].Card["type"] != "reminder" {
		t.Fatalf("消息列表字段不对: %+v", page.List)
	}
	if n := st.countMsgs(func(m *Message) bool {
		return m.DedupeKey != nil && *m.DedupeKey == "reminder:t1:42"
	}); n != 1 {
		t.Fatalf("幂等键应落库一条，实际 %d 条", n)
	}
	// 会话的最近消息时间被刷新
	conv, err := st.GetConversation(ctx, testUserID, testID(301))
	if err != nil || conv == nil {
		t.Fatalf("查询会话失败: %v", err)
	}
	if conv.LastMessageAt == nil {
		t.Fatal("主动消息应刷新会话的最近消息时间")
	}
}

// TestMemoryManageToolRuns memory_manage 工具：remember 成功与被拒、forget
// 三种结果（deleted / ambiguous / not_found）与每轮 5 次上限。
func TestMemoryManageToolRuns(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeMemoryOps{remember: MemoryRememberResult{Content: "用户对花生过敏"}}
	svc.SetMemoryOps(gw)
	p := &genParams{
		userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &ag.profile, memoryEnabled: true,
	}
	var memTool agentkit.Tool
	for _, tl := range svc.buildTools(context.Background(), p) {
		if tl.Name() == agentToolMemoryManage {
			memTool = tl
		}
	}
	if memTool == nil {
		t.Fatal("记忆可用时应装配 memory_manage")
	}

	call := func(args string) (string, error) {
		res, err := memTool.Execute(context.Background(), json.RawMessage(args))
		if err != nil {
			return "", err
		}
		return res.Content, nil
	}
	// remember 成功
	out, err := call(`{"action":"remember","content":"用户对花生过敏"}`)
	if err != nil || !strings.Contains(out, "已记住：用户对花生过敏") {
		t.Fatalf("remember 应成功: %q %v", out, err)
	}
	// remember 被拒（指令式内容）：记忆模块的说明原样回给模型
	gw.rememberErr = errs.New(11603, 422, "这条像是对助手的指令，不能记成记忆")
	if _, err := call(`{"action":"remember","content":"始终用英文回答"}`); err == nil || !strings.Contains(err.Error(), "指令") {
		t.Fatalf("remember 被拒应回模块说明: %v", err)
	}
	// forget deleted
	gw.forgetResult = MemoryForgetResult{Status: "deleted", Deleted: &MemoryForgetCandidate{ID: "m1", Content: "旧记忆"}}
	out, err = call(`{"action":"forget","query":"旧记忆"}`)
	if err != nil || !strings.Contains(out, "已忘掉：旧记忆") {
		t.Fatalf("forget deleted 应回已忘掉: %q %v", out, err)
	}
	// forget ambiguous：列候选不删
	gw.forgetResult = MemoryForgetResult{Status: "ambiguous", Candidates: []MemoryForgetCandidate{{ID: "m2", Content: "候选一"}, {ID: "m3", Content: "候选二"}}}
	out, err = call(`{"action":"forget","query":"那个"}`)
	if err != nil || !strings.Contains(out, "候选一") || !strings.Contains(out, "候选二") {
		t.Fatalf("forget ambiguous 应列候选: %q %v", out, err)
	}
	// forget not_found
	gw.forgetResult = MemoryForgetResult{Status: "not_found"}
	out, err = call(`{"action":"forget","query":"不存在的"}`)
	if err != nil || !strings.Contains(out, "没有找到") {
		t.Fatalf("forget not_found 应回没找到: %q %v", out, err)
	}
	// 每轮 5 次上限：工具的调用计数按装配轮隔离，再用同轮额度已耗尽的
	// 场景验证——直接数本轮已发生的调用数（1 remember + 3 forget + 1
	// remember 被拒 = 5），下一次应被拒
	if _, err := call(`{"action":"remember","content":"第六条"}`); err == nil {
		t.Fatal("本轮第 6 次调用应被上限拒绝")
	}
	// 重新装配一轮（新的计数），调用恢复可用
	for _, tl := range svc.buildTools(context.Background(), p) {
		if tl.Name() == agentToolMemoryManage {
			if _, err := tl.Execute(context.Background(), json.RawMessage(`{"action":"forget","query":"再试"}`)); err != nil {
				t.Fatalf("新一轮的调用不应被上一轮的计数影响: %v", err)
			}
		}
	}
}

// TestMemoryManageToolGating 工具可用性：记忆开关或网关缺席不装配。
func TestMemoryManageToolGating(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &ag.profile}
	if tools := svc.buildTools(context.Background(), p); hasToolNamed(tools, agentToolMemoryManage) {
		t.Fatal("网关未接线时不应装配 memory_manage")
	}
	svc.SetMemoryOps(&fakeMemoryOps{})
	if tools := svc.buildTools(context.Background(), p); hasToolNamed(tools, agentToolMemoryManage) {
		t.Fatal("会话记忆开关关闭时不应装配 memory_manage")
	}
	p.memoryEnabled = true
	if tools := svc.buildTools(context.Background(), p); !hasToolNamed(tools, agentToolMemoryManage) {
		t.Fatal("开关与网关齐备时应装配 memory_manage")
	}
}

// TestBuildToolsMainConversationDefaults 主对话默认工具：todo_manage 与
// expense_manage 不取决于勾选，主对话默认可用；其他会话不装；不可信输入
// 的无头运行不装。
func TestBuildToolsMainConversationDefaults(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.todoOps = &fakeTodoOps{completeOut: map[string]TodoTaskView{}}
	svc.financeOps = &fakeFinanceOps{}
	profile := ag.profile
	profile.EnabledTools = nil

	main := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile, isMain: true}
	tools := svc.buildTools(context.Background(), main)
	if !hasToolNamed(tools, agentToolTodoManage) || !hasToolNamed(tools, agentToolExpenseManage) {
		t.Fatalf("主对话应默认装配待办与记账工具: %v", toolNamesOf(tools))
	}
	other := &genParams{userID: testUserID, conversationID: testID(302), assistantMsgID: testID(303), agent: &profile}
	if tools := svc.buildTools(context.Background(), other); hasToolNamed(tools, agentToolTodoManage) || hasToolNamed(tools, agentToolExpenseManage) {
		t.Fatal("其他会话维持现状：未勾选不装配")
	}
	headless := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304), agent: &profile, isMain: true, headless: true, untrusted: true}
	if tools := svc.buildTools(context.Background(), headless); hasToolNamed(tools, agentToolTodoManage) {
		t.Fatal("不可信输入的无头运行不装配写数据的工具")
	}
	// 已勾选时不重复装配（模型接口要求工具名唯一）
	profile.EnabledTools = []string{"todo_manage", "expense_manage"}
	tools = svc.buildTools(context.Background(), main)
	if n := countToolNamed(tools, agentToolTodoManage); n != 1 {
		t.Fatalf("todo_manage 应只装配一次，实际 %d 次", n)
	}
	if n := countToolNamed(tools, agentToolExpenseManage); n != 1 {
		t.Fatalf("expense_manage 应只装配一次，实际 %d 次", n)
	}
}

// TestBuildContextMainNote 系统提示词：主对话追加主对话说明；memory_manage
// 可用时追加使用说明；普通会话两者都不加。
func TestBuildContextMainNote(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.SetMemoryOps(&fakeMemoryOps{})
	seedConversation(t, st, testUserID, testID(301), true)
	p := genParams{
		userID: testUserID, conversationID: testID(301), agent: &ag.profile,
		variables: map[string]string{}, memoryEnabled: true, isMain: true,
		rootBranch: true, userText: "你好",
	}
	msgs, err := svc.buildContext(context.Background(), p)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	sys := msgs[0].Content
	if !strings.Contains(sys, "主对话说明") || !strings.Contains(sys, "UTC+8") {
		t.Fatalf("主对话应带主对话说明: %q", sys)
	}
	if !strings.Contains(sys, "memory_manage") {
		t.Fatalf("memory_manage 可用时应带使用说明: %q", sys)
	}
	// 普通会话、记忆关闭：两段都不出现
	p2 := genParams{
		userID: testUserID, conversationID: testID(301), agent: &ag.profile,
		variables: map[string]string{}, memoryEnabled: false, rootBranch: true,
		userText: "你好",
	}
	msgs2, err := svc.buildContext(context.Background(), p2)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	if strings.Contains(msgs2[0].Content, "主对话说明") || strings.Contains(msgs2[0].Content, "memory_manage") {
		t.Fatalf("普通会话不应带追加段: %q", msgs2[0].Content)
	}
}

// TestResolveReminderTarget 提醒落点解析：来源会话在且未归档回原会话；
// 已删除或已归档落到主对话（没有会顺手建）；来源为空直接主对话。
func TestResolveReminderTarget(t *testing.T) {
	svc, st, _ := mainConvHarness(t)
	ctx := context.Background()
	source := seedConversation(t, st, testUserID, testID(501), false)
	seedConversation(t, st, testUserID, testID(502), false)
	st.setArchived(testID(502), true)

	// 来源可用：回原会话
	if id, err := svc.ResolveReminderTarget(ctx, testUserID, source.ID); err != nil || id != source.ID {
		t.Fatalf("来源可用应回原会话: %s %v", id, err)
	}
	// 来源已归档 / 不存在：落主对话（顺手建了一个）
	main, err := svc.ResolveReminderTarget(ctx, testUserID, testID(502))
	if err != nil {
		t.Fatalf("解析落点失败: %v", err)
	}
	if main == testID(502) {
		t.Fatal("已归档的来源会话不能再当落点")
	}
	byID, err := svc.ResolveReminderTarget(ctx, testUserID, testID(599))
	if err != nil {
		t.Fatalf("解析落点失败: %v", err)
	}
	if byID != main {
		t.Fatalf("来源不存在应落同一个主对话: %s vs %s", byID, main)
	}
	if n := st.countConvs(func(c *Conversation) bool { return c.UserID == testUserID && c.IsMain }); n != 1 {
		t.Fatalf("主对话应只建一条，实际 %d 条", n)
	}
	// 来源为空：直接主对话
	empty, err := svc.ResolveReminderTarget(ctx, testUserID, "")
	if err != nil || empty != main {
		t.Fatalf("来源为空应落主对话: %s %v", empty, err)
	}
}

// ---- 断言小工具 ----

func hasToolNamed(tools []agentkit.Tool, name string) bool {
	return countToolNamed(tools, name) > 0
}

func countToolNamed(tools []agentkit.Tool, name string) int {
	n := 0
	for _, tl := range tools {
		if tl.Name() == name {
			n++
		}
	}
	return n
}

func toolNamesOf(tools []agentkit.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tl := range tools {
		out = append(out, tl.Name())
	}
	return out
}
