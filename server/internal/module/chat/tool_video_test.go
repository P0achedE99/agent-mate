package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// tool_video_test.go：对话里的生视频工具（异步提交）的装配、执行与业务码
// 转中文的用例，全部走假网关（不提交真实任务、不产生费用）。

// fakeVideoGen 是 VideoGenGateway 的假实现：Submit 记录入参并返回预置结果
// 或错误。生视频一律异步，假网关没有查询方法。
type fakeVideoGen struct {
	mu      sync.Mutex
	submits []VideoGenInput
	result  VideoGenSubmitResult
	err     error
}

func (f *fakeVideoGen) Submit(_ context.Context, _ string, in VideoGenInput) (VideoGenSubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits = append(f.submits, in)
	if f.err != nil {
		return VideoGenSubmitResult{}, f.err
	}
	if f.result == (VideoGenSubmitResult{}) {
		return VideoGenSubmitResult{JobID: testID(8001), Created: true}, nil
	}
	return f.result, nil
}

func (f *fakeVideoGen) submitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.submits)
}

// videoGenHarness 是流式装置 + 假生视频网关：模型脚本第一轮调用
// generate_video，第二轮给正文。
func videoGenHarness(t *testing.T) (*streamHarness, *fakeVideoGen) {
	t.Helper()
	model := &fakeModel{usage: llmTypesUsage(10, 6)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-video", Name: generateVideoToolName, Arguments: `{"prompt":"柯基在雪地里奔跑五秒"}`})},
		{llmtypes.ContentDelta("视频开始生成了"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	h := newStreamHarnessWithAgents(t, model, defaultAgentsWithTools("video_generation"))
	gw := &fakeVideoGen{}
	h.svc.videoGen = gw
	return h, gw
}

// TestBuildToolsVideoGenAssembly 装配口径：勾选 + 网关接线才装配；未勾选、
// 网关未接线、无头运行（定时 / 手动触发的自动化与不可信的外部 Webhook 都
// 算无头）一律不装配。
func TestBuildToolsVideoGenAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.videoGen = &fakeVideoGen{}

	profile := ag.profile
	profile.EnabledTools = []string{"video_generation", "calculator"}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile}
	tools := explicitToolsOf(svc.buildTools(context.Background(), p))
	if len(tools) != 2 {
		t.Fatalf("应装配 2 个工具，得到 %d", len(tools))
	}
	var video agentkit.Tool
	for _, tl := range tools {
		if tl.Name() == generateVideoToolName {
			video = tl
		}
	}
	if video == nil {
		t.Fatal("generate_video 未被装配")
	}
	if video.Sensitive() {
		t.Fatal("生视频工具不是敏感工具，不应经确认流程")
	}
	for _, want := range []string{"异步", "3 到 6 分钟", "不要为等待结果重复调用"} {
		if !strings.Contains(video.Description(), want) {
			t.Fatalf("描述缺 %q: %q", want, video.Description())
		}
	}
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(video.Parameters(), &schema); err != nil {
		t.Fatalf("参数应为合法 JSON Schema: %v", err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "prompt" {
		t.Fatalf("只有 prompt 必填: %+v", schema.Required)
	}
	for _, name := range []string{"seconds", "size", "description"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Fatalf("缺 %s 参数", name)
		}
	}
	if _, ok := schema.Properties["first_frame_file_id"]; ok {
		t.Fatal("首帧图这一版不开放，不应出现在参数里")
	}

	// 未勾选不装配
	notChecked := defaultAgentsWithTools("calculator").profile
	p2 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &notChecked}
	if got := explicitToolsOf(svc.buildTools(context.Background(), p2)); len(got) != 1 {
		t.Fatalf("未勾选不应装配生视频工具，得到 %d 个", len(got))
	}
	// 网关未接线不装配
	svc2 := newTestService(st, ag, ch, fl, mq, nil)
	if got := explicitToolsOf(svc2.buildTools(context.Background(), p)); len(got) != 1 {
		t.Fatalf("网关未接线不应装配生视频工具，得到 %d 个", len(got))
	}
	// 无头运行不装配（定时 / 手动触发的自动化运行都是 headless）
	headlessProfile := defaultAgentsWithTools("video_generation").profile
	p3 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &headlessProfile, headless: true}
	if got := explicitToolsOf(svc.buildTools(context.Background(), p3)); len(got) != 0 {
		t.Fatalf("无头运行不应装配生视频工具，得到 %d 个", len(got))
	}
	// 不可信输入的无头运行（外部 Webhook 触发）同上
	untrustedProfile := defaultAgentsWithTools("video_generation").profile
	p4 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &untrustedProfile, headless: true, untrusted: true}
	if got := explicitToolsOf(svc.buildTools(context.Background(), p4)); len(got) != 0 {
		t.Fatalf("不可信无头运行不应装配生视频工具，得到 %d 个", len(got))
	}
}

