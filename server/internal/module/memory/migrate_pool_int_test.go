package memory

// 记忆范围 isolated → global 切换迁移的集成用例（只需要 PostgreSQL，不需要
// Redis；迁移本身不依赖向量模型）。设置环境变量才执行：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:55453/agentmate?sslmode=disable' \
//	    go test ./internal/module/memory -run TestIntMigratePool
//
// 复现联调缺陷：MigratePoolToGlobal 旧实现把独立池的行按原 id 复制回同一
// 张表，主键必然冲突（memories_pkey，SQLSTATE 23505），迁移整体回滚——
// 切换返回 200，但原独立池的记忆两边都看不见。修复后：同内容哈希的独立
// 池行合并提及统计后删除（全局版本优先），其余原地并入（agent_id 置 NULL），
// 迁移后独立池为空；中途出错整个事务回滚、独立池原样保留。
// 用户 ID 每次现生成，不依赖库的既有状态。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

var (
	poolOnce sync.Once
	poolDB   *gorm.DB
	poolSQL  *sql.DB
	poolErr  error
)

// setupPoolInt 连接一次性库并迁移到最新（本文件的用例只要 PostgreSQL，
// 与 integration_test.go 里需要 Redis 的 setupInt 互不依赖）。
func setupPoolInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过记忆池迁移集成测试")
	}
	poolOnce.Do(func() {
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			poolErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			poolErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			poolErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		poolDB, poolSQL = db, sqlDB
	})
	if poolErr != nil {
		t.Fatalf("集成装置初始化失败: %v", poolErr)
	}
	return poolDB
}

// poolMemory 直插一条记忆（不经抽取），统计字段由用例显式给定，
// 供合并断言用。
func poolMemory(t *testing.T, ctx context.Context, db *gorm.DB, userID string, agentID *string,
	content, typ string, mention int, mentionedAt, usedAt *time.Time) Memory {
	t.Helper()
	now := time.Now().UTC().Add(-time.Hour)
	m := Memory{
		ID: idgen.NewID(), UserID: userID, AgentID: agentID, Type: typ,
		Content: content, ContentHash: ContentHash(content),
		Importance: 0.6, Confidence: 0.9, MentionCount: mention,
		LastMentionedAt: mentionedAt, LastUsedAt: usedAt,
		Status: StatusActive, CreatedAt: now, UpdatedAt: now,
	}
	if err := NewRepo(db).Create(ctx, &m); err != nil {
		t.Fatalf("写入记忆失败: %v", err)
	}
	return m
}

// poolRows 取该用户指定池的行（id、提及统计与内容，供断言）。
type poolRow struct {
	ID           string
	Content      string
	MentionCount int
}

func poolRows(t *testing.T, db *gorm.DB, userID string, agentID *string) []poolRow {
	t.Helper()
	var rows []poolRow
	q := db.Raw(`SELECT id::text, content, mention_count FROM memories
		WHERE user_id = ? AND agent_id IS NOT DISTINCT FROM ? ORDER BY content`, userID, agentID)
	if err := q.Scan(&rows).Error; err != nil {
		t.Fatalf("查询记忆池失败: %v", err)
	}
	return rows
}

