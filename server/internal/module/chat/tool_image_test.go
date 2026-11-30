package chat

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/agentkit"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// tool_image_test.go：对话里的生图工具（F12）的装配、执行与图片进附件的
// 用例，全部走假网关（不真实出图、不产生费用）。

// imageGenHarness 是流式装置 + 假生图网关：模型脚本第一轮调用 generate_image，
// 第二轮给正文。假网关按序号发任务 ID（首个任务是 testID(7001)），预置状态
// 挂在这个 ID 上即可控制查询结果。
func imageGenHarness(t *testing.T) (*streamHarness, *fakeImageGen) {
	t.Helper()
	model := &fakeModel{usage: llmTypesUsage(10, 6)}
	model.script = [][]llmtypes.StreamEvent{
		{llmtypes.ToolCallComplete(0, llmtypes.ToolCall{ID: "call-img", Name: generateImageToolName, Arguments: `{"prompt":"一只在雪地里的橘猫"}`})},
		{llmtypes.ContentDelta("图片好了"), llmtypes.FinishEvent(llmtypes.FinishStop, nil)},
	}
	h := newStreamHarnessWithAgents(t, model, defaultAgentsWithTools("image_generation"))
	gw := newFakeImageGen()
	h.svc.imagegen = gw
	return h, gw
}

// shortenImageGenWait 缩短等待预算与轮询步长（超时路径的用例），测试结束恢复。
func shortenImageGenWait(t *testing.T, budget, step time.Duration) {
	t.Helper()
	oldBudget, oldStep := imageGenWaitBudget, imageGenPollStep
	imageGenWaitBudget, imageGenPollStep = budget, step
	t.Cleanup(func() { imageGenWaitBudget, imageGenPollStep = oldBudget, oldStep })
}

func TestBuildToolsImageGenAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.imagegen = newFakeImageGen()

	profile := ag.profile
	profile.EnabledTools = []string{"image_generation", "calculator"}
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile}
	tools := explicitToolsOf(svc.buildTools(context.Background(), p))
	if len(tools) != 2 {
		t.Fatalf("应装配 2 个工具，得到 %d", len(tools))
	}
	var img agentkit.Tool
	for _, tl := range tools {
		if tl.Name() == generateImageToolName {
			img = tl
		}
	}
	if img == nil {
		t.Fatal("generate_image 未被装配")
	}
	if img.Sensitive() {
		t.Fatal("生图工具不是敏感工具，不应经确认流程")
	}
	for _, want := range []string{"每次调用只生成 1 张", "按张计费", "提示词要具体"} {
		if !strings.Contains(img.Description(), want) {
			t.Fatalf("描述缺 %q: %q", want, img.Description())
		}
	}
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(img.Parameters(), &schema); err != nil {
		t.Fatalf("参数应为合法 JSON Schema: %v", err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "prompt" {
		t.Fatalf("只有 prompt 必填: %+v", schema.Required)
	}
	for _, name := range []string{"size", "quality", "background", "reference_image_file_id"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Fatalf("缺 %s 参数", name)
		}
	}
	if len(schema.Properties["background"].Enum) == 0 {
		t.Fatal("background 应带取值枚举")
	}

	// 未启用或网关未接线时不装配
	profile2 := ag.profile
	profile2.EnabledTools = []string{"calculator"}
	p2 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile2}
	if got := explicitToolsOf(svc.buildTools(context.Background(), p2)); len(got) != 1 {
		t.Fatalf("未启用不应装配生图工具，得到 %d 个", len(got))
	}
	svc2 := newTestService(st, ag, ch, fl, mq, nil)
	profile3 := ag.profile
	profile3.EnabledTools = []string{"image_generation"}
	p3 := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302), agent: &profile3}
	if got := explicitToolsOf(svc2.buildTools(context.Background(), p3)); len(got) != 0 {
		t.Fatalf("网关未接线不应装配生图工具，得到 %d 个", len(got))
	}
}

