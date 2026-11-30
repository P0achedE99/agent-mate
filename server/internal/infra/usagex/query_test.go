package usagex

// 只读聚合查询的集成用例：需要真实 PostgreSQL（开发依赖栈），
// 设置环境变量才执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:5433/agentmate?sslmode=disable' \
//	    go test ./internal/infra/usagex -run TestReaderAggregates
//
// 用已知数据验证三个聚合（总量、按业务类型、按渠道）的数值、token 可空
// 语义，以及 UTC+8 日历日的含端边界与用户隔离。库指向空库也能跑：
// 先跑迁移，测试数据带专属 request_id 标记，前后各清一次。

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// integUserB 是隔离校验用的另一个用户（合法 UUID，uuid 列要求）。
const integUserB = "01950000-0000-7000-8000-000000000004"

// integCST 构造 UTC+8 时刻并转成绝对时刻（库里 created_at 是 timestamptz）。
func integCST(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, cstZone)
}

// cstZone 与站点约定一致的固定时区（UTC+8，中国无夏令时）。
var cstZone = time.FixedZone("UTC+8", 8*3600)

// integSeed 往 usage_logs 插一批已知用量。行 5/6 故意落在统计区间外、
// 行 7 属于另一个用户，用来验证边界与隔离。行 9 压在 UTC+8 零点边界后
// 5 分钟（UTC 下还是上一年 12 月 31 日），专测 by_day 的分桶时区。
func integSeed(t *testing.T, db *gorm.DB, marker string) {
	t.Helper()
	prov1 := testProvID
	prov2 := "01950000-0000-7000-8000-000000000005"
	rows := []usageLog{
		// 2026-01-01 00:30 +08：恰好压在 start_date 当天零点之后（含端下界）
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov1, BusinessType: "chat", Model: "deepseek-chat", Quantity: 120, Unit: "tokens", InputTokens: 100, OutputTokens: 20, Cost: 0.012, RequestID: marker, CreatedAt: integCST(2026, 1, 1, 0, 30)},
		// 2026-01-31 23:50 +08：压在 end_date 当天结束之前（含端上界）
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov1, BusinessType: "chat", Model: "deepseek-chat", Quantity: 250, Unit: "tokens", InputTokens: 200, OutputTokens: 50, Cost: 0.03, RequestID: marker, CreatedAt: integCST(2026, 1, 31, 23, 50)},
		// 语音识别：按秒计量，无渠道无模型，不计 token → tokens 应为 null
		{ID: idgen.NewID(), UserID: testUserID, BusinessType: "asr", Model: "", Quantity: 30, Unit: "seconds", Cost: 0.06, RequestID: marker, CreatedAt: integCST(2026, 1, 5, 12, 0)},
		// 同日多渠道：chat 拆到第二个渠道
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov2, BusinessType: "chat", Model: "glm-4.7", Quantity: 15, Unit: "tokens", InputTokens: 10, OutputTokens: 5, Cost: 0.001, RequestID: marker, CreatedAt: integCST(2026, 1, 1, 0, 10)},
		// 2025-12-31 23:50 +08：start_date 之前 → 不应计入
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov1, BusinessType: "chat", Model: "deepseek-chat", Quantity: 999, Unit: "tokens", InputTokens: 999, OutputTokens: 0, Cost: 0.999, RequestID: marker, CreatedAt: integCST(2025, 12, 31, 23, 50)},
		// 2026-02-01 00:05 +08：end_date 之后 → 不应计入
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov1, BusinessType: "chat", Model: "deepseek-chat", Quantity: 777, Unit: "tokens", InputTokens: 777, OutputTokens: 0, Cost: 0.777, RequestID: marker, CreatedAt: integCST(2026, 2, 1, 0, 5)},
		// 生图：按张计量，不计 token，模型为生图模型
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov1, BusinessType: "image_generation", Model: "gpt-image-2", Quantity: 1, Unit: "images", Cost: 0.5, RequestID: marker, CreatedAt: integCST(2026, 1, 20, 8, 0)},
		// 另一个用户的记录 → 任何查询都不应串进来
		{ID: idgen.NewID(), UserID: integUserB, ProviderID: &prov1, BusinessType: "chat", Model: "deepseek-chat", Quantity: 42, Unit: "tokens", InputTokens: 42, OutputTokens: 0, Cost: 0.042, RequestID: marker, CreatedAt: integCST(2026, 1, 10, 10, 0)},
		// 2026-01-01 00:05 +08（= UTC 2025-12-31 16:05）：UTC 下是上一年
		// 12 月 31 日，按 UTC 分桶会掉出统计区间；按 UTC+8 应落在 1 月 1 日
		{ID: idgen.NewID(), UserID: testUserID, ProviderID: &prov2, BusinessType: "chat", Model: "glm-4.7", Quantity: 18, Unit: "tokens", InputTokens: 12, OutputTokens: 6, Cost: 0.002, RequestID: marker, CreatedAt: integCST(2026, 1, 1, 0, 5)},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatalf("插入测试用量失败: %v", err)
	}
}