// TestVideoGenExecSubmitAndReturn 提交后立刻返回（不等待）：入参带会话与
// 助手消息归属、seconds 缺省 5、size 原样透传；description 进工具摘要。
func TestVideoGenExecSubmitAndReturn(t *testing.T) {
	h, gw := videoGenHarness(t)
	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
	}
	tool := h.svc.videoGenTool(p)
	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"prompt":"柯基在雪地里奔跑","size":"720p","description":"生成一段柯基奔跑的视频"}`))
	if err != nil {
		t.Fatalf("提交不应失败: %v", err)
	}
	if !strings.Contains(out.Content, "视频已开始生成") || !strings.Contains(out.Content, "自动附在这条回答里") {
		t.Fatalf("结果应说明异步口径: %q", out.Content)
	}
	if !strings.Contains(out.Summary, "柯基奔跑") {
		t.Fatalf("description 应进工具摘要: %q", out.Summary)
	}
	if gw.submitCount() != 1 {
		t.Fatalf("应提交一次任务: %d", gw.submitCount())
	}
	in := gw.submits[0]
	if in.ConversationID != p.conversationID || in.MessageID != p.assistantMsgID {
		t.Fatalf("任务应挂到本轮会话与助手消息: %+v", in)
	}
	if in.Prompt != "柯基在雪地里奔跑" || in.Seconds != 5 || in.Size != "720p" {
		t.Fatalf("参数换算不对（seconds 缺省 5）: %+v", in)
	}
}

// TestVideoGenExecParamValidation 参数校验：缺提示词、超长、非法 JSON、
// seconds 越界、size 超长都直接拒绝，不触达网关。
func TestVideoGenExecParamValidation(t *testing.T) {
	h, gw := videoGenHarness(t)
	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.videoGenTool(p)
	cases := []struct {
		name string
		args string
	}{
		{"缺 prompt", `{}`},
		{"空白 prompt", `{"prompt":"   "}`},
		{"非法 JSON", `{bad`},
		{"prompt 超长", `{"prompt":"` + strings.Repeat("长", 2001) + `"}`},
		{"seconds 越界", `{"prompt":"画","seconds":121}`},
		{"seconds 为负", `{"prompt":"画","seconds":-1}`},
		{"size 超长", `{"prompt":"画","size":"` + strings.Repeat("x", 33) + `"}`},
	}
	for _, tc := range cases {
		if _, err := tool.Execute(context.Background(), json.RawMessage(tc.args)); err == nil {
			t.Fatalf("%s 应失败", tc.name)
		}
	}
	if gw.submitCount() != 0 {
		t.Fatalf("参数不合法不应提交任务: %d", gw.submitCount())
	}
}

// videogen 业务错误的测试构造：chat 不导入 videogen 包，这里按相同业务码
// 现场构造（与 videogen/model.go 的哨兵同码同文案），只断言转译行为。
func videogenConcurrentLimitForTest() error {
	return errs.New(14402, 429, "同时进行的生视频任务已达上限，请等待当前任务完成后再提交")
}

func videogenDailyLimitForTest() error {
	return errs.New(14403, 429, "今天的生视频任务已达上限（10 个），请明天再试")
}

func videogenNoChannelForTest() error {
	return errs.New(14401, 422, "当前没有可用的生视频渠道，请先在服务渠道里配置一个带「视频生成」能力的渠道")
}

// TestVideoGenExecBusinessErrors 业务错误转中文说明回给模型：并发上限、
// 每日上限、渠道缺失取模块的中文说明让它转告用户；未知错误收敛成通用文案
// （不泄内部细节）。
func TestVideoGenExecBusinessErrors(t *testing.T) {
	h, gw := videoGenHarness(t)
	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.videoGenTool(p)

	// 并发上限（14402）：让模型转告「等当前任务」
	gw.err = videogenConcurrentLimitForTest()
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"画一段视频"}`))
	if err == nil || !strings.Contains(err.Error(), "上限") || !strings.Contains(err.Error(), "等待") {
		t.Fatalf("并发上限应转成中文说明: %v", err)
	}
	// 每日上限（14403）
	gw.err = videogenDailyLimitForTest()
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"prompt":"画一段视频"}`))
	if err == nil || !strings.Contains(err.Error(), "10 个") {
		t.Fatalf("每日上限应转成中文说明: %v", err)
	}
	// 渠道缺失（14401）
	gw.err = videogenNoChannelForTest()
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"prompt":"画一段视频"}`))
	if err == nil || !strings.Contains(err.Error(), "生视频渠道") {
		t.Fatalf("渠道缺失应转成中文说明: %v", err)
	}
	// 未知错误：通用文案，不带内部细节
	gw.err = errors.New("internal boom with secret")
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"prompt":"画一段视频"}`))
	if err == nil || strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("未知错误应收敛成通用文案: %v", err)
	}
	if gw.submitCount() != 4 {
		t.Fatalf("每个错误用例都应先触达网关: %d", gw.submitCount())
	}
}

// TestVideoGenExecDedupHit 60 秒同提示词去重命中（Created=false）仍是成功
// 结果：语义是「已开始生成」，不区分新建还是复用已有任务。
func TestVideoGenExecDedupHit(t *testing.T) {
	h, gw := videoGenHarness(t)
	gw.result = VideoGenSubmitResult{JobID: testID(8002), Created: false}
	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.videoGenTool(p)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"同一句话再提交一次"}`))
	if err != nil {
		t.Fatalf("去重命中不是错误: %v", err)
	}
	if !strings.Contains(out.Content, "视频已开始生成") {
		t.Fatalf("去重命中也应告知已开始生成: %q", out.Content)
	}
}

// ---- 端到端：工具当轮即结束、收尾不写附件（结果异步回挂） ----

func TestStreamVideoGenerationSubmitsAndReturns(t *testing.T) {
	h, gw := videoGenHarness(t)

	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"生成一段柯基奔跑的视频"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	sawResult := false
	for _, f := range frames {
		if f.Name != "tool.result" {
			continue
		}
		var d struct {
			CallID  string `json:"call_id"`
			Success bool   `json:"success"`
		}
		if err := json.Unmarshal(f.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.CallID == "call-video" {
			sawResult = d.Success
		}
	}
	if !sawResult {
		t.Fatal("生视频工具应在当轮成功回填结果（提交即返回）")
	}
	if gw.submitCount() != 1 {
		t.Fatalf("应恰好提交一次任务: %d", gw.submitCount())
	}
	in := gw.submits[0]
	if in.ConversationID == "" || in.MessageID == "" {
		t.Fatalf("端到端路径也应带会话归属: %+v", in)
	}
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted
	})
	m := h.store.firstAssistantMsg()
	if len(m.Attachments) != 0 {
		t.Fatalf("提交即返回，当轮不应写附件: %+v", m.Attachments)
	}
}
