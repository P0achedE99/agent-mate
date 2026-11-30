package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 集成测试（真实 PG，装置见 integration_test.go）：调试模式开启时一次带
// 工具调用的真实生成落下的轨迹结构完整；调试模式关着不写；当前开关关闭
// 时读取接口 404；清空对话与注销清理后 message_traces 无残留。环境变量同 setupInt。

// intTraceFixture 在共享装置上叠加调试偏好网关。
type intTraceFixture struct {
	*intFixture
	prefs *fakeTonePrefs
}

func setupTraceInt(t *testing.T, debug bool) *intTraceFixture {
	t.Helper()
	fx := setupInt(t)
	prefs := &fakeTonePrefs{debug: debug}
	fx.svc.SetPreferences(prefs)
	return &intTraceFixture{intFixture: fx, prefs: prefs}
}

// intRunOnce 发一条消息并读到 message.done，返回助手消息 ID（message.done
// 在轨迹落库之后才发布，读到即意味着轨迹行已存在——F2 的固定顺序）。
func (fx *intTraceFixture) intRunOnce(t *testing.T, conv, content string) string {
	t.Helper()
	resp, stream := fx.intStream(t, "/api/v1/conversations/"+conv+"/messages",
		fmt.Sprintf(`{"content":%q}`, content), nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("流应以 message.done 结束: %+v", frames)
	}
	var d struct {
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(frames[len(frames)-1].Data, &d); err != nil {
		t.Fatalf("message.done 解析失败: %v", err)
	}
	return d.MessageID
}

// intTraceRow 按消息 ID 取 message_traces 行（断言用）。
func (fx *intTraceFixture) intTraceRow(t *testing.T, messageID string) (*MessageTraceRow, error) {
	t.Helper()
	var row MessageTraceRow
	err := fx.db.WithContext(context.Background()).
		Where("message_id = ?", messageID).First(&row).Error
	return &row, err
}

// TestRealMessageTraceEndToEnd 带一次工具调用的真实生成：轨迹结构与读取
// 接口（含调试模式关闭后的 404 与注销清理的无残留）。
func TestRealMessageTraceEndToEnd(t *testing.T) {
	fx := setupTraceInt(t, true)
	ctx := context.Background()

	// 换成带计算器工具的智能体与两轮脚本（第一轮要求调用工具，第二轮回答）
	ag := defaultAgentsWithTools("calculator")
	fx.svc.agents = ag
	fx.model = &fakeModel{usage: llmTypesUsage(20, 10)}
	fx.model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-int-1", Name: "calculator", Arguments: `{"expression":"2+3"}`})},
		{llmtypes.ContentDelta("等于 5"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	fx.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return fx.model, nil }

	conv := fx.intCreateConv(t)
	msgID := fx.intRunOnce(t, conv, "2+3 等于几")

	// 轨迹行：结构完整
	row, err := fx.intTraceRow(t, msgID)
	if err != nil {
		t.Fatalf("调试模式打开时应落库轨迹: %v", err)
	}
	if row.UserID != intUser || row.ConversationID != conv {
		t.Fatalf("轨迹归属列不对: user=%s conv=%s", row.UserID, row.ConversationID)
	}
	trace := row.Trace
	if trace.Context.SystemPrompt == "" || !strings.Contains(trace.Context.SystemPrompt, "当前时间") {
		t.Fatal("轨迹应含最终系统提示词全文")
	}
	segNames := map[string]bool{}
	for _, s := range trace.Context.Segments {
		segNames[s.Name] = true
	}
	if !segNames[traceSegPersona] || !segNames[traceSegTone] {
		t.Fatalf("人设与语气分段应记录: %+v", trace.Context.Segments)
	}
	if trace.Totals.Rounds != 2 || len(trace.Rounds) != 2 {
		t.Fatalf("应有两轮: totals=%d rounds=%d", trace.Totals.Rounds, len(trace.Rounds))
	}
	if trace.Totals.FinalStatus != StatusCompleted || trace.Totals.MaxRounds != maxRounds {
		t.Fatalf("汇总不对: %+v", trace.Totals)
	}
	first := trace.Rounds[0]
	if first.FinishReason != "tool_calls" || len(first.ToolCalls) != 1 {
		t.Fatalf("第一轮应对应工具调用: %+v", first)
	}
	tc := first.ToolCalls[0]
	if tc.CallID != "call-int-1" || tc.ToolName != "calculator" || !tc.Success {
		t.Fatalf("工具调用明细不对: %+v", tc)
	}
	if !strings.Contains(tc.Result, "5") {
		t.Fatalf("工具结果应为全文（含计算结果）: %q", tc.Result)
	}
	if trace.Totals.InputTokens != 40 || trace.Totals.OutputTokens != 20 {
		t.Fatalf("汇总 token 应为两轮合计: %+v", trace.Totals)
	}

	// HTTP 读取（调试开着）：200
	statusCode, body := fx.intGetJSON(t, "/api/v1/conversations/"+conv+"/messages/"+msgID+"/trace")
	if statusCode != http.StatusOK {
		t.Fatalf("调试开着读取应 200，得到 %d: %s", statusCode, body)
	}

	// 当前调试模式关闭：同一条消息读取 404（与无轨迹同口径）
	fx.prefs.debug = false
	statusCode, body = fx.intGetJSON(t, "/api/v1/conversations/"+conv+"/messages/"+msgID+"/trace")
	if statusCode != http.StatusNotFound {
		t.Fatalf("调试关着读取应 404，得到 %d: %s", statusCode, body)
	}

	// 调试模式关着的新生成：不写轨迹
	conv2 := fx.intCreateConv(t)
	msg2 := fx.intRunOnce(t, conv2, "不需要工具的问题")
	if row2, err := fx.intTraceRow(t, msg2); err == nil && row2.MessageID != "" {
		t.Fatalf("调试模式关着不应写轨迹: %+v", row2.Trace.Totals)
	}

	// 清空对话：轨迹随 messages 一并显式清掉（ClearAllConversations 的兜底删除）
	if _, err := fx.svc.ClearAllConversations(ctx, intUser); err != nil {
		t.Fatalf("清空对话失败: %v", err)
	}
	var n int64
	if err := fx.db.WithContext(ctx).
		Table("message_traces").Where("user_id = ?", intUser).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("清空对话后 message_traces 应无残留，还剩 %d 条", n)
	}

	// 注销清理：message_traces 无残留（幂等，清空后再清一遍仍应成功）
	if err := fx.svc.PurgeUserData(ctx, intUser); err != nil {
		t.Fatalf("注销清理失败: %v", err)
	}
	if err := fx.db.WithContext(ctx).
		Table("message_traces").Where("user_id = ?", intUser).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("注销清理后 message_traces 应无残留，还剩 %d 条", n)
	}
}

// intGetJSON 发一个 GET 请求，返回 (HTTP 状态码, 响应体)。
func (fx *intTraceFixture) intGetJSON(t *testing.T, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fx.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer int-token")
	resp, err := fx.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 1024)
	for {
		n, rerr := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if rerr != nil {
			break
		}
	}
	return resp.StatusCode, string(buf)
}
