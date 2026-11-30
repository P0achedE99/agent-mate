package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// newTestService 构造带假依赖的服务（redis/mq/usage 为 nil，走进程内逻辑）。
func newTestService(st *fakeStore, ag *fakeAgents, ch *fakeChannels, fl *fakeFiles, mq *fakeMQ, factory ModelFactory) *Service {
	hub := NewEventHub(nil, zerolog.Nop())
	svc := NewService(st, ag, ch, fl, hub, nil, mq, nil, nil, zerolog.Nop(), nil)
	if factory != nil {
		svc.factory = factory
	}
	return svc
}

func defaultFakes() (*fakeStore, *fakeAgents, *fakeChannels, *fakeFiles, *fakeMQ) {
	st := newFakeStore()
	ag := &fakeAgents{
		profile: AgentProfile{
			ID: testAgentID, Name: "通用助手",
			SystemPrompt: "你是测试助手。",
			Temperature:  0.7, TopP: 1, MaxOutputTokens: 1024,
			EnabledTools: []string{},
			Variables:    []string{},
		},
		brief: AgentBriefDTO{ID: testAgentID, Name: "通用助手"},
	}
	ch := &fakeChannels{
		resolveOK: true,
		res: func() ChatModelResolution {
			r := ChatModelResolution{ProviderID: testID(9), ModelID: "fake-chat-model"}
			r.Endpoint.Type = "openai_compatible"
			r.Endpoint.BaseURL = "http://127.0.0.1:1"
			r.Endpoint.APIKey = "unit-test-secret"
			return r
		}(),
	}
	fl := &fakeFiles{files: map[string]FileMeta{}}
	mq := &fakeMQ{published: map[string][][]byte{}}
	return st, ag, ch, fl, mq
}

// ---- 会话增删改查与归属校验 ----

func TestConversationCRUDAndOwnership(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	// 新建：标题缺省「新对话」
	c1, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	if err != nil {
		t.Fatalf("新建会话失败: %v", err)
	}
	if c1.Title != DefaultTitle {
		t.Fatalf("缺省标题应为「%s」，得到 %q", DefaultTitle, c1.Title)
	}
	if c1.Agent.ID != testAgentID || c1.Agent.Name != "通用助手" {
		t.Fatalf("智能体摘要不对: %+v", c1.Agent)
	}

	// 新建：自定义标题
	c2, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: "周报助手"})
	if err != nil {
		t.Fatalf("新建第二个会话失败: %v", err)
	}
	if c2.Title != "周报助手" {
		t.Fatalf("自定义标题不对: %q", c2.Title)
	}

	// 详情
	got, err := svc.Get(ctx, testUserID, c1.ID)
	if err != nil || got.ID != c1.ID {
		t.Fatalf("查询详情失败: %v", err)
	}

	// 归属校验：别人的会话一律 404
	if _, err := svc.Get(ctx, testOtherID, c1.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人会话应 404，得到 %v", err)
	}
	if _, err := svc.Get(ctx, testUserID, "not-a-uuid"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("非法 ID 应 404，得到 %v", err)
	}

	// 修改：部分更新
	newTitle := "新标题"
	archived := true
	up, err := svc.Update(ctx, testUserID, c1.ID, UpdateRequest{Title: &newTitle, Archived: &archived})
	if err != nil {
		t.Fatalf("修改会话失败: %v", err)
	}
	if up.Title != newTitle || !up.Archived {
		t.Fatalf("修改结果不对: %+v", up)
	}
	if up.Pinned {
		t.Fatal("未提供的字段不应被改动")
	}
	// 至少一项
	if _, err := svc.Update(ctx, testUserID, c1.ID, UpdateRequest{}); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("空修改应 422，得到 %v", err)
	}

	// 删除：连同消息与反馈
	msgs, err := svc.AppendMessages(ctx, testUserID, c2.ID, []AppendMessageInput{{Role: RoleUser, Content: "你好"}})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("追加消息失败: %v", err)
	}
	if err := svc.Delete(ctx, testOtherID, c2.ID); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人删除应 404，得到 %v", err)
	}
	if err := svc.Delete(ctx, testUserID, c2.ID); err != nil {
		t.Fatalf("删除会话失败: %v", err)
	}
	if st.msg(msgs[0].ID) != nil {
		t.Fatal("删除会话应连带删除消息")
	}
	if st.conv(c2.ID) != nil {
		t.Fatal("会话应已删除")
	}
}