// TestReaderAggregates 聚合查询的主用例：数值、token 可空、边界、隔离。
func TestReaderAggregates(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过用量聚合集成测试")
	}
	db, err := gormOpen(dsn)
	if err != nil {
		t.Fatalf("连接数据库失败: %v", err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	marker := fmt.Sprintf("stats-integ-%d", time.Now().UnixNano())
	clean := func() {
		if err := db.Exec(`DELETE FROM usage_logs WHERE request_id = ?`, marker).Error; err != nil {
			t.Fatalf("清理测试数据失败: %v", err)
		}
	}
	clean()
	defer clean()
	integSeed(t, db, marker)

	reader := NewReader(db)
	ctx := context.Background()
	// 服务层解析 2026-01-01 ~ 2026-01-31（UTC+8 含端）得到的绝对区间
	rng := UsageRange{
		UserID: testUserID,
		Start:  time.Date(2026, 1, 1, 0, 0, 0, 0, cstZone),
		End:    time.Date(2026, 2, 1, 0, 0, 0, 0, cstZone),
	}

	// 总量：只含区间内用户 A 的四行 chat 与一行 asr、一行生图
	totals, err := reader.Totals(ctx, rng)
	if err != nil {
		t.Fatalf("Totals 失败: %v", err)
	}
	if totals.InputTokens != 322 || totals.OutputTokens != 81 {
		t.Fatalf("token 合计应为 322/81，得到 %d/%d", totals.InputTokens, totals.OutputTokens)
	}
	// 费用是 NUMERIC 精确求和：0.012+0.03+0.001+0.06+0.5+0.002 = 0.605000
	if totals.Cost != "0.605000" {
		t.Fatalf("费用合计应为 0.605000，得到 %q", totals.Cost)
	}

	// 按业务类型：asr 与 image_generation 不计 token → null；chat 计入
	biz, err := reader.ByBusinessType(ctx, rng)
	if err != nil {
		t.Fatalf("ByBusinessType 失败: %v", err)
	}
	if len(biz) != 3 {
		t.Fatalf("应聚合出 3 个业务类型，得到 %d：%+v", len(biz), biz)
	}
	if biz[0].BusinessType != "asr" || biz[0].Calls != 1 || biz[0].Tokens != nil || biz[0].Cost != "0.060000" {
		t.Fatalf("asr 分组不对：%+v", biz[0])
	}
	if biz[1].BusinessType != "chat" || biz[1].Calls != 4 || biz[1].Tokens == nil || *biz[1].Tokens != 403 || biz[1].Cost != "0.045000" {
		t.Fatalf("chat 分组应为 calls=4 tokens=403 cost=0.045000，得到 %+v", biz[1])
	}
	if biz[2].BusinessType != "image_generation" || biz[2].Tokens != nil || biz[2].Cost != "0.500000" {
		t.Fatalf("image_generation 分组不对：%+v", biz[2])
	}

	// 按渠道：p1 三行、无渠道（asr）一行、p2 两行；tokens 只在有 token
	// 计量的渠道组非空（生图那行 input/output 为 0，不影响 SUM）
	prov, err := reader.ByProvider(ctx, rng)
	if err != nil {
		t.Fatalf("ByProvider 失败: %v", err)
	}
	if len(prov) != 3 {
		t.Fatalf("应聚合出 3 个渠道分组，得到 %d：%+v", len(prov), prov)
	}
	byID := map[string]ProviderUsage{}
	for _, p := range prov {
		byID[p.ProviderID] = p
	}
	if p := byID[testProvID]; p.Calls != 3 || p.Tokens == nil || *p.Tokens != 370 || p.Cost != "0.542000" {
		t.Fatalf("渠道 1 应为 calls=3 tokens=370 cost=0.542000，得到 %+v", p)
	}
	if p := byID[""]; p.Calls != 1 || p.Tokens != nil || p.Cost != "0.060000" {
		t.Fatalf("无渠道分组应为 calls=1 tokens=null cost=0.060000，得到 %+v", p)
	}
	if p := byID["01950000-0000-7000-8000-000000000005"]; p.Calls != 2 || p.Tokens == nil || *p.Tokens != 33 || p.Cost != "0.003000" {
		t.Fatalf("渠道 2 应为 calls=2 tokens=33 cost=0.003000，得到 %+v", p)
	}

	// 按日（UTC+8 日历日）：只返回有用量的日子，升序
	days, err := reader.ByDay(ctx, rng)
	if err != nil {
		t.Fatalf("ByDay 失败: %v", err)
	}
	if len(days) != 4 {
		t.Fatalf("应聚合出 4 个有用量的日子，得到 %d：%+v", len(days), days)
	}
	// 1 月 1 日三行（00:05/00:10/00:30 +08）：行 9 在 UTC 下属于上一年
	// 12 月 31 日，按 UTC 分桶会掉出区间——它计入 1 日即证明分桶是 UTC+8
	if days[0].Date != "2026-01-01" || days[0].Calls != 3 || days[0].Tokens == nil || *days[0].Tokens != 153 || days[0].Cost != "0.015000" {
		t.Fatalf("1 月 1 日应为 calls=3 tokens=153 cost=0.015000，得到 %+v", days[0])
	}
	if days[1].Date != "2026-01-05" || days[1].Calls != 1 || days[1].Tokens != nil || days[1].Cost != "0.060000" {
		t.Fatalf("1 月 5 日（仅语音）应为 calls=1 tokens=null cost=0.060000，得到 %+v", days[1])
	}
	if days[2].Date != "2026-01-20" || days[2].Calls != 1 || days[2].Tokens != nil || days[2].Cost != "0.500000" {
		t.Fatalf("1 月 20 日（仅生图）应为 calls=1 tokens=null cost=0.500000，得到 %+v", days[2])
	}
	if days[3].Date != "2026-01-31" || days[3].Calls != 1 || days[3].Tokens == nil || *days[3].Tokens != 250 || days[3].Cost != "0.030000" {
		t.Fatalf("1 月 31 日应为 calls=1 tokens=250 cost=0.030000，得到 %+v", days[3])
	}

	// 按模型：费用降序、调用次数降序；model 为空串（语音）单独成组
	models, err := reader.ByModel(ctx, rng)
	if err != nil {
		t.Fatalf("ByModel 失败: %v", err)
	}
	if len(models) != 4 {
		t.Fatalf("应聚合出 4 个模型分组，得到 %d：%+v", len(models), models)
	}
	if models[0].Model != "gpt-image-2" || models[0].BusinessType != "image_generation" || models[0].Calls != 1 || models[0].Tokens != nil || models[0].Cost != "0.500000" {
		t.Fatalf("生图模型分组不对：%+v", models[0])
	}
	if models[1].Model != "" || models[1].BusinessType != "asr" || models[1].Calls != 1 || models[1].Tokens != nil || models[1].Cost != "0.060000" {
		t.Fatalf("model 为空串的分组应原样归组：%+v", models[1])
	}
	if models[2].Model != "deepseek-chat" || models[2].BusinessType != "chat" || models[2].Calls != 2 || models[2].Tokens == nil || *models[2].Tokens != 370 || models[2].Cost != "0.042000" {
		t.Fatalf("deepseek-chat 分组应为 calls=2 tokens=370 cost=0.042000，得到 %+v", models[2])
	}
	if models[3].Model != "glm-4.7" || models[3].BusinessType != "chat" || models[3].Calls != 2 || models[3].Tokens == nil || *models[3].Tokens != 33 || models[3].Cost != "0.003000" {
		t.Fatalf("glm-4.7 分组应为 calls=2 tokens=33 cost=0.003000，得到 %+v", models[3])
	}

	// 用户隔离：B 用户只有自己那一行
	totalsB, err := reader.Totals(ctx, UsageRange{
		UserID: integUserB,
		Start:  rng.Start,
		End:    rng.End,
	})
	if err != nil {
		t.Fatalf("B 用户 Totals 失败: %v", err)
	}
	if totalsB.InputTokens != 42 || totalsB.OutputTokens != 0 || totalsB.Cost != "0.042000" {
		t.Fatalf("B 用户应只看到自己的 42/0/0.042000，得到 %+v", totalsB)
	}

	// 空区间：合计为 0，分组为空数组
	empty, err := reader.Totals(ctx, UsageRange{UserID: integUserB, Start: time.Date(2030, 1, 1, 0, 0, 0, 0, cstZone), End: time.Date(2030, 2, 1, 0, 0, 0, 0, cstZone)})
	if err != nil {
		t.Fatalf("空区间 Totals 失败: %v", err)
	}
	if empty.InputTokens != 0 || empty.OutputTokens != 0 || empty.Cost != "0" {
		t.Fatalf("空区间合计应为 0/0/0，得到 %+v", empty)
	}
	emptyBiz, err := reader.ByBusinessType(ctx, UsageRange{UserID: integUserB, Start: time.Date(2030, 1, 1, 0, 0, 0, 0, cstZone), End: time.Date(2030, 2, 1, 0, 0, 0, 0, cstZone)})
	if err != nil {
		t.Fatalf("空区间 ByBusinessType 失败: %v", err)
	}
	if len(emptyBiz) != 0 {
		t.Fatalf("空区间业务分组应为空，得到 %+v", emptyBiz)
	}
}
