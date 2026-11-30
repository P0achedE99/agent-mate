package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// automation_test.go：无头运行（自动化触发的一轮回答，automation.go）与
// 无头工具策略（tools.go 的 headless 闸门）的单元用例，全部走假模型与假
// 网关，不连任何外部服务。

// TestRunHeadlessCompletesAndArchives 无头运行成功路径：归档会话 + 一轮
// 回答落库，结果带回正文、用量与会话/消息 ID。
func TestRunHeadlessCompletesAndArchives(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := scriptNormal("自动化运行的回答")
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:  testAgentID,
		Title:    "自动化 · 每日简报",
		Prompt:   "写一份简报",
		Headless: true,
	})
	if err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	if res.Status != StatusCompleted {
		t.Fatalf("状态应为 completed，得到 %s（err=%s）", res.Status, res.ErrorMessage)
	}
	if res.Content != "自动化运行的回答" {
		t.Fatalf("正文不对: %q", res.Content)
	}
	if res.Usage == nil || res.Usage.InputTokens != 12 || res.Usage.OutputTokens != 34 {
		t.Fatalf("用量应带回（12/34），得到 %+v", res.Usage)
	}
	if res.DurationMS < 0 {
		t.Fatalf("耗时应非负: %d", res.DurationMS)
	}
	// 会话存在、归档、标题正确；不在未归档列表里
	conv, err := svc.st.GetConversation(context.Background(), testUserID, res.ConversationID)
	if err != nil || conv == nil {
		t.Fatalf("会话应已创建: %v", err)
	}
	if !conv.Archived {
		t.Fatal("会话应带归档标记（不污染侧栏最近会话）")
	}
	if conv.Title != "自动化 · 每日简报" {
		t.Fatalf("标题不对: %q", conv.Title)
	}
	// 用户消息与助手消息都落库，助手消息是完成态
	msg, err := svc.st.GetMessageInConversation(context.Background(), res.ConversationID, res.AssistantMessageID)
	if err != nil || msg == nil {
		t.Fatalf("助手消息应已落库: %v", err)
	}
	if msg.Status != StatusCompleted {
		t.Fatalf("助手消息应为完成态，得到 %s", msg.Status)
	}
	if len(mq.published[TitleQueue]) != 0 {
		t.Fatal("无头会话有明确标题，不应派发标题任务")
	}
	_ = st
	_ = fl
}

// TestRunHeadlessTimeout 无头运行超时：按运行器上下文取消收尾，运行结果
// 标为 timeout，助手消息落库为失败并写统一的超时文案。
func TestRunHeadlessTimeout(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := &fakeModel{usage: llmTypesUsage(1, 1), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{
		llmtypes.MessageStart("fake-chat-model"),
		llmtypes.ContentDelta("刚开头就卡住"),
	}}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	res, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID:  testAgentID,
		Title:    "自动化 · 慢任务",
		Prompt:   "慢慢想",
		Headless: true,
		Timeout:  150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("超时路径不应返回错误: %v", err)
	}
	if res.Status != "timeout" {
		t.Fatalf("状态应为 timeout，得到 %s（err=%s）", res.Status, res.ErrorMessage)
	}
	if res.ErrorMessage != genTimeoutMessage {
		t.Fatalf("超时文案应统一: %q", res.ErrorMessage)
	}
	msg, merr := svc.st.GetMessageInConversation(context.Background(), res.ConversationID, res.AssistantMessageID)
	if merr != nil || msg == nil {
		t.Fatalf("助手消息应已落库: %v", merr)
	}
	if msg.Status != StatusFailed || msg.ErrorMessage == nil || *msg.ErrorMessage != genTimeoutMessage {
		t.Fatalf("助手消息应为失败并带超时文案: %+v", msg.ErrorMessage)
	}
}

// TestHeadlessToolPolicy 无头模式工具闸门：敏感的自定义与 MCP 工具、生图
// 工具不装配；非敏感工具与交互式生成照常。
func TestHeadlessToolPolicy(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	customGW := newFakeCustomTools()
	mcpGW := newFakeMcpGateway()
	svc.customTools = customGW
	svc.mcpTools = mcpGW
	svc.imagegen = newFakeImageGen()

	sensitiveCustom := customSpecFixture(testID(500), "send_email", true)
	plainCustom := customSpecFixture(testID(501), "crm_lookup", false)
	customGW.add(sensitiveCustom)
	customGW.add(plainCustom)
	sensitiveMcp := mcpSpecFixture(testID(510), "delete_file", true)
	plainMcp := mcpSpecFixture(testID(511), "list_files", false)
	mcpGW.addServer(*sensitiveMcp)
	mcpGW.addServer(*plainMcp)

	profile := ag.profile
	profile.EnabledTools = []string{
		"web_search",
		agentToolImageGeneration,
		customToolRefPrefix + sensitiveCustom.ID,
		customToolRefPrefix + plainCustom.ID,
		"mcp:" + sensitiveMcp.ID + ":delete_file",
		"mcp:" + plainMcp.ID + ":list_files",
	}

	names := func(p *genParams) map[string]bool {
		out := map[string]bool{}
		for _, tl := range svc.buildTools(context.Background(), p) {
			out[tl.Name()] = true
		}
		return out
	}

	headless := names(&genParams{
		userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &profile, headless: true,
	})
	for _, forbidden := range []string{"generate_image", "send_email", "delete_file"} {
		if headless[forbidden] {
			t.Fatalf("无头模式不应装配 %s", forbidden)
		}
	}
	for _, required := range []string{"web_search", "crm_lookup", "list_files"} {
		if !headless[required] {
			t.Fatalf("无头模式应照常装配 %s", required)
		}
	}

	interactive := names(&genParams{
		userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &profile,
	})
	for _, expected := range []string{"generate_image", "send_email", "delete_file"} {
		if !interactive[expected] {
			t.Fatalf("交互式生成应装配 %s", expected)
		}
	}
}