// ---- 列表过滤与排序 ----

func TestConversationListFilterAndOrder(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	base := time.Now().Add(-time.Hour)
	mk := func(title string, pinned, archived bool, last time.Time) string {
		c, err := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID, Title: title})
		if err != nil {
			t.Fatalf("新建失败: %v", err)
		}
		cc := st.conv(c.ID)
		cc.Pinned = pinned
		cc.Archived = archived
		lt := last
		cc.LastMessageAt = &lt
		st.convs[c.ID] = cc
		return c.ID
	}
	_ = mk("早对话", false, false, base)
	idNew := mk("最新对话", false, false, base.Add(2*time.Hour))
	idPin := mk("置顶对话", true, false, base)
	idArch := mk("已归档", false, true, base.Add(time.Hour))
	idOld := mk("旧对话", false, false, base.Add(-time.Hour))

	// 默认列表：未归档；置顶在前，其余按最近消息时间倒序
	list, total, err := svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("列表失败: %v", err)
	}
	if total != 4 {
		t.Fatalf("未归档应有 4 条，得到 %d", total)
	}
	if len(list) == 0 || list[0].ID != idPin {
		t.Fatalf("置顶应排最前: %+v", list)
	}
	if list[1].ID != idNew || list[2].ID != "早对话" && list[2].Title != "早对话" {
		t.Fatalf("排序不对: %+v", list)
	}

	// 归档视图
	list, total, err = svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10, Archived: true})
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != idArch {
		t.Fatalf("归档过滤不对: total=%d err=%v", total, err)
	}

	// 只看置顶
	list, total, err = svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10, Pinned: true})
	if err != nil || total != 1 || list[0].ID != idPin {
		t.Fatalf("置顶过滤不对: total=%d err=%v", total, err)
	}

	// 标题搜索
	list, total, err = svc.List(ctx, testUserID, ListQuery{Page: 1, PageSize: 10, Search: "最新"})
	if err != nil || total != 1 || list[0].Title != "最新对话" {
		t.Fatalf("搜索不对: total=%d err=%v", total, err)
	}

	// 分页
	list, total, err = svc.List(ctx, testUserID, ListQuery{Page: 2, PageSize: 2})
	if err != nil || total != 4 || len(list) != 2 {
		t.Fatalf("分页不对: total=%d len=%d err=%v", total, len(list), err)
	}
	if list[0].ID == idOld {
		t.Fatalf("旧对话应排最后: %+v", list)
	}
}

// ---- 消息游标分页 ----

func TestMessageCursorPagination(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	var ids []string
	for i := 0; i < 5; i++ {
		m := Message{ConversationID: conv.ID, UserID: testUserID, Role: RoleUser, Content: "m", CreatedAt: time.Now()}
		if err := st.InsertMessage(ctx, &m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
		time.Sleep(time.Millisecond) // 保证 created_at 有差异（假仓储按 ID 排序，不影响）
	}

	// 首页：最新在前，limit=2，has_more=true
	page, err := svc.ListMessages(ctx, testUserID, conv.ID, "", 2)
	if err != nil {
		t.Fatalf("消息分页失败: %v", err)
	}
	if !page.HasMore || len(page.List) != 2 {
		t.Fatalf("首页不对: has_more=%v len=%d", page.HasMore, len(page.List))
	}
	if page.List[0].ID != ids[4] || page.List[1].ID != ids[3] {
		t.Fatalf("首页顺序不对: %+v", page.List)
	}

	// 第二页：before_id = 本页最旧一条
	page2, err := svc.ListMessages(ctx, testUserID, conv.ID, page.List[1].ID, 2)
	if err != nil {
		t.Fatalf("第二页失败: %v", err)
	}
	if !page2.HasMore || page2.List[0].ID != ids[2] {
		t.Fatalf("第二页不对: %+v", page2.List)
	}

	// 最后一页：has_more=false
	page3, err := svc.ListMessages(ctx, testUserID, conv.ID, page2.List[1].ID, 2)
	if err != nil {
		t.Fatalf("第三页失败: %v", err)
	}
	if page3.HasMore || len(page3.List) != 1 || page3.List[0].ID != ids[0] {
		t.Fatalf("最后一页不对: has_more=%v %+v", page3.HasMore, page3.List)
	}

	// 他人访问 404；before_id 非法 400
	if _, err := svc.ListMessages(ctx, testOtherID, conv.ID, "", 20); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人访问应 404，得到 %v", err)
	}
	if _, err := svc.ListMessages(ctx, testUserID, conv.ID, "bad", 20); errs.From(err).HTTP != http.StatusBadRequest {
		t.Fatalf("非法 before_id 应 400，得到 %v", err)
	}
}

