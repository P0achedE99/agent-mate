package chat

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// tool_clip_test.go：网页剪藏工具（D10）的装配与执行用例，全部走假网关
// （不连数据库、不抓真实网页）。抓取与入库的真实行为由 knowledge 包对
// ClipFromURL 的用例证明（含 httptest 假上游），服务层隔离由 registry 包
// 的集成用例证明。

// fakeClipOps 是剪藏网关的内存实现：记录每次调用的入参（含 userID 与
// 目标库），返回预置结果或错误。
type fakeClipOps struct {
	mu       sync.Mutex
	kbs      []ClipKBRef
	listN    int
	clipUser []string
	clipKB   []string
	clipURL  []string
	out      ClipPageResult
	clipErr  error
}

func (f *fakeClipOps) ListOwnKBs(_ context.Context, _ string) ([]ClipKBRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listN++
	return f.kbs, nil
}

func (f *fakeClipOps) Clip(_ context.Context, userID, kbID, pageURL string) (ClipPageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clipUser = append(f.clipUser, userID)
	f.clipKB = append(f.clipKB, kbID)
	f.clipURL = append(f.clipURL, pageURL)
	if f.clipErr != nil {
		return ClipPageResult{}, f.clipErr
	}
	return f.out, nil
}

// TestClipPageExec 目标库选取顺序、成功返回、重复链接、失败回话。
func TestClipPageExec(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	kbs := []ClipKBRef{
		{ID: testID(901), Name: "美食库"},
		{ID: testID(902), Name: "工作库"},
	}
	gw := &fakeClipOps{kbs: kbs}
	svc.clipOps = gw
	gw.out = ClipPageResult{
		DocumentID:    testID(951),
		DocumentTitle: "成都美食攻略",
		SourceURL:     "https://example.com/food",
		CharCount:     3500,
		Preview:       strings.Repeat("味", 2000),
	}
	profile := ag.profile
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &profile, clipKBs: kbs}
	// 本用例连续验证多条路径：计数上限是「每次生成」口径，这里放宽
	//（上限本身由 TestClipPageAssembly 单独验证）
	tool := svc.clipPageTool(p, &callCounter{limit: 100})

	// 用户自建库有两个、智能体没挂库：定不下来 → 列出清单让模型问用户
	out, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "需要先确认存到哪个知识库") ||
		!strings.Contains(out.Content, "美食库") || !strings.Contains(out.Content, testID(901)) {
		t.Fatalf("定不下来应列出候选库: %q", out.Content)
	}
	if len(gw.clipURL) != 0 {
		t.Fatalf("确认前不应触达网关: %d", len(gw.clipURL))
	}

	// 智能体挂载的库恰好一个（属于用户自建）：优先用它
	profile.KnowledgeBaseIDs = []string{testID(902)}
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.clipKB[0] != testID(902) {
		t.Fatalf("智能体挂载的唯一库应优先: %q", gw.clipKB[0])
	}

	// 参数指定优先于一切
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food","knowledge_base_id":"`+testID(901)+`"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.clipKB[1] != testID(901) {
		t.Fatalf("参数指定的库应优先: %q", gw.clipKB[1])
	}

	// 参数指定的库不属于用户：不触达网关，说明原因并列出可用的
	gw.mu.Lock()
	n := len(gw.clipURL)
	gw.mu.Unlock()
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food","knowledge_base_id":"`+testID(999)+`"}`)); err != nil {
		t.Fatal(err)
	}
	gw.mu.Lock()
	still := len(gw.clipURL) == n
	gw.mu.Unlock()
	if !still {
		t.Fatal("指定的库不可用不应触达网关")
	}

	// 成功：带文档 ID、标题、来源链接、字数与前 2000 字，userId 随调用透传
	profile.KnowledgeBaseIDs = []string{testID(902)}
	out, err = tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gw.clipUser[len(gw.clipUser)-1] != testUserID {
		t.Fatalf("剪藏应带 userID: %q", gw.clipUser[len(gw.clipUser)-1])
	}
	for _, want := range []string{"成都美食攻略", testID(951), "https://example.com/food", "3500 字", "已存入知识库", "knowledge_search"} {
		if !strings.Contains(out.Content, want) {
			t.Fatalf("成功结果缺 %q: %q", want, out.Content)
		}
	}
	if !strings.Contains(out.Content, strings.Repeat("味", 2000)) {
		t.Fatal("成功结果应带前 2000 字正文")
	}

	// 重复链接：说明之前存过、不重复保存
	gw.out.Existed = true
	gw.out.Preview = ""
	out, err = tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/food"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Content, "之前已经存过") || !strings.Contains(out.Content, "没有重复保存") {
		t.Fatalf("重复链接应说明之前存过: %q", out.Content)
	}

	// 抓取失败：中文原因回给模型（404）
	gw.clipErr = errs.New(12100, 422, "网页不存在或已被删除（HTTP 404）")
	_, err = tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/gone"}`))
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("抓取失败应回中文原因: %v", err)
	}
	// 内部错误：收敛成通用文案
	gw.clipErr = errs.ErrInternal.WithDetail("数据库抖动")
	_, err = tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/x"}`))
	if err == nil || err.Error() != "网页保存失败，请稍后再试" {
		t.Fatalf("内部错误应收敛成通用文案: %v", err)
	}

	// 链接校验：非 http/https 拒绝
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"ftp://example.com/file"}`)); err == nil || !strings.Contains(err.Error(), "http") {
		t.Fatalf("非 http(s) 链接应拒绝: %v", err)
	}
}

// TestClipPageSelectionWithSingleKB 用户只有一个自建库时直接用它（智能体
// 没挂库）；一个都没有时不装配。
func TestClipPageSelectionWithSingleKB(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	kbs := []ClipKBRef{{ID: testID(901), Name: "唯一的库"}}
	gw := &fakeClipOps{kbs: kbs}
	svc.clipOps = gw
	gw.out = ClipPageResult{DocumentID: testID(951), DocumentTitle: "标题", SourceURL: "https://example.com/", CharCount: 10, Preview: "内容"}
	profile := ag.profile
	p := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &profile, clipKBs: kbs}
	tool := svc.clipPageTool(p, &callCounter{limit: clipToolMaxCalls})
	if _, err := tool.Execute(context.Background(), json.RawMessage(
		`{"url":"https://example.com/"}`)); err != nil {
		t.Fatal(err)
	}
	if gw.clipKB[0] != testID(901) {
		t.Fatalf("唯一自建库应直接用: %q", gw.clipKB[0])
	}
}

// TestClipPageAssembly 隐式装配口径：所有会话可用；用户一个知识库都没有
// 不装配；不可信输入的无头运行不装配；每次生成最多 3 次。
func TestClipPageAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	svc.clipOps = &fakeClipOps{kbs: []ClipKBRef{{ID: testID(901), Name: "库"}}}
	profile := ag.profile
	profile.EnabledTools = nil

	main := &genParams{userID: testUserID, conversationID: testID(301), assistantMsgID: testID(302),
		agent: &profile, isMain: true, clipKBs: []ClipKBRef{{ID: testID(901), Name: "库"}}}
	if tools := svc.buildTools(context.Background(), main); !hasToolNamed(tools, agentToolClipPage) {
		t.Fatalf("有候选库时应装配: %v", toolNamesOf(tools))
	}
	// 普通会话也可用（不限于主对话）
	other := &genParams{userID: testUserID, conversationID: testID(302), assistantMsgID: testID(303),
		agent: &profile, clipKBs: []ClipKBRef{{ID: testID(901), Name: "库"}}}
	if tools := svc.buildTools(context.Background(), other); !hasToolNamed(tools, agentToolClipPage) {
		t.Fatalf("普通会话也应装配剪藏工具: %v", toolNamesOf(tools))
	}
	// 用户一个知识库都没有：不装配
	nokb := &genParams{userID: testUserID, conversationID: testID(303), assistantMsgID: testID(304), agent: &profile}
	if tools := svc.buildTools(context.Background(), nokb); hasToolNamed(tools, agentToolClipPage) {
		t.Fatal("没有知识库不应装配剪藏工具")
	}
	// 不可信输入的无头运行：不装配
	headless := &genParams{userID: testUserID, conversationID: testID(304), assistantMsgID: testID(305),
		agent: &profile, headless: true, untrusted: true, clipKBs: []ClipKBRef{{ID: testID(901), Name: "库"}}}
	if tools := svc.buildTools(context.Background(), headless); hasToolNamed(tools, agentToolClipPage) {
		t.Fatal("不可信输入的无头运行不装配剪藏工具")
	}
	// 网关未接线：不装配
	svc2 := newTestService(st, ag, ch, fl, mq, nil)
	if tools := svc2.buildTools(context.Background(), main); hasToolNamed(tools, agentToolClipPage) {
		t.Fatal("网关未接线不应装配")
	}
	// 每次生成最多 3 次
	tool := svc.clipPageTool(main, &callCounter{limit: clipToolMaxCalls})
	for i := 0; i < clipToolMaxCalls; i++ {
		if _, err := tool.Execute(context.Background(), json.RawMessage(
			`{"url":"ftp://bad"}`)); err != nil && strings.Contains(err.Error(), "上限") {
			t.Fatalf("前 3 次不应超限: %v", err)
		}
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"url":"ftp://bad"}`)); err == nil ||
		!strings.Contains(err.Error(), "上限") {
		t.Fatalf("第 4 次应超限: %v", err)
	}
}

// TestClipPromptNoteCoversD10 剪藏说明的触发词覆盖（存下来 / 收藏 / 剪藏 /
// 存进知识库）与「概括并说明存到哪个库」的口径。
func TestClipPromptNoteCoversD10(t *testing.T) {
	for _, want := range []string{"存下来", "收藏", "剪藏", "存进知识库", "clip_page", "两三句话概括", "存到了哪个知识库"} {
		if !strings.Contains(clipToolPromptNote, want) {
			t.Fatalf("剪藏说明缺 %q: %q", want, clipToolPromptNote)
		}
	}
	for _, want := range []string{"history_search", "history_read", "哪个会话", "不要编造"} {
		if !strings.Contains(historyToolPromptNote, want) {
			t.Fatalf("历史说明缺 %q: %q", want, historyToolPromptNote)
		}
	}
}
