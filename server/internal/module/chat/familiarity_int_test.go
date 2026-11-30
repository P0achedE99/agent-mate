package chat

// 交流量聚合（AgentUsageStats，熟悉度的数据源）的集成用例：需要真实
// PostgreSQL，设置环境变量才会执行（与使用画像的集成测试同一模式）：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:55432/agentmate?sslmode=disable' \
//	    go test ./internal/module/chat -run TestAgentUsageStats
//
// 真实库上验证 SQL 的「真正对话」口径：只数 origin = chat 的消息、空会话与
// 只有系统投递消息的会话不计、首末时间取对话消息的时间、归档与历史分支
// 照常计入、用户之间互相隔离、删消息后重算、零行返回 (0,0,nil,nil)；
// 并用 EXPLAIN 断言计划用上了迁移 000061 的 idx_conversations_user_agent。
// 测试数据按 user_id 前后各清一次，不依赖库的既有状态。

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// usageInt 的种子数据 ID（独立于使用画像用例的用户，互不干扰）。
var (
	usageIntUser = "01970000-0000-7000-8000-000000000101"
	usageIntAgX  = "01970000-0000-7000-8000-000000000201"
	usageIntAgY  = "01970000-0000-7000-8000-000000000202"
	usageIntAgZ  = "01970000-0000-7000-8000-000000000203" // 从未有数据的智能体
)

func usageIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过交流量统计集成测试")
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
	// 空的一次性测试库也要先跑迁移（幂等；与包内 setupInt 的同一做法）
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db
}

func usageIntClean(t *testing.T, db *gorm.DB) {
	t.Helper()
	clean := func() {
		if err := db.Exec(`DELETE FROM messages WHERE user_id = ?`, usageIntUser).Error; err != nil {
			t.Fatalf("清理测试消息失败: %v", err)
		}
		if err := db.Exec(`DELETE FROM conversations WHERE user_id = ?`, usageIntUser).Error; err != nil {
			t.Fatalf("清理测试会话失败: %v", err)
		}
	}
	clean()
	t.Cleanup(clean)
}

// usageIntConv 插一条会话（archived 可选）。
func usageIntConv(t *testing.T, db *gorm.DB, agentID string, archived bool) string {
	t.Helper()
	id := uuid.NewString()
	if err := db.Exec(`INSERT INTO conversations (id, user_id, agent_id, archived) VALUES (?, ?, ?, ?)`,
		id, usageIntUser, agentID, archived).Error; err != nil {
		t.Fatalf("插入测试会话失败: %v", err)
	}
	return id
}

// usageIntMsg 插一条消息（role / origin / created_at 自定）。
func usageIntMsg(t *testing.T, db *gorm.DB, convID, role, origin string, at time.Time) string {
	t.Helper()
	id := uuid.NewString()
	if err := db.Exec(`INSERT INTO messages
		(id, conversation_id, user_id, role, content, origin, status, created_at)
		VALUES (?, ?, ?, ?, '', ?, 'completed', ?)`,
		id, convID, usageIntUser, role, origin, at).Error; err != nil {
		t.Fatalf("插入测试消息失败: %v", err)
	}
	return id
}

// usageIntStats 调 Repo 的聚合并拍平成便于断言的四元组。
func usageIntStats(t *testing.T, db *gorm.DB, agentID string) (int64, int64, *time.Time, *time.Time) {
	t.Helper()
	repo := NewRepo(db)
	row, err := repo.AgentUsageStats(context.Background(), usageIntUser, agentID)
	if err != nil {
		t.Fatalf("交流量聚合失败: %v", err)
	}
	return row.Conversations, row.Messages, row.FirstChattedAt, row.LastActiveAt
}

// usageTimeEqual 判断可空时间相等（都 nil 视为相等）。
func usageTimeEqual(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == want
	}
	return got.Equal(*want)
}

