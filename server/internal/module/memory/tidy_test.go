package memory

import (
	"context"
	"testing"
	"time"
)

// TestMergeDuplicates 每日整理的合并：同类型相似度 ≥0.96 合并成一条，
// 保留重要度高的；类型不同不合并；相似度不足不合并。
func TestMergeDuplicates(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	// 同类型（偏好）高相似度：保留重要度高的 a（0.8）
	vecA := Vector{1, 0, 0}
	a := testMemory(testID(301), TypePreference, "回答先给结论", vecA)
	a.Importance = 0.8
	b := testMemory(testID(302), TypePreference, "回答要先给结论再展开", Vector{0.999, 0.05, 0})
	b.Importance = 0.6
	// 同向量但类型不同：不合并
	c := testMemory(testID(303), TypeProfile, "偏好先给结论的表达", Vector{1, 0, 0})
	c.Importance = 0.1
	// 同类型低相似度：不合并
	d := testMemory(testID(304), TypePreference, "喜欢简洁", Vector{0, 1, 0})

	for _, m := range []Memory{a, b, c, d} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.RunDailyTidy(context.Background())

	if st.mustGet(testID(302)) != nil {
		t.Fatal("重要度低的重复项应被删除")
	}
	kept := st.mustGet(testID(301))
	if kept == nil {
		t.Fatal("重要度高的应保留")
	}
	if kept.MentionCount != 2 {
		t.Fatalf("保留项应并入提到次数，got %d", kept.MentionCount)
	}
	if st.mustGet(testID(303)) == nil || st.mustGet(testID(304)) == nil {
		t.Fatal("类型不同或相似度不足的不应合并")
	}
}

// TestMergeClusterOfThree 三条互相相似的同类记忆合并成一条（P2-B3）：
// 置顶的优先保留（即使重要度最低），提到次数并入。
func TestMergeClusterOfThree(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	base := vec1024(1)
	mk := func(id string, imp float32, mentions int, pinned bool) Memory {
		m := testMemory(id, TypePreference, "回答先给结论变体", Vector(base))
		m.Importance = imp
		m.MentionCount = mentions
		m.Pinned = pinned
		return m
	}
	// 三条内容不同（哈希不同，不撞唯一约束）但语义几乎相同（向量两两相似度 ≥0.96）
	a := mk(testID(351), 0.8, 1, false)
	a.Content = "回答先给结论"
	a.ContentHash = ContentHash(a.Content)
	b := mk(testID(352), 0.3, 2, true) // 置顶：必须保留
	b.Content = "回答要先给结论再展开"
	b.ContentHash = ContentHash(b.Content)
	b.Embedding = vec1024(1, 0.01)
	c := mk(testID(353), 0.7, 3, false)
	c.Content = "回答应该先给结论再展开讲"
	c.ContentHash = ContentHash(c.Content)
	c.Embedding = vec1024(0.999, 0.02)
	for _, m := range []Memory{a, b, c} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.RunDailyTidy(context.Background())

	kept := st.mustGet(testID(352))
	if kept == nil {
		t.Fatalf("置顶的应保留，got %+v", st.mustGet(testID(352)))
	}
	if st.mustGet(testID(351)) != nil || st.mustGet(testID(353)) != nil {
		t.Fatal("簇里其余两条应被删除")
	}
	if kept.MentionCount != 6 {
		t.Fatalf("提到次数应并入保留项（1+2+3），got %d", kept.MentionCount)
	}
}

// TestArchiveStale 归档口径：进行中的事 90 天未提及、事件创建超 30 天。
func TestArchiveStale(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	ongoingStale := testMemory(testID(311), TypeOngoing, "在学法语", nil) // 91 天未提及
	t91 := fixedTime.Add(-91 * 24 * time.Hour)
	ongoingStale.LastMentionedAt = &t91
	ongoingFresh := testMemory(testID(312), TypeOngoing, "在做毕业设计", nil) // 80 天未提及
	t80 := fixedTime.Add(-80 * 24 * time.Hour)
	ongoingFresh.LastMentionedAt = &t80
	ongoingPinned := testMemory(testID(315), TypeOngoing, "置顶的在做的事", nil) // 置顶：不归档（P1-A4）
	ongoingPinned.Pinned = true
	ongoingPinned.LastMentionedAt = &t91
	ongoingExplicit := testMemory(testID(316), TypeOngoing, "明确要求记的事", nil) // 明确要求：不归档
	ongoingExplicit.Explicit = true
	ongoingExplicit.LastMentionedAt = &t91
	eventStale := testMemory(testID(313), TypeEvent, "提交了论文", nil) // 事件不自动归档（P1-A4）
	eventStale.CreatedAt = fixedTime.Add(-400 * 24 * time.Hour)

	for _, m := range []Memory{ongoingStale, ongoingFresh, ongoingPinned, ongoingExplicit, eventStale} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.RunDailyTidy(context.Background())

	if m := st.mustGet(testID(311)); m == nil || m.Status != StatusArchived {
		t.Fatalf("90 天未提及的进行中的事应归档，got %+v", st.mustGet(testID(311)))
	}
	if m := st.mustGet(testID(312)); m == nil || m.Status != StatusActive {
		t.Fatal("80 天未提及的进行中的事不应归档")
	}
	if m := st.mustGet(testID(315)); m == nil || m.Status != StatusActive {
		t.Fatal("置顶的进行中的事不应被归档")
	}
	if m := st.mustGet(testID(316)); m == nil || m.Status != StatusActive {
		t.Fatal("明确要求保存的进行中的事不应被归档")
	}
	if m := st.mustGet(testID(313)); m == nil || m.Status != StatusActive {
		t.Fatal("事件类不自动归档，只靠召回时衰减淡出")
	}
}