// ---- 分支链回溯（线性、分叉、默认接续）与上下文组装 ----

func seedMessages(t *testing.T, st *fakeStore, convID string, seed func(n int) Message) []Message {
	t.Helper()
	var out []Message
	for i := 1; ; i++ {
		m := seed(i)
		if m.Role == "" {
			return out
		}
		m.ConversationID = convID
		m.UserID = testUserID
		if m.ID == "" {
			m.ID = testID(3000 + i)
		}
		m.Status = StatusCompleted
		if err := st.InsertMessage(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
}

func TestBranchChainLinear(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	// 线性：u1 → a1 → u2 → a2（无 parent，默认接续）
	seeded := seedMessages(t, st, conv.ID, func(n int) Message {
		roles := []string{RoleUser, RoleAssistant, RoleUser, RoleAssistant}
		if n > 4 {
			return Message{}
		}
		contents := []string{"u1", "a1", "u2", "a2"}
		return Message{Role: roles[n-1], Content: contents[n-1]}
	})

	chain, err := svc.branchChain(ctx, conv.ID, seeded[3].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 4 || chain[0].Content != "u1" || chain[3].Content != "a2" {
		t.Fatalf("线性链不对: %+v", chain)
	}

	// 整条会话（锚点为空）与最新链一致
	chainAll, err := svc.branchChain(ctx, conv.ID, "")
	if err != nil || len(chainAll) != 4 {
		t.Fatalf("空锚点链不对: len=%d err=%v", len(chainAll), err)
	}
}

func TestBranchChainForkAndDefault(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	// 分叉：u1 → a1 → u2；u2 之后再生一个兄弟 a2'（parent=u2），以及另一分支 u2'
	seeded := seedMessages(t, st, conv.ID, func(n int) Message {
		switch n {
		case 1:
			return Message{ID: testID(3001), Role: RoleUser, Content: "u1"}
		case 2:
			return Message{ID: testID(3002), Role: RoleAssistant, Content: "a1"}
		case 3:
			return Message{ID: testID(3003), Role: RoleUser, Content: "u2", ParentMessageID: strPtr(testID(3002))}
		}
		return Message{}
	})
	// 兄弟分支：从 a1 分出 u2'（有 parent），其后再一条助手
	u2p := Message{ID: testID(3004), Role: RoleUser, Content: "u2-分支", ConversationID: conv.ID, UserID: testUserID, ParentMessageID: strPtr(testID(3002)), Status: StatusCompleted}
	a2p := Message{ID: testID(3005), Role: RoleAssistant, Content: "a2-分支", ConversationID: conv.ID, UserID: testUserID, ParentMessageID: strPtr(testID(3004)), Status: StatusCompleted}
	_ = st.InsertMessage(ctx, &u2p)
	_ = st.InsertMessage(ctx, &a2p)

	// 无父消息的 u2 默认接在它之前那条（a1）后面 —— 链：u1, a1, u2
	chain, err := svc.branchChain(ctx, conv.ID, seeded[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 3 || chain[0].Content != "u1" || chain[1].Content != "a1" || chain[2].Content != "u2" {
		t.Fatalf("默认接续链不对: %+v", chain)
	}

	// 分支链只走自己的分支：a2-分支 的链是 u1, a1, u2-分支, a2-分支
	chainB, err := svc.branchChain(ctx, conv.ID, a2p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chainB) != 4 || chainB[2].Content != "u2-分支" || chainB[3].Content != "a2-分支" {
		t.Fatalf("分叉链不对: %+v", chainB)
	}

	// 链内不含另一分支的消息
	for _, m := range chainB {
		if m.Content == "u2" {
			t.Fatal("分叉链不应包含另一分支的消息")
		}
	}
}

func TestBuildContextAssembly(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	seedMessages(t, st, conv.ID, func(n int) Message {
		switch n {
		case 1:
			return Message{ID: testID(3001), Role: RoleUser, Content: "第一个问题"}
		case 2:
			return Message{ID: testID(3002), Role: RoleAssistant, Content: "第一个回答", ReasoningContent: "推理过程不回放"}
		case 3:
			return Message{ID: testID(3003), Role: RoleUser, Content: "第二个问题"}
		}
		return Message{}
	})

	p := genParams{
		userID: testUserID, conversationID: conv.ID,
		userMsgID: testID(3003),
		userText:  "第二个问题",
		anchorID:  testID(3002), // parent = a1
		agent:     &ag.profile,
	}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("组装上下文失败: %v", err)
	}
	// system + u1 + a1 + 本轮用户消息
	if len(msgs) != 4 {
		t.Fatalf("上下文应有 4 条，得到 %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != llmRoleSystem() || !contains(msgs[0].Content, ag.profile.SystemPrompt) {
		t.Fatalf("系统提示词不对: %+v", msgs[0])
	}
	if !contains(msgs[0].Content, "当前时间") {
		t.Fatal("系统提示词末尾应附当前时间")
	}
	if msgs[1].Content != "第一个问题" || msgs[2].Content != "第一个回答" {
		t.Fatalf("历史回放不对: %+v %+v", msgs[1], msgs[2])
	}
	if msgs[2].Reasoning != "" {
		t.Fatal("历史不应回放推理过程")
	}
	if msgs[3].Role != llmRoleUser() || msgs[3].Content != "第二个问题" {
		t.Fatalf("本轮用户消息应在最末尾: %+v", msgs[3])
	}
}

func TestBuildContextTrimming(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	// 构造超预算历史：每条约 8000 token（中文按 1 字 1 token）
	long := make([]rune, 8000)
	for i := range long {
		long[i] = '甲'
	}
	longText := string(long)
	seedMessages(t, st, conv.ID, func(n int) Message {
		switch n {
		case 1:
			return Message{ID: testID(3001), Role: RoleUser, Content: longText}
		case 2:
			return Message{ID: testID(3002), Role: RoleAssistant, Content: "回答一"}
		case 3:
			return Message{ID: testID(3003), Role: RoleUser, Content: longText}
		case 4:
			return Message{ID: testID(3004), Role: RoleAssistant, Content: "回答二"}
		case 5:
			return Message{ID: testID(3005), Role: RoleUser, Content: longText}
		}
		return Message{}
	})

	p := genParams{
		userID: testUserID, conversationID: conv.ID,
		userMsgID: testID(3005),
		userText:  longText,
		agent:     &ag.profile,
	}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatalf("组装失败: %v", err)
	}
	// 系统提示词始终保留；预算 32000 token，装不下全部三条长消息
	if msgs[0].Role != llmRoleSystem() {
		t.Fatal("系统消息应始终保留")
	}
	total := 0
	for _, m := range msgs {
		for _, r := range m.Content {
			if r >= 0x4E00 && r <= 0x9FFF {
				total++
			}
		}
	}
	if total > maxContextTokens+10 {
		t.Fatalf("上下文超过 token 预算: %d", total)
	}
	// 最后一条消息所在组始终保留
	if msgs[len(msgs)-1].Content != longText || msgs[len(msgs)-1].Role != llmRoleUser() {
		t.Fatalf("最后一组应保留: %+v", msgs[len(msgs)-1])
	}
}

// ---- 图片附件校验与 data URI ----

func TestAttachmentValidationAndDataURL(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	imgID := testID(5001)
	bigID := testID(5003)
	oldID := testID(5004)
	avrID := testID(5005)
	fl.files = map[string]FileMeta{
		imgID: {ID: imgID, FileName: "a.png", MimeType: "image/png", SizeBytes: int64(len(png)), Purpose: "image"},
		bigID: {ID: bigID, FileName: "c.png", MimeType: "image/png", SizeBytes: maxImageBytes + 1, Purpose: "image"},
		oldID: {ID: oldID, FileName: "d.doc", MimeType: "application/msword", SizeBytes: 100, Purpose: "document"},
		avrID: {ID: avrID, FileName: "e.wav", MimeType: "audio/wav", SizeBytes: 100, Purpose: "audio"},
	}
	fl.url = srv.URL + "/dl/"

	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	model := &fakeModel{usage: llmTypesUsage(3, 2)}
	model.script = [][]llmtypes.StreamEvent{{{}}}
	svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model, nil }

	// 旧版 Office 文档 11517（G2 起文档附件放开，.doc 不在可解析类型里）
	err := svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "看这个", AttachmentIDs: []string{oldID}}, "", sinkOK)
	if errs.From(err).HTTP != http.StatusUnprocessableEntity || errs.From(err).Code != errDocTypeUnsupported.Code {
		t.Fatalf("旧版 Office 文档应 422/11517，得到 %v", err)
	}
	// 非文档用途（音频）同样 11517
	if err := svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "x", AttachmentIDs: []string{avrID}}, "", sinkOK); errs.From(err).Code != errDocTypeUnsupported.Code {
		t.Fatalf("音频附件应 422/11517，得到 %v", err)
	}
	// 超大图片 422
	if err := svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "看这个", AttachmentIDs: []string{bigID}}, "", sinkOK); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("超大图片应 422，得到 %v", err)
	}
	// 内容与附件同时为空 422
	if err := svc.SendMessage(ctx, testUserID, conv.ID, SendInput{}, "", sinkOK); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("空消息应 422，得到 %v", err)
	}
	// 他人文件 404
	if err := svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "x", AttachmentIDs: []string{testID(9999)}}, "", sinkOK); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("未知附件应 404，得到 %v", err)
	}

	// 正常带图发送：上下文里图片转 data URI
	err = svc.SendMessage(ctx, testUserID, conv.ID, SendInput{Content: "这是什么图", AttachmentIDs: []string{imgID}}, "", sinkOK)
	if err != nil {
		t.Fatalf("带图发送失败: %v", err)
	}
	waitFor(t, time.Second, func() bool { return model.calls.Load() >= 1 })
	seen := model.lastSeenMsgs()
	if len(seen) == 0 {
		t.Fatal("模型未收到上下文")
	}
	last := seen[len(seen)-1]
	if last.Role != llmRoleUser() || last.Content != "这是什么图" {
		t.Fatalf("本轮用户消息不对: %+v", last)
	}
	found := false
	for _, b := range last.Blocks {
		if b.Type == llmBlockImageURL() && b.ImageURL != nil && len(b.ImageURL.URL) > 22 && b.ImageURL.URL[:22] == "data:image/png;base64," {
			found = true
		}
	}
	if !found {
		t.Fatalf("图片应转成 data URI: %+v", last.Blocks)
	}
}