// TestImageGenExecParams 创建任务带会话与助手消息 ID，参数按契约换算。
func TestImageGenExecParams(t *testing.T) {
	h, gw := imageGenHarness(t)
	shortenImageGenWait(t, 150*time.Millisecond, 20*time.Millisecond)

	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
		genImages:      newGeneratedImages(),
	}
	tool := h.svc.imageGenTool(p)
	// 任务一直 pending：走到超时路径即可（本用例关心创建入参）
	out, err := tool.Execute(context.Background(),
		json.RawMessage(`{"prompt":"一只在雪地里的橘猫","size":"1024x1024","quality":"high","background":"transparent"}`))
	if err != nil {
		t.Fatalf("超时不是错误: %v", err)
	}
	if !strings.Contains(out.Content, "仍在生成") {
		t.Fatalf("应告知仍在生成: %q", out.Content)
	}
	if gw.createCount() != 1 {
		t.Fatalf("应创建一次任务: %d", gw.createCount())
	}
	in := gw.creates[0]
	if in.ConversationID != p.conversationID || in.MessageID != p.assistantMsgID {
		t.Fatalf("任务应挂到本轮会话与助手消息: %+v", in)
	}
	if in.Prompt != "一只在雪地里的橘猫" || in.Size != "1024x1024" || in.Quality != "high" || in.Background != "transparent" {
		t.Fatalf("参数应透传: %+v", in)
	}
}

// TestImageGenExecSuccessWait 预算内成功：结果带地址与「已附在回答里」，
// 文件 ID 进收集器。
func TestImageGenExecSuccessWait(t *testing.T) {
	h, gw := imageGenHarness(t)
	shortenImageGenWait(t, 5*time.Second, 20*time.Millisecond)

	fileID := testID(306)
	jobID := testID(7001) // 假网关的首个任务 ID
	gw.flipAfter(jobID, 1, ImageGenStatus{Status: "succeeded", FileID: fileID})
	// 预签名按文件存在性查询：把生成图登记进假文件网关
	h.svc.files.(*fakeFiles).files[fileID] = FileMeta{
		ID: fileID, FileName: "generated_unit-test.png", MimeType: "image/png", SizeBytes: 4096, Purpose: "image",
	}

	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
		genImages:      newGeneratedImages(),
	}
	tool := h.svc.imageGenTool(p)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "图片已附在本条回答里") {
		t.Fatalf("结果应说明已附在回答里: %q", out.Content)
	}
	// 假文件网关的地址模板拼接文件 ID：结果里带上访问地址
	if !strings.Contains(out.Content, "访问地址：") || !strings.Contains(out.Content, fileID) {
		t.Fatalf("结果应带图片访问地址: %q", out.Content)
	}
	if ids := p.genImages.snapshot(); len(ids) != 1 || ids[0] != fileID {
		t.Fatalf("生成图应进收集器: %v", ids)
	}
	in := gw.creates[0]
	if in.ConversationID != p.conversationID || in.MessageID != p.assistantMsgID || in.Prompt != "一只猫" {
		t.Fatalf("创建入参不对: %+v", in)
	}
}

// TestImageGenExecTimeout 超时：返回「仍在生成」的结果（不是错误），任务
// 不被取消也不重建。
func TestImageGenExecTimeout(t *testing.T) {
	h, gw := imageGenHarness(t)
	shortenImageGenWait(t, 200*time.Millisecond, 20*time.Millisecond)

	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
		genImages:      newGeneratedImages(),
	}
	tool := h.svc.imageGenTool(p)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err != nil {
		t.Fatalf("超时应返回结果而不是错误: %v", err)
	}
	if !strings.Contains(out.Content, "仍在生成") || !strings.Contains(out.Content, "自动附在这条回答里") {
		t.Fatalf("超时应告知仍在生成且承诺异步回挂: %q", out.Content)
	}
	if ids := p.genImages.snapshot(); len(ids) != 0 {
		t.Fatalf("超时不应写附件: %v", ids)
	}
	if gw.createCount() != 1 {
		t.Fatalf("任务不应被取消或重复创建: %d", gw.createCount())
	}
}

