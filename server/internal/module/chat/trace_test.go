// trace_test.go 是调试模式运行轨迹的单测：截断上限（记忆 80 字、分块
// 120 字、工具结果 4 KB）、采集器对 nil 的安全性、调试模式关着不写、
// 写轨迹失败不影响消息、读取接口的权限口径（别人的消息 404、调试模式
// 关着 404、无轨迹 404）与带工具调用轮次的轨迹结构。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 截断上限 ----

func TestTraceTruncateResult(t *testing.T) {
	// 未超限：原样返回、未截断
	small := strings.Repeat("a", 100)
	got, truncated := traceTruncateResult(small)
	if truncated || got != small {
		t.Fatalf("未超限的结果不应截断: truncated=%v len=%d", truncated, len(got))
	}
	// 恰好 4KB：不截断
	exact := strings.Repeat("a", traceToolResultMaxBytes)
	got, truncated = traceTruncateResult(exact)
	if truncated || len(got) != traceToolResultMaxBytes {
		t.Fatalf("恰好 4KB 不应截断: truncated=%v len=%d", truncated, len(got))
	}
	// 超限：截到 4KB 且必须仍是合法 UTF-8（中文按 3 字节计，截断点不能劈开字符）
	big := strings.Repeat("中", traceToolResultMaxBytes) // 每个 3 字节，远超 4KB
	got, truncated = traceTruncateResult(big)
	if !truncated {
		t.Fatal("超限结果应标记截断")
	}
	if len(got) > traceToolResultMaxBytes {
		t.Fatalf("截断后应不超过 4096 字节，得到 %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("截断点应落在合法 UTF-8 边界上")
	}
}

func TestTraceCollectorNilSafe(t *testing.T) {
	var c *traceCollector
	// 全部采集点对 nil 安全：调试模式关闭时这些调用都是空操作
	c.noteSegment("记忆", "内容")
	c.noteSystemPrompt("提示词")
	c.noteMemories([]Recalled{{ID: "m1", Type: "profile", Content: "内容"}})
	c.noteKnowledge([]knowledgeRef{{hit: KnowledgeHit{ChunkID: "c1"}}})
	c.noteSkills([]SkillHit{{Name: "写作"}})
	c.noteHistory(1, 10, 0, false)
	c.noteEvent("tool_skipped", "跳过")
	c.addRound(agentkit.RoundTrace{Round: 1})
	payload := c.finalize(agentkit.RunResult{}, &genParams{}, StatusCompleted, nil)
	if payload.Totals.FinalStatus != StatusCompleted {
		t.Fatalf("nil 采集器的汇总应保留终态，得到 %+v", payload.Totals)
	}
}

func TestTraceCollectorPreviewLimits(t *testing.T) {
	c := newTraceCollector()
	// 记忆预览截断到 80 字
	long := strings.Repeat("记", 200)
	c.noteMemories([]Recalled{{ID: "m1", Type: "profile", Content: long}})
	if got := c.ctxData.Memories[0].Preview; utf8.RuneCountInString(got) != traceMemoryPreviewRunes {
		t.Fatalf("记忆预览应截断到 %d 字，得到 %d", traceMemoryPreviewRunes, utf8.RuneCountInString(got))
	}
	// 预览折行：换行不进轨迹（与注入内容同一套折行）
	c2 := newTraceCollector()
	c2.noteMemories([]Recalled{{ID: "m2", Type: "event", Content: "第一行\n第二行"}})
	if strings.Contains(c2.ctxData.Memories[0].Preview, "\n") {
		t.Fatal("记忆预览应折成单行")
	}
	// 知识库分块预览截断到 120 字，得分重排分优先
	score := 0.87
	c3 := newTraceCollector()
	c3.noteKnowledge([]knowledgeRef{{hit: KnowledgeHit{
		ChunkID: "c1", DocumentID: "d1", KnowledgeBaseID: "kb1",
		Content: strings.Repeat("知", 300), RerankScore: &score,
	}}})
	chunk := c3.ctxData.KnowledgeChunks[0]
	if utf8.RuneCountInString(chunk.Preview) != traceKnowledgePreviewRunes {
		t.Fatalf("分块预览应截断到 %d 字，得到 %d", traceKnowledgePreviewRunes, utf8.RuneCountInString(chunk.Preview))
	}
	if chunk.Score == nil || *chunk.Score != score {
		t.Fatalf("分块得分应取重排分: %+v", chunk.Score)
	}
	// 诊断事件条数封顶
	for i := 0; i < traceMaxEvents+10; i++ {
		c3.noteEvent("tool_skipped", "x")
	}
	if len(c3.ctxData.Events) != traceMaxEvents {
		t.Fatalf("诊断事件应封顶 %d 条，得到 %d", traceMaxEvents, len(c3.ctxData.Events))
	}
}

// TestTraceCollectorDiagnosticEvents 验证两类诊断事件的自动记录：
// 上下文被裁剪（noteHistory）与工具被跳过（addRound）。
func TestTraceCollectorDiagnosticEvents(t *testing.T) {
	c := newTraceCollector()
	c.noteHistory(5, 1200, 3, false)
	if len(c.ctxData.Events) != 1 || c.ctxData.Events[0].Name != traceEventContextTrimmed {
		t.Fatalf("裁剪应记录 context_trimmed 事件: %+v", c.ctxData.Events)
	}
	c.addRound(agentkit.RoundTrace{Round: 1, FinishReason: "tool_calls", Tools: []agentkit.ToolTrace{
		{CallID: "c1", ToolName: "web_search", Skipped: true, Summary: "已达工具调用轮数上限，本次未执行"},
		{CallID: "c2", ToolName: "calculator", Success: true},
	}})
	if len(c.ctxData.Events) != 2 || c.ctxData.Events[1].Name != traceEventToolSkipped {
		t.Fatalf("跳过应记录 tool_skipped 事件: %+v", c.ctxData.Events)
	}
	// 正常执行的调用不产生事件；轮次明细照记
	if len(c.rounds) != 1 || len(c.rounds[0].ToolCalls) != 2 || c.rounds[0].ToolCalls[1].Success != true {
		t.Fatalf("轮次明细不对: %+v", c.rounds)
	}
}

// ---- 调试模式开关与落库 ----

// traceHarness 在流式装置上叠加调试偏好网关。
type traceHarness struct {
	*streamHarness
	prefs *fakeTonePrefs
}

func newTraceHarness(t *testing.T, model *fakeModel, debug bool) *traceHarness {
	t.Helper()
	h := newStreamHarness(t, model)
	prefs := &fakeTonePrefs{debug: debug}
	h.svc.SetPreferences(prefs)
	return &traceHarness{streamHarness: h, prefs: prefs}
}

// runOnce 发一条消息并等到 message.done，返回助手消息 ID。
func (h *traceHarness) runOnce(t *testing.T, conv, content string) string {
	t.Helper()
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"`+content+`"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("流应以 message.done 结束: %+v", frames)
	}
	m := h.store.firstAssistantMsg()
	if m == nil {
		t.Fatal("助手消息应已落库")
	}
	return m.ID
}