// ---- 消息反馈 ----

func TestFeedbackRatings(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	asst := Message{ConversationID: conv.ID, UserID: testUserID, Role: RoleAssistant, Content: "答", Status: StatusCompleted}
	user := Message{ConversationID: conv.ID, UserID: testUserID, Role: RoleUser, Content: "问", Status: StatusCompleted}
	_ = st.InsertMessage(ctx, &asst)
	_ = st.InsertMessage(ctx, &user)

	// like
	if err := svc.RateMessage(ctx, testUserID, asst.ID, RatingLike); err != nil {
		t.Fatalf("点赞失败: %v", err)
	}
	if fb := st.feedbacks[asst.ID]; fb == nil || fb.Rating != RatingLike {
		t.Fatalf("点赞未落库: %+v", st.feedbacks[asst.ID])
	}
	// 切换 dislike（更新）
	if err := svc.RateMessage(ctx, testUserID, asst.ID, RatingDislike); err != nil {
		t.Fatalf("改踩失败: %v", err)
	}
	if fb := st.feedbacks[asst.ID]; fb == nil || fb.Rating != RatingDislike {
		t.Fatalf("改踩未更新: %+v", st.feedbacks[asst.ID])
	}
	// none 撤销
	if err := svc.RateMessage(ctx, testUserID, asst.ID, RatingNone); err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if _, ok := st.feedbacks[asst.ID]; ok {
		t.Fatal("撤销应删行")
	}
	// 撤销不存在的反馈也幂等成功
	if err := svc.RateMessage(ctx, testUserID, asst.ID, RatingNone); err != nil {
		t.Fatalf("幂等撤销失败: %v", err)
	}
	// 非法取值 422
	if err := svc.RateMessage(ctx, testUserID, asst.ID, "meh"); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("非法 rating 应 422，得到 %v", err)
	}
	// 用户消息不能反馈 422；消息不存在 404
	if err := svc.RateMessage(ctx, testUserID, user.ID, RatingLike); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("用户消息反馈应 422，得到 %v", err)
	}
	if err := svc.RateMessage(ctx, testUserID, testID(8888), RatingLike); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("未知消息应 404，得到 %v", err)
	}
}

