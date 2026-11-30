package memory

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// 第二轮复审修复的单元回归（假仓储；真库回归见 integration_test.go）：
// P1-1 更新保护、P1-2 哈希冲突降级、P2-1 退避期跳过、P2-4 整理游标、
// P2-5 合并保留手动编辑、P2-7 向量分批、决定 21 清空丢弃、logReject 审计。

// TestExtractUpdateProtectedMemorySkipped P1-1：置顶、明确要求或手动编辑
// 过的记忆不被模型的 update 覆盖（update 即使带合法依据也要跳过）。
func TestExtractUpdateProtectedMemorySkipped(t *testing.T) {
	for _, flag := range []string{"pinned", "explicit", "manually_edited"} {
		t.Run(flag, func(t *testing.T) {
			existing := testMemory(testID(231), TypePreference, "回答要简短", nil)
			switch flag {
			case "pinned":
				existing.Pinned = true
			case "explicit":
				existing.Explicit = true
			case "manually_edited":
				existing.ManuallyEdited = true
			}
			svc, st, chat, _ := newExtractFixture(presetOutput(t, extractOutput{
				Update: []extractUpdate{{
					ID:        testID(231),
					Content:   "用户希望回答尽量长而完整",
					Evidence:  "请记住：我在学日语，回答先给结论",
					MessageID: testID(101),
				}},
			}))
			if err := st.Create(context.Background(), &existing); err != nil {
				t.Fatal(err)
			}
			body := `{"conversation_id":"` + testConvID + `","user_id":"` + testUserID + `","until_message_id":"` + testID(500) + `"}`
			if err := svc.HandleExtractTask(context.Background(), []byte(body)); err != nil {
				t.Fatalf("受保护记忆的更新应跳过而不是让任务失败: %v", err)
			}
			m := st.mustGet(testID(231))
			if m == nil || m.Content != "回答要简短" {
				t.Fatalf("受保护的记忆不应被改写，got %+v", m)
			}
			chat.mu.Lock()
			defer chat.mu.Unlock()
			if len(chat.finished) != 1 || !chat.finished[0].ok {
				t.Fatalf("任务应成功结束，got %+v", chat.finished)
			}
		})
	}
}

// TestExtractUpdateRequiresEvidence P1-1 的另一半：没有原文依据的 update
// 一律丢弃（用户消息里粘贴的网页内容不能驱动改写）。
func TestExtractUpdateRequiresEvidence(t *testing.T) {
	existing := testMemory(testID(232), TypePreference, "回答要简短", nil)
	svc, st, chat, _ := newExtractFixture(presetOutput(t, extractOutput{
		Update: []extractUpdate{
			{ID: testID(232), Content: "回答要尽量长"},                                            // 无依据
			{ID: testID(232), Content: "回答要更简短", Evidence: "依据对不上", MessageID: testID(103)}, // 依据不在那条消息里
		},
	}))
	if err := st.Create(context.Background(), &existing); err != nil {
		t.Fatal(err)
	}
	body := `{"conversation_id":"` + testConvID + `","user_id":"` + testUserID + `","until_message_id":"` + testID(500) + `"}`
	if err := svc.HandleExtractTask(context.Background(), []byte(body)); err != nil {
		t.Fatalf("无依据的更新应丢弃而不是失败: %v", err)
	}
	if m := st.mustGet(testID(232)); m == nil || m.Content != "回答要简短" {
		t.Fatalf("无依据的更新不应落库，got %+v", m)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("任务应成功结束，got %+v", chat.finished)
	}
}