func TestStreamTraceRecordedWhenDebugOn(t *testing.T) {
	model := scriptNormal("调试模式的回答")
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	msgID := h.runOnce(t, conv, "问题")

	row, err := h.store.GetMessageTrace(context.Background(), msgID)
	if err != nil || row == nil {
		t.Fatalf("调试模式打开时应落库轨迹: row=%v err=%v", row, err)
	}
	if row.UserID != testUserID || row.ConversationID != conv {
		t.Fatalf("轨迹归属列不对: %+v", row)
	}
	ctx := row.Trace.Context
	if ctx.SystemPrompt == "" || !strings.Contains(ctx.SystemPrompt, "当前时间") {
		t.Fatal("轨迹应含最终系统提示词全文（含当前时间行）")
	}
	// 分段：脚本智能体有人设（「你是测试助手。」），语气块恒注入
	segs := map[string]int{}
	for _, s := range ctx.Segments {
		segs[s.Name] = s.Chars
	}
	if segs[traceSegPersona] == 0 || segs[traceSegTone] == 0 {
		t.Fatalf("人设与语气分段应记录: %+v", segs)
	}
	if segs[traceSegMemory] != 0 || segs[traceSegKnowledge] != 0 || segs[traceSegSkills] != 0 {
		t.Fatalf("未注入的段不应出现在轨迹里: %+v", segs)
	}
	// 历史统计：首轮对话没有历史回放、没有裁剪、未用摘要
	if ctx.History.ReplayedMessages != 0 || ctx.History.TrimmedMessages != 0 || ctx.History.SummaryUsed {
		t.Fatalf("首轮历史统计不对: %+v", ctx.History)
	}
	// 汇总：单轮、最终完成
	if row.Trace.Totals.FinalStatus != StatusCompleted || row.Trace.Totals.Rounds != 1 {
		t.Fatalf("汇总不对: %+v", row.Trace.Totals)
	}
	if row.Trace.Totals.MaxRounds != maxRounds {
		t.Fatalf("轮数上限应为默认 %d: %+v", maxRounds, row.Trace.Totals)
	}
	if len(row.Trace.Rounds) != 1 {
		t.Fatalf("逐轮明细应有 1 条: %d", len(row.Trace.Rounds))
	}
	round := row.Trace.Rounds[0]
	if round.InputTokens != 12 || round.OutputTokens != 34 {
		t.Fatalf("逐轮 token 应为单轮口径: %+v", round)
	}
	if round.Cost != nil {
		t.Fatal("生成时费用不可知，cost 应为 null")
	}
	if round.FinishReason != "stop" || round.Model != "fake-chat-model" {
		t.Fatalf("轮次结束原因 / 模型不对: %+v", round)
	}
}

