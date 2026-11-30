package todo

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：验证手写 SQL（迁移、领取条件更新、超时释放）需要真实
// PostgreSQL（含 pgvector，跑全量迁移到最新）。设置环境变量
// AGENTMATE_TEST_PG_DSN 才会执行；用一次性容器时端口不要占用开发库的
// 5433。例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:15433/agentmate_test_todo?sslmode=disable' \
//	  go test ./internal/module/todo -run Int
//
// 不连任何真实模型与外部服务。

var (
	intOnce sync.Once
	intDB   *gorm.DB
	intSQL  *sql.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过待办集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		intDB = db
		intSQL = sqlDB
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
	return intDB
}

// intUpDownPair 验证 000029 的 up/down 成对：执行 down 内容后表消失，
// 再执行 up 内容后表恢复（直接等价执行迁移文件内容，schema_migrations
// 由 migrations.Up 统一管理）。
func TestIntTasksMigrationUpDown(t *testing.T) {
	db := setupInt(t)

	// 最新版本下表与关键约束、索引存在
	var n int64
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'tasks'`).Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("tasks 表应存在: n=%d err=%v", n, err)
	}
	checks := []struct {
		sql  string
		want int64
	}{
		{`SELECT count(*) FROM information_schema.columns WHERE table_name='tasks' AND column_name IN
			('id','user_id','title','notes','due_at','remind_at','repeat_rule','status','delivery_status',
			 'delivery_attempts','next_attempt_at','delivery_claimed_at','delivered_count','last_delivered_at',
			 'source','completed_at','created_at','updated_at')`, 18},
		{`SELECT count(*) FROM pg_indexes WHERE tablename='tasks' AND indexname IN
			('idx_tasks_user_status_remind','idx_tasks_pending_delivery','idx_tasks_delivery_claimed')`, 3},
		{`SELECT count(*) FROM pg_constraint WHERE conrelid='tasks'::regclass AND conname IN
			('ck_tasks_status','ck_tasks_delivery_status','ck_tasks_source','ck_tasks_repeat_rule_json')`, 4},
	}
	for _, c := range checks {
		var got int64
		if err := db.Raw(c.sql).Scan(&got).Error; err != nil {
			t.Fatalf("结构检查失败: %v", err)
		}
		if got != c.want {
			t.Fatalf("结构检查 = %d, 期望 %d: %s", got, c.want, c.sql)
		}
	}
	// jsonb_typeof 约束生效：非对象会被拒绝
	if err := db.Exec(`INSERT INTO tasks (id, user_id, title, repeat_rule) VALUES (gen_random_uuid(), gen_random_uuid(), 'x', '[]'::jsonb)`).Error; err == nil {
		t.Fatal("repeat_rule 非对象应被 jsonb_typeof 约束拒绝")
	}

	// down：执行 000029 down 的等价内容，表应消失；再执行 up 的等价内容恢复
	up, down, err := readMigrationFiles()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(down).Error; err != nil {
		t.Fatalf("执行 000029 down 失败: %v", err)
	}
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'tasks'`).Scan(&n).Error; err != nil || n != 0 {
		t.Fatalf("down 后 tasks 表应不存在: n=%d err=%v", n, err)
	}
	if err := db.Exec(up).Error; err != nil {
		t.Fatalf("执行 000029 up 失败: %v", err)
	}
	// 恢复到最新形状：000044 起后续迁移会给 tasks 加列（首个是
	// source_conversation_id），这里只重放了 000029 的 up 内容，必须把后续
	// 迁移对 tasks 的增量补回来，否则后续用例撞「列不存在」。用增量的
	// 幂等形式（IF EXISTS / IF NOT EXISTS），后续迁移再加列时在这里续补。
	for _, stmt := range []string{
		`ALTER TABLE tasks ADD COLUMN IF NOT EXISTS source_conversation_id UUID`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_source_conversation ON tasks (source_conversation_id)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("补回 tasks 的后续迁移增量失败: %v (%s)", err, stmt)
		}
	}
}

// readMigrationFiles 读 000029 的 up/down SQL 内容（down 重放用；migrations
// 包只暴露 Up，且 file 源在 Windows 路径上有解析问题，等价执行文件内容）。
// go test 的工作目录是包目录，向上三级到 server 根。
func readMigrationFiles() (up, down string, err error) {
	upB, err := os.ReadFile("../../../migrations/000029_tasks.up.sql")
	if err != nil {
		return "", "", fmt.Errorf("读 up 文件失败: %w", err)
	}
	downB, err := os.ReadFile("../../../migrations/000029_tasks.down.sql")
	if err != nil {
		return "", "", fmt.Errorf("读 down 文件失败: %w", err)
	}
	return string(upB), string(downB), nil
}

