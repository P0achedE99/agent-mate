package chat

// 使用画像聚合的集成用例：需要真实 PostgreSQL（开发依赖栈），设置环境变量
// 才会执行（与 stats 模块的集成测试同一模式）：
//
//	AGENTMATE_TEST_PG_DSN='postgres://user:pass@127.0.0.1:5433/agentmate?sslmode=disable' \
//	    go test ./internal/module/chat -run TestProfileStats
//
// 真实库上验证窄接口的 SQL：合计（分角色 / 主动消息 / 工具调用）、按日与
// 按小时分桶的 UTC+8 口径、按智能体聚合的排序与截断、用户之间互相隔离。
// 测试数据按 user_id 前后各清一次，不依赖库的既有状态。

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// profileIntCST 是断言分桶用的固定时区，与 profile_stats.go 的口径一致。
var profileIntCST = time.FixedZone("UTC+8", 8*3600)

// profileIntUsers 是种子数据的两个用户 ID（A 查询绝不能看到 B 的行）。
var (
	profileIntUserA = "01970000-0000-7000-8000-000000000001"
	profileIntUserB = "01970000-0000-7000-8000-000000000002"
	profileIntAgX   = "01970000-0000-7000-8000-0000000000aa"
	profileIntAgY   = "01970000-0000-7000-8000-0000000000bb"
)

func profileIntDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过使用画像集成测试")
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
	return db
}