// TestImageGenExecFailure 失败：错误只带中文说明。
func TestImageGenExecFailure(t *testing.T) {
	h, gw := imageGenHarness(t)
	shortenImageGenWait(t, 5*time.Second, 20*time.Millisecond)

	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.imageGenTool(p)
	gw.setStatus(testID(7001), ImageGenStatus{Status: "failed", ErrMsg: "生图渠道返回了不支持的参数"})
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err == nil {
		t.Fatal("失败应返回错误")
	}
	if !strings.Contains(err.Error(), "生图渠道返回了不支持的参数") {
		t.Fatalf("应透出任务的中文说明: %v", err)
	}

	// 失败说明缺失时兜底一句中文
	gw2 := newFakeImageGen()
	h.svc.imagegen = gw2
	gw2.setStatus(testID(7001), ImageGenStatus{Status: "failed"})
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`)); err == nil ||
		!strings.Contains(err.Error(), "失败") {
		t.Fatalf("说明缺失应有兜底文案: %v", err)
	}
}

// TestImageGenExecRateLimited 在途上限（429/10006）→ 告诉模型稍后再试。
func TestImageGenExecRateLimited(t *testing.T) {
	h, gw := imageGenHarness(t)
	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.imageGenTool(p)
	gw.createErr = errs.ErrRateLimited
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err == nil {
		t.Fatal("在途上限应失败")
	}
	if !strings.Contains(err.Error(), "上限") || !strings.Contains(err.Error(), "稍后") {
		t.Fatalf("应明确提示稍后再试: %v", err)
	}

	// 渠道缺失等业务错误取中文说明；未知错误按通用文案
	gw.createErr = errs.ErrNotFound.WithUserMsg("当前没有可用的生图渠道")
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err == nil || !strings.Contains(err.Error(), "没有可用的生图渠道") {
		t.Fatalf("业务错误应透出中文说明: %v", err)
	}
	gw.createErr = errors.New("internal boom with secret")
	_, err = tool.Execute(context.Background(), json.RawMessage(`{"prompt":"一只猫"}`))
	if err == nil || strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("未知错误应收敛成通用文案: %v", err)
	}
}

// TestImageGenExecParamValidation 缺提示词等参数校验。
func TestImageGenExecParamValidation(t *testing.T) {
	h, gw := imageGenHarness(t)
	p := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304)}
	tool := h.svc.imageGenTool(p)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("缺 prompt 应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"   "}`)); err == nil {
		t.Fatal("空白 prompt 应失败")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{bad`)); err == nil {
		t.Fatal("非法 JSON 应失败")
	}
	if gw.createCount() != 0 {
		t.Fatalf("参数不合法不应创建任务: %d", gw.createCount())
	}
}

// ---- 端到端：成功图片进助手消息 attachments ----

func TestStreamImageGenerationAttached(t *testing.T) {
	h, gw := imageGenHarness(t)
	fileID := testID(307)
	ff := h.svc.files.(*fakeFiles)
	ff.files[fileID] = FileMeta{ID: fileID, FileName: "generated_unit-test.png", MimeType: "image/png", SizeBytes: 4096, Purpose: "image"}
	gw.setStatus(testID(7001), ImageGenStatus{Status: "succeeded", FileID: fileID})

	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"画一只猫"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	sawToolResult := false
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
		if d.CallID == "call-img" {
			sawToolResult = d.Success
		}
	}
	if !sawToolResult {
		t.Fatal("生图工具应成功回填结果")
	}
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted && len(m.Attachments) == 1
	})
	m := h.store.firstAssistantMsg()
	if len(m.Attachments) != 1 {
		t.Fatalf("助手消息应带生成图附件: %+v", m.Attachments)
	}
	att := m.Attachments[0]
	if att.FileID != fileID || att.MimeType == nil || *att.MimeType != "image/png" || att.SizeBytes == nil {
		t.Fatalf("附件快照不对: %+v", att)
	}
}

// ---- 端到端：超时不写附件、任务继续 ----

func TestStreamImageGenerationTimeoutNotAttached(t *testing.T) {
	h, gw := imageGenHarness(t)
	shortenImageGenWait(t, 150*time.Millisecond, 20*time.Millisecond)

	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"画一只猫"}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	timedOut := false
	summary := ""
	for _, f := range frames {
		if f.Name != "tool.result" {
			continue
		}
		var d struct {
			CallID  string `json:"call_id"`
			Success bool   `json:"success"`
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(f.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.CallID == "call-img" && d.Success {
			timedOut = true
			summary = d.Summary
		}
	}
	if !timedOut {
		t.Fatal("超时应以成功结果回填（内容告知仍在生成），不是错误")
	}
	if summary != "图片生成超时，任务仍在后台进行" {
		t.Fatalf("超时的摘要应为「图片生成超时，任务仍在后台进行」: %q", summary)
	}
	waitFor(t, 2*time.Second, func() bool {
		m := h.store.firstAssistantMsg()
		return m != nil && m.Status == StatusCompleted
	})
	m := h.store.firstAssistantMsg()
	if len(m.Attachments) != 0 {
		t.Fatalf("超时未完成的任务不应写附件: %+v", m.Attachments)
	}
	if gw.createCount() != 1 {
		t.Fatalf("超时的任务不应被取消或重建: %d", gw.createCount())
	}
}

// TestImageGenExecStopDuringWait 生图等待期间点停止：结果仍以成功回填（任务
// 不取消），摘要区分「用户停止」——必须是「回答已停止」口径。
func TestImageGenExecStopDuringWait(t *testing.T) {
	h, gw := imageGenHarness(t)

	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
		genImages:      newGeneratedImages(),
		act:            &activeGen{conversationID: testID(303), userID: testUserID, stop: make(chan struct{})},
	}
	tool := h.svc.imageGenTool(p)
	ctx, cancel := context.WithCancel(context.Background())
	p.act.triggerStop() // 用户点停止 → 运行上下文随之取消
	cancel()
	out, err := tool.Execute(ctx, json.RawMessage(`{"prompt":"一只猫"}`))
	if err != nil {
		t.Fatalf("停止不是错误（任务继续在后台）: %v", err)
	}
	if out.Summary != "回答已停止，图片任务仍在后台进行" {
		t.Fatalf("用户停止的摘要应为「回答已停止，图片任务仍在后台进行」: %q", out.Summary)
	}
	if gw.createCount() != 1 {
		t.Fatalf("停止不应取消或重建任务: %d", gw.createCount())
	}
}

// TestImageGenExecOverallTimeoutDuringWait 整体超时（非用户停止）时摘要
// 不显示「回答已停止」：这是时长上限截断，不是用户意图。
func TestImageGenExecOverallTimeoutDuringWait(t *testing.T) {
	h, _ := imageGenHarness(t)

	p := &genParams{
		userID:         testUserID,
		conversationID: testID(303),
		assistantMsgID: testID(304),
		genImages:      newGeneratedImages(),
		act:            &activeGen{conversationID: testID(303), userID: testUserID, stop: make(chan struct{})},
	}
	tool := h.svc.imageGenTool(p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 只取消上下文，没有停止信号（模拟整体时长上限截断）
	out, err := tool.Execute(ctx, json.RawMessage(`{"prompt":"一只猫"}`))
	if err != nil {
		t.Fatalf("整体超时不是错误: %v", err)
	}
	if out.Summary != "生成已超时，图片任务仍在后台进行" {
		t.Fatalf("整体超时的摘要不应说「回答已停止」: %q", out.Summary)
	}
}

// TestStreamImageGenerationStopDuringWait 端到端：生图等待期间点停止，
// tool.result 的摘要是「回答已停止，图片任务仍在后台进行」且 success=true，
// 生成以 cancelled 收尾。
func TestStreamImageGenerationStopDuringWait(t *testing.T) {
	h, _ := imageGenHarness(t)

	conv := h.createConv(t)
	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages", `{"content":"画一只猫"}`, nil)
	defer resp.Body.Close()
	// 等工具调用事件到达（生图进入轮询等待）后点停止
	stream.readUntil(t, "tool.call")
	if st, _, _ := h.postJSON(t, "POST", "/api/v1/conversations/"+conv+"/stop", `{}`); st != 200 {
		t.Fatalf("停止应 200，得到 %d", st)
	}
	frames := stream.readUntil(t, "message.done")

	summary := ""
	success := false
	for _, f := range frames {
		if f.Name != "tool.result" {
			continue
		}
		var d struct {
			CallID  string `json:"call_id"`
			Success bool   `json:"success"`
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(f.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.CallID == "call-img" {
			success = d.Success
			summary = d.Summary
		}
	}
	if !success {
		t.Fatal("停止生图不应算工具失败（任务在后台继续）")
	}
	if summary != "回答已停止，图片任务仍在后台进行" {
		t.Fatalf("停止的生图摘要不对: %q", summary)
	}
}
