package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
)

// tool_history_test.go：历史对话问答两个隐式工具（I3）的装配与执行用例，
// 全部走假仓储（不连数据库、不连模型）。ILIKE 与窗口 SQL 的真实行为由
// history_int_test.go 对真库证明（与待办工具用例同一分工）。

// seedHistoryMsg 往假仓储里塞一条消息（不落会话行的兜底由调用方建）。
func seedHistoryMsg(st *fakeStore, id, convID, userID, role, content string, at time.Time) {
	st.msgs[id] = &Message{ID: id, ConversationID: convID, UserID: userID, Role: role, Content: content, CreatedAt: at, Status: StatusCompleted}
}

// explicitToolsOf 滤掉恒定装配的隐式工具（历史问答两个，I3）：按「勾选
// 清单决定了哪些工具」断言数量的既有用例经它排除隐式工具后再数。
func explicitToolsOf(tools []agentkit.Tool) []agentkit.Tool {
	out := make([]agentkit.Tool, 0, len(tools))
	for _, tl := range tools {
		switch tl.Name() {
		case agentToolHistorySearch, agentToolHistoryRead:
			continue
		}
		out = append(out, tl)
	}
	return out
}

// TestHistorySearchIsolation 当前会话默认排除、只搜本人、片段按命中位置裁剪。
func TestHistorySearchIsolation(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	// 两个会话：301 是当前会话，302 是更早的会话；再加别人的会话 303
	st.convs[testID(301)] = &Conversation{ID: testID(301), UserID: testUserID, Title: "当前会话", CreatedAt: time.Now()}
	st.convs[testID(302)] = &Conversation{ID: testID(302), UserID: testUserID, Title: "成都攻略", CreatedAt: time.Now().Add(-time.Hour)}
	st.convs[testID(303)] = &Conversation{ID: testID(303), UserID: testOtherID, Title: "别人的会话", CreatedAt: time.Now().Add(-2 * time.Hour)}
	base := time.Date(2026, 11, 20, 6, 0, 0, 0, time.UTC)
	seedHistoryMsg(st, testID(601), testID(301), testUserID, RoleUser, "我之前问过成都的美食吗？", base.Add(time.Minute))
	seedHistoryMsg(st, testID(602), testID(302), testUserID, RoleUser, "帮我推荐一些成都的美食，火锅串串都要", base)
	seedHistoryMsg(st, testID(603), testID(302), testUserID, RoleAssistant, "成都的美食首推火锅和串串香，还有钟水饺。", base.Add(30*time.Second))
	seedHistoryMsg(st, testID(604), testID(303), testOtherID, RoleUser, "别人的成都美食记录，不应该出现", base)

	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.historySearchTool(p, &callCounter{limit: historyToolMaxCalls})
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"成都的美食"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Content, testID(301)) {
		t.Fatalf("当前会话默认应被排除: %q", out.Content)
	}
	if strings.Contains(out.Content, "别人的成都美食记录") || strings.Contains(out.Content, testID(303)) {
		t.Fatalf("别人的消息不应出现在结果里: %q", out.Content)
	}
	if !strings.Contains(out.Content, "成都攻略") || !strings.Contains(out.Content, testID(302)) {
		t.Fatalf("结果应带会话标题与会话 ID: %q", out.Content)
	}
	if !strings.Contains(out.Content, "帮我推荐一些成都的美食") {
		t.Fatalf("结果应带命中片段: %q", out.Content)
	}
	if !strings.Contains(out.Content, "消息 ID：") || !strings.Contains(out.Content, "2026-11-20") {
		t.Fatalf("结果应带消息 ID 与时间: %q", out.Content)
	}

	// include_current=true 时当前会话也参与
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"query":"成都的美食","include_current":true}`)); err != nil {
		t.Fatal(err)
	}
	rows, err := st.SearchHistoryMessages(context.Background(), testUserID, "成都的美食", "", historyToolMaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	foundCurrent := false
	for _, r := range rows {
		if r.ConversationID == testID(301) {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Fatalf("include_current=true 时当前会话应参与: %d 条", len(rows))
	}
}

// TestHistorySearchCapsAndEmpty limit 上限校验、查询词长度校验、无结果的
// 「如实说没找到」文案。
func TestHistorySearchCapsAndEmpty(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.historySearchTool(p, &callCounter{limit: historyToolMaxCalls})

	// 查询词太短（单字命中太泛，与全局搜索同一口径）
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"成"}`)); err == nil ||
		!strings.Contains(err.Error(), "2") {
		t.Fatalf("单字查询应被拒并说明下限: %v", err)
	}
	// limit 超上限
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"query":"成都","limit":21}`)); err == nil || !strings.Contains(err.Error(), "20") {
		t.Fatalf("limit 超上限应说明: %v", err)
	}
	// 无结果：让模型如实转达，不要编造
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"完全无关的词"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "没有找到") || !strings.Contains(out.Content, "不要编造") {
		t.Fatalf("无结果应说明并禁止编造: %q", out.Content)
	}
}

// TestHistoryReadWindow window 边界（消息不足 window 时全量返回）、都给 ID
// 以 message_id 为准、conversation_id 路径锚在最新消息。
func TestHistoryReadWindow(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	st.convs[testID(401)] = &Conversation{ID: testID(401), UserID: testUserID, Title: "Python 报错", CreatedAt: time.Now()}
	base := time.Date(2026, 11, 10, 2, 0, 0, 0, time.UTC)
	// 会话里 8 条消息（601..608，按 ID 序即时间序），目标是 604
	for i := 1; i <= 8; i++ {
		role := RoleUser
		if i%2 == 0 {
			role = RoleAssistant
		}
		seedHistoryMsg(st, testID(600+i), testID(401), testUserID, role,
			"第"+string(rune('0'+i))+"条消息内容", base.Add(time.Duration(i)*time.Minute))
	}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.historyReadTool(p, &callCounter{limit: historyToolMaxCalls})

	// message_id 路径：window=2 → 602..606 共 5 条（含锚点），带会话标题
	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"message_id":"`+testID(604)+`","window":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "Python 报错") || !strings.Contains(out.Content, testID(401)) {
		t.Fatalf("结果应带会话标题与会话 ID: %q", out.Content)
	}
	for _, want := range []string{"第2条", "第3条", "第4条", "第5条", "第6条"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("窗口应含 %s: %q", want, out.Content)
		}
	}
	for _, gone := range []string{"第1条", "第7条", "第8条"} {
		if strings.Contains(out.Content, gone) {
			t.Fatalf("窗口不应含 %s: %q", gone, out.Content)
		}
	}
	// 时间正序：第2条出现在第3条之前
	if strings.Index(out.Content, "第2条") > strings.Index(out.Content, "第3条") {
		t.Fatalf("应按时间正序: %q", out.Content)
	}

	// 都给以 message_id 为准：conversation 指到别的会话也按消息的会话来
	st.convs[testID(402)] = &Conversation{ID: testID(402), UserID: testUserID, Title: "另一个会话", CreatedAt: time.Now()}
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"message_id":"`+testID(604)+`","conversation_id":"`+testID(402)+`"}`)); err != nil {
		t.Fatal(err)
	}

	// conversation_id 路径：锚在最新消息 → 窗口取末尾（605..608，window=3 最多 7 条但只有 4 条在锚点之后）
	out, err = tool.Execute(context.Background(), json.RawMessage(
		`{"conversation_id":"`+testID(401)+`","window":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "第8条") || !strings.Contains(out.Content, "第5条") {
		t.Fatalf("会话路径应取最近一段: %q", out.Content)
	}
	if strings.Contains(out.Content, "第1条") {
		t.Fatalf("会话路径不应含最早的第1条: %q", out.Content)
	}

	// 消息不足 window：锚在第 1 条、window=6 → 锚点 + 后面 6 条（第1..第7），
	// 后面不够 window 时有多少带多少
	out, err = tool.Execute(context.Background(), json.RawMessage(
		`{"message_id":"`+testID(601)+`","window":6}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "第1条") || !strings.Contains(out.Content, "第7条") {
		t.Fatalf("锚点与后续 6 条都应在窗口里: %q", out.Content)
	}
	if strings.Contains(out.Content, "第8条") {
		t.Fatalf("window=6 时第8条应被截掉: %q", out.Content)
	}
}