func profileIntClean(t *testing.T, db *gorm.DB) {
	t.Helper()
	clean := func() {
		for _, uid := range []string{profileIntUserA, profileIntUserB} {
			if err := db.Exec(`DELETE FROM messages WHERE user_id = ?`, uid).Error; err != nil {
				t.Fatalf("清理测试消息失败: %v", err)
			}
			if err := db.Exec(`DELETE FROM conversations WHERE user_id = ?`, uid).Error; err != nil {
				t.Fatalf("清理测试会话失败: %v", err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
}

func profileIntConv(t *testing.T, db *gorm.DB, userID, agentID string) string {
	t.Helper()
	id := uuid.NewString()
	if err := db.Exec(`INSERT INTO conversations (id, user_id, agent_id) VALUES (?, ?, ?)`,
		id, userID, agentID).Error; err != nil {
		t.Fatalf("插入测试会话失败: %v", err)
	}
	return id
}

// profileIntMsg 插一条消息；toolCallsJSON 为空串表示空数组，"null" 表示
// 生产的「没有工具调用」形态（JSON null）。
func profileIntMsg(t *testing.T, db *gorm.DB, convID, userID, role, origin, toolCallsJSON string, at time.Time) {
	t.Helper()
	toolCalls := `[]`
	if toolCallsJSON != "" {
		toolCalls = toolCallsJSON
	}
	if err := db.Exec(`INSERT INTO messages
		(id, conversation_id, user_id, role, content, origin, tool_calls, status, created_at)
		VALUES (?, ?, ?, ?, '', ?, ?::jsonb, 'completed', ?)`,
		uuid.NewString(), convID, userID, role, origin, toolCalls, at).Error; err != nil {
		t.Fatalf("插入测试消息失败: %v", err)
	}
}

func TestProfileStatsAggregation(t *testing.T) {
	db := profileIntDB(t)
	profileIntClean(t, db)

	convA1 := profileIntConv(t, db, profileIntUserA, profileIntAgX)
	convA2 := profileIntConv(t, db, profileIntUserA, profileIntAgY)
	convB1 := profileIntConv(t, db, profileIntUserB, profileIntAgX)

	// 「今天」锚在库写入当天的 UTC+8 日历日：跨月边界附近跑也不失真
	today := time.Now().In(profileIntCST)
	today = time.Date(today.Year(), today.Month(), today.Day(), 10, 30, 0, 0, profileIntCST)
	yesterday := today.AddDate(0, 0, -1)
	outOfRange := today.AddDate(0, 0, -100)

	// A：今天 4 条（含 1 条主动提醒、2 次工具调用）、昨天 2 条（1 次工具调用）。
	// 没有工具调用的行按生产的真实形态写 JSON null（不是空数组）：合计里的
	// jsonb_array_length 遇到非数组会报错，这里必须覆盖到
	profileIntMsg(t, db, convA1, profileIntUserA, "user", "chat", "null", today)
	profileIntMsg(t, db, convA1, profileIntUserA, "assistant", "chat", `[{"call_id":"c1"},{"call_id":"c2"}]`, today)
	profileIntMsg(t, db, convA1, profileIntUserA, "assistant", "reminder", "null", today)
	profileIntMsg(t, db, convA2, profileIntUserA, "user", "chat", "null", today)
	profileIntMsg(t, db, convA1, profileIntUserA, "user", "chat", `[{"call_id":"c3"}]`, yesterday)
	profileIntMsg(t, db, convA1, profileIntUserA, "assistant", "chat", "null", yesterday)
	// A：区间外一条（绝不能计入）
	profileIntMsg(t, db, convA1, profileIntUserA, "user", "chat", "null", outOfRange)
	// B：两条（A 查询绝不能看到）
	profileIntMsg(t, db, convB1, profileIntUserB, "user", "chat", "null", today)
	profileIntMsg(t, db, convB1, profileIntUserB, "assistant", "chat", "null", today)

	svc := NewService(NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
	ctx := context.Background()
	start := time.Date(today.Year(), today.Month(), today.Day()-1, 0, 0, 0, 0, profileIntCST)
	end := time.Date(today.Year(), today.Month(), today.Day()+1, 0, 0, 0, 0, profileIntCST)

	got, err := svc.ProfileUsage(ctx, profileIntUserA, start, end)
	if err != nil {
		t.Fatalf("ProfileUsage 失败: %v", err)
	}

	// 合计：A 区间内 6 条（3 用户 3 助手，主动提醒以助手身份写入，计入
	// assistant_messages），会话 2 个去重
	if got.Totals.UserMessages != 3 || got.Totals.AssistantMessages != 3 {
		t.Fatalf("分角色消息数不对：%+v", got.Totals)
	}
	if got.Totals.Conversations != 2 {
		t.Fatalf("去重会话数应为 2，得到 %d", got.Totals.Conversations)
	}
	if got.Totals.ProactiveMessages != 1 {
		t.Fatalf("主动消息数应为 1，得到 %d", got.Totals.ProactiveMessages)
	}
	if got.Totals.ToolCalls != 3 {
		t.Fatalf("工具调用数应为 3，得到 %d", got.Totals.ToolCalls)
	}

	// 按日：昨天 2、今天 4；区间外不计
	if len(got.ByDay) != 2 || got.ByDay[0].Count != 2 || got.ByDay[1].Count != 4 {
		t.Fatalf("按日聚合不对：%+v", got.ByDay)
	}
	wantToday := today.Format("2006-01-02")
	wantYesterday := yesterday.Format("2006-01-02")
	if got.ByDay[0].Day != wantYesterday || got.ByDay[1].Day != wantToday {
		t.Fatalf("按日键不对：%+v（want %s/%s）", got.ByDay, wantYesterday, wantToday)
	}

	// 按小时：今天 10 点与昨天 10 点合并为 10 点桶 6 条
	if len(got.ByHour) != 1 || got.ByHour[0].Hour != 10 || got.ByHour[0].Count != 6 {
		t.Fatalf("按小时聚合不对：%+v", got.ByHour)
	}

	// 按智能体：X 5 条 1 会话、Y 1 条 1 会话，按消息数降序
	if len(got.ByAgent) != 2 {
		t.Fatalf("按智能体聚合应有 2 行：%+v", got.ByAgent)
	}
	if got.ByAgent[0].AgentID != profileIntAgX || got.ByAgent[0].Messages != 5 || got.ByAgent[0].Conversations != 1 {
		t.Fatalf("智能体 X 行不对：%+v", got.ByAgent[0])
	}
	if got.ByAgent[1].AgentID != profileIntAgY || got.ByAgent[1].Messages != 1 || got.ByAgent[1].Conversations != 1 {
		t.Fatalf("智能体 Y 行不对：%+v", got.ByAgent[1])
	}

	// 用户隔离：B 只看到自己的 2 条、1 个会话、0 工具调用
	gotB, err := svc.ProfileUsage(ctx, profileIntUserB, start, end)
	if err != nil {
		t.Fatalf("ProfileUsage(B) 失败: %v", err)
	}
	if gotB.Totals.UserMessages != 1 || gotB.Totals.AssistantMessages != 1 || gotB.Totals.Conversations != 1 || gotB.Totals.ToolCalls != 0 {
		t.Fatalf("B 的合计应只有自己的数据：%+v", gotB.Totals)
	}
	if len(gotB.ByAgent) != 1 || gotB.ByAgent[0].AgentID != profileIntAgX || gotB.ByAgent[0].Messages != 2 {
		t.Fatalf("B 的智能体榜不应混入 A 的数据：%+v", gotB.ByAgent)
	}
}

func TestProfileStatsDayBucketAtCSTMidnight(t *testing.T) {
	db := profileIntDB(t)
	profileIntClean(t, db)

	conv := profileIntConv(t, db, profileIntUserA, profileIntAgX)
	// UTC+8 的 2026-01-01 00:30 = UTC 2025-12-31 16:30：必须计入 1 月 1 日，
	// 证明分桶与现有用量统计的 UTC+8 日界一致（固定偏移，无夏令时）
	at := time.Date(2026, 1, 1, 0, 30, 0, 0, profileIntCST)
	profileIntMsg(t, db, conv, profileIntUserA, "user", "chat", "", at)

	repo := NewRepo(db)
	rows, err := repo.ProfileByDay(context.Background(), profileIntUserA,
		time.Date(2025, 12, 25, 0, 0, 0, 0, profileIntCST),
		time.Date(2026, 1, 8, 0, 0, 0, 0, profileIntCST))
	if err != nil {
		t.Fatalf("ProfileByDay 失败: %v", err)
	}
	if len(rows) != 1 || rows[0].Day != "2026-01-01" || rows[0].Count != 1 {
		t.Fatalf("UTC+8 零点后的消息应计入当天：%+v", rows)
	}
}