// TestIntMigratePoolToGlobalOnScopeSwitch 全链路：建 isolated 智能体 + 三条
// 独立池记忆（其中一条与全局池内容重复）→ 切到 global → 两条独有的出现在
// 全局池（agent_id 为空、id 不变）、重复那条被删且统计合并进全局那条、
// 独立池为空；再切回 isolated 时全局池不受影响（不回迁）。
func TestIntMigratePoolToGlobalOnScopeSwitch(t *testing.T) {
	db := setupPoolInt(t)
	ctx := context.Background()
	userID := idgen.NewID()

	agSvc := agents.NewService(agents.NewRepo(db), nil, nil, nopLogger())
	iso, err := agSvc.Create(ctx, userID, agents.CreateRequest{
		Name: "迁移联调助手", MemoryScope: agents.MemoryScopeIsolated,
	})
	if err != nil {
		t.Fatalf("创建 isolated 智能体失败: %v", err)
	}
	agentID := iso.ID

	// 全局池已有的那条（与独立池一条内容相同）：提到过 2 次，最近提及 t1
	// 截到毫秒：timestamptz 只有微秒精度，带纳秒的时间读回后 Equal 不成立
	base := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Millisecond)
	t1 := base
	t1Used := base.Add(-time.Hour)
	globTwin := poolMemory(t, ctx, db, userID, nil, "中文回答请用简体", TypePreference, 2, &t1, &t1Used)

	// 独立池三条：一条与全局重复（提到过 3 次、最近提及更晚）、两条独有
	aid := agentID
	t2 := base.Add(2 * time.Hour)
	t2Used := base.Add(3 * time.Hour)
	dup := poolMemory(t, ctx, db, userID, &aid, "中文回答请用简体", TypePreference, 3, &t2, &t2Used)
	uniqA := poolMemory(t, ctx, db, userID, &aid, "在做一个 Go 后端项目", TypeOngoing, 1, nil, nil)
	uniqB := poolMemory(t, ctx, db, userID, &aid, "偏好深色主题", TypePreference, 1, nil, nil)

	// 切换记忆范围 isolated → global（agents 服务经窄接口触发迁移）
	memSvc := NewService(NewRepo(db), nil, nil, nil, nil, nopLogger())
	agSvc.SetMemoryPoolMigrator(memSvc)
	globalScope := agents.MemoryScopeGlobal
	if _, err := agSvc.Update(ctx, userID, agentID, agents.UpdateRequest{MemoryScope: &globalScope}); err != nil {
		t.Fatalf("切换记忆范围失败: %v", err)
	}

	// 独立池应为空（修复前：迁移撞主键整体回滚，三条全留在独立池）
	if rows := poolRows(t, db, userID, &aid); len(rows) != 0 {
		t.Fatalf("迁移后独立池应为空，还剩 %+v", rows)
	}

	// 全局池：原全局那条 + 两条独有的（id 原样保留、agent_id 为空）
	got := poolRows(t, db, userID, nil)
	if len(got) != 3 {
		t.Fatalf("全局池应有 3 条，得到 %+v", got)
	}
	byContent := map[string]poolRow{}
	for _, r := range got {
		byContent[r.Content] = r
	}
	// 重复那条：全局版本优先，独立池的删除；提及次数合并（2+3）、
	// 最近提及 / 最近使用取较晚的独立池时间
	var globStats struct {
		mention  int
		mentT    *time.Time
		usedT    *time.Time
		twinGone bool
	}
	if err := db.Raw(`SELECT mention_count, last_mentioned_at, last_used_at,
			NOT EXISTS (SELECT 1 FROM memories WHERE id = ?) AS twin_gone
		FROM memories WHERE id = ?`, dup.ID, globTwin.ID).
		Row().Scan(&globStats.mention, &globStats.mentT, &globStats.usedT, &globStats.twinGone); err != nil {
		t.Fatalf("查询合并结果失败: %v", err)
	}
	if !globStats.twinGone {
		t.Fatal("独立池里与全局重复的那条应被删除")
	}
	if globStats.mention != 5 {
		t.Fatalf("提及次数应合并为 2+3=5，得到 %d", globStats.mention)
	}
	if globStats.mentT == nil || !globStats.mentT.Equal(t2) {
		t.Fatalf("最近提及应取较晚的独立池时间 %v，得到 %v", t2, globStats.mentT)
	}
	if globStats.usedT == nil || !globStats.usedT.Equal(t2Used) {
		t.Fatalf("最近使用应取较晚的独立池时间 %v，得到 %v", t2Used, globStats.usedT)
	}
	// 两条独有的：同 id 出现在全局池
	for content, wantID := range map[string]string{
		"在做一个 Go 后端项目": uniqA.ID,
		"偏好深色主题":       uniqB.ID,
	} {
		r, ok := byContent[content]
		if !ok {
			t.Fatalf("全局池缺少迁移来的记忆 %q：%+v", content, got)
		}
		if r.ID != wantID {
			t.Fatalf("迁移应保留原 id %s，得到 %s", wantID, r.ID)
		}
		var aid any
		if err := db.Raw(`SELECT agent_id FROM memories WHERE id = ?`, wantID).Row().Scan(&aid); err != nil {
			t.Fatal(err)
		}
		if aid != nil {
			t.Fatalf("迁移后 agent_id 应为 NULL，得到 %v", aid)
		}
	}

	// 再切回 isolated：全局池不回迁（全局池是共享的，别人的记忆不能搬进独立池）
	isoScope := agents.MemoryScopeIsolated
	if _, err := agSvc.Update(ctx, userID, agentID, agents.UpdateRequest{MemoryScope: &isoScope}); err != nil {
		t.Fatalf("切回 isolated 失败: %v", err)
	}
	if rows := poolRows(t, db, userID, &aid); len(rows) != 0 {
		t.Fatalf("切回 isolated 不应回迁，独立池出现 %+v", rows)
	}
	if rows := poolRows(t, db, userID, nil); len(rows) != 3 {
		t.Fatalf("切回 isolated 后全局池应原样保留 3 条，得到 %+v", rows)
	}
}