// TestHeadlessUntrustedToolPolicy 无头工具策略的「不可信输入」级别：
// webhook 触发（prompt 含外部数据）的运行不装配会写用户数据的工具
// （todo_manage / expense_manage）；定时与手动触发的 prompt 是用户自己写的，
// 照常装配；fetch_url 是 webhook 的正当用途（对 payload 里的链接做摘要），
// 三个触发方式都保留。修复前 webhook 触发的运行也装配写数据工具。
func TestHeadlessUntrustedToolPolicy(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.todoOps = &fakeTodoOps{completeOut: map[string]TodoTaskView{}}
	svc.financeOps = &fakeFinanceOps{}

	profile := ag.profile
	profile.EnabledTools = []string{agentToolFetchURL, agentToolTodoManage, agentToolExpenseManage}

	names := func(untrusted bool) map[string]bool {
		out := map[string]bool{}
		for _, tl := range svc.buildTools(context.Background(), &genParams{
			userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
			agent: &profile, headless: true, untrusted: untrusted,
		}) {
			out[tl.Name()] = true
		}
		return out
	}

	// 定时 / 手动（不可信级别关）：写数据工具照常装配
	trusted := names(false)
	for _, want := range []string{agentToolFetchURL, agentToolTodoManage, agentToolExpenseManage} {
		if !trusted[want] {
			t.Fatalf("定时与手动的无头运行应装配 %s", want)
		}
	}
	// webhook（不可信级别开）：写数据工具不装配，fetch_url 保留
	untrusted := names(true)
	for _, gone := range []string{agentToolTodoManage, agentToolExpenseManage} {
		if untrusted[gone] {
			t.Fatalf("不可信输入的无头运行不应装配 %s", gone)
		}
	}
	if !untrusted[agentToolFetchURL] {
		t.Fatal("fetch_url 是 webhook 的正当用途，应保留")
	}
}

// TestRunHeadlessNoSyncBroadcasts 无头运行不向用户广播会话同步事件
// （conversation.updated / message.created——没有人应该看到归档会话）。
// 修复前每次运行都会广播会话创建与消息完成。运行级事件
// automation.completed 由 automation 模块发，不在本断言范围。
func TestRunHeadlessNoSyncBroadcasts(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := scriptNormal("自动化运行的回答")
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	ctx := context.Background()
	sub, err := svc.Events().Subscribe(ctx, testUserID, "")
	if err != nil {
		t.Fatalf("订阅事件失败: %v", err)
	}
	defer sub.Close()

	if _, err := svc.RunHeadless(ctx, testUserID, HeadlessRunInput{
		AgentID:  testAgentID,
		Title:    "自动化 · 静默",
		Prompt:   "写一份简报",
		Headless: true,
	}); err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	// 事件中枢是同步投递（buffered channel），运行结束后仍收到任何同步
	// 事件都算广播了
	for {
		select {
		case f := <-sub.C:
			t.Fatalf("无头运行不得广播会话同步事件，收到 %s", f.Type)
		default:
		}
		break
	}
}

// TestDeleteArchivedConversationOnlyArchived 归档会话清理只删带归档标记
// 的会话（自动化运行历史的配套）：用户可见的普通会话永远删不到。
func TestDeleteArchivedConversationOnlyArchived(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	normal, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "普通会话"})
	if err != nil {
		t.Fatal(err)
	}
	archived, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "归档会话", Archived: true})
	if err != nil {
		t.Fatal(err)
	}

	// 归档会话：删掉
	if err := svc.DeleteArchivedConversation(ctx, testUserID, archived.ID); err != nil {
		t.Fatalf("删除归档会话失败: %v", err)
	}
	if c, _ := svc.st.GetConversation(ctx, testUserID, archived.ID); c != nil {
		t.Fatal("归档会话应被删除")
	}
	// 普通会话：静默跳过，安然无恙
	if err := svc.DeleteArchivedConversation(ctx, testUserID, normal.ID); err != nil {
		t.Fatalf("普通会话应静默跳过: %v", err)
	}
	if c, _ := svc.st.GetConversation(ctx, testUserID, normal.ID); c == nil {
		t.Fatal("普通会话不得被删除")
	}
	// 不存在的会话：静默跳过
	if err := svc.DeleteArchivedConversation(ctx, testUserID, testID(999)); err != nil {
		t.Fatalf("不存在的会话应静默跳过: %v", err)
	}
}

// TestHeadlessRunPromptCarriedToModel 无头运行的用户消息就是 prompt，
// 系统提示词取智能体画像（证明复用交互式的上下文组装）。
func TestHeadlessRunPromptCarriedToModel(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	model := scriptNormal("好的")
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	if _, err := svc.RunHeadless(context.Background(), testUserID, HeadlessRunInput{
		AgentID: testAgentID, Title: "自动化 · 提示词", Prompt: "每天汇总待办",
		Headless: true,
	}); err != nil {
		t.Fatalf("无头运行失败: %v", err)
	}
	msgs := model.lastSeenMsgs()
	if len(msgs) < 2 {
		t.Fatalf("应至少有系统与用户两条消息，得到 %d", len(msgs))
	}
	if msgs[0].Role != llmtypes.RoleSystem || !strings.Contains(msgs[0].Content, "你是测试助手") {
		t.Fatalf("系统提示词应取智能体画像: %q", msgs[0].Content)
	}
	last := msgs[len(msgs)-1]
	if last.Role != llmtypes.RoleUser || last.Content != "每天汇总待办" {
		t.Fatalf("用户消息应是自动化的 prompt: %+v", last)
	}
}
