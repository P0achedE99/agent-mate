package chat

// 滚动摘要 SQL 的真库回归：新列的形状与全部条件更新（领取互斥、按领取
// 时间的落库/释放、卡住清理、触发计数）都在手写 SQL 里，假仓储覆盖不到。
// 需要 AGENTMATE_TEST_PG_DSN，未设置则跳过。
import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

func newSummaryTestDB(t *testing.T) (*gorm.DB, func()) {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过摘要 SQL 集成测试")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	return db, func() { _ = sqlDB.Close() }
}

// newSummaryFixture 建一个测试会话与 n 条线性消息（v7 时间有序，错开毫秒），
// 返回会话 ID 与升序消息 ID。
func newSummaryFixture(t *testing.T, db *gorm.DB, n int) (string, []string) {
	t.Helper()
	ctx := context.Background()
	repo := NewRepo(db)
	userID := idgen.NewID()
	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "摘要集成回归", CreatedAt: time.Now().UTC().Add(-time.Hour), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		time.Sleep(2 * time.Millisecond) // 错开毫秒，保证 v7 ID 严格递增
		m := &Message{ID: idgen.NewID(), ConversationID: conv.ID, UserID: userID,
			Role: "user", Content: "摘要回归消息", Status: "completed", CreatedAt: time.Now().UTC()}
		if i > 0 {
			m.ParentMessageID = &ids[i-1]
		}
		if err := repo.InsertMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	return conv.ID, ids
}

// TestSummaryColumnsShape 迁移 000018 的列形状：四个新列在、旧预留列
// rolling_summary 已删；会话行模型的字段映射与默认值正确。
func TestSummaryColumnsShape(t *testing.T) {
	db, closeDB := newSummaryTestDB(t)
	defer closeDB()
	ctx := context.Background()
	repo := NewRepo(db)
	userID := idgen.NewID()
	conv := &Conversation{ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "摘要列形状", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })

	type colRow struct {
		ColumnName    string  `gorm:"column:column_name"`
		DataType      string  `gorm:"column:data_type"`
		IsNullable    string  `gorm:"column:is_nullable"`
		ColumnDefault *string `gorm:"column:column_default"`
	}
	var rows []colRow
	if err := db.Raw(`SELECT column_name, data_type, is_nullable, column_default
		FROM information_schema.columns
		WHERE table_name = 'conversations'
		  AND column_name IN ('summary_text', 'summary_upto_message_id', 'summary_claimed_at',
		      'summary_msg_count', 'rolling_summary')`).
		Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	cols := make(map[string]colRow, len(rows))
	for _, r := range rows {
		cols[r.ColumnName] = r
	}
	wantText, ok := cols["summary_text"]
	if !ok || wantText.DataType != "text" || wantText.IsNullable != "NO" ||
		wantText.ColumnDefault == nil || !strings.Contains(*wantText.ColumnDefault, "''") {
		t.Fatalf("summary_text 列形状不对: %+v", wantText)
	}
	wantUpto, ok := cols["summary_upto_message_id"]
	if !ok || wantUpto.DataType != "uuid" || wantUpto.IsNullable != "YES" {
		t.Fatalf("summary_upto_message_id 列形状不对: %+v", wantUpto)
	}
	wantClaimed, ok := cols["summary_claimed_at"]
	if !ok || wantClaimed.DataType != "timestamp with time zone" || wantClaimed.IsNullable != "YES" {
		t.Fatalf("summary_claimed_at 列形状不对: %+v", wantClaimed)
	}
	wantCount, ok := cols["summary_msg_count"]
	if !ok || wantCount.DataType != "integer" || wantCount.IsNullable != "NO" ||
		wantCount.ColumnDefault == nil || !strings.Contains(*wantCount.ColumnDefault, "0") {
		t.Fatalf("summary_msg_count 列形状不对: %+v", wantCount)
	}
	if _, ok := cols["rolling_summary"]; ok {
		t.Fatal("旧预留列 rolling_summary 应已被 000018 删除")
	}

	// 行模型映射与默认值：新会话 summary_text 为空串、两个指针为 nil
	c, err := repo.GetConversationAny(ctx, conv.ID)
	if err != nil || c == nil {
		t.Fatalf("读回会话失败: %v", err)
	}
	if c.SummaryText != "" || c.SummaryUptoMessageID != nil || c.SummaryClaimedAt != nil {
		t.Fatalf("新会话的摘要字段应为默认值: %+v", c)
	}
}