// TestIntMigratePoolRollbackKeepsPool 迁移中途出错时整个事务回滚、独立池
// 原样保留：用 BEFORE UPDATE 触发器让第二步（agent_id 置 NULL）失败，验证
// 第一步已做的「统计合并 + 删除重复」也被回滚。撤掉触发器后重跑迁移成功。
func TestIntMigratePoolRollbackKeepsPool(t *testing.T) {
	db := setupPoolInt(t)
	ctx := context.Background()
	userID := idgen.NewID()

	agSvc := agents.NewService(agents.NewRepo(db), nil, nil, nopLogger())
	iso, err := agSvc.Create(ctx, userID, agents.CreateRequest{
		Name: "回滚联调助手", MemoryScope: agents.MemoryScopeIsolated,
	})
	if err != nil {
		t.Fatalf("创建 isolated 智能体失败: %v", err)
	}
	agentID := iso.ID

	base := time.Now().UTC().Add(-24 * time.Hour)
	globTwin := poolMemory(t, ctx, db, userID, nil, "回答要带引用来源", TypePreference, 2, &base, nil)
	aid := agentID
	t2 := base.Add(time.Hour)
	dup := poolMemory(t, ctx, db, userID, &aid, "回答要带引用来源", TypePreference, 3, &t2, nil)
	uniq := poolMemory(t, ctx, db, userID, &aid, "备忘录都放在工作台", TypeOngoing, 1, nil, nil)

	// 注入第二步失败：该用户的行做 agent_id 非空 → NULL 的更新时抛异常
	//（函数与触发器名带用户片段，避免共享测试库上互相干扰；用完即删）
	fn := "mem_mig_fail_" + idgen.NewID()[:8]
	if err := db.Exec(fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger AS $trg$
		BEGIN
			IF NEW.user_id = '%s' AND OLD.agent_id IS NOT NULL AND NEW.agent_id IS NULL THEN
				RAISE EXCEPTION '模拟迁移第二步失败';
			END IF;
			RETURN NEW;
		END
		$trg$ LANGUAGE plpgsql`, fn, userID)).Error; err != nil {
		t.Fatalf("创建注入触发器函数失败: %v", err)
	}
	trg := trgName(fn)
	if err := db.Exec(fmt.Sprintf(`
		CREATE TRIGGER %s BEFORE UPDATE ON memories
		FOR EACH ROW EXECUTE FUNCTION %s()`, trg, fn)).Error; err != nil {
		t.Fatalf("创建注入触发器失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON memories", trg)).Error
		_ = db.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", fn)).Error
	})

	if _, err := NewRepo(db).MigratePoolToGlobal(ctx, userID, agentID); err == nil {
		t.Fatal("注入失败后迁移应返回错误（事务回滚）")
	}

	// 回滚：独立池两条原样保留（agent_id 仍指向智能体），全局那条的统计
	// 未被合并、重复条目未被删
	rows := poolRows(t, db, userID, &aid)
	if len(rows) != 2 {
		t.Fatalf("迁移失败后独立池应原样保留 2 条，得到 %+v", rows)
	}
	var gMention int
	var gDupGone bool
	if err := db.Raw(`SELECT mention_count,
			NOT EXISTS (SELECT 1 FROM memories WHERE id = ?) AS dup_gone
		FROM memories WHERE id = ?`, dup.ID, globTwin.ID).
		Row().Scan(&gMention, &gDupGone); err != nil {
		t.Fatalf("查询回滚后的全局行失败: %v", err)
	}
	if gMention != 2 {
		t.Fatalf("回滚后全局行的提及次数不应被合并，应为 2，得到 %d", gMention)
	}
	if gDupGone {
		t.Fatal("回滚后独立池的重复条目不应被删除")
	}

	// 撤掉注入后重跑：迁移成功，独立池清空，独有那条同 id 入全局池
	if err := db.Exec(fmt.Sprintf("DROP TRIGGER %s ON memories", trg)).Error; err != nil {
		t.Fatal(err)
	}
	moved, err := NewRepo(db).MigratePoolToGlobal(ctx, userID, agentID)
	if err != nil {
		t.Fatalf("撤掉注入后迁移应成功: %v", err)
	}
	if moved != 1 {
		t.Fatalf("应迁入 1 条（重复那条被合并删除），得到 %d", moved)
	}
	if rows := poolRows(t, db, userID, &aid); len(rows) != 0 {
		t.Fatalf("重跑后独立池应为空，还剩 %+v", rows)
	}
	var gotAgentID *string
	var movedID string
	if err := db.Raw(`SELECT id::text, agent_id FROM memories WHERE id = ?`, uniq.ID).
		Row().Scan(&movedID, &gotAgentID); err != nil {
		t.Fatal(err)
	}
	if gotAgentID != nil {
		t.Fatalf("重跑迁移后 agent_id 应为 NULL，得到 %v", *gotAgentID)
	}
	var gMentionAfter int
	if err := db.Raw(`SELECT mention_count FROM memories WHERE id = ?`, globTwin.ID).
		Scan(&gMentionAfter).Error; err != nil {
		t.Fatal(err)
	}
	if gMentionAfter != 5 {
		t.Fatalf("重跑迁移后重复条目的统计应合并（2+3=5），得到 %d", gMentionAfter)
	}
}

// trgName 由函数名推导触发器名（保持一一对应）。
func trgName(fn string) string { return "trg_" + fn }