func TestStreamTraceNotRecordedWhenDebugOff(t *testing.T) {
	model := scriptNormal("不开调试")
	h := newTraceHarness(t, model, false)
	conv := h.createConv(t)
	h.runOnce(t, conv, "问题")
	if n := h.store.traceCount(); n != 0 {
		t.Fatalf("调试模式关着不应写轨迹，实际写了 %d 条", n)
	}
}

func TestStreamTraceToolCallRound(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(20, 10)}
	model.script = [][]llmtypes.StreamEvent{
		{ // 第一轮：要求调用计算器
			llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"expression":"1+2"}`}),
		},
		{ // 第二轮：给出最终回答
			llmtypes.ContentDelta("等于 3"),
			llmtypes.FinishEvent(llmtypes.FinishStop, nil),
		},
	}
	ag := defaultAgentsWithTools("calculator")
	h0 := newStreamHarnessWithAgents(t, model, ag)
	h0.svc.SetPreferences(&fakeTonePrefs{debug: true})
	h := &traceHarness{streamHarness: h0, prefs: &fakeTonePrefs{debug: true}}
	conv := h.createConv(t)
	msgID := h.runOnce(t, conv, "1+2 等于几")

	row, err := h.store.GetMessageTrace(context.Background(), msgID)
	if err != nil || row == nil {
		t.Fatalf("调试模式打开时应落库轨迹: %v", err)
	}
	if row.Trace.Totals.Rounds != 2 || len(row.Trace.Rounds) != 2 {
		t.Fatalf("带一次工具调用的生成应有两轮: totals=%+v rounds=%d",
			row.Trace.Totals.Rounds, len(row.Trace.Rounds))
	}
	first := row.Trace.Rounds[0]
	if first.FinishReason != "tool_calls" {
		t.Fatalf("第一轮应按 tool_calls 收口: %+v", first.FinishReason)
	}
	if len(first.ToolCalls) != 1 {
		t.Fatalf("第一轮应有一条工具调用: %d", len(first.ToolCalls))
	}
	tc := first.ToolCalls[0]
	if tc.CallID != "call-1" || tc.ToolName != "calculator" || !tc.Success {
		t.Fatalf("工具调用明细不对: %+v", tc)
	}
	var args map[string]any
	if err := json.Unmarshal(tc.Arguments, &args); err != nil || args["expression"] != "1+2" {
		t.Fatalf("工具入参应保留全文 JSON: %s %v", string(tc.Arguments), err)
	}
	if tc.Result == "" || !strings.Contains(tc.Result, "3") {
		t.Fatalf("工具结果应为回填给模型的全文: %q", tc.Result)
	}
	if tc.ResultTruncated {
		t.Fatal("短结果不应标记截断")
	}
	if row.Trace.Totals.InputTokens != 40 || row.Trace.Totals.OutputTokens != 20 {
		t.Fatalf("汇总 token 应为两轮合计: %+v", row.Trace.Totals)
	}
	if row.Trace.Totals.FinalStatus != StatusCompleted {
		t.Fatalf("最终状态应为 completed: %+v", row.Trace.Totals)
	}
}

func TestTraceWriteFailureDoesNotFailMessage(t *testing.T) {
	model := scriptNormal("轨迹写失败的消息")
	h := newTraceHarness(t, model, true)
	h.store.failTrace = true
	conv := h.createConv(t)
	msgID := h.runOnce(t, conv, "问题")

	m := h.store.msg(msgID)
	if m == nil || m.Status != StatusCompleted || m.Content != "轨迹写失败的消息" {
		t.Fatalf("轨迹写失败不应影响消息本身: %+v", m)
	}
	if n := h.store.traceCount(); n != 0 {
		t.Fatalf("失败的轨迹写入不应留下行: %d", n)
	}
}

// ---- 读取接口的权限口径 ----

func seedTraceMessage(t *testing.T, h *traceHarness, conv, msgID string) {
	t.Helper()
	err := h.store.InsertMessage(context.Background(), &Message{
		ID: msgID, ConversationID: conv, UserID: testUserID, Role: RoleAssistant,
		Content: "历史回答", Status: StatusCompleted, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("插入测试消息失败: %v", err)
	}
	if err := h.store.CreateMessageTrace(context.Background(), &MessageTraceRow{
		MessageID: msgID, ConversationID: conv, UserID: testUserID,
		Trace:     messageTracePayload{Totals: traceTotals{FinalStatus: StatusCompleted}},
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("插入测试轨迹失败: %v", err)
	}
}

func isNotFound(t *testing.T, err error) {
	t.Helper()
	if err == nil || errs.From(err).Code != errs.CodeNotFound {
		t.Fatalf("应返回 404 口径错误，实际: %v", err)
	}
}

func TestGetMessageTracePermissions(t *testing.T) {
	model := scriptNormal("x")
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	msgID := testID(7001)
	seedTraceMessage(t, h, conv, msgID)
	ctx := context.Background()

	// 本人 + 调试开着：可读
	dto, err := h.svc.GetMessageTrace(ctx, testUserID, conv, msgID)
	if err != nil {
		t.Fatalf("本人开调试应可读: %v", err)
	}
	if dto.MessageID != msgID {
		t.Fatalf("返回的消息 ID 不对: %s", dto.MessageID)
	}
	// 别人的消息：404（traceHarness 的偏好网关对任何用户返回同一开关，
	// 归属校验在偏好之前）
	if _, err := h.svc.GetMessageTrace(ctx, testOtherID, conv, msgID); err == nil {
		t.Fatal("别人的消息应 404")
	} else {
		isNotFound(t, err)
	}
	// 消息不在该会话：404
	isNotFound(t, func() error { _, err := h.svc.GetMessageTrace(ctx, testUserID, conv, testID(7999)); return err }())
	// 无轨迹：404
	emptyMsg := testID(7002)
	if err := h.store.InsertMessage(ctx, &Message{
		ID: emptyMsg, ConversationID: conv, UserID: testUserID, Role: RoleAssistant,
		Content: "没有轨迹", Status: StatusCompleted, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	isNotFound(t, func() error { _, err := h.svc.GetMessageTrace(ctx, testUserID, conv, emptyMsg); return err }())
	// 调试模式关着：404（有轨迹也读不到，与无轨迹同口径）
	h.prefs.debug = false
	isNotFound(t, func() error { _, err := h.svc.GetMessageTrace(ctx, testUserID, conv, msgID); return err }())
	// 非法消息 ID：404
	isNotFound(t, func() error { _, err := h.svc.GetMessageTrace(ctx, testUserID, conv, "not-a-uuid"); return err }())
}

// ---- HTTP 层 ----

// getJSON 发一个 GET 请求，返回 (HTTP 状态码, 响应体)。
func (h *traceHarness) getJSON(t *testing.T, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer unit-test-token")
	resp, err := h.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestMessageTraceHTTP(t *testing.T) {
	model := scriptNormal("接口读取")
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	msgID := testID(7010)
	seedTraceMessage(t, h, conv, msgID)

	// 开着：200 且 data.trace 结构完整（postJSON 只回状态码与业务码，
	// 读响应体走独立请求）
	statusCode, body := h.getJSON(t, "/api/v1/conversations/"+conv+"/messages/"+msgID+"/trace")
	if statusCode != 200 {
		t.Fatalf("调试开着应 200，得到 %d: %s", statusCode, body)
	}
	var env struct {
		Data MessageTraceDTO `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if env.Data.Trace.Context.SystemPrompt != "" || env.Data.Trace.Totals.FinalStatus == "" {
		t.Fatalf("trace 结构不对: %+v", env.Data.Trace)
	}
	// 关着：404
	h.prefs.debug = false
	statusCode, body = h.getJSON(t, "/api/v1/conversations/"+conv+"/messages/"+msgID+"/trace")
	if statusCode != 404 {
		t.Fatalf("调试关着应 404，得到 %d: %s", statusCode, body)
	}
	var errEnv struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &errEnv); err != nil || errEnv.Code != errs.CodeNotFound {
		t.Fatalf("404 响应的业务码应为 %d: %s", errs.CodeNotFound, body)
	}
}