// TestSummaryConditionalUpdatesSQL 全部条件更新的真库回归：领取互斥、
// 按领取时间的落库与释放（不匹配时 0 行，落库连带写冗余覆盖条数）、
// 卡住清理只动过期的领取。
func TestSummaryConditionalUpdatesSQL(t *testing.T) {
	db, closeDB := newSummaryTestDB(t)
	defer closeDB()
	ctx := context.Background()
	repo := NewRepo(db)
	convID, ids := newSummaryFixture(t, db, 3)

	// 领取互斥：第一个领到，第二个领不到
	now := time.Now().UTC()
	if ok, err := repo.ClaimSummaryMark(ctx, convID, now); err != nil || !ok {
		t.Fatalf("首次领取应成功: %v %v", ok, err)
	}
	if ok, err := repo.ClaimSummaryMark(ctx, convID, time.Now().UTC()); err != nil || ok {
		t.Fatalf("重复领取应返回 0 行: %v %v", ok, err)
	}

	// 落库：领取时间不匹配（被别的实例接手）时 0 行、不写任何字段
	if ok, err := repo.FinishSummary(ctx, convID, now.Add(time.Minute), "错误来源的摘要", ids[1], 2); err != nil || ok {
		t.Fatalf("领取时间不匹配的落库应返回 0 行: %v %v", ok, err)
	}
	c, err := repo.GetConversationAny(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if c.SummaryText != "" || c.SummaryUptoMessageID != nil || c.SummaryClaimedAt == nil || c.SummaryMsgCount != 0 {
		t.Fatalf("不匹配的落库不应改动会话: %+v", c)
	}

	// 落库：领取时间匹配时写摘要正文、覆盖点与冗余覆盖条数并清掉领取时间
	if ok, err := repo.FinishSummary(ctx, convID, now, "真库摘要", ids[1], 2); err != nil || !ok {
		t.Fatalf("落库应生效: %v %v", ok, err)
	}
	c, err = repo.GetConversationAny(ctx, convID)
	if err != nil {
		t.Fatal(err)
	}
	if c.SummaryText != "真库摘要" || c.SummaryUptoMessageID == nil || *c.SummaryUptoMessageID != ids[1] ||
		c.SummaryClaimedAt != nil || c.SummaryMsgCount != 2 {
		t.Fatalf("落库结果不对: %+v", c)
	}

	// 释放：领取时间不匹配返回 false；匹配时清掉领取标记
	if ok, err := repo.ClaimSummaryMark(ctx, convID, now); err != nil || !ok {
		t.Fatalf("重新领取应成功: %v %v", ok, err)
	}
	if ok, err := repo.ReleaseSummaryClaim(ctx, convID, now.Add(time.Hour)); err != nil || ok {
		t.Fatalf("领取时间不匹配的释放应返回 0 行: %v %v", ok, err)
	}
	if ok, err := repo.ReleaseSummaryClaim(ctx, convID, now); err != nil || !ok {
		t.Fatalf("释放应生效: %v %v", ok, err)
	}
	if c, err = repo.GetConversationAny(ctx, convID); err != nil || c.SummaryClaimedAt != nil {
		t.Fatalf("释放后领取时间应为空: %+v %v", c, err)
	}

	// 卡住清理：只动领取时间早于阈值的行
	stale := time.Now().UTC().Add(-time.Hour)
	fresh := time.Now().UTC()
	if err := db.Exec(`UPDATE conversations SET summary_claimed_at = ? WHERE id = ?`, stale, convID).Error; err != nil {
		t.Fatal(err)
	}
	otherID, _ := newSummaryFixture(t, db, 1)
	if err := db.Exec(`UPDATE conversations SET summary_claimed_at = ? WHERE id = ?`, fresh, otherID).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := repo.ReleaseStuckSummaryClaims(ctx, time.Now().UTC().Add(-10*time.Minute)); err != nil || n < 1 {
		t.Fatalf("应至少清理自己造的那条卡住任务: %d %v", n, err)
	}
	if c, err = repo.GetConversationAny(ctx, convID); err != nil || c.SummaryClaimedAt != nil {
		t.Fatalf("过期的领取应被清理: %+v %v", c, err)
	}
	if c, err = repo.GetConversationAny(ctx, otherID); err != nil || c.SummaryClaimedAt == nil {
		t.Fatalf("新鲜的领取不应被清理: %+v %v", c, err)
	}

	// 卡住释放走服务入口（周期任务的实际调用路径），不计失败、无其他副作用
	if err := db.Exec(`UPDATE conversations SET summary_claimed_at = ? WHERE id = ?`, stale, convID).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewService(repo, nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
	if err := svc.ReleaseStuckSummaryTasks(ctx); err != nil {
		t.Fatalf("周期任务入口失败: %v", err)
	}
	if c, err = repo.GetConversationAny(ctx, convID); err != nil || c.SummaryClaimedAt != nil {
		t.Fatalf("周期任务入口应清理卡住的领取: %+v %v", c, err)
	}
}