// TestIntClaimDeliveryMutex 领取条件更新在真实 PostgreSQL 上互斥：
// 同一到期任务两个并发领取只有一个生效；失败退避到期前不会被领取；
// 超时释放把过期领取标记清掉。
func TestIntClaimDeliveryMutex(t *testing.T) {
	db := setupInt(t)
	repo := NewRepo(db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	task := &Task{
		ID:             newIntID(),
		UserID:         newIntID(),
		Title:          "集成-领取互斥",
		RemindAt:       &now,
		Status:         StatusPending,
		DeliveryStatus: DeliveryScheduled,
		Source:         SourceManual,
	}
	if err := repo.Create(ctx, task); err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 并发领取：只有一个生效
	var wg sync.WaitGroup
	var winners int
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.ClaimDelivery(ctx, task.ID, now)
			if err != nil {
				t.Errorf("领取失败: %v", err)
				return
			}
			if ok {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("并发领取的赢家 = %d, 期望 1", winners)
	}

	// 已领取的任务不会被再次扫出
	ids, err := repo.ListDueIDs(ctx, now.Add(time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id == task.ID {
			t.Fatal("已领取的任务不应出现在待投递清单")
		}
	}

	// 超时释放后重新可领取
	n, err := repo.ReleaseStuckClaims(ctx, now.Add(6*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("释放条数 = %d, 期望 1", n)
	}
	ok, err := repo.ClaimDelivery(ctx, task.ID, now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("释放后应可重新领取: ok=%v err=%v", ok, err)
	}

	// 失败退避：next_attempt_at 在未来时不会被领取；到期后会被领取
	if err := repo.MarkFailed(ctx, task.ID, now.Add(time.Minute), 1, tp(now.Add(2*time.Minute))); err != nil {
		t.Fatal(err)
	}
	ids, _ = repo.ListDueIDs(ctx, now.Add(time.Minute), 10)
	for _, id := range ids {
		if id == task.ID {
			t.Fatal("退避期内不应被扫出")
		}
	}
	ids, _ = repo.ListDueIDs(ctx, now.Add(3*time.Minute), 10)
	found := false
	for _, id := range ids {
		if id == task.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("退避到期后应被扫出")
	}
	// 第 5 次失败后 next_attempt_at=NULL：永不被自动领取（先按到期时间重新领取）
	ok3, err := repo.ClaimDelivery(ctx, task.ID, now.Add(3*time.Minute))
	if err != nil || !ok3 {
		t.Fatalf("退避到期后应可领取: ok=%v err=%v", ok3, err)
	}
	if err := repo.MarkFailed(ctx, task.ID, now.Add(3*time.Minute), 5, nil); err != nil {
		t.Fatal(err)
	}
	ids, _ = repo.ListDueIDs(ctx, now.Add(time.Hour), 10)
	for _, id := range ids {
		if id == task.ID {
			t.Fatal("超过重试上限（next=NULL）不应再被自动扫出")
		}
	}
}

// TestIntDeliveryEndToEnd 用真实 Repo 跑一轮完整投递：到期任务经 Notifier
// 投递成功、重复任务推进、完成后不再投递。
func TestIntDeliveryEndToEnd(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	notify := &fakeNotifier{}
	repo := NewRepo(db)
	s := NewService(repo, notify, nil, zerolog.Nop())
	s.now = func() time.Time { return now }

	due := now.Add(2 * time.Hour)
	dto, err := s.Create(ctx, newIntID(), TaskCreateRequest{
		Title:      "集成-每日提醒",
		DueAt:      &due,
		RemindAt:   flexTime{Set: true, Value: now.Add(-time.Minute)},
		RepeatRule: &RepeatRule{Freq: FreqDaily},
	}, SourceManual)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if err := s.RunDeliveryPass(ctx); err != nil {
		t.Fatal(err)
	}
	if notify.count() != 1 {
		t.Fatalf("通知次数 = %d, 期望 1", notify.count())
	}
	got, err := repo.GetByIDAny(ctx, dto.ID)
	if err != nil || got == nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if got.DeliveryStatus != DeliveryScheduled || got.DeliveredCount != 1 {
		t.Fatalf("投递后状态 = %s/%d, 期望 scheduled/1", got.DeliveryStatus, got.DeliveredCount)
	}
	if got.RemindAt == nil || !got.RemindAt.After(now.Add(23*time.Hour)) {
		t.Fatalf("下一轮 remind_at = %v, 期望推进一天", got.RemindAt)
	}
	// 完成后不再投递（创建时的 userID 从存储读回，避免 DTO 暴露内部字段）
	row, err := repo.GetByIDAny(ctx, dto.ID)
	if err != nil || row == nil {
		t.Fatalf("读取任务失败: %v", err)
	}
	if _, err := s.Complete(ctx, row.UserID, dto.ID); err != nil {
		t.Fatal(err)
	}
	// 把 remind_at 拨回已到期，验证完成状态挡住投递
	if err := db.Exec(`UPDATE tasks SET remind_at = ? WHERE id = ?`, now.Add(-time.Minute), dto.ID).Error; err != nil {
		t.Fatal(err)
	}
	before := notify.count()
	if err := s.RunDeliveryPass(ctx); err != nil {
		t.Fatal(err)
	}
	if notify.count() != before {
		t.Fatal("完成的任务不应再被投递")
	}
}

// newIntID 用 idgen 生成 UUID v7 测试 ID。
func newIntID() string {
	return idgen.NewID()
}