// ---- 热路径守卫（P2：调试关闭时不白付插桩开销） ----

// swapTraceProbes 把两个较贵的插桩换成计数版，返回恢复函数。
func swapTraceProbes() (tokCalls, memCalls *int, restore func()) {
	tok, mem := 0, 0
	origTok, origMem := historyTokensOf, renderedMemoriesFn
	historyTokensOf = func(m []llmtypes.Message) int {
		tok++
		return origTok(m)
	}
	renderedMemoriesFn = func(ms []Recalled, il func(string) bool) []Recalled {
		mem++
		return origMem(ms, il)
	}
	return &tok, &mem, func() { historyTokensOf, renderedMemoriesFn = origTok, origMem }
}

func TestTraceProbeIdleWhenDebugOff(t *testing.T) {
	h := newTraceHarness(t, scriptNormal("首答"), false)
	conv := h.createConv(t)
	h.runOnce(t, conv, "首问") // 建立一条会被回放的历史

	tokCalls, memCalls, restore := swapTraceProbes()
	defer restore()
	h.runOnce(t, conv, "次问") // 这次组装会回放首问的历史
	if *tokCalls != 0 || *memCalls != 0 {
		t.Fatalf("调试关闭时不应执行轨迹插桩：token 估算 %d 次、记忆过滤 %d 次", *tokCalls, *memCalls)
	}
}