// TestHistoryReadIsolation 本人隔离：别人的消息、别人的会话都按不存在处理。
func TestHistoryReadIsolation(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	st.convs[testID(501)] = &Conversation{ID: testID(501), UserID: testOtherID, Title: "别人的会话", CreatedAt: time.Now()}
	seedHistoryMsg(st, testID(701), testID(501), testOtherID, RoleUser, "别人的隐私内容", time.Now())
	st.convs[testID(502)] = &Conversation{ID: testID(502), UserID: testUserID, Title: "自己的空会话", CreatedAt: time.Now()}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.historyReadTool(p, &callCounter{limit: historyToolMaxCalls})

	out, err := tool.Execute(context.Background(), json.RawMessage(`{"message_id":"`+testID(701)+`"}`))
	if err != nil || !strings.Contains(out.Content, "不属于当前用户") {
		t.Fatalf("别人的消息应按不存在处理: %v %q", err, out.Content)
	}
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"conversation_id":"`+testID(501)+`"}`))
	if err != nil || !strings.Contains(out.Content, "不属于当前用户") {
		t.Fatalf("别人的会话应按不存在处理: %v %q", err, out.Content)
	}
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"conversation_id":"`+testID(502)+`"}`))
	if err != nil || !strings.Contains(out.Content, "还没有消息") {
		t.Fatalf("空会话应如实说明: %v %q", err, out.Content)
	}
	// 两个参数都不给：参数错误
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{}`)); err == nil ||
		!strings.Contains(err.Error(), "conversation_id") {
		t.Fatalf("缺参数应说明: %v", err)
	}
	// window 超上限
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"conversation_id":"`+testID(502)+`","window":21}`)); err == nil {
		t.Fatal("window 超上限应失败")
	}
}

