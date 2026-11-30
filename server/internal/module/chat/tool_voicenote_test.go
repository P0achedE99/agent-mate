package chat

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// tool_voicenote_test.go：对话里的速记工具（主对话第二棒）的装配与执行
// 用例，全部走假网关（不连数据库、不连模型）。服务层的隔离由 registry 包
// 的集成用例对真库证明（与待办工具用例同一分工）。

// fakeVoiceNoteOps 是速记网关的内存实现：记录每次调用的入参（含 userID）。
type fakeVoiceNoteOps struct {
	mu          sync.Mutex
	createUsers []string
	creates     []VoiceNoteCreateInput
	listUsers   []string
	listLimits  []int
	listTags    []string
	listOut     []VoiceNoteView
	listTotal   int64
	createErr   error
	listErr     error
}

func (f *fakeVoiceNoteOps) CreateFromText(_ context.Context, userID string, in VoiceNoteCreateInput) (VoiceNoteView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return VoiceNoteView{}, f.createErr
	}
	f.createUsers = append(f.createUsers, userID)
	f.creates = append(f.creates, in)
	title := in.Title
	if title == "" {
		title = "速记 2026-11-28 1"
	}
	return VoiceNoteView{
		ID:        testID(7501),
		Title:     title,
		Text:      in.Text,
		Tags:      in.Tags,
		Source:    "text",
		CreatedAt: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeVoiceNoteOps) List(_ context.Context, userID string, limit int, tag string) ([]VoiceNoteView, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, 0, f.listErr
	}
	f.listUsers = append(f.listUsers, userID)
	f.listLimits = append(f.listLimits, limit)
	f.listTags = append(f.listTags, tag)
	return f.listOut, f.listTotal, nil
}