func TestTraceProbeActiveWhenDebugOn(t *testing.T) {
	h := newTraceHarness(t, scriptNormal("首答"), true)
	conv := h.createConv(t)
	h.runOnce(t, conv, "首问")

	tokCalls, _, restore := swapTraceProbes()
	defer restore()
	h.runOnce(t, conv, "次问")
	if *tokCalls == 0 {
		t.Fatal("调试打开时应估算回放历史的 token")
	}
}

// TestRenderedMemoriesOnlyWhenTraceOn 记忆注入清单的过滤只在调试打开时
// 执行（记忆确实会被注入的场景）。
func TestRenderedMemoriesOnlyWhenTraceOn(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	tokCalls, memCalls, restore := swapTraceProbes()
	defer restore()

	p := toneBuildContextParams(testUserID, &ag.profile)
	p.memories = []Recalled{{ID: "m1", Type: "profile", Content: "用户喜欢简洁的表达"}}
	svc.buildContext(ctx, p) // p.trace == nil
	if *memCalls != 0 || *tokCalls != 0 {
		t.Fatalf("调试关闭时不应过滤记忆/估算 token：%d/%d", *memCalls, *tokCalls)
	}

	p.trace = newTraceCollector()
	svc.buildContext(ctx, p)
	if *memCalls != 1 {
		t.Fatalf("调试打开时应过滤一次记忆：%d", *memCalls)
	}
}

