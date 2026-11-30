package accountdata

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试（数据自主权，仓储层）：需要真实 PostgreSQL（跑全量迁移）。
// 设置 AGENTMATE_TEST_PG_DSN 才会执行。覆盖兜底扫描的真实 SQL 口径
// （P2-4 / P3-10）：queued/failed 的指数退避、settling 的重投、running
// 滞留 15 分钟纳入扫描。
func migrateUpForPurge(t *testing.T, sqlDB *sql.DB) error {
	t.Helper()
	return migrations.Up(sqlDB)
}

func intPurgeDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过清理进度仓储集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateUpForPurge(t, sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

func upsertPurgeRow(t *testing.T, db *gorm.DB, uid, state string, attempts int, updatedAgo time.Duration, startedAgo *time.Duration) {
	t.Helper()
	q := `INSERT INTO account_purges (user_id, state, attempts, run_started_at, updated_at)
		VALUES (?, ?, ?, ?, now() - make_interval(secs => ?))
		ON CONFLICT (user_id) DO UPDATE SET state = EXCLUDED.state, attempts = EXCLUDED.attempts,
		run_started_at = EXCLUDED.run_started_at, updated_at = EXCLUDED.updated_at`
	var started any
	if startedAgo != nil {
		started = time.Now().UTC().Add(-*startedAgo)
	}
	if err := db.Exec(q, uid, state, attempts, started, updatedAgo.Seconds()).Error; err != nil {
		t.Fatalf("写进度行失败: %v", err)
	}
}

// TestIntListStaleQueuedBackoff 兜底扫描的真实 SQL 口径。
func TestIntListStaleQueuedBackoff(t *testing.T) {
	db := intPurgeDB(t)
	ctx := context.Background()
	r := NewRepo(db)

	mk := func(id, state string, attempts int, updatedAgo time.Duration, startedAgo *time.Duration) {
		upsertPurgeRow(t, db, id, state, attempts, updatedAgo, startedAgo)
	}
	fresh := "01962000-0000-7000-8000-00000000c001"
	backoff := "01962000-0000-7000-8000-00000000c002" // attempts=2：退避 480s，4 分钟 → 退避期内不重投
	due := "01962000-0000-7000-8000-00000000c003"     // attempts=2：已过 11 分钟（>480s）→ 重投
	settling := "01962000-0000-7000-8000-00000000c004"
	runningStuck := "01962000-0000-7000-8000-00000000c005"
	capped := "01962000-0000-7000-8000-00000000c006" // attempts 达上限 → 永不重投

	mk(fresh, purgeStateQueued, 0, 3*time.Minute, nil)   // 基础阈值 2 分钟已过 → 重投
	mk(backoff, purgeStateFailed, 2, 4*time.Minute, nil) // 退避期内 → 不重投
	mk(due, purgeStateFailed, 2, 11*time.Minute, nil)    // 退避已过 → 重投
	sAgo := 1 * time.Minute
	mk(settling, purgeStateSettling, 1, 1*time.Minute, &sAgo) // settling 每分钟重投（消费者到点前 ACK）
	rsAgo := 20 * time.Minute
	mk(runningStuck, purgeStateRunning, 1, 20*time.Minute, &rsAgo) // 滞留 running → 纳入扫描
	freshAgo := 2 * time.Minute
	mk(capped, purgeStateFailed, maxPurgeAttempts, freshAgo, nil) // 达上限 → 不重投

	ids, err := r.ListStaleQueued(ctx, time.Now().UTC().Add(-purgeStaleAfter), 100)
	if err != nil {
		t.Fatalf("扫描失败: %v", err)
	}
	t.Logf("scanned=%v", ids)
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	if !set[fresh] || !set[due] || !set[settling] || !set[runningStuck] {
		t.Fatalf("fresh/due/settling/running 滞留都应被扫出: %v", ids)
	}
	if set[backoff] {
		t.Fatal("指数退避期内的行不应被扫出")
	}
	if set[capped] {
		t.Fatal("达到尝试上限的行不应被扫出")
	}
}