// TestDeleteExpiredArchived 归档满 30 天删除，未满保留。
func TestDeleteExpiredArchived(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	expired := testMemory(testID(321), TypeOngoing, "旧项目", nil)
	t31 := fixedTime.Add(-31 * 24 * time.Hour)
	expired.Status = StatusArchived
	expired.ArchivedAt = &t31
	kept := testMemory(testID(322), TypeOngoing, "新归档", nil)
	t10 := fixedTime.Add(-10 * 24 * time.Hour)
	kept.Status = StatusArchived
	kept.ArchivedAt = &t10
	keptPinned := testMemory(testID(323), TypeOngoing, "置顶的旧归档", nil) // 置顶：不删（P1-A4）
	keptPinned.Status = StatusArchived
	keptPinned.ArchivedAt = &t31
	keptPinned.Pinned = true
	keptExplicit := testMemory(testID(324), TypeOngoing, "明确要求的旧归档", nil) // 明确要求：不删
	keptExplicit.Status = StatusArchived
	keptExplicit.ArchivedAt = &t31
	keptExplicit.Explicit = true

	for _, m := range []Memory{expired, kept, keptPinned, keptExplicit} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.RunDailyTidy(context.Background())

	if st.mustGet(testID(321)) != nil {
		t.Fatal("归档满 30 天应删除")
	}
	if st.mustGet(testID(322)) == nil {
		t.Fatal("归档未满 30 天应保留")
	}
	if st.mustGet(testID(323)) == nil || st.mustGet(testID(324)) == nil {
		t.Fatal("置顶与明确要求保存的归档不应被物理删除")
	}
}

// TestRunClaimPass 领取任务：候选逐个发布；发布失败按失败结束。
func TestRunClaimPass(t *testing.T) {
	chat := &fakeChat{candidates: []ExtractionCandidate{
		{ConversationID: testID(401), UserID: testUserID, UntilMessageID: testID(402)},
		{ConversationID: testID(403), UserID: testUserID, UntilMessageID: testID(404)},
	}}
	mq := &fakeMQ{}
	svc := NewService(newFakeStore(), chat, nil, mq, nil, nopLogger())
	if err := svc.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("领取任务应成功: %v", err)
	}
	mq.mu.Lock()
	published := len(mq.published)
	mq.mu.Unlock()
	if published != 2 {
		t.Fatalf("应发布 2 条抽取任务，got %d", published)
	}
	// 消息体形状与对话模块约定的 JSON 一致
	if string(mq.published[0]) != `{"conversation_id":"`+testID(401)+`","user_id":"`+testUserID+`","until_message_id":"`+testID(402)+`"}` {
		t.Fatalf("消息体形状不对: %s", mq.published[0])
	}
	chat.mu.Lock()
	if len(chat.finished) != 0 {
		t.Fatalf("全部发布成功不应有失败结束，got %+v", chat.finished)
	}
	chat.mu.Unlock()

	// 第二个候选发布失败 → 该候选按失败结束，第一个不受影响
	chat2 := &fakeChat{candidates: []ExtractionCandidate{
		{ConversationID: testID(411), UserID: testUserID, UntilMessageID: testID(412)},
		{ConversationID: testID(413), UserID: testUserID, UntilMessageID: testID(414)},
	}}
	mq2 := &fakeMQ{failAt: 2}
	svc2 := NewService(newFakeStore(), chat2, nil, mq2, nil, nopLogger())
	if err := svc2.RunClaimPass(context.Background()); err != nil {
		t.Fatalf("单个候选发布失败不应让整轮失败: %v", err)
	}
	chat2.mu.Lock()
	defer chat2.mu.Unlock()
	// P2-B10：发布失败不再按失败结束（不消耗失败上限）；假网关没有
	// 「不计失败释放」能力，保留在途标记等下一轮/卡住清理兜底。
	if len(chat2.finished) != 0 {
		t.Fatalf("发布失败不应按失败结束，got %+v", chat2.finished)
	}
	mq2.mu.Lock()
	published2 := len(mq2.published)
	mq2.mu.Unlock()
	if published2 != 1 {
		t.Fatalf("失败的发布之后的候选应退避中止本轮，已发布 %d 条", published2)
	}
}

// TestReleaseStuckSkipped 对话模块未提供可选清理能力时，整理照常完成。
func TestReleaseStuckSkipped(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, &fakeChat{}, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	if err := svc.RunDailyTidy(context.Background()); err != nil {
		t.Fatalf("未接线清理能力时整理不应报错: %v", err)
	}
}

// TestRunClaimPassNoGateway 网关未接线时领取任务报错（不静默空转）。
func TestRunClaimPassNoGateway(t *testing.T) {
	svc := NewService(newFakeStore(), nil, nil, nil, nil, nopLogger())
	if err := svc.RunClaimPass(context.Background()); err == nil {
		t.Fatal("对话网关未接线应报错")
	}
	svc2 := NewService(newFakeStore(), &fakeChat{}, nil, nil, nil, nopLogger())
	if err := svc2.RunClaimPass(context.Background()); err == nil {
		t.Fatal("队列发布器未接线应报错")
	}
}