// ---- 三种终态的轨迹（P2：completed 之外也要有守卫） ----

// traceRowOf 取一条消息的轨迹行（断言用）。
func traceRowOf(t *testing.T, h *traceHarness, msgID string) MessageTraceRow {
	t.Helper()
	row, err := h.store.GetMessageTrace(context.Background(), msgID)
	if err != nil || row == nil {
		t.Fatalf("轨迹应已落库: row=%v err=%v", row, err)
	}
	return *row
}

func TestStreamTraceStopped(t *testing.T) {
	model := &fakeModel{usage: llmTypesUsage(9, 4), block: true, release: make(chan struct{})}
	model.script = [][]llmtypes.StreamEvent{{llmtypes.ContentDelta("停前的部分内容")}}
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"慢慢写"}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.delta")
	if code, _, _ := h.postJSON(t, "POST", "/api/v1/conversations/"+conv+"/stop", ""); code != 200 {
		t.Fatalf("停止应 200，得到 %d", code)
	}
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("停止后流应以 message.done 结束: %+v", frames)
	}
	m := h.store.firstAssistantMsg()
	if m == nil || m.Status != StatusStopped {
		t.Fatalf("消息应落为 stopped: %+v", m)
	}
	row := traceRowOf(t, h, m.ID)
	totals := row.Trace.Totals
	if totals.FinalStatus != StatusStopped || totals.Error != nil {
		t.Fatalf("停止终态的汇总不对: %+v", totals)
	}
	if len(row.Trace.Rounds) != 1 || row.Trace.Rounds[0].FinishReason != "stopped" {
		t.Fatalf("被停止轮的轨迹不对: %+v", row.Trace.Rounds)
	}
}

func TestStreamTraceModelError(t *testing.T) {
	model := scriptNormal("不会到达的正文")
	model.err = errors.New("上游连接中断（测试注入）")
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"问"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "error")
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("模型报错应以 error 事件收尾: %+v", frames)
	}
	m := h.store.firstAssistantMsg()
	waitFor(t, time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusFailed
	})
	if m == nil {
		t.Fatal("助手消息应已落库")
	}
	row := traceRowOf(t, h, m.ID)
	totals := row.Trace.Totals
	if totals.FinalStatus != StatusFailed || totals.Error == nil {
		t.Fatalf("失败终态的汇总不对: %+v", totals)
	}
	// 轨迹里的失败原因与消息落库的 error_message 同源
	if m.ErrorMessage == nil || *m.ErrorMessage != *totals.Error {
		t.Fatalf("失败原因应与消息一致: msg=%v totals=%v", m.ErrorMessage, totals.Error)
	}
	if len(row.Trace.Rounds) != 1 || row.Trace.Rounds[0].FinishReason != "error" {
		t.Fatalf("报错轮的轨迹不对: %+v", row.Trace.Rounds)
	}
}