// ---- 供其他模块的接口 ----

func TestAppendMessagesForModules(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	msgs, err := svc.AppendMessages(ctx, testUserID, conv.ID, []AppendMessageInput{
		{Role: RoleUser, Content: "自动化写入的问题"},
		{Role: RoleAssistant, Content: "自动化写入的回答", Model: "some-model"},
	})
	if err != nil || len(msgs) != 2 {
		t.Fatalf("追加失败: %v", err)
	}
	if msgs[1].Model == nil || *msgs[1].Model != "some-model" {
		t.Fatalf("模型没写进消息: %+v", msgs[1])
	}
	if st.conv(conv.ID).LastMessageAt == nil {
		t.Fatal("追加后应刷新会话最近消息时间")
	}
	// 同步事件已发布（hub 无 redis 时事件仍进订阅通道，这里只验证不报错）
	if len(mq.published[TitleQueue]) != 0 {
		t.Fatal("追加消息不应派发标题任务")
	}
	// 角色校验
	if _, err := svc.AppendMessages(ctx, testUserID, conv.ID, []AppendMessageInput{{Role: "tool", Content: "x"}}); errs.From(err).HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("非法角色应 422，得到 %v", err)
	}
}

// ---- 测试小工具 ----

func strPtr(s string) *string { return &s }