// TestHistoryToolsAssembly 隐式装配口径：所有会话可用（不限主对话）；不可信
// 输入的无头运行不装配；不在内置工具清单里；每次生成各最多 5 次。
func TestHistoryToolsAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	profile := ag.profile
	profile.EnabledTools = nil

	main := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile, isMain: true}
	tools := svc.buildTools(context.Background(), main)
	if !hasToolNamed(tools, agentToolHistorySearch) || !hasToolNamed(tools, agentToolHistoryRead) {
		t.Fatalf("主对话应装配两个历史工具: %v", toolNamesOf(tools))
	}
	other := &genParams{userID: testUserID, conversationID: testID(302), assistantMsgID: testID(303), agent: &profile}
	if tools := svc.buildTools(context.Background(), other); !hasToolNamed(tools, agentToolHistorySearch) {
		t.Fatalf("普通会话也应装配历史工具: %v", toolNamesOf(tools))
	}
	headless := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304), agent: &profile, headless: true, untrusted: true}
	if tools := svc.buildTools(context.Background(), headless); hasToolNamed(tools, agentToolHistorySearch) || hasToolNamed(tools, agentToolHistoryRead) {
		t.Fatal("不可信输入的无头运行不装配历史工具")
	}
	// 三个名字都不在内置工具清单（不进 EnabledTool 枚举）
	for _, names := range builtinToolNames {
		if names == agentToolHistorySearch || names == agentToolHistoryRead || names == agentToolClipPage {
			t.Fatalf("隐式工具不应进内置工具清单: %v", builtinToolNames)
		}
	}
	// 每次生成各最多 5 次
	tool := svc.historySearchTool(main, &callCounter{limit: historyToolMaxCalls})
	for i := 0; i < historyToolMaxCalls; i++ {
		if _, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"成都"}`)); err != nil {
			t.Fatalf("前 5 次应成功: %v", err)
		}
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"成都"}`)); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("第 6 次应超限: %v", err)
	}
}

// TestHistoryToolNamesReservedInUsed 三个隐式工具的名字在 used 表里保留：
// 自定义工具与它们重名时被改名（模型接口要求工具名唯一），不占用历史工具名。
func TestHistoryToolNamesReservedInUsed(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := newFakeCustomTools()
	gw.add(CustomToolSpec{ID: testID(801), Name: agentToolHistorySearch})
	svc.SetCustomTools(gw)
	profile := ag.profile
	profile.EnabledTools = []string{customToolRefPrefix + testID(801)}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile}
	tools := svc.buildTools(context.Background(), p)
	if !hasToolNamed(tools, agentToolHistorySearch) {
		t.Fatalf("history_search 的名字应保留给隐式工具: %v", toolNamesOf(tools))
	}
	if !hasToolNamed(tools, agentToolHistoryRead) {
		t.Fatalf("history_read 应照常装配: %v", toolNamesOf(tools))
	}
}

// TestHistoryPromptNotes 系统提示词的两个说明与装配口径一致：可用时追加、
// 不可信无头运行不追加。
func TestHistoryPromptNotes(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.clipOps = &fakeClipOps{kbs: []ClipKBRef{{ID: testID(901), Name: "剪藏库"}}}
	profile := ag.profile
	profile.EnabledTools = nil

	p := &genParams{userID: testUserID, conversationID: testID(999), assistantMsgID: testID(302), agent: &profile,
		clipKBs: svc.clipOps.(*fakeClipOps).kbs}
	msgs, err := svc.buildContext(context.Background(), *p)
	if err != nil {
		t.Fatal(err)
	}
	system := msgs[0].Content
	if !strings.Contains(system, "history_search") || !strings.Contains(system, "history_read") {
		t.Fatalf("可用时应追加历史工具说明: %q", system)
	}
	if !strings.Contains(system, "clip_page") {
		t.Fatalf("有候选库时应追加剪藏说明: %q", system)
	}

	// 不可信无头运行：两个说明都不追加（工具也不装配，与 buildTools 同口径）
	headless := &genParams{userID: testUserID, conversationID: testID(999), assistantMsgID: testID(302), agent: &profile,
		headless: true, untrusted: true, clipKBs: p.clipKBs}
	msgs, err = svc.buildContext(context.Background(), *headless)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msgs[0].Content, "history_search") || strings.Contains(msgs[0].Content, "clip_page") {
		t.Fatalf("不可信无头运行不应追加两个说明: %q", msgs[0].Content)
	}

	// 没有候选库：剪藏说明不追加（工具也不装配），历史说明照常
	nokb := &genParams{userID: testUserID, conversationID: testID(999), assistantMsgID: testID(302), agent: &profile}
	msgs, err = svc.buildContext(context.Background(), *nokb)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msgs[0].Content, "clip_page") || !strings.Contains(msgs[0].Content, "history_search") {
		t.Fatalf("无候选库时剪藏说明不应追加、历史说明应照常: %q", msgs[0].Content)
	}
}