// TestVoiceNoteManageCreateExec 创建：text 原样透传、来源会话带当前会话
// （无头运行不带），结果文本按「已记下速记：<标题>（可在速记页查看）」回。
func TestVoiceNoteManageCreateExec(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeVoiceNoteOps{}
	svc.voiceNoteOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.voiceNoteManageTool(p, &callCounter{limit: voiceNoteToolMaxCalls})

	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","text":"这家店的牛肉面不错，下次再来","tags":["美食","探店"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.createUsers[0] != testUserID {
		t.Fatalf("创建应带会话的 userID: %q", gw.createUsers[0])
	}
	in := gw.creates[0]
	if in.Text != "这家店的牛肉面不错，下次再来" || len(in.Tags) != 2 {
		t.Fatalf("入参应原样透传: %+v", in)
	}
	if in.SourceConversationID != testID(301) {
		t.Fatalf("应记下来源会话: %q", in.SourceConversationID)
	}
	if !strings.Contains(out.Content, "已记下速记：「速记 2026-11-28 1」（可在速记页查看）") {
		t.Fatalf("结果文本口径不对: %q", out.Content)
	}
	if !strings.Contains(out.Content, "可以在速记页面修改或删除") {
		t.Fatalf("结果应说明怎么撤销: %q", out.Content)
	}

	// 标题透传 + 无头运行不带来源会话（主对话永不是无头，判断只是防御）
	headless := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), headless: true}
	tool2 := svc.voiceNoteManageTool(headless, &callCounter{limit: voiceNoteToolMaxCalls})
	if _, err := tool2.Execute(context.Background(), json.RawMessage(
		`{"action":"create","title":"店记","text":"老板人很好"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.creates[1].Title != "店记" || gw.creates[1].SourceConversationID != "" {
		t.Fatalf("无头运行不应记来源会话: %+v", gw.creates[1])
	}

	// 缺 text / 超长 text 的中文说明
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create"}`)); err == nil ||
		!strings.Contains(err.Error(), "text") {
		t.Fatalf("缺 text 应给出字段名: %v", err)
	}
	long := strings.Repeat("长", 4001)
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"create","text":"`+long+`"}`)); err == nil || !strings.Contains(err.Error(), "4000") {
		t.Fatalf("超长 text 应说明上限: %v", err)
	}
	if len(gw.creates) != 2 {
		t.Fatalf("参数不合法不应触达网关: %d", len(gw.creates))
	}
}

// TestVoiceNoteManageListExec 列表：默认 5 条上限 10、tag 透传、结果带标题
// 与记录时间（UTC+8）。
func TestVoiceNoteManageListExec(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeVoiceNoteOps{}
	svc.voiceNoteOps = gw
	at := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC) // UTC+8 的 10:00
	gw.listOut = []VoiceNoteView{
		{ID: testID(7501), Title: "店记", Text: "牛肉面不错", Tags: []string{"美食"}, CreatedAt: at},
	}
	gw.listTotal = 3
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.voiceNoteManageTool(p, &callCounter{limit: voiceNoteToolMaxCalls})

	out, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.listLimits[0] != 5 || gw.listTags[0] != "" {
		t.Fatalf("默认应取 5 条且不过滤: %d %q", gw.listLimits[0], gw.listTags[0])
	}
	for _, want := range []string{"店记", "牛肉面不错", "美食", "2026-11-28 10:00", "共 3 条"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("列表结果缺 %q: %q", want, out.Content)
		}
	}

	// limit 与 tag 透传
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"action":"list","limit":10,"tag":"美食"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.listLimits[1] != 10 || gw.listTags[1] != "美食" {
		t.Fatalf("limit/tag 应透传: %d %q", gw.listLimits[1], gw.listTags[1])
	}

	// 空列表与 limit 超上限
	gw.listOut, gw.listTotal = nil, 0
	out, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`))
	if err != nil || !strings.Contains(out.Content, "没有找到") {
		t.Fatalf("空列表应有说明: %v %q", err, out.Content)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list","limit":11}`)); err == nil {
		t.Fatal("limit 超上限应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"delete"}`)); err == nil ||
		!strings.Contains(err.Error(), "create") {
		t.Fatalf("未知 action 应列出合法取值: %v", err)
	}
}

// TestVoiceNoteManageAssembly 隐式装配口径：只在主对话默认可用（网关接线
// 时）；其他会话不装；不可信输入的无头运行不装；不在 EnabledTool 枚举里。
func TestVoiceNoteManageAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.voiceNoteOps = &fakeVoiceNoteOps{}
	svc.automationOps = &fakeAutomationOps{}
	profile := ag.profile
	profile.EnabledTools = nil

	main := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile, isMain: true}
	tools := svc.buildTools(context.Background(), main)
	if !hasToolNamed(tools, agentToolVoiceNoteManage) || !hasToolNamed(tools, agentToolAutomationManage) {
		t.Fatalf("主对话应默认装配速记与自动化工具: %v", toolNamesOf(tools))
	}
	other := &genParams{userID: testUserID, conversationID: testID(302), assistantMsgID: testID(303), agent: &profile}
	if tools := svc.buildTools(context.Background(), other); hasToolNamed(tools, agentToolVoiceNoteManage) || hasToolNamed(tools, agentToolAutomationManage) {
		t.Fatal("其他会话不应装配两个隐式工具")
	}
	headless := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304), agent: &profile, isMain: true, headless: true, untrusted: true}
	if tools := svc.buildTools(context.Background(), headless); hasToolNamed(tools, agentToolVoiceNoteManage) {
		t.Fatal("不可信输入的无头运行不装配速记工具")
	}
	// 网关未接线：不装配
	svc2 := newTestService(st, ag, ch, fl, mq, nil)
	if tools := svc2.buildTools(context.Background(), main); hasToolNamed(tools, agentToolVoiceNoteManage) || hasToolNamed(tools, agentToolAutomationManage) {
		t.Fatal("网关未接线不应装配")
	}
	// 每次生成最多 5 次：第 6 次返回超限说明
	tool := svc.voiceNoteManageTool(main, &callCounter{limit: voiceNoteToolMaxCalls})
	for i := 0; i < voiceNoteToolMaxCalls; i++ {
		if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`)); err != nil {
			t.Fatalf("前 5 次应成功: %v", err)
		}
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"list"}`)); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("第 6 次应超限: %v", err)
	}
}

// TestVoiceNoteToolErrText 速记模块的业务错误透出中文说明；未知错误收敛成
// 通用文案（与待办工具同一口径）。
func TestVoiceNoteToolErrText(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	gw := &fakeVoiceNoteOps{}
	svc.voiceNoteOps = gw
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302)}
	tool := svc.voiceNoteManageTool(p, &callCounter{limit: voiceNoteToolMaxCalls})

	gw.createErr = errs.New(13307, 422, "文字速记的正文不能为空，且不能超过 4000 字")
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"action":"create","text":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "4000 字") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	gw.createErr = context.DeadlineExceeded
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"action":"create","text":"x"}`))
	if err == nil || err.Error() != "速记操作失败，请稍后重试" {
		t.Fatalf("未知错误应收敛成通用文案: %v", err)
	}
}

// TestVoiceNoteToolCapsAlignedWithModule 工具 schema 的 text 上限与速记模块
// 文字速记正文的长度上限一致（4000）：一侧调大另一侧没跟上，超长入参就会
// 在工具层放行、服务层报错。
func TestVoiceNoteToolCapsAlignedWithModule(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			MaxLen int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(voiceNoteToolParams), &schema); err != nil {
		t.Fatalf("工具参数应为合法 JSON Schema: %v", err)
	}
	if schema.Properties["text"].MaxLen != 4000 {
		t.Fatalf("text 的上限应与速记模块的 from-text 接口一致（4000）: %d", schema.Properties["text"].MaxLen)
	}
}