func contains(s, sub string) bool {
	return strings.Contains(s, sub)
}

// llmTypesUsage 构造测试用量。
func llmTypesUsage(in, out int) llmtypes.Usage {
	return llmtypes.Usage{InputTokens: in, OutputTokens: out, TotalTokens: in + out}
}

// llmRoleSystem / llmRoleUser / llmBlockImageURL 避免测试里反复写字符串。
func llmRoleSystem() llmtypes.Role    { return llmtypes.RoleSystem }
func llmRoleUser() llmtypes.Role      { return llmtypes.RoleUser }
func llmBlockImageURL() string        { return llmtypes.BlockTypeImageURL }
func llmRoleAssistant() llmtypes.Role { return llmtypes.RoleAssistant }

// sinkOK 是永远成功开流的 sink 工厂（单元测试用，不写任何字节）。
func sinkOK() (Sink, error) {
	m := &memSink{}
	return m, nil
}

// memSink 把帧收进内存，供断言。
type memSink struct {
	mu     sync.Mutex
	frames []GenFrame
	gone   chan struct{}
}

func (s *memSink) Event(id uint64, name string, data any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, GenFrame{ID: id, Name: name, Data: data})
	return nil
}

func (s *memSink) ClientGone() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone == nil {
		s.gone = make(chan struct{})
	}
	return s.gone
}

func (s *memSink) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone != nil {
		close(s.gone)
	}
}

func (s *memSink) list() []GenFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]GenFrame(nil), s.frames...)
}

// waitFor 轮询直到 cond 为真或超时。
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}