func TestStreamTraceToolLimitSkips(t *testing.T) {
	// 脚本耗尽后重复最后一个脚本：每轮都要求调用计算器，8 轮执行 + 1 轮
	// 跳过 + 1 轮总结（脚本化假模型，全部在内存里跑）
	model := &fakeModel{usage: llmTypesUsage(3, 3)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-1", Name: "calculator", Arguments: `{"expression":"1"}`})},
	}
	ag := defaultAgentsWithTools("calculator")
	h0 := newStreamHarnessWithAgents(t, model, ag)
	h0.svc.SetPreferences(&fakeTonePrefs{debug: true})
	h := &traceHarness{streamHarness: h0, prefs: &fakeTonePrefs{debug: true}}
	conv := h.createConv(t)
	msgID := h.runOnce(t, conv, "一直调工具")

	m := h.store.msg(msgID)
	if m == nil || m.FinishReason != "tool_limit" {
		t.Fatalf("到上限应按 tool_limit 收尾: %+v", m)
	}
	row := traceRowOf(t, h, msgID)
	totals := row.Trace.Totals
	if totals.FinalStatus != StatusCompleted || totals.MaxRounds != maxRounds || totals.Rounds != maxRounds+2 {
		t.Fatalf("上限终态的汇总不对: %+v", totals)
	}
	if len(row.Trace.Rounds) != maxRounds+2 {
		t.Fatalf("应有 %d 条轮次明细: %d", maxRounds+2, len(row.Trace.Rounds))
	}
	// 第 maxRounds+1 轮是跳过轮：被跳过的调用落在该轮明细里（skipped 标记）
	skip := row.Trace.Rounds[maxRounds]
	if skip.FinishReason != "tool_calls" || len(skip.ToolCalls) != 1 || !skip.ToolCalls[0].Skipped {
		t.Fatalf("跳过轮的明细不对: %+v", skip)
	}
	if skip.ToolCalls[0].Success || skip.ToolCalls[0].DurationMS != 0 ||
		!strings.Contains(skip.ToolCalls[0].Result, "未执行") {
		t.Fatalf("跳过明细字段不对: %+v", skip.ToolCalls[0])
	}
	// 最后一轮是总结轮（length），诊断事件里有 tool_skipped
	if last := row.Trace.Rounds[maxRounds+1]; last.FinishReason != "length" || len(last.ToolCalls) != 0 {
		t.Fatalf("总结轮轨迹不对: %+v", last)
	}
	found := false
	for _, ev := range row.Trace.Context.Events {
		if ev.Name == traceEventToolSkipped {
			found = true
		}
	}
	if !found {
		t.Fatalf("跳过应产生诊断事件: %+v", row.Trace.Context.Events)
	}
}

// TestGenerationPanicWritesTrace panic 路径也补一条最小轨迹（只有汇总）：
// 终态 failed、失败原因与 abortFailed 的文案一致。
func TestGenerationPanicWritesTrace(t *testing.T) {
	model := &fakeModel{panicOnCall: "注入的模型异常"}
	h := newTraceHarness(t, model, true)
	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"会炸"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "error")
	if len(frames) == 0 || frames[len(frames)-1].Name != "error" {
		t.Fatalf("panic 后应以 error 事件收尾: %+v", frames)
	}
	waitFor(t, time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusFailed
	})
	m := h.store.firstAssistantMsg()
	if m == nil || m.ErrorMessage == nil {
		t.Fatalf("panic 消息应落为失败并带原因: %+v", m)
	}
	row := traceRowOf(t, h, m.ID)
	totals := row.Trace.Totals
	if totals.FinalStatus != StatusFailed || totals.Error == nil || *totals.Error != *m.ErrorMessage {
		t.Fatalf("panic 轨迹的汇总不对: %+v msg=%v", totals, m.ErrorMessage)
	}
}