func TestAgentUsageStatsAggregation(t *testing.T) {
	db := usageIntDB(t)
	usageIntClean(t, db)

	// 时间锚：t1 < t2 < t3 < t4（UTC，库里 timestamptz 存的是绝对时刻）
	base := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	t1, t2, t3, t4 := base, base.Add(time.Hour), base.Add(2*time.Hour), base.Add(3*time.Hour)

	// conv1（X）：一条用户、一条助手（t2），之后系统投了一条提醒（t3）——
	// 提醒刷新了 last_message_at，但「最近对话」应停在 t2
	conv1 := usageIntConv(t, db, usageIntAgX, false)
	usageIntMsg(t, db, conv1, RoleUser, OriginChat, t1)
	usageIntMsg(t, db, conv1, RoleAssistant, OriginChat, t2)
	usageIntMsg(t, db, conv1, RoleAssistant, OriginReminder, t3)

	// conv2（X）：只有系统投递（自动化结果），整条会话不算「聊过」
	conv2 := usageIntConv(t, db, usageIntAgX, false)
	usageIntMsg(t, db, conv2, RoleAssistant, OriginAutomation, t3)

	// conv3（X）：空会话，一条消息都没有
	_ = usageIntConv(t, db, usageIntAgX, false)

	// conv4（X，归档）：一条更晚的对话消息——归档照常计入，最近活跃推到 t4
	conv4 := usageIntConv(t, db, usageIntAgX, true)
	usageIntMsg(t, db, conv4, RoleUser, OriginChat, t4)

	// convY（Y）：另一智能体的对话，不得串到 X 的结果里
	convY := usageIntConv(t, db, usageIntAgY, false)
	usageIntMsg(t, db, convY, RoleUser, OriginChat, t2)
	usageIntMsg(t, db, convY, RoleAssistant, OriginChat, t3)

	convX, msgsX, firstX, lastX := usageIntStats(t, db, usageIntAgX)
	// 会话：conv1 与 conv4（conv2 只有系统投递、conv3 空）；消息：3 条对话
	if convX != 2 || msgsX != 3 {
		t.Fatalf("X 的交流量应 (2 会话, 3 消息)，得到 (%d, %d)", convX, msgsX)
	}
	if !usageTimeEqual(firstX, &t1) {
		t.Fatalf("首次对话应是首条对话消息 t1，得到 %v", firstX)
	}
	if !usageTimeEqual(lastX, &t4) {
		t.Fatalf("最近活跃应是末条对话消息 t4（不含 t3 的系统提醒），得到 %v", lastX)
	}

	// 用户隔离：Y 自己的口径不受 X 影响
	convYn, msgsY, firstY, lastY := usageIntStats(t, db, usageIntAgY)
	if convYn != 1 || msgsY != 2 {
		t.Fatalf("Y 的交流量应 (1, 2)，得到 (%d, %d)", convYn, msgsY)
	}
	if !usageTimeEqual(firstY, &t2) || !usageTimeEqual(lastY, &t3) {
		t.Fatalf("Y 的首末时间应取自己的对话消息，得到 %v / %v", firstY, lastY)
	}

	// 零行：从未聊过的智能体返回 (0, 0, nil, nil)
	convZ, msgsZ, firstZ, lastZ := usageIntStats(t, db, usageIntAgZ)
	if convZ != 0 || msgsZ != 0 || firstZ != nil || lastZ != nil {
		t.Fatalf("零行应返回 (0,0,nil,nil)，得到 (%d,%d,%v,%v)", convZ, msgsZ, firstZ, lastZ)
	}

	// 删掉 conv4 的对话消息后重算：conv4 不再计入，最近活跃回到 t2
	var conv4MsgID string
	if err := db.Raw(`SELECT id FROM messages WHERE conversation_id = ? LIMIT 1`, conv4).
		Scan(&conv4MsgID).Error; err != nil || conv4MsgID == "" {
		t.Fatalf("读取 conv4 消息失败: %v", err)
	}
	if err := db.Exec(`DELETE FROM messages WHERE id = ?`, conv4MsgID).Error; err != nil {
		t.Fatalf("删除测试消息失败: %v", err)
	}
	convX, msgsX, _, lastX = usageIntStats(t, db, usageIntAgX)
	if convX != 1 || msgsX != 2 {
		t.Fatalf("删消息后 X 的交流量应 (1, 2)，得到 (%d, %d)", convX, msgsX)
	}
	if !usageTimeEqual(lastX, &t2) {
		t.Fatalf("删消息后最近活跃应回到 t2，得到 %v", lastX)
	}
}

// TestAgentUsageStatsPlanUsesIndex EXPLAIN 断言：计划必须用上迁移 000061 的
// idx_conversations_user_agent（这是把每轮生成的事实行查询收敛进索引内的
// 前提）。测试表的行数极少，优化器可能更喜欢顺序扫描——用事务里的
// SET LOCAL enable_seqscan = off 强制走索引路径，断言的正是「该查询能用上
// 这个复合索引」而不是「小表上的成本比较结果」。
func TestAgentUsageStatsPlanUsesIndex(t *testing.T) {
	db := usageIntDB(t)
	usageIntClean(t, db)
	conv := usageIntConv(t, db, usageIntAgX, false)
	usageIntMsg(t, db, conv, RoleUser, OriginChat, time.Now().UTC())

	// 与 agentUsageStatsSQL 同一份文本，参数按占位顺序内联成字面量（EXPLAIN
	// 的参数化语句可能走通用计划形状，字面量才能拿到真实路径；ID 是本文件
	// 的固定测试常量，不存在注入面）
	q := strings.Replace(agentUsageStatsSQL, "?", "'"+usageIntUser+"'", 1)
	q = strings.Replace(q, "?", "'"+usageIntAgX+"'", 1)
	explain := "EXPLAIN " + q

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("开启事务失败: %v", tx.Error)
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.Exec(`SET LOCAL enable_seqscan = off`).Error; err != nil {
		t.Fatalf("关闭顺序扫描失败: %v", err)
	}
	var lines []struct {
		QueryPlan string `gorm:"column:QUERY PLAN"`
	}
	if err := tx.Raw(explain).Scan(&lines).Error; err != nil {
		t.Fatalf("EXPLAIN 失败: %v", err)
	}
	var plan strings.Builder
	for _, l := range lines {
		plan.WriteString(l.QueryPlan)
		plan.WriteString("\n")
	}
	if !strings.Contains(plan.String(), "idx_conversations_user_agent") {
		t.Fatalf("执行计划应使用 idx_conversations_user_agent，实际计划:\n%s", plan.String())
	}
}
