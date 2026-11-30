package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/opsmon"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// Worker 失败落表（FailureLog）的单测与集成测试，以及 Worker 运行时
// 两类失败（周期任务失败 / 队列消费重试耗尽）落表的接线验证。
// 落表是异步的（有界队列 + 单写入协程），集成断言一律轮询等待，不假设
// Record 返回时已可见。

// waitUntil 在 jobs_test.go 定义（周期任务时序断言共用）。

// ---- 纯单测（不连任何依赖） ----

// db 为 nil（含 nil 接收者）时全部方法空操作：测试与无数据库场景不能崩，
// 也不应拉起写入协程。
func TestFailureLogNilDBNoOp(t *testing.T) {
	fl := NewFailureLog(nil)
	fl.Record(context.Background(), failureKindJob, "x.tick", errors.New("boom"))
	if err := fl.Prune(context.Background(), 30); err != nil {
		t.Fatalf("nil db 的 Prune 应为空操作: %v", err)
	}
	rows, err := fl.RecentFailures(context.Background(), time.Now().Add(-time.Hour), 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("nil db 的 RecentFailures 应返回空列表: %v %v", rows, err)
	}
	var nilLog *FailureLog
	nilLog.Record(context.Background(), failureKindJob, "x.tick", errors.New("boom"))
	_ = nilLog.Prune(context.Background(), 30)
}

// failureHash 稳定性：同一原文恒得同一哈希（跨进程合并的前提），不同根因
// 不得相撞；输出为 32 个十六进制字符。仅数字不同的文本按归一化口径视为
// 同因（见 TestFailureHashNormalizesVariables），不用它当反例。
func TestFailureHashStable(t *testing.T) {
	a1 := failureHash("上游渠道返回 429")
	a2 := failureHash("上游渠道返回 429")
	if a1 != a2 {
		t.Fatalf("同一原文应得到同一哈希: %q vs %q", a1, a2)
	}
	if a1 == failureHash("模型返回内容被安全策略拦截") {
		t.Fatal("不同根因不应得到同一哈希")
	}
	if len(a1) != 32 || strings.Trim(a1, "0123456789abcdef") != "" {
		t.Fatalf("哈希应为 32 个十六进制字符: %q", a1)
	}
}

// 哈希归一化：可变 ID（UUID、数字）不影响合并——同一根因携带不同 ID / 计数
// 仍应视为同因一行，而不是按 ID 拆成很多行。
func TestFailureHashNormalizesVariables(t *testing.T) {
	a1 := failureHash("自动化 018f3a2b-7c1d-7c1d-8f2a-000000000001 执行失败，重试 3 次")
	a2 := failureHash("自动化 0199ffff-1111-7222-8333-999999999999 执行失败，重试 7 次")
	if a1 != a2 {
		t.Fatalf("仅可变 ID / 数字不同的根因应同哈希: %q vs %q", a1, a2)
	}
	if a1 == failureHash("查询到期的自动化失败: pq: deadlock detected") {
		t.Fatal("不同根因不应因归一化被误合并")
	}
}

