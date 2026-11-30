package usagex

// BillingStore 的集成用例：需要真实 PostgreSQL，设置环境变量才执行：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:55437/agentmate?sslmode=disable' \
//	    go test ./internal/infra/usagex -run TestIntBilling
//
// 真实库上验证：cost_source 过滤与条件回填（仅当仍是 unknown）、游标表的
// 写入与读取、远端日志账本的唯一键去重、会话与渠道两个汇总口径、统计
// Totals 新增的 billed/unbilled 字段。测试数据带专属 request_id 标记，
// 前后各清一次，不依赖库的既有状态。

import (
	"context"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

func billIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过对账窄方法集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取底层连接失败: %v", err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// billFixture 清场并建种子数据：同一渠道 4 条记录（2 条未知待对账、1 条
// 自报 reported、1 条已计费 billed），另有一段会话（1 已计费 + 1 未知）。
// 会话 ID 每次现生成：共享库上别的用例也会往 testSessUID 写，固定值会串数。
func billFixture(t *testing.T, db *gorm.DB) (marker string, sessID string, userID string, provID string) {
	t.Helper()
	marker = "usagebill-store-" + time.Now().Format("150405.000000000")
	sessID = idgen.NewID()
	userID = idgen.NewID() // 现生成用户：共享库上同用户的聚合会串进别的用例的数据
	provID = idgen.NewID() // 现生成渠道：落库类用例（TestRealDatabase）也写共享的 testProvID
	clean := func() {
		_ = db.Exec(`DELETE FROM usage_billing_entries WHERE base_hash = ?`, marker).Error
		_ = db.Exec(`DELETE FROM usage_billing_providers WHERE provider_id = ?`, provID).Error
		_ = db.Exec(`DELETE FROM usage_logs WHERE request_id = ? OR provider_id = ?`, marker, provID).Error
	}
	clean()
	t.Cleanup(clean)

	prov := provID
	sess := sessID
	uid := userID
	rows := []usageLog{
		// 待对账的 chat（带渠道）
		{ID: idgen.NewID(), UserID: uid, ProviderID: &prov, BusinessType: "chat", Model: "glm-5.4",
			Quantity: 120, Unit: "tokens", InputTokens: 98, OutputTokens: 22, CostSource: CostSourceUnknown,
			RequestID: marker, CreatedAt: time.Now().UTC().Add(-5 * time.Minute)},
		// 待对账的生图（带渠道）
		{ID: idgen.NewID(), UserID: uid, ProviderID: &prov, BusinessType: "image_generation", Model: "gpt-image-2",
			Quantity: 1, Unit: "images", CostSource: CostSourceUnknown,
			RequestID: marker, CreatedAt: time.Now().UTC().Add(-4 * time.Minute)},
		// 自报 reported：对账候选必须排除
		{ID: idgen.NewID(), UserID: uid, ProviderID: &prov, BusinessType: "chat", Model: "glm-5.4",
			Quantity: 10, Unit: "tokens", InputTokens: 8, OutputTokens: 2, Cost: 0.5, CostSource: CostSourceReported,
			RequestID: marker, CreatedAt: time.Now().UTC().Add(-3 * time.Minute)},
		// 会话里的一条未知（无渠道）
		{ID: idgen.NewID(), UserID: uid, BusinessType: "chat", Model: "glm-5.4",
			Quantity: 30, Unit: "tokens", InputTokens: 20, OutputTokens: 10, CostSource: CostSourceUnknown,
			SessionID: &sess, RequestID: marker, CreatedAt: time.Now().UTC().Add(-2 * time.Minute)},
		// 会话里的一条已计费 0.25
		{ID: idgen.NewID(), UserID: uid, BusinessType: "chat", Model: "glm-5.4",
			Quantity: 50, Unit: "tokens", InputTokens: 40, OutputTokens: 10, Cost: 0.25, CostSource: CostSourceBilled,
			SessionID: &sess, RequestID: marker, CreatedAt: time.Now().UTC().Add(-time.Minute)},
	}
	for _, r := range rows {
		if err := db.Create(&r).Error; err != nil {
			t.Fatalf("插入种子数据失败: %v", err)
		}
	}
	return marker, sessID, userID, provID
}

// TestIntBillingStoreRoundTrip 窄方法全链路。
func TestIntBillingStoreRoundTrip(t *testing.T) {
	db := billIntDB(t)
	marker, sessID, userID, provID := billFixture(t, db)
	s := NewBillingStore(db)
	ctx := context.Background()
	now := time.Now().UTC()

	// UnknownProviders：渠道维度只看到有未知记录的渠道
	ids, err := s.UnknownProviders(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("UnknownProviders 失败: %v", err)
	}
	found := false
	for _, id := range ids {
		if id == provID {
			found = true
		}
	}
	if !found {
		t.Fatalf("渠道 %s 应在活动清单里：%v", provID, ids)
	}

	// UnknownInWindow：只含未计价的 2 条，reported/billed 不出现
	recs, err := s.UnknownInWindow(ctx, []string{provID}, now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatalf("UnknownInWindow 失败: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("应只取 2 条未计价记录，得到 %d：%+v", len(recs), recs)
	}
	for _, r := range recs {
		if r.BusinessType != "chat" && r.BusinessType != "image_generation" {
			t.Fatalf("候选意外包含 %s", r.BusinessType)
		}
	}

	// 条件回填：第一条成功，重复回填返回 false
	ok, err := s.ApplyBilledCost(ctx, recs[0].ID, "0.045000", map[string]any{"quota": 22500, "currency": "CNY"})
	if err != nil || !ok {
		t.Fatalf("首次回填应成功: %v %v", ok, err)
	}
	ok2, err := s.ApplyBilledCost(ctx, recs[0].ID, "9.999999", nil)
	if err != nil || ok2 {
		t.Fatalf("重复回填应返回 false: %v %v", ok2, err)
	}
	var costText, source, detail string
	if err := db.Raw(`SELECT cost::text, cost_source, billing_detail::text FROM usage_logs WHERE id = ?`, recs[0].ID).
		Row().Scan(&costText, &source, &detail); err != nil {
		t.Fatalf("查询回填结果失败: %v", err)
	}
	if costText != "0.045000" || source != CostSourceBilled {
		t.Fatalf("回填结果不对：cost=%s source=%s", costText, source)
	}
	if !strings.Contains(detail, `"quota"`) || !strings.Contains(detail, `22500`) {
		// jsonb 会规整键序与空白，只断言键与值都在
		t.Fatalf("billing_detail 不对：%s", detail)
	}

	// 再次 UnknownInWindow：已回填的那条不再出现
	recs2, err := s.UnknownInWindow(ctx, []string{provID}, now.Add(-24*time.Hour), now)
	if err != nil || len(recs2) != 1 {
		t.Fatalf("回填后候选应只剩 1 条：%d %v", len(recs2), err)
	}

	// 游标表：探测 → 读回 → 同步推进 → 失败原因
	up := BillingProviderUpsert{ProviderID: provID, BaseHash: marker, Supported: true,
		QuotaPerUnit: "500000", Currency: "CNY", Rate: "1"}
	if err := s.UpsertBillingProviderProbe(ctx, up); err != nil {
		t.Fatalf("写探测结论失败: %v", err)
	}
	if err := s.UpsertBillingProviderProbe(ctx, up); err != nil {
		t.Fatalf("重复探测应幂等: %v", err)
	}
	states, err := s.BillingStates(ctx, []string{provID})
	if err != nil || len(states) != 1 {
		t.Fatalf("读游标失败: %v %d", err, len(states))
	}
	// NUMERIC 读回 ::text 带固定小数位（"500000.0000"），按数值等值比较
	if states[0].QuotaPerUnit == nil || !numEq(*states[0].QuotaPerUnit, "500000") || states[0].Currency != "CNY" {
		t.Fatalf("探测结论不对：%+v", states[0])
	}
	if states[0].Rate == nil || !numEq(*states[0].Rate, "1") {
		t.Fatalf("汇率参数不对：%+v", states[0])
	}
	cur := int64(1795827285)
	if err := s.SaveBillingSyncOK(ctx, provID, &cur); err != nil {
		t.Fatalf("推进游标失败: %v", err)
	}
	if err := s.SaveBillingSyncError(ctx, provID, "渠道密钥被拒绝"); err != nil {
		t.Fatalf("记失败原因失败: %v", err)
	}
	states, _ = s.BillingStates(ctx, []string{provID})
	if states[0].Cursor == nil || *states[0].Cursor != 1795827285 {
		t.Fatalf("游标不对：%+v", states[0])
	}
	if states[0].LastError == nil || *states[0].LastError != "渠道密钥被拒绝" {
		t.Fatalf("last_error 不对：%+v", states[0])
	}

	// 账本：同一条远端日志只插一次，可挂到本地记录
	prov := testProvID
	e := BillingEntry{ID: idgen.NewID(), BaseHash: marker, RemoteLogID: "remote-1",
		ProviderID: &prov, Model: "glm-5.4", Quota: "22500", Cost: "0.045000",
		BilledAt: now.Add(-5 * time.Minute)}
	inserted, err := s.InsertBillingEntry(ctx, e)
	if err != nil || !inserted {
		t.Fatalf("首次落账本应成功: %v %v", inserted, err)
	}
	inserted2, err := s.InsertBillingEntry(ctx, e)
	if err != nil || inserted2 {
		t.Fatalf("重复落账本应冲突返回 false: %v %v", inserted2, err)
	}
	if err := s.AttachBillingEntry(ctx, e.ID, recs[0].ID); err != nil {
		t.Fatalf("挂匹配失败: %v", err)
	}
	var n int64
	if err := db.Raw(`SELECT COUNT(*) FROM usage_billing_entries WHERE base_hash = ?`, marker).Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("账本应恰好 1 行：%d %v", n, err)
	}

	// PendingCounts：渠道还剩 1 条未计价（生图那条）
	pending, err := s.PendingCounts(ctx, []string{provID}, now.Add(-24*time.Hour))
	if err != nil || pending[provID] != 1 {
		t.Fatalf("待对账数应为 1：%v %v", pending, err)
	}

	// SessionBilling：1 已计费 0.25 + 1 未计价
	sum, err := s.SessionBilling(ctx, userID, sessID)
	if err != nil {
		t.Fatalf("会话汇总失败: %v", err)
	}
	if sum.BilledCalls != 1 || sum.UnbilledCalls != 1 || sum.Cost != "0.250000" {
		t.Fatalf("会话汇总不对：%+v", sum)
	}
	if sum.InputTokens != 60 || sum.OutputTokens != 20 {
		t.Fatalf("会话 token 合计不对：%+v", sum)
	}

	// Reader.Totals 的新字段：种子 4 条 + 回填 1 条后，当前用户
	// 3 已计费（reported + billed 种子 + 本用例回填）2 未计价
	reader := NewReader(db)
	totals, err := reader.Totals(ctx, UsageRange{UserID: userID, Start: now.Add(-24 * time.Hour), End: now})
	if err != nil {
		t.Fatalf("Totals 失败: %v", err)
	}
	if totals.BilledCalls != 3 || totals.UnbilledCalls != 2 {
		t.Fatalf("Totals 计费拆分不对：%+v", totals)
	}
	if totals.Cost != "0.795000" { // 0.5（reported）+ 0.25（billed 种子）+ 0.045（回填）
		t.Fatalf("Totals 费用合计不对：%s", totals.Cost)
	}
}

// numEq 判断两个十进制串数值相等（NUMERIC 的 ::text 带固定小数位）。
func numEq(a, b string) bool {
	ra, oka := new(big.Rat).SetString(a)
	rb, okb := new(big.Rat).SetString(b)
	return oka && okb && ra.Cmp(rb) == 0
}

// TestIntBillingStoreReconcileFixes 000051 引入的列与窄方法的集成用例：
// 探测写 last_probed_at / key_hash、游标「没拉到不动」与换站清空、账本行
// 带 key_hash 与 token 列、未匹配账本行的重试查询。
func TestIntBillingStoreReconcileFixes(t *testing.T) {
	db := billIntDB(t)
	marker, _, _, provID := billFixture(t, db)
	s := NewBillingStore(db)
	ctx := context.Background()
	now := time.Now().UTC()
	keyHash := KeyHash("sk-unit-test-secret")

	// 探测 upsert：last_probed_at 与 key_hash 一起落库、读得回
	up := BillingProviderUpsert{ProviderID: provID, BaseHash: marker, KeyHash: keyHash,
		Supported: true, QuotaPerUnit: "500000", Currency: "CNY", Rate: "1"}
	if err := s.UpsertBillingProviderProbe(ctx, up); err != nil {
		t.Fatalf("写探测结论失败: %v", err)
	}
	states, err := s.BillingStates(ctx, []string{provID})
	if err != nil || len(states) != 1 {
		t.Fatalf("读游标失败: %v %d", err, len(states))
	}
	if states[0].LastProbedAt == nil {
		t.Fatalf("探测应刷新 last_probed_at：%+v", states[0])
	}
	if states[0].KeyHash != keyHash {
		t.Fatalf("key_hash 应落库：%+v", states[0].KeyHash)
	}

	// 游标：显式推进才动；没拉到（nil）原地不动；换站清空
	cur := int64(1795827300)
	if err := s.SaveBillingSyncOK(ctx, provID, &cur); err != nil {
		t.Fatalf("推进游标失败: %v", err)
	}
	states, _ = s.BillingStates(ctx, []string{provID})
	if states[0].Cursor == nil || *states[0].Cursor != cur {
		t.Fatalf("游标应推进到 %d：%+v", cur, states[0].Cursor)
	}
	if err := s.SaveBillingSyncOK(ctx, provID, nil); err != nil {
		t.Fatalf("空轮同步失败: %v", err)
	}
	states, _ = s.BillingStates(ctx, []string{provID})
	if states[0].Cursor == nil || *states[0].Cursor != cur {
		t.Fatalf("nil 游标不应改变已有值：%+v", states[0].Cursor)
	}
	if err := s.ClearBillingCursor(ctx, provID); err != nil {
		t.Fatalf("清空游标失败: %v", err)
	}
	states, _ = s.BillingStates(ctx, []string{provID})
	if states[0].Cursor != nil {
		t.Fatalf("换站后游标应为 NULL：%+v", states[0].Cursor)
	}

	// 账本：key_hash 与远端 token 数落库；按唯一键读回；未匹配重试查询
	prov := provID
	pt, ct := int64(98), int64(1584)
	e := BillingEntry{ID: idgen.NewID(), BaseHash: marker, KeyHash: keyHash,
		RemoteLogID: "remote-fix-1", ProviderID: &prov, Model: "glm-5.4",
		Quota: "22500", Cost: "0.045000", PromptTokens: &pt, CompletionTokens: &ct,
		BilledAt: now.Add(-5 * time.Minute)}
	if inserted, err := s.InsertBillingEntry(ctx, e); err != nil || !inserted {
		t.Fatalf("落账本失败: %v %v", inserted, err)
	}
	got, err := s.BillingEntryByKey(ctx, marker, "remote-fix-1")
	if err != nil || got == nil {
		t.Fatalf("按唯一键读账本失败: %v %v", got, err)
	}
	if got.KeyHash != keyHash || got.PromptTokens == nil || *got.PromptTokens != 98 ||
		got.CompletionTokens == nil || *got.CompletionTokens != 1584 {
		t.Fatalf("账本行字段不对：%+v", got)
	}
	pend, err := s.UnmatchedBillingEntries(ctx, marker, keyHash, now.Add(-24*time.Hour))
	if err != nil || len(pend) != 1 {
		t.Fatalf("未匹配账本行应 1 条：%d %v", len(pend), err)
	}
	// 别的 Key 的候选查不到这条；已挂上的不再出现
	if pend2, _ := s.UnmatchedBillingEntries(ctx, marker, KeyHash("another-key"), now.Add(-24*time.Hour)); len(pend2) != 0 {
		t.Fatalf("不同 Key 的候选应为空：%d", len(pend2))
	}
	if err := s.AttachBillingEntry(ctx, e.ID, "01960000-0000-7000-8000-0000000000f1"); err != nil {
		t.Fatalf("挂匹配失败: %v", err)
	}
	if pend3, _ := s.UnmatchedBillingEntries(ctx, marker, keyHash, now.Add(-24*time.Hour)); len(pend3) != 0 {
		t.Fatalf("挂上后未匹配应为空：%d", len(pend3))
	}
}