// TestExtractUpdateHashConflictKeepsBatch P1-2：模型的 update 把记忆 A 改成
// 与 B 相同的正文时，冲突项被丢弃，同批合法的 add 照常落库，任务成功。
func TestExtractUpdateHashConflictKeepsBatch(t *testing.T) {
	// B 的正文与 update 给 A 的新正文相同（规范化后）
	existingA := testMemory(testID(241), TypePreference, "回答要简短", nil)
	existingB := testMemory(testID(242), TypePreference, "回答要先给结论再展开", nil)
	msgID := testID(101)
	svc, st, chat, _ := newExtractFixture(presetOutput(t, extractOutput{
		Update: []extractUpdate{{
			ID: testID(241), Content: "回答要先给结论再展开",
			Evidence: "请记住：我在学日语，回答先给结论", MessageID: msgID,
		}},
		Add: []extractAdd{{
			Type: TypeProfile, Content: "职业是前端工程师", Evidence: "请记住：我在学日语",
			MessageID: msgID, Confidence: 0.9,
		}},
	}))
	for _, m := range []Memory{existingA, existingB} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"conversation_id":"` + testConvID + `","user_id":"` + testUserID + `","until_message_id":"` + testID(500) + `"}`
	if err := svc.HandleExtractTask(context.Background(), []byte(body)); err != nil {
		t.Fatalf("哈希冲突应降级为跳过该项，不让整批失败: %v", err)
	}
	if m := st.mustGet(testID(241)); m == nil || m.Content != "回答要简短" {
		t.Fatalf("冲突的 update 不应改写 A，got %+v", m)
	}
	if st.mustGet(testID(242)) == nil {
		t.Fatal("B 应原样保留")
	}
	if st.mustCount() != 3 {
		t.Fatalf("同批的 add 应照常落库（共 3 条），got %d", st.mustCount())
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("任务应成功结束，got %+v", chat.finished)
	}
}

// TestExtractClearDiscardsClaimedBatch 决定 21：清空之前已经领取的任务
// 直接丢弃（清空时间晚于领取时间、早于处理时间——修复前按处理时间比，
// 这批会被写回）。
func TestExtractClearDiscardsClaimedBatch(t *testing.T) {
	claimedAt := fixedTime.Add(-time.Hour)        // 领取于 1 小时前
	clearedAt := fixedTime.Add(-30 * time.Minute) // 清空发生在领取之后
	msgID := testID(101)
	svc, st, chat, model := newExtractFixture(presetOutput(t, extractOutput{
		Add: []extractAdd{{
			Type: TypeOngoing, Content: "2026年11月起在学日语", Evidence: "我在学日语",
			MessageID: msgID, Confidence: 0.9,
		}},
	}))
	svc.now = func() time.Time { return fixedTime } // 处理时刻在清空之后
	chat.claimedAt = claimedAt
	st.mu.Lock()
	st.settings[testUserID] = &MemorySettings{UserID: testUserID, Enabled: true, ClearedAt: &clearedAt}
	st.mu.Unlock()
	body := `{"conversation_id":"` + testConvID + `","user_id":"` + testUserID + `","until_message_id":"` + testID(500) + `"}`
	if err := svc.HandleExtractTask(context.Background(), []byte(body)); err != nil {
		t.Fatalf("清空后到达的旧任务应按丢弃处理: %v", err)
	}
	if st.mustCount() != 0 {
		t.Fatalf("清空之前的消息不应被重新抽取，落库 %d 条", st.mustCount())
	}
	model.mu.Lock()
	calls := len(model.prompts)
	model.mu.Unlock()
	if calls != 1 {
		t.Fatalf("模型应被调用一次（丢弃发生在整合阶段），got %d", calls)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("丢弃按成功结束（推进水位，不再重试），got %+v", chat.finished)
	}
}

// TestExtractBackoffRedeliverySkipsModel P2-1 附带第一点：数据库退避期内
// 重投的任务不调模型，释放回领取循环，不计失败。
func TestExtractBackoffRedeliverySkipsModel(t *testing.T) {
	until := testID(500)
	svc, st, chat, model := newExtractFixture(`{"add":[]}`)
	chat.scheduled = until
	chat.nextAttempt = fixedTime.Add(5 * time.Minute) // 退避未到期
	chat.claimedAt = fixedTime.Add(-time.Minute)
	body := `{"conversation_id":"` + testConvID + `","user_id":"` + testUserID + `","until_message_id":"` + until + `"}`
	if err := svc.HandleExtractTask(context.Background(), []byte(body)); err != nil {
		t.Fatalf("退避期内的重投应安静跳过: %v", err)
	}
	model.mu.Lock()
	calls := len(model.prompts)
	model.mu.Unlock()
	if calls != 0 {
		t.Fatalf("退避期内不应调模型，调了 %d 次", calls)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.released) != 1 {
		t.Fatalf("应释放一次等退避到期后再领取，got %+v", chat.released)
	}
	if len(chat.finished) != 0 {
		t.Fatalf("不应记失败，got %+v", chat.finished)
	}
	_ = st
}

// recordingEmbedder 记录每次调用的批量大小；limit 超 0 时超限直接报错
// （P2-7：模拟渠道的批量上限）。
type recordingEmbedder struct {
	mu    sync.Mutex
	sizes []int
}

func (e *recordingEmbedder) Embed(_ context.Context, _ string, input []string) ([][]float32, *llmtypes.Usage, error) {
	e.mu.Lock()
	e.sizes = append(e.sizes, len(input))
	e.mu.Unlock()
	out := make([][]float32, 0, len(input))
	for range input {
		out = append(out, vec1024(1))
	}
	return out, &llmtypes.Usage{TotalTokens: 1}, nil
}

func (e *recordingEmbedder) callSizes() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]int(nil), e.sizes...)
}

// failingEmbedder 永远失败（回填失败日志带原因的断言用）。
type failingEmbedder struct{}

func (failingEmbedder) Embed(context.Context, string, []string) ([][]float32, *llmtypes.Usage, error) {
	return nil, nil, errBackfillInjected
}

var errBackfillInjected = errInternalStub("注入的向量回填失败")

type errInternalStub string

func (e errInternalStub) Error() string { return string(e) }

// TestBackfillEmbeddingsBatches P2-7：回填按 32 条分批，每批独立写回。
func TestBackfillEmbeddingsBatches(t *testing.T) {
	st := newFakeStore()
	emb := &recordingEmbedder{}
	svc := NewService(st, nil, &fakeModels{embed: emb}, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	userID := idgen.NewID()
	for i := 0; i < 40; i++ {
		m := testMemory(testID(600+i), TypeOngoing, "在学方言"+string(rune('a'+i%26))+string(rune(i)), nil)
		m.UserID = userID
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.backfillEmbeddings(context.Background())
	if got := emb.callSizes(); len(got) != 2 || got[0] != 32 || got[1] != 8 {
		t.Fatalf("应按 32+8 两批调用，got %v", got)
	}
	var withEmb int
	st.mu.Lock()
	for _, m := range st.memories {
		if len(m.Embedding) > 0 {
			withEmb++
		}
	}
	st.mu.Unlock()
	if withEmb != 40 {
		t.Fatalf("40 条都应回填到向量，got %d", withEmb)
	}
}

// TestBackfillEmbeddingsFailureLogsReason P2-7：调用失败时日志带原因。
func TestBackfillEmbeddingsFailureLogsReason(t *testing.T) {
	st := newFakeStore()
	buf := &bytes.Buffer{}
	logger := zerolog.New(buf)
	svc := NewService(st, nil, &fakeModels{embed: failingEmbedder{}}, nil, nil, logger)
	svc.now = func() time.Time { return fixedTime }
	userID := idgen.NewID()
	m := testMemory(testID(650), TypeOngoing, "在学手语", nil)
	m.UserID = userID
	if err := st.Create(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	svc.backfillEmbeddings(context.Background())
	if !strings.Contains(buf.String(), "向量回填调用失败") || !strings.Contains(buf.String(), "注入的向量回填失败") {
		t.Fatalf("失败日志应带原因: %s", buf.String())
	}
}

// TestTidyMergesKeepManuallyEdited P2-5：合并时优先保留手动编辑的那条，
// 删掉的是自动抽取的近似文本。
func TestTidyMergesKeepManuallyEdited(t *testing.T) {
	st := newFakeStore()
	svc := NewService(st, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	manual := testMemory(testID(701), TypePreference, "回答要先给结论再展开", vec1024(1))
	manual.ManuallyEdited = true
	manual.Importance = 0.5 // 重要度更低、更新时间更早，仍应保留
	auto := testMemory(testID(702), TypePreference, "回答先给结论再给细节", vec1024(1, 0.01))
	auto.Importance = 0.9
	auto.UpdatedAt = fixedTime.Add(time.Hour)
	for _, m := range []Memory{manual, auto} {
		if err := st.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	svc.RunDailyTidy(context.Background())
	kept := st.mustGet(testID(701))
	if kept == nil || kept.Content != "回答要先给结论再展开" {
		t.Fatalf("手动编辑的应保留原文，got %+v", st.mustGet(testID(701)))
	}
	if st.mustGet(testID(702)) != nil {
		t.Fatal("自动抽取的近似文本应被删除")
	}
}

// TestPickMergePairPriority P2-5 的优先级：置顶 > 手动编辑 > 明确要求 >
// 重要度 > 更新时间。
func TestPickMergePairPriority(t *testing.T) {
	mk := func(pinned, manual, explicit bool, imp float32) Memory {
		m := testMemory(testID(1), TypePreference, "内容", vec1024(1))
		m.Pinned, m.ManuallyEdited, m.Explicit, m.Importance = pinned, manual, explicit, imp
		return m
	}
	// 手动编辑压过重要度更高的
	keep, _ := pickMergePair(mk(false, true, false, 0.4), mk(false, false, false, 0.9))
	if !keep.ManuallyEdited {
		t.Fatal("手动编辑的应优先保留")
	}
	// 明确要求压过重要度更高的
	keep, _ = pickMergePair(mk(false, false, true, 0.4), mk(false, false, false, 0.9))
	if !keep.Explicit {
		t.Fatal("明确要求的应优先保留")
	}
	// 置顶仍然最高
	keep, _ = pickMergePair(mk(false, true, true, 0.4), mk(true, false, false, 0.9))
	if !keep.Pinned {
		t.Fatal("置顶的应优先保留")
	}
}

// TestTidyUserCursorResume P2-4：用户枚举按键集游标翻页（游标排他：表示
// 「该用户及之前都已处理」），任务中断后下一轮从游标续跑不重不漏；扫完
// 一轮游标复位。
func TestTidyUserCursorResume(t *testing.T) {
	oldSize := tidyPageSize
	tidyPageSize = 2
	t.Cleanup(func() { tidyPageSize = oldSize })

	st := newFakeStore()
	kv := newFakeKV()
	svc := NewService(st, nil, nil, nil, kv, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	// 五个用户，每个两条语义相同的生效记忆（都该被合并成一条）
	users := make([]string, 0, 5)
	for i := 0; i < 5; i++ {
		uid := idgen.NewID()
		users = append(users, uid)
		a := testMemory(testID(710+i*2), TypePreference, "回答先给结论", vec1024(1))
		a.UserID = uid
		b := testMemory(testID(711+i*2), TypePreference, "回答要先给结论再展开", vec1024(1, 0.01))
		b.UserID = uid
		for _, m := range []Memory{a, b} {
			if err := st.Create(context.Background(), &m); err != nil {
				t.Fatal(err)
			}
		}
	}
	sortStrings(users)

	// 预置游标到第 2 个用户（模拟上一轮在它之后中断）：这一轮从它之后接着
	// 处理，它本身与它之前的用户不动
	kv.store[tidyCursorKey+"merge"] = users[1]
	svc.mergeDuplicates(context.Background(), fixedTime)

	countOf := func(uid string) int {
		st.mu.Lock()
		defer st.mu.Unlock()
		n := 0
		for _, m := range st.memories {
			if m.UserID == uid {
				n++
			}
		}
		return n
	}
	for i := 0; i <= 1; i++ {
		if n := countOf(users[i]); n != 2 {
			t.Fatalf("游标之前的用户本轮不应被处理，用户 %d 剩 %d 条", i, n)
		}
	}
	for i := 2; i < 5; i++ {
		if n := countOf(users[i]); n != 1 {
			t.Fatalf("游标之后的用户应被合并，用户 %d 剩 %d 条", i, n)
		}
	}
	// 最后不满一页 → 一轮结束，游标复位
	if _, ok := kv.store[tidyCursorKey+"merge"]; ok {
		t.Fatalf("扫完一轮游标应复位，got %q", kv.store[tidyCursorKey+"merge"])
	}

	// 中断续跑的另一种形态：游标推进确实按页写入（历史按序含第 1、3 个用户）
	kv.history = nil
	kv.store[tidyCursorKey+"merge"] = ""
	svc.mergeDuplicates(context.Background(), fixedTime)
	if len(kv.history) < 2 || kv.history[0] != users[1] || kv.history[1] != users[3] {
		t.Fatalf("游标应按页推进（users[1]、users[3]），got %v（users=%v）", kv.history, users)
	}
	if _, ok := kv.store[tidyCursorKey+"merge"]; ok {
		t.Fatal("扫完一轮游标应复位")
	}
}

// TestLogRejectAuditsWithoutContent logReject（P3）：拦截审计只记用户 ID、
// 规则名与条数，绝不记正文。
func TestLogRejectAuditsWithoutContent(t *testing.T) {
	st := newFakeStore()
	buf := &bytes.Buffer{}
	svc := NewService(st, nil, nil, nil, nil, zerolog.New(buf))
	secret := "abc123456"
	_, err := svc.Create(context.Background(), testUserID, CreateMemoryRequest{Type: TypeProfile, Content: "我的密码是 " + secret})
	if err == nil {
		t.Fatal("命中硬拦截的创建应被拒绝")
	}
	out := buf.String()
	if !strings.Contains(out, `"rule":"credential_value"`) || !strings.Contains(out, `"count":1`) {
		t.Fatalf("审计日志应含规则名与条数: %s", out)
	}
	if !strings.Contains(out, `"user_id":"`+testUserID+`"`) {
		t.Fatalf("审计日志应含用户 ID: %s", out)
	}
	if strings.Contains(out, secret) {
		t.Fatal("审计日志不应包含正文")
	}
}

// sortStrings 升序排序（测试用）。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