// 写入出错不 panic（写入协程静默失败只记 warn，RecentFailures 返回错误）：
// 数据库连不上时落表不能反过来影响任务与消费路径。
func TestFailureLogWriteErrorNoPanic(t *testing.T) {
	// 指向必然拒绝连接的端口；跳过自动 Ping 让 gorm.Open 成功，出错发生在
	// 首次真正使用连接时
	db, err := gorm.Open(postgres.Open(
		"host=127.0.0.1 port=1 user=unit-test dbname=unit-test sslmode=disable"),
		&gorm.Config{DisableAutomaticPing: true, Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("构造惰性连接的 gorm 实例失败: %v", err)
	}
	fl := NewFailureLog(db)
	t.Cleanup(func() { fl.Close() })
	fl.Record(context.Background(), failureKindJob, "wf-test.tick", errors.New("boom"))
	if err := fl.Prune(context.Background(), 30); err == nil {
		t.Log("Prune 的连接错误未立即浮现（驱动惰性建连），不视为失败")
	}
	if _, err := fl.RecentFailures(context.Background(), time.Now().Add(-time.Hour), 10); err == nil {
		t.Fatal("连不上数据库时 RecentFailures 应返回错误")
	}
	// Close 尽力刷完（写入失败只 warn），必须正常返回不挂起
	fl.Close()
}

// ---- 集成测试（AGENTMATE_TEST_PG_DSN 门控，一次性 PG） ----

// newFailureLogTestDB 连接测试库并把迁移跑到最新（用例不依赖库的既有状态）。
func newFailureLogTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 Worker 失败落表集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

// cleanFailureLogRows 清掉本组用例的落表行（name 统一以 wf-test. 前缀隔离，
// 不碰同表其它用例——如 registry 接线用例——写入的行）。
func cleanFailureLogRows(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`DELETE FROM worker_failures WHERE name LIKE 'wf-test.%'`).Error; err != nil {
		t.Fatalf("清理测试失败记录失败: %v", err)
	}
}

// countFailureRows 统计指定 name 的落表行数，查询失败视为测试失败。
func countFailureRows(t *testing.T, db *gorm.DB, name string) (rows int64, count int) {
	t.Helper()
	if err := db.Raw(`SELECT count(*), COALESCE(sum(count), 0) FROM worker_failures WHERE name = ?`, name).
		Row().Scan(&rows, &count); err != nil {
		t.Fatalf("查询落表行失败: %v", err)
	}
	return rows, count
}

// Record 的落表与合并口径：首次插入 count=1；同键合并只增计数并更新最近
// 时间、保留首因原文；不同错误、不同 kind 不合并；错误原文截 500 字符；
// 业务错误取 Detail() 根因而非用户文案；nil 错误与空任务名不落表。
func TestIntFailureLogRecordMerges(t *testing.T) {
	db := newFailureLogTestDB(t)
	cleanFailureLogRows(t, db)
	t.Cleanup(func() { cleanFailureLogRows(t, db) })
	fl := NewFailureLog(db)
	t.Cleanup(func() { fl.Close() })
	ctx := context.Background()

	// nil 错误与空任务名不落表（此时队列为空，断言无竞态）
	fl.Record(ctx, failureKindJob, "wf-test.nil", nil)
	fl.Record(ctx, failureKindJob, "", errors.New("no name"))
	if rows, _ := countFailureRows(t, db, "wf-test.nil"); rows != 0 {
		t.Fatalf("nil 错误不应落表，实际 %d 行", rows)
	}

	// 同键三次落表合并为一行、计数累加到 3（区分「表内自增」与
	// excluded.count + 1：只调两次区分不了两条路径）
	errA := errors.New("依赖不可达")
	fl.Record(ctx, failureKindJob, "wf-test.tick", errA)
	fl.Record(ctx, failureKindJob, "wf-test.tick", errA)
	waitUntil(t, 2*time.Second, func() bool {
		_, cnt := countFailureRows(t, db, "wf-test.tick")
		return cnt >= 2
	})
	fl.Record(ctx, failureKindJob, "wf-test.tick", errA)
	waitUntil(t, 2*time.Second, func() bool {
		rows, cnt := countFailureRows(t, db, "wf-test.tick")
		return rows == 1 && cnt == 3
	})

	var msg string
	var first, last time.Time
	if err := db.Raw(`SELECT error_message, first_occurred_at, last_occurred_at
		FROM worker_failures WHERE kind = 'job' AND name = 'wf-test.tick'`).
		Row().Scan(&msg, &first, &last); err != nil {
		t.Fatalf("查询落表行失败: %v", err)
	}
	if msg != "依赖不可达" {
		t.Fatalf("合并后应保留首因原文，实际 %q", msg)
	}
	if last.Before(first) {
		t.Fatalf("最近时间不应早于首次时间: first=%v last=%v", first, last)
	}

	// 不同错误文本不合并：另起一行；kind 不同不合并：consumer 与 job 同名
	// 同错误也各自成行
	fl.Record(ctx, failureKindJob, "wf-test.tick", errors.New("另一种失败"))
	fl.Record(ctx, failureKindConsumer, "wf-test.tick", errA)
	waitUntil(t, 2*time.Second, func() bool {
		rows, _ := countFailureRows(t, db, "wf-test.tick")
		return rows == 3
	})

	// 错误原文按 rune 截 500 字符
	fl.Record(ctx, failureKindJob, "wf-test.long", errors.New(strings.Repeat("错", 600)))
	waitUntil(t, 2*time.Second, func() bool {
		rows, _ := countFailureRows(t, db, "wf-test.long")
		return rows == 1
	})
	var runeLen int
	if err := db.Raw(`SELECT char_length(error_message) FROM worker_failures
		WHERE kind = 'job' AND name = 'wf-test.long'`).Row().Scan(&runeLen); err != nil {
		t.Fatal(err)
	}
	if runeLen != 500 {
		t.Fatalf("错误原文应截到 500 字符，实际 %d", runeLen)
	}

	// 业务错误落 Detail() 根因，不落「[code] 用户文案」（否则监控页看不出
	// 原因、不同根因还会被合并成同一行）
	fl.Record(ctx, failureKindJob, "wf-test.detail",
		errs.ErrInternal.WithDetail("查询到期的自动化失败: pq: deadlock detected"))
	waitUntil(t, 2*time.Second, func() bool {
		rows, _ := countFailureRows(t, db, "wf-test.detail")
		return rows == 1
	})
	var detailMsg string
	if err := db.Raw(`SELECT error_message FROM worker_failures
		WHERE kind = 'job' AND name = 'wf-test.detail'`).Row().Scan(&detailMsg); err != nil {
		t.Fatal(err)
	}
	if detailMsg != "查询到期的自动化失败: pq: deadlock detected" {
		t.Fatalf("应落 Detail() 根因，实际 %q", detailMsg)
	}
}

