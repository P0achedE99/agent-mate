package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

// fixedTime 是测试统一的「现在」。
var fixedTime = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// decay 测试用记忆构造器。
func testMemory(id, typ, content string, emb Vector) Memory {
	now := fixedTime
	return Memory{
		ID:           id,
		UserID:       testUserID,
		Type:         typ,
		Content:      content,
		ContentHash:  ContentHash(content),
		Embedding:    emb,
		Importance:   0.5,
		Confidence:   0.9,
		MentionCount: 1,
		Status:       StatusActive,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
}

// TestDecayFactor 类型化时间衰减：画像与偏好不衰减；进行中的事半衰期
// 45 天；事件半衰期 7 天。
func TestDecayFactor(t *testing.T) {
	// 画像/偏好：过去一年也不衰减
	old := testMemory(testID(2), TypeProfile, "职业是程序员", nil)
	old.UpdatedAt = fixedTime.Add(-365 * 24 * time.Hour)
	if got := decayFactor(old, fixedTime); got != 1 {
		t.Fatalf("画像不应衰减，got %v", got)
	}

	// 进行中的事：最近提及恰好在半衰期前 → 衰减到约 0.5
	ongoing := testMemory(testID(3), TypeOngoing, "在学日语", nil)
	t45 := fixedTime.Add(-45 * 24 * time.Hour)
	ongoing.LastMentionedAt = &t45
	if got := decayFactor(ongoing, fixedTime); got < 0.49 || got > 0.51 {
		t.Fatalf("进行中的事 45 天应衰减到约 0.5，got %v", got)
	}

	// 事件：创建 7 天前 → 约 0.5；创建 14 天前 → 约 0.25
	event := testMemory(testID(4), TypeEvent, "提交了论文", nil)
	event.CreatedAt = fixedTime.Add(-7 * 24 * time.Hour)
	if got := decayFactor(event, fixedTime); got < 0.49 || got > 0.51 {
		t.Fatalf("事件 7 天应衰减到约 0.5，got %v", got)
	}
	event2 := testMemory(testID(5), TypeEvent, "提交了论文", nil)
	event2.CreatedAt = fixedTime.Add(-14 * 24 * time.Hour)
	if got := decayFactor(event2, fixedTime); got < 0.24 || got > 0.26 {
		t.Fatalf("事件 14 天应衰减到约 0.25，got %v", got)
	}
}

// TestTrimRecalled 裁剪：置顶优先、条数上限、字符预算。
func TestTrimRecalled(t *testing.T) {
	mk := func(id, content string, score float64, pinned bool) recallCandidate {
		m := testMemory(id, TypePreference, content, nil)
		return recallCandidate{memory: m, relevance: score, score: score, pinned: pinned}
	}
	// 甲乙丙各 300 字符；丁 10 字符置顶；戊 400 字符分数最高。
	// 顺序应为：置顶丁 → 戊(0.95) → 甲(0.9)，预算 600：
	// 丁 10 + 戊 400 = 410，甲 300 放不下（710 > 600），乙丙同理 → 共 2 条。
	cands := []recallCandidate{
		mk(testID(11), strings.Repeat("甲", 300), 0.9, false),
		mk(testID(12), strings.Repeat("乙", 300), 0.8, false),
		mk(testID(13), strings.Repeat("丙", 300), 0.7, false),
		mk(testID(14), "丁（置顶，过阈值）", 0.35, true),
		mk(testID(15), strings.Repeat("戊", 400), 0.95, false),
	}
	got, ids := trimRecalled(cands, 3, 600)
	// 置顶丁在前；丁 10 字 + 戊 400 字 = 410，剩余 190 不足 300 → 甲被截断
	// 到 190 字放进第三条（P2-B4：放不下就截断计入预算）
	if len(got) != 3 {
		t.Fatalf("置顶+预算内截断应有 3 条，got %d：%v", len(got), ids)
	}
	if ids[0] != testID(14) || ids[1] != testID(15) {
		t.Fatalf("置顶的丁应排第一、高分戊第二，got %v", ids)
	}
	if got[2].ID != testID(11) || got[2].Content != strings.Repeat("甲", 191) {
		t.Fatalf("甲应被截断到剩余预算 191 字，got %d 字", len([]rune(got[2].Content)))
	}

	// 条数上限：5 条短记忆、limit=2 → 只取 2 条，且按分数排序
	cands = []recallCandidate{
		mk(testID(21), "一", 0.5, false),
		mk(testID(22), "二", 0.9, false),
		mk(testID(23), "三", 0.3, false),
		mk(testID(24), "四", 0.8, false),
		mk(testID(25), "五", 0.1, false), // 低于阈值被过滤（P2-B4）
	}
	got, ids = trimRecalled(cands, 2, 600)
	if len(got) != 2 || ids[0] != testID(22) || ids[1] != testID(24) {
		t.Fatalf("条数上限与分数排序不符，got %v", ids)
	}
	for _, r := range got {
		if r.ID == testID(25) {
			t.Fatal("低于相关度阈值的不应入选")
		}
	}

	// 超预算的候选被跳过后，更短的仍能入选（不因一条超长而截断全部）
	cands = []recallCandidate{
		mk(testID(31), strings.Repeat("长", 500), 0.9, false),
		mk(testID(32), "短", 0.35, false),
	}
	got, _ = trimRecalled(cands, 5, 600)
	if len(got) != 2 || got[0].ID != testID(31) || got[1].ID != testID(32) {
		t.Fatalf("预算内应尽量多带，got %d", len(got))
	}
}

// TestRecallFlow 召回编排：禁用返回空、无模型网关报错、正常路径走
// 向量→近邻→重排→打分，被用到的记忆异步刷新最近使用时间。
func TestRecallFlow(t *testing.T) {
	m1 := testMemory(testID(21), TypeProfile, "职业是程序员", vec1024(1))
	m1.Importance = 0.8
	m2 := testMemory(testID(22), TypeOngoing, "在学日语", vec1024(0.9, 0.1))
	m2.Importance = 0.6
	st := newFakeStore()
	_ = st.Create(context.Background(), &m1)
	_ = st.Create(context.Background(), &m2)

	fixed := fixedTime
	// 重排序给「在学日语」更高的相关度：最终排序应跟重排分数走，
	// 而不是向量相似度（证明相关度确实来自重排序，P2-B4 的对照）。
	models := &fakeModels{
		embed:  &fakeEmbedder{fixed: map[string]Vector{"现在的职业是什么\n工作": vec1024(1, 0.05)}},
		rerank: &fakeRerankerOrder{scores: []float64{0.42, 0.95}},
	}
	svc := NewService(st, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixed }

	// 正常路径
	got, err := svc.Recall(context.Background(), testUserID, "", "现在的职业是什么", "工作", 5)
	if err != nil {
		t.Fatalf("Recall 失败: %v", err)
	}
	if len(got) != 2 || got[0].ID != m2.ID || got[1].ID != m1.ID {
		t.Fatalf("排序应按重排分数（在学日语在前），got %+v", got)
	}

	// 等异步刷新：最近使用时间被写入
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fresh := st.mustGet(m1.ID); fresh != nil && fresh.LastUsedAt != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if fresh := st.mustGet(m1.ID); fresh == nil || fresh.LastUsedAt == nil {
		t.Fatal("被用到的记忆应异步刷新最近使用时间")
	}

	// 关闭总开关 → 空结果、无错误
	_ = st.UpsertSettings(context.Background(), testUserID, false)
	got, err = svc.Recall(context.Background(), testUserID, "", "现在的职业是什么", "", 5)
	if err != nil {
		t.Fatalf("关闭开关不应报错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("关闭开关应返回空，got %d", len(got))
	}
	_ = st.UpsertSettings(context.Background(), testUserID, true)

	// 无模型网关 → 返回空（「不适用」不报错，P2 新口径）
	svcNoModels := NewService(st, nil, nil, nil, nil, nopLogger())
	svcNoModels.now = func() time.Time { return fixed }
	gotNoModels, err := svcNoModels.Recall(context.Background(), testUserID, "", "职业", "", 5)
	if err != nil || len(gotNoModels) != 0 {
		t.Fatalf("无模型网关应返回空，err=%v got=%d", err, len(gotNoModels))
	}

	// 向量渠道不可用（404/未找到）→ 返回空
	svcNoEmbed := NewService(st, nil, &fakeModels{embedErr: notFoundErr}, nil, nil, nopLogger())
	svcNoEmbed.now = func() time.Time { return fixed }
	gotNoEmbed, err := svcNoEmbed.Recall(context.Background(), testUserID, "", "职业", "", 5)
	if err != nil || len(gotNoEmbed) != 0 {
		t.Fatalf("无向量渠道应返回空，err=%v got=%d", err, len(gotNoEmbed))
	}

	// 读取别人的记忆 → 空（按用户过滤）
	got, err = svc.Recall(context.Background(), testOtherID, "", "职业", "", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("别人的用户应召回为空，err=%v got=%d", err, len(got))
	}
}

// TestRecallRerankFailureFallback 重排序渠道调用失败：相关度退回向量
// 相似度，整轮召回不失败（P2-B4）。
func TestRecallRerankFailureFallback(t *testing.T) {
	m1 := testMemory(testID(41), TypeProfile, "职业是程序员", vec1024(1))
	m1.Importance = 0.8
	m2 := testMemory(testID(42), TypeOngoing, "在学日语", vec1024(0.9, 0.1))
	m2.Importance = 0.6
	st := newFakeStore()
	_ = st.Create(context.Background(), &m1)
	_ = st.Create(context.Background(), &m2)
	models := &fakeModels{
		embed:  &fakeEmbedder{fixed: map[string]Vector{"现在的职业是什么": vec1024(1, 0.05)}},
		rerank: &fakeRerankerErr{},
	}
	svc := NewService(st, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	got, err := svc.Recall(context.Background(), testUserID, "", "现在的职业是什么", "", 5)
	if err != nil {
		t.Fatalf("重排失败时召回不应失败: %v", err)
	}
	if len(got) == 0 || got[0].ID != m1.ID {
		t.Fatalf("应退回向量相似度并召回最接近的画像，got %+v", got)
	}
	if !got[0].Sensitive == false && got[0].Sensitive {
		t.Fatalf("非敏感记忆的 Sensitive 应为假：%+v", got[0])
	}
}

// TestRecallEmptySemantics 「不可用或不适用」一律返回空且不取向量、
// 不重排；只有存储故障才返回错误（P2 新口径）。
func TestRecallEmptySemantics(t *testing.T) {
	embed := &fakeEmbedder{}
	rerank := &fakeReranker{}

	// 1) 用户没有任何生效中的记忆：不取向量、不重排
	st := newFakeStore()
	models := &fakeModels{embed: embed, rerank: rerank}
	svc := NewService(st, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	got, err := svc.Recall(context.Background(), testUserID, "", "职业", "", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("无记忆应返回空，err=%v got=%d", err, len(got))
	}
	if embed.calls != 0 || rerank.calls != 0 {
		t.Fatalf("无记忆不应调向量(%d)与重排(%d)", embed.calls, rerank.calls)
	}

	// 2) 有记忆但没有向量渠道：返回空
	m := testMemory(testID(61), TypeProfile, "职业是程序员", vec1024(1))
	_ = st.Create(context.Background(), &m)
	modelsNoEmbed := &fakeModels{embedErr: notFoundErr, rerank: rerank}
	svc2 := NewService(st, nil, modelsNoEmbed, nil, nil, nopLogger())
	svc2.now = func() time.Time { return fixedTime }
	got, err = svc2.Recall(context.Background(), testUserID, "", "职业", "", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("无向量渠道应返回空，err=%v got=%d", err, len(got))
	}
	if rerank.calls != 0 {
		t.Fatalf("无向量渠道不应调重排(%d)", rerank.calls)
	}

	// 3) 有记忆有渠道但全都没有向量（候选为空）：返回空，不调重排
	st3 := newFakeStore()
	m2 := testMemory(testID(62), TypeOngoing, "在学日语", nil)
	_ = st3.Create(context.Background(), &m2)
	svc3 := NewService(st3, nil, &fakeModels{embed: embed, rerank: rerank}, nil, nil, nopLogger())
	svc3.now = func() time.Time { return fixedTime }
	got, err = svc3.Recall(context.Background(), testUserID, "", "在学什么", "", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("无向量候选应返回空，err=%v got=%d", err, len(got))
	}
	if rerank.calls != 0 {
		t.Fatalf("候选为空不应调重排(%d)", rerank.calls)
	}

	// 4) 存储故障：返回错误（真故障）
	m3 := testMemory(testID(63), TypeProfile, "职业是程序员", vec1024(1))
	_ = st3.Create(context.Background(), &m3)
	st3.failNearest = true
	modelsOK := &fakeModels{embed: &fakeEmbedder{fixed: map[string]Vector{"在学什么": vec1024(1)}}, rerank: rerank}
	svc3.models = modelsOK
	if _, err = svc3.Recall(context.Background(), testUserID, "", "在学什么", "", 5); err == nil {
		t.Fatal("存储故障应返回错误")
	}
}

// TestRecallDisabledByDefault 无设置行按开启处理。
func TestRecallDisabledByDefault(t *testing.T) {
	m1 := testMemory(testID(23), TypeProfile, "职业是程序员", vec1024(1))
	st := newFakeStore()
	_ = st.Create(context.Background(), &m1)
	models := &fakeModels{embed: &fakeEmbedder{}, rerank: &fakeReranker{}}
	svc := NewService(st, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	got, err := svc.Recall(context.Background(), testUserID, "", "职业", "", 5)
	if err != nil || len(got) == 0 {
		t.Fatalf("默认开启应召回，err=%v got=%d", err, len(got))
	}
}
