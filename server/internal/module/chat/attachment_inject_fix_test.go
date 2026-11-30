package chat

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 注入口径审查修复的用例：全文预算当前消息优先（P1）、工具装配窗口按全部
// 用户消息计数（P2-1）、摘要替换与裁剪后孤儿引用回收（P2-2）、卡住的摘要
// 领取回收（P2-4）、工具行缓存复用与参数校验（P3 与测试缺口）。

// chainUserMsg 造一条接在 prev（消息 ID，空串即链头）之后的用户消息并落库。
func chainUserMsg(t *testing.T, st *fakeStore, convID string, id int, prev, content string, atts ...Attachment) Message {
	t.Helper()
	m := Message{
		ID: testID(id), ConversationID: convID, UserID: testUserID,
		Role: RoleUser, Status: StatusCompleted, Content: content,
	}
	if len(atts) > 0 {
		m.Attachments = AttachmentList(atts)
	}
	if prev != "" {
		pid := prev
		m.ParentMessageID = &pid
	}
	if err := st.InsertMessage(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// chainAsstMsg 造一条接在 prev 之后的助手消息并落库。
func chainAsstMsg(t *testing.T, st *fakeStore, convID string, id int, prev, content string) Message {
	t.Helper()
	m := Message{
		ID: testID(id), ConversationID: convID, UserID: testUserID,
		Role: RoleAssistant, Status: StatusCompleted, Content: content,
	}
	if prev != "" {
		pid := prev
		m.ParentMessageID = &pid
	}
	if err := st.InsertMessage(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// ---- P1：全文预算当前消息优先，历史文档单独封顶 ----

func TestAttachmentInjectionCurrentDocWinsBudget(t *testing.T) {
	// 历史文档 15000 token + 当前消息文档 2000 token：修复前按链序消耗
	// 预算，历史先拿走额度，当前的小文档只剩头部。修复后当前消息优先，
	// 且历史单独封顶 8000——当前全文、历史头部
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	histID, curID := testID(6300), testID(6301)
	seedAttText(t, st, histID, strings.Repeat("历", 15000), 2, AttachmentSummaryNone, "")
	seedAttText(t, st, curID, strings.Repeat("当", 2000), 1, AttachmentSummaryNone, "")
	attH := docAttSnapshot(histID, "历史.pdf", TextStatusReady, 2, 15000)
	attC := docAttSnapshot(curID, "当前.pdf", TextStatusReady, 1, 2000)
	mH := chainUserMsg(t, st, conv.ID, 6310, "", "上一轮的问题", attH)
	aH := chainAsstMsg(t, st, conv.ID, 6311, mH.ID, "上一轮的回答")
	mC := chainUserMsg(t, st, conv.ID, 6312, aH.ID, "这一轮的问题", attC)

	p := attBuildContextParams(conv.ID, mC.ID, attC)
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	idx := userMessageIndexes(msgs)
	if len(idx) != 2 {
		t.Fatalf("应回放两条用户消息，得到 %d", len(idx))
	}
	bHist, bCur := blocksOfMessage(msgs, idx[0]), blocksOfMessage(msgs, idx[1])
	// 当前消息的小文档全文注入
	if !strings.Contains(bCur, strings.Repeat("当", 2000)) {
		t.Fatalf("当前消息的小文档应全文注入: %q", truncateRunesN(bCur, 300))
	}
	if strings.Contains(bCur, "未全文注入") {
		t.Fatalf("当前消息的小文档不应退化: %q", truncateRunesN(bCur, 300))
	}
	// 历史大文档只注入头部 800 字样本（单份超出历史封顶 8000，原因是内容长）
	if !strings.Contains(bHist, strings.Repeat("历", 800)) || strings.Contains(bHist, strings.Repeat("历", 1500)) {
		t.Fatalf("历史大文档应只注入头部: %q", truncateRunesN(bHist, 400))
	}
	if !strings.Contains(bHist, "内容较长") || !strings.Contains(bHist, "未全文注入") {
		t.Fatalf("历史大文档应说明退化原因: %q", truncateRunesN(bHist, 400))
	}
	// 两份文档都拿到引用序号（当前优先）
	if snap := p.cites.snapshot(); len(snap) != 2 || *snap[0].FileID != curID || *snap[1].FileID != histID {
		t.Fatalf("引用应当前文档在前: %+v", snap)
	}
}

// ---- P2-1：工具装配窗口按全部用户消息计数，只看实际回放范围 ----

func TestAttachmentToolWindowCountsAllUserMsgs(t *testing.T) {
	// 7 条用户消息（第 7 条是当前消息）：文档在第 2 条（窗口内第 6 条）
	// 时装配工具；文档在第 1 条（窗口外第 7 条）时不装配
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	build := func(docID int, attAt int) (string, Attachment) {
		var att Attachment
		if docID != 0 {
			seedAttText(t, st, testID(docID), strings.Repeat("文", 500), 1, AttachmentSummaryNone, "")
			att = docAttSnapshot(testID(docID), "文档.txt", TextStatusReady, 1, 500)
		}
		prev := ""
		next := 6400
		for i := 1; i <= 6; i++ {
			var atts []Attachment
			if i == attAt {
				atts = []Attachment{att}
			}
			m := chainUserMsg(t, st, conv.ID, next, prev, "问题", atts...)
			prev = m.ID
			next++
			a := chainAsstMsg(t, st, conv.ID, next, prev, "回答")
			prev = a.ID
			next++
		}
		m := chainUserMsg(t, st, conv.ID, next, prev, "当前问题")
		return m.ID, att
	}
	hasTool := func(p genParams) bool {
		for _, tl := range svc.buildTools(context.Background(), &p) {
			if tl.Name() == agentToolReadAttachment {
				return true
			}
		}
		return false
	}
	// 文档在第 2 条用户消息：按用户消息数它是窗口内的第 6 条，装配工具
	anchor, att := build(6399, 2)
	p := attBuildContextParams(conv.ID, anchor, att)
	// 生产由 runGeneration 预建计划；这里预建以便从外部断言计划内容
	p.attPlan = newAttachmentPlan()
	if _, err := svc.buildContext(ctx, p); err != nil {
		t.Fatal(err)
	}
	if !p.attPlan.toolReady || !hasTool(p) {
		t.Fatal("窗口内第 6 条用户消息（当前消息为第 1 条）的文档应装配工具")
	}
	// 文档在第 1 条用户消息：它是窗口外的第 7 条，不装配；占位行也换成
	// 无工具文案（工具没装配就不能引导模型去调用）
	anchor2, att2 := build(6450, 1)
	p2 := attBuildContextParams(conv.ID, anchor2, att2)
	// 生产由 runGeneration 预建计划；这里预建以便从外部断言计划内容
	p2.attPlan = newAttachmentPlan()
	msgs2, err := svc.buildContext(ctx, p2)
	if err != nil {
		t.Fatal(err)
	}
	if p2.attPlan.toolReady || hasTool(p2) {
		t.Fatal("窗口外第 7 条用户消息的文档不应装配工具")
	}
	b1 := blocksOfMessage(msgs2, userMessageIndexes(msgs2)[0])
	if !strings.Contains(b1, "本轮没有装配附件读取工具") {
		t.Fatalf("工具未装配时占位行应如实说明: %q", b1)
	}
	if strings.Contains(b1, "可用 read_attachment 读取") {
		t.Fatalf("工具未装配时不应引导调用: %q", b1)
	}
	// 窗口外的文档仍注入全文（它是回放范围里最近的带文档消息）且入池，
	// 只是工具没装配、不能续读
	if !strings.Contains(b1, strings.Repeat("文", 500)) {
		t.Fatalf("窗口外的最近文档消息仍应全文注入: %q", truncateRunesN(b1, 300))
	}
	if len(p2.cites.snapshot()) != 1 {
		t.Fatalf("窗口外的文档引用仍应入池: %+v", p2.cites.snapshot())
	}
}

// ---- P2-2：摘要替换与裁剪后，看不见的消息的附件引用不再出现 ----

func TestAttachmentInjectionSummaryReplacedOrphanRefGone(t *testing.T) {
	// 早期消息带文档、其后的历史超出预算触发摘要替换：被替换的消息模型
	// 根本看不到，它的附件不注册、不注入、引用不入池
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	oldID, newID := testID(6500), testID(6501)
	seedAttText(t, st, oldID, "旧文档的内容", 1, AttachmentSummaryNone, "")
	seedAttText(t, st, newID, "新文档的内容", 1, AttachmentSummaryNone, "")
	attOld := docAttSnapshot(oldID, "旧.pdf", TextStatusReady, 1, 6)
	attNew := docAttSnapshot(newID, "新.pdf", TextStatusReady, 1, 6)
	u1 := chainUserMsg(t, st, conv.ID, 6510, "", "第一轮的问题", attOld)
	a1 := chainAsstMsg(t, st, conv.ID, 6511, u1.ID, "第一轮的回答")
	u2 := chainUserMsg(t, st, conv.ID, 6512, a1.ID, strings.Repeat("史", 33000))
	a2 := chainAsstMsg(t, st, conv.ID, 6513, u2.ID, "第二轮的回答")
	u3 := chainUserMsg(t, st, conv.ID, 6514, a2.ID, "第三轮的问题", attNew)

	p := attBuildContextParams(conv.ID, u3.ID, attNew)
	// 生产由 runGeneration 预建计划；这里预建以便从外部断言计划内容
	p.attPlan = newAttachmentPlan()
	p.summaryText = "旧历史的摘要"
	p.summaryUptoID = u1.ID
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	// 摘要替换生效（系统侧出现摘要块），被替换消息的文档没有引用与正文
	if !strings.Contains(msgs[0].Content, "旧历史的摘要") {
		t.Fatalf("摘要块应进系统侧上下文: %q", truncateRunesN(msgs[0].Content, 200))
	}
	for _, ref := range p.cites.snapshot() {
		if ref.FileID != nil && *ref.FileID == oldID {
			t.Fatalf("被摘要替换的消息的附件引用不应入池: %+v", p.cites.snapshot())
		}
	}
	if snap := p.cites.snapshot(); len(snap) != 1 || snap[0].FileID == nil || *snap[0].FileID != newID {
		t.Fatalf("只应有当前文档一条引用: %+v", snap)
	}
	if _, ok := p.attPlan.docs[oldID]; ok {
		t.Fatal("被摘要替换的消息的附件不应注册进可读取集合")
	}
	if strings.Contains(replayedContents(msgs), "旧文档的内容") {
		t.Fatal("被摘要替换的消息的附件正文不应注入")
	}
}

func TestAttachmentInjectionTrimReclaimsCitations(t *testing.T) {
	// 早期消息带文档、注入后整链超出预算被 TrimHistory 裁掉：被裁消息的
	// 附件引用要从池里回收，不再落库成模型从未见过的「来源」卡片
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	oldID, curID := testID(6530), testID(6531)
	seedAttText(t, st, oldID, strings.Repeat("旧", 6000), 1, AttachmentSummaryNone, "")
	seedAttText(t, st, curID, strings.Repeat("新", 2000), 1, AttachmentSummaryNone, "")
	attOld := docAttSnapshot(oldID, "旧.pdf", TextStatusReady, 1, 6000)
	attCur := docAttSnapshot(curID, "新.pdf", TextStatusReady, 1, 2000)
	prev := ""
	// u1 带文档，其后 9 轮每条约 3000 token：注入后整链超出预算，
	// TrimHistory 从最旧的消息开始裁
	m1 := chainUserMsg(t, st, conv.ID, 6540, "", "第一轮的问题", attOld)
	prev = m1.ID
	for i := 0; i < 9; i++ {
		a := chainAsstMsg(t, st, conv.ID, 6541+i*2, prev, "回答")
		u := chainUserMsg(t, st, conv.ID, 6542+i*2, a.ID, strings.Repeat("史", 3000))
		prev = u.ID
	}
	anchor := chainUserMsg(t, st, conv.ID, 6560, prev, "当前问题", attCur)

	p := attBuildContextParams(conv.ID, anchor.ID, attCur)
	// 生产由 runGeneration 预建计划；这里预建以便从外部断言计划内容
	p.attPlan = newAttachmentPlan()
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	// 被裁掉的旧文档引用已回收，池里只剩当前文档
	snap := p.cites.snapshot()
	if len(snap) != 1 || snap[0].FileID == nil || *snap[0].FileID != curID {
		t.Fatalf("被裁消息的附件引用应回收，只留当前文档: %+v", snap)
	}
	joined := replayedContents(msgs)
	if strings.Contains(joined, strings.Repeat("旧", 900)) {
		t.Fatal("被裁消息的附件正文不应注入")
	}
	if !strings.Contains(joined, strings.Repeat("新", 2000)) {
		t.Fatal("当前文档应全文注入")
	}
	// 组装完成后计划不再持有提取正文（注入块已渲染成字符串）
	if len(p.attPlan.fullRows) != 0 {
		t.Fatalf("组装完成后应释放提取正文: %d", len(p.attPlan.fullRows))
	}
}

// ---- P2-4：卡住的摘要领取在注入取行时回收 ----

func TestAttachmentInjectionReleasesStuckPendingSummary(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	stuckID, freshID := testID(6570), testID(6571)
	seedAttText(t, st, stuckID, strings.Repeat("卡", 17000), 1, AttachmentSummaryPending, "")
	seedAttText(t, st, freshID, strings.Repeat("新", 17000), 1, AttachmentSummaryPending, "")
	// 卡住的领取：领取时间推到阈值之前；新领取的保持当前时间
	st.mu.Lock()
	st.attTexts[stuckID].UpdatedAt = time.Now().UTC().Add(-attachmentSummaryStuckThreshold - time.Minute)
	st.mu.Unlock()
	attStuck := docAttSnapshot(stuckID, "卡.pdf", TextStatusReady, 1, 17000)
	attFresh := docAttSnapshot(freshID, "新.pdf", TextStatusReady, 1, 17000)
	anchor := chainUserMsg(t, st, conv.ID, 6580, "", "问题", attStuck, attFresh)

	p := attBuildContextParams(conv.ID, anchor.ID, attStuck, attFresh)
	// 生产由 runGeneration 预建计划；这里预建以便从外部断言计划内容
	p.attPlan = newAttachmentPlan()
	if _, err := svc.buildContext(ctx, p); err != nil {
		t.Fatal(err)
	}
	// 卡住的领取回收为 none 并进入本轮派发；新领取的不动
	if row, _ := st.GetAttachmentTextContent(ctx, testUserID, stuckID); row == nil || row.SummaryStatus != AttachmentSummaryNone {
		t.Fatalf("卡住的 pending 应回收为 none: %+v", row)
	}
	if row, _ := st.GetAttachmentTextContent(ctx, testUserID, freshID); row == nil || row.SummaryStatus != AttachmentSummaryPending {
		t.Fatalf("在途的 pending 不应被回收: %+v", row)
	}
	found := false
	for _, id := range p.attPlan.summaryNeeded {
		if id == stuckID {
			found = true
		}
		if id == freshID {
			t.Fatal("在途的 pending 不应重复派发")
		}
	}
	if !found {
		t.Fatalf("回收后应进入本轮摘要派发: %v", p.attPlan.summaryNeeded)
	}
}

// ---- read_attachment：行缓存复用、参数校验、页截断提示 ----

// multiDocToolEnv 造一个带 n 份就绪文档的工具执行环境（文件 ID 从 baseID 起）。
func multiDocToolEnv(t *testing.T, baseID, n, runes int) (*Service, *attachmentPlan, *citationPool, *fakeStore) {
	t.Helper()
	st, _, _, _, _ := defaultFakes()
	svc := newTestService(st, &fakeAgents{profile: AgentProfile{ID: testAgentID}},
		&fakeChannels{resolveOK: true}, &fakeFiles{files: map[string]FileMeta{}},
		&fakeMQ{published: map[string][][]byte{}}, nil)
	plan := newAttachmentPlan()
	for i := 0; i < n; i++ {
		id := testID(baseID + i)
		seedAttText(t, st, id, strings.Repeat("料", runes), 1, AttachmentSummaryNone, "")
		plan.docs[id] = docAttSnapshot(id, "文档.txt", TextStatusReady, 1, runes)
	}
	plan.toolReady = true
	return svc, plan, newCitationPool(), st
}

func TestReadAttachmentToolReusesCachedRow(t *testing.T) {
	// 同一文档的重复读取复用计划里的缓存行，不整行重读；缓存 FIFO 封顶 4
	svc, plan, pool, st := multiDocToolEnv(t, 6600, 6, 100)
	read := func(fileID string) {
		t.Helper()
		p := &genParams{userID: testUserID, attPlan: plan}
		if _, err := svc.execReadAttachment(context.Background(), plan, pool, p,
			json.RawMessage(`{"file_id":"`+fileID+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	// 依次读 6 份文档：每份恰好落库一次
	ids := make([]string, 6)
	for i := range ids {
		ids[i] = testID(6600 + i)
		read(ids[i])
	}
	if got := st.attContentFetchCount(); got != 6 {
		t.Fatalf("6 份文档各读一次应落库 6 次，得到 %d", got)
	}
	// 重读仍在缓存里的第 3 份（FIFO 封顶 4，最旧的第 1、2 份已被挤出）：
	// 不再落库
	read(ids[2])
	if got := st.attContentFetchCount(); got != 6 {
		t.Fatalf("缓存内的重复读取不应落库，得到 %d", got)
	}
	// 重读已被挤出缓存的第 1 份：重新落库
	read(ids[0])
	if got := st.attContentFetchCount(); got != 7 {
		t.Fatalf("被挤出的文档重读应重新落库，得到 %d", got)
	}
}

func TestReadAttachmentToolParamValidation(t *testing.T) {
	content := "一二三四五六七八九十"
	svc, plan, pool, _ := toolTestEnv(t, content, 3, TextStatusReady)
	docID := testID(5700)
	// page 与 offset 同时给出：按页读取（页码优先），不是按偏移切片
	res, err := execRead(t, svc, plan, pool, `{"file_id":"`+docID+`","page":2,"offset":4,"limit":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "四五六") || strings.Contains(res.Content, "五六七") {
		t.Fatalf("page 与 offset 同给时应按页读取: %q", res.Content)
	}
	cases := []struct {
		name string
		args string
		want string
	}{
		{"page 为负", `{"file_id":"` + docID + `","page":-1}`, "page 需为从 1 开始的页码"},
		{"page 为零", `{"file_id":"` + docID + `","page":0}`, "page 需为从 1 开始的页码"},
		{"offset 为负", `{"file_id":"` + docID + `","offset":-5}`, "offset 需为不小于 0"},
		{"limit 为负", `{"file_id":"` + docID + `","limit":-3}`, "limit 需在 1 到 4000 之间"},
		{"page 非整数", `{"file_id":"` + docID + `","page":1.5}`, "参数解析失败"},
		{"page 是字符串", `{"file_id":"` + docID + `","page":"2"}`, "参数解析失败"},
		{"limit 非整数", `{"file_id":"` + docID + `","limit":2.5}`, "参数解析失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := execRead(t, svc, plan, pool, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应报 %q，得到 %v", tc.want, err)
			}
		})
	}
}

func TestReadAttachmentToolContinueHintOnlyWhenTruncated(t *testing.T) {
	// 整页读全（哪怕后面还有别的页）不附续读提示；页内被截断或偏移读取
	// 未到末尾才附
	content := "一二三四五六七八九十"
	svc, plan, pool, _ := toolTestEnv(t, content, 3, TextStatusReady)
	docID := testID(5700)
	// 第 1 页整页读全（后面还有 2 页）：不提示续读，翻页用页码
	res, err := execRead(t, svc, plan, pool, `{"file_id":"`+docID+`","page":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "未读完") || strings.Contains(res.Content, "offset=") {
		t.Fatalf("整页读全不应提示续读: %q", res.Content)
	}
	// 第 3 页（末页）整页读全：同样不提示
	res, err = execRead(t, svc, plan, pool, `{"file_id":"`+docID+`","page":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "未读完") {
		t.Fatalf("末页读全不应提示续读: %q", res.Content)
	}
	// 一次偏移读完全文：不提示续读
	res, err = execRead(t, svc, plan, pool, `{"file_id":"`+docID+`","offset":4,"limit":10}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "未读完") {
		t.Fatalf("读完全文不应提示续读: %q", res.Content)
	}
	// 超长页被截断：提示续读
	big := strings.Repeat("字", 5000)
	svc2, plan2, pool2, _ := toolTestEnv(t, big, 1, TextStatusReady)
	res, err = execRead(t, svc2, plan2, pool2, `{"file_id":"`+testID(5700)+`","page":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "未读完") || !strings.Contains(res.Content, "offset=4000") {
		t.Fatalf("页内被截断应提示续读: %q", truncateRunesN(res.Content, 200))
	}
}

// ---- 同一文件重复出现：保留当前消息的最新快照 ----

func TestAttachmentPlanKeepsCurrentSnapshotForSameFile(t *testing.T) {
	// 同一文件先出现在历史、又出现在当前消息：可读取集合里保留当前消息
	// 的快照（最新提取状态），不让历史快照占位
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	docID := testID(6700)
	seedAttText(t, st, docID, "同一份文件的内容", 1, AttachmentSummaryNone, "")
	// 历史：旧的快照（页数 5，旧提取）；当前：最新快照（页数 1）
	attOld := docAttSnapshot(docID, "同名.pdf", TextStatusReady, 5, 500)
	attCur := docAttSnapshot(docID, "同名.pdf", TextStatusReady, 1, 8)
	mH := chainUserMsg(t, st, conv.ID, 6710, "", "上一轮的问题", attOld)
	aH := chainAsstMsg(t, st, conv.ID, 6711, mH.ID, "上一轮的回答")
	mC := chainUserMsg(t, st, conv.ID, 6712, aH.ID, "这一轮的问题", attCur)

	p := attBuildContextParams(conv.ID, mC.ID, attCur)
	p.attPlan = newAttachmentPlan()
	if _, err := svc.buildContext(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, ok := p.attPlan.docs[docID]
	if !ok {
		t.Fatal("同一文件应在可读取集合里")
	}
	if derefInt(got.PageCount) != 1 || derefInt(got.CharCount) != 8 {
		t.Fatalf("应保留当前消息的最新快照: %+v", got)
	}
	// 注入正文的同一文件只加载一次，当前消息全文注入
	if snap := p.cites.snapshot(); len(snap) != 1 {
		t.Fatalf("同一文件不应重复入池: %+v", snap)
	}
}

// ---- 停止信号：停止后跳过正文加载 ----

func TestAttachmentPlanSkipsLoadingAfterStop(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	docID := testID(6720)
	seedAttText(t, st, docID, "停止后的正文不该被加载", 1, AttachmentSummaryNone, "")
	att := docAttSnapshot(docID, "停.txt", TextStatusReady, 1, 12)
	m := chainUserMsg(t, st, conv.ID, 6730, "", "问题", att)

	stop := make(chan struct{})
	close(stop) // 用户已停止
	p := attBuildContextParams(conv.ID, m.ID, att)
	p.attPlan = newAttachmentPlan()
	p.act = &activeGen{stop: stop}
	msgs, err := svc.buildContext(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.attPlan.fullRows) != 0 {
		t.Fatalf("停止后不应加载正文: %d", len(p.attPlan.fullRows))
	}
	// ready 文档降级为占位行（工具装配标记按快照状态仍为真，但正文没加载，
	// 读取不到内容）
	if !strings.Contains(lastUserBlocks(msgs), "附件《停.txt》") {
		t.Fatalf("ready 文档应降级为占位行: %q", lastUserBlocks(msgs))
	}
}