// RecentFailures 的取数口径：按最近发生时间倒序、since 过滤、limit 截断、
// kind 到来源与类别名的映射、count>1 带累计次数文案、UserID 恒为空串。
// 种子取未来时刻（now + 48h / +47h）：并行的其它包用例（如 registry 接线
// 用例）可能往同一张测试表写 now() 时刻的行，未来时刻保证本用例的行恒为
// 全表最近，limit 断言不受干扰；行级断言只认自己的种子 ID，不做整表计数。
func TestIntFailureLogRecentFailures(t *testing.T) {
	db := newFailureLogTestDB(t)
	cleanFailureLogRows(t, db)
	t.Cleanup(func() { cleanFailureLogRows(t, db) })
	fl := NewFailureLog(db)
	t.Cleanup(func() { fl.Close() })
	now := time.Now().UTC()
	seed := []struct {
		id   string
		kind string
		name string
		msg  string
		cnt  int
		last time.Time
	}{
		{"01990000-0000-7000-8000-0000000000c1", "consumer", "wf-test.q", "毒消息处理失败", 3, now.Add(48 * time.Hour)},
		{"01990000-0000-7000-8000-0000000000c2", "job", "wf-test.j", "任务体失败", 1, now.Add(47 * time.Hour)},
		{"01990000-0000-7000-8000-0000000000c3", "job", "wf-test.old", "过期失败", 1, now.Add(-48 * time.Hour)},
	}
	for _, r := range seed {
		if err := db.Exec(`INSERT INTO worker_failures
			(id, kind, name, error_hash, error_message, count, first_occurred_at, last_occurred_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.kind, r.name, "hash-"+r.id, r.msg, r.cnt, r.last.Add(-time.Minute), r.last).Error; err != nil {
			t.Fatalf("插入种子数据失败: %v", err)
		}
	}
	indexByID := func(rows []opsmon.Failure) map[string]int {
		m := make(map[string]int, len(rows))
		for i, r := range rows {
			m[r.ID] = i
		}
		return m
	}

	rows, err := fl.RecentFailures(context.Background(), now.Add(-24*time.Hour), 10)
	if err != nil {
		t.Fatalf("取数失败: %v", err)
	}
	idx := indexByID(rows)
	// c1、c2 在窗口内，48 小时前的 c3 被 since 过滤（不做整表计数：同表可能
	// 有并行用例写入的行）
	if _, ok := idx[seed[0].id]; !ok {
		t.Fatalf("窗口内应能看到 c1: %+v", rows)
	}
	if _, ok := idx[seed[1].id]; !ok {
		t.Fatalf("窗口内应能看到 c2: %+v", rows)
	}
	if _, ok := idx[seed[2].id]; ok {
		t.Fatalf("48 小时前的 c3 不应出现在窗口内: %+v", rows)
	}
	// 倒序：最近的最前
	if idx[seed[0].id] > idx[seed[1].id] {
		t.Fatalf("应按 last_occurred_at 倒序: %+v", rows)
	}
	// consumer → 队列消费 / queue_consumer，count>1 带累计次数
	r1 := rows[idx[seed[0].id]]
	if r1.Source != opsmon.SourceQueueConsumer || r1.Kind != "队列消费" {
		t.Fatalf("consumer 行的来源与类别不对: %+v", r1)
	}
	if r1.UserID != "" {
		t.Fatalf("Worker 失败不是用户数据，UserID 应为空串: %+v", r1)
	}
	if r1.ErrorMessage != "累计 3 次：毒消息处理失败" {
		t.Fatalf("count>1 的文案应带累计次数: %q", r1.ErrorMessage)
	}
	// count=1 不加前缀
	r2 := rows[idx[seed[1].id]]
	if r2.Source != opsmon.SourceWorkerJob || r2.Kind != "后台任务" || r2.ErrorMessage != "任务体失败" {
		t.Fatalf("count=1 的行不应带前缀: %+v", r2)
	}

	// limit 截断：本用例种子是全表最近的两条，limit=1 必取 c1
	rows, err = fl.RecentFailures(context.Background(), now.Add(-24*time.Hour), 1)
	if err != nil || len(rows) != 1 || rows[0].ID != seed[0].id {
		t.Fatalf("limit=1 应只返回最近一条: %v %+v", err, rows)
	}
	// limit<=0 兜底成 DefaultLimit：两条种子都应可见
	rows, err = fl.RecentFailures(context.Background(), now.Add(-24*time.Hour), 0)
	if err != nil {
		t.Fatalf("limit<=0 不应报错: %v", err)
	}
	idx = indexByID(rows)
	if _, ok := idx[seed[0].id]; !ok {
		t.Fatalf("limit<=0 应按 DefaultLimit 处理且能看到 c1: %+v", rows)
	}
	if _, ok := idx[seed[1].id]; !ok {
		t.Fatalf("limit<=0 应按 DefaultLimit 处理且能看到 c2: %+v", rows)
	}
}

// Prune 只删超过保留期的行；keepDays<=0 按默认 30 天。
func TestIntFailureLogPrune(t *testing.T) {
	db := newFailureLogTestDB(t)
	cleanFailureLogRows(t, db)
	t.Cleanup(func() { cleanFailureLogRows(t, db) })
	fl := NewFailureLog(db)
	now := time.Now().UTC()
	seed := func(id, name string, last time.Time) {
		t.Helper()
		if err := db.Exec(`INSERT INTO worker_failures
			(id, kind, name, error_hash, error_message, count, first_occurred_at, last_occurred_at)
			VALUES (?, 'job', ?, 'h', 'x', 1, ?, ?)`, id, name, last, last).Error; err != nil {
			t.Fatalf("插入种子数据失败: %v", err)
		}
	}
	seed("01990000-0000-7000-8000-0000000000d1", "wf-test.stale40", now.Add(-40*24*time.Hour))
	seed("01990000-0000-7000-8000-0000000000d2", "wf-test.stale29", now.Add(-29*24*time.Hour))
	seed("01990000-0000-7000-8000-0000000000d3", "wf-test.fresh", now)

	// Prune(30)：40 天前的过期被删，29 天前的还在保留期内
	if err := fl.Prune(context.Background(), 30); err != nil {
		t.Fatalf("Prune 不应报错: %v", err)
	}
	var left []string
	if err := db.Raw(`SELECT name FROM worker_failures WHERE name LIKE 'wf-test.%' ORDER BY name`).Scan(&left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0] != "wf-test.fresh" || left[1] != "wf-test.stale29" {
		t.Fatalf("Prune(30) 应只删 40 天前的行: %v", left)
	}

	// keepDays<=0 按默认 30 天：刚插入的 31 天前行应被清掉，29 天前的仍在期内
	seed("01990000-0000-7000-8000-0000000000d4", "wf-test.stale31", now.Add(-31*24*time.Hour))
	if err := fl.Prune(context.Background(), 0); err != nil {
		t.Fatalf("Prune 不应报错: %v", err)
	}
	if err := db.Raw(`SELECT name FROM worker_failures WHERE name LIKE 'wf-test.%' ORDER BY name`).Scan(&left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0] != "wf-test.fresh" || left[1] != "wf-test.stale29" {
		t.Fatalf("Prune(0) 应按默认 30 天清理，只留 29 天内与新鲜行: %v", left)
	}
}

// 周期任务失败经 runJobOnce 落表（假任务 + 测试库）；成功不落表。
func TestIntJobFailureRecorded(t *testing.T) {
	db := newFailureLogTestDB(t)
	cleanFailureLogRows(t, db)
	t.Cleanup(func() { cleanFailureLogRows(t, db) })
	w := &Worker{deps: &deps{Logger: zerolog.Nop(), DB: db}, failures: NewFailureLog(db)}
	t.Cleanup(func() { w.failures.Close() })
	var okRuns atomic.Int64
	w.RegisterJob(Job{
		Name:  "wf-test.jobrun",
		Every: 30 * time.Millisecond,
		Run: func(context.Context) error {
			return errors.New("任务体失败")
		},
	})
	w.RegisterJob(Job{
		Name:  "wf-test.jobok",
		Every: 30 * time.Millisecond,
		Run: func(context.Context) error {
			okRuns.Add(1)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.startJobs(ctx)

	// 等「同键合并」真的发生（失败轮次累计到 2+）再收尾断言
	waitUntil(t, 2*time.Second, func() bool {
		_, cnt := countFailureRows(t, db, "wf-test.jobrun")
		return cnt >= 2
	})
	cancel()

	rows, cnt := countFailureRows(t, db, "wf-test.jobrun")
	if rows != 1 || cnt < 2 {
		t.Fatalf("同因失败应合并为一行且累计: rows=%d count=%d", rows, cnt)
	}
	var kind, msg string
	if err := db.Raw(`SELECT kind, error_message FROM worker_failures WHERE name = 'wf-test.jobrun'`).
		Row().Scan(&kind, &msg); err != nil {
		t.Fatalf("周期任务失败应已落表: %v", err)
	}
	if kind != failureKindJob || msg != "任务体失败" {
		t.Fatalf("落表内容不对: kind=%s msg=%q", kind, msg)
	}
	if okRuns.Load() < 1 {
		t.Fatal("成功任务应已运行")
	}
	if rows, _ := countFailureRows(t, db, "wf-test.jobok"); rows != 0 {
		t.Fatalf("成功的任务不应落表，实际 %d 行", rows)
	}
}

// 队列消费失败经 handleFailed 落表的口径：重试耗尽（x-death 达上限）才落，
// 未耗尽只走重试不落；耗尽的同因消息重复落表由 upsert 合并。
// 需要真实 RabbitMQ（handleFailed 要真实 channel 完成 Nack / 死信投递）。
func TestIntConsumerExhaustionRecorded(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	amqpURL := os.Getenv("AGENTMATE_TEST_AMQP_URL")
	if dsn == "" || amqpURL == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN / AGENTMATE_TEST_AMQP_URL，跳过消费耗尽落表集成测试")
	}
	db := newFailureLogTestDB(t)
	cleanFailureLogRows(t, db)
	t.Cleanup(func() { cleanFailureLogRows(t, db) })
	w := &Worker{deps: &deps{Logger: zerolog.Nop()}, failures: NewFailureLog(db)}
	t.Cleanup(func() { w.failures.Close() })
	const queue = "wf-test.queue"

	// 未耗尽（deaths=2 < 上限 3）：不落表（路径本身不入队，短暂等待只为
	// 排除前序用例余量的干扰）
	w.handleFailed(context.Background(), dialTestChannel(t, amqpURL), queue,
		deliveryWithDeaths(queue, 2), errors.New("处理失败"))
	time.Sleep(200 * time.Millisecond)
	if rows, _ := countFailureRows(t, db, queue); rows != 0 {
		t.Fatalf("未耗尽的失败不应落表，实际 %d 行", rows)
	}

	// 耗尽（deaths=3）：落表一行
	w.handleFailed(context.Background(), dialTestChannel(t, amqpURL), queue,
		deliveryWithDeaths(queue, 3), errors.New("处理失败"))
	waitUntil(t, 2*time.Second, func() bool {
		rows, _ := countFailureRows(t, db, queue)
		return rows == 1
	})
	var kind, msg string
	var cnt int
	if err := db.Raw(`SELECT kind, error_message, count FROM worker_failures WHERE name = ?`, queue).
		Row().Scan(&kind, &msg, &cnt); err != nil {
		t.Fatalf("重试耗尽应已落表: %v", err)
	}
	if kind != failureKindConsumer || msg != "处理失败" || cnt != 1 {
		t.Fatalf("落表内容不对: kind=%s msg=%q count=%d", kind, msg, cnt)
	}

	// 又一条同因消息耗尽：合并计数（handleFailed 每次耗尽都调 Record，
	// 由 upsert 合并成一行）
	w.handleFailed(context.Background(), dialTestChannel(t, amqpURL), queue,
		deliveryWithDeaths(queue, 3), errors.New("处理失败"))
	waitUntil(t, 2*time.Second, func() bool {
		_, cnt := countFailureRows(t, db, queue)
		return cnt == 2
	})
}

// dialTestChannel 为 handleFailed 单次调用开一条独立 channel：Nack / Ack 用
// 的假 delivery tag（0）会让 broker 关掉该 channel，不能复用。
func dialTestChannel(t *testing.T, url string) *amqp.Channel {
	t.Helper()
	conn, err := amqp.Dial(url)
	if err != nil {
		t.Fatalf("连接 RabbitMQ 失败: %v", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		t.Fatalf("打开 channel 失败: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return ch
}

// deliveryWithDeaths 构造一条带 x-death 头的消息（queue 为来源队列、count
// 为已进入死信路径的次数），deathCount 从这里读重试轮数。
func deliveryWithDeaths(queue string, deaths int) amqp.Delivery {
	return amqp.Delivery{
		MessageId: "wf-test-" + queue,
		Headers: amqp.Table{"x-death": []any{
			amqp.Table{"queue": queue, "count": int64(deaths)},
		}},
	}
}
