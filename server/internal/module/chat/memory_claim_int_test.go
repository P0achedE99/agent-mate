package chat

// 记忆领取 SQL 的真库回归：ClaimMemoryCandidates 的条件都在 SQL 里，
// 假仓储测试（memory_hooks_test.go）覆盖不到它——uuid 上的 MAX 聚合在
// PostgreSQL 17 以下直接报 function max(uuid) does not exist，领取完全
// 无法工作，就是从这里漏出去的（2026-11-27 修复，见该查询的水位子查询）。
// 需要 AGENTMATE_TEST_PG_DSN，未设置则跳过；Redis 不需要。
import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

func TestClaimMemoryCandidatesSQL(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过领取 SQL 集成测试")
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

	ctx := context.Background()
	repo := NewRepo(db)
	userID := idgen.NewID()
	past := time.Now().UTC().Add(-30 * time.Minute)

	// 会话：开着记忆、空闲超阈值
	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "领取 SQL 回归", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}

	// 两条用户消息（没有助手消息视为可抽取）；v7 时间有序，第二条更大
	msg1 := idgen.NewID()
	time.Sleep(2 * time.Millisecond) // 错开毫秒，保证第二条 ID 严格更大
	msg2 := idgen.NewID()
	for id := range map[string]struct{}{msg1: {}, msg2: {}} {
		m := &Message{
			ID: id, ConversationID: conv.ID, UserID: userID, IsRoot: id == msg1,
			Role: "user", Content: "接线回归消息 " + id, Status: "completed",
			CreatedAt: past,
		}
		if err := repo.InsertMessage(ctx, m); err != nil {
			t.Fatalf("插消息失败: %v", err)
		}
	}

	// findConv 在领取结果里找本会话的行（共享测试库里有历史遗留的空闲
	// 会话，领取会一并返回，所以按会话过滤断言）。
	findConv := func(rows []MemoryClaimRow) *MemoryClaimRow {
		for i := range rows {
			if rows[i].ID == conv.ID {
				return &rows[i]
			}
		}
		return nil
	}

	// 领取：本会话应出现在结果里，until 是最新一条消息
	got, err := repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatalf("领取查询应可执行（回归：uuid 上的 MAX 聚合曾直接报错）: %v", err)
	}
	row := findConv(got)
	if row == nil || row.LatestMessageID != msg2 {
		t.Fatalf("应领到本会话且 until=%s，got %+v", msg2, got)
	}

	// 带排除集（关闭记忆的智能体集合）的领取：NOT IN 的绑定展开要在真库
	// 上验证，假仓储测不出语法错误。排除本会话的智能体后不应再领到它。
	got, err = repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, []string{conv.AgentID})
	if err != nil {
		t.Fatalf("带排除集的领取查询应可执行: %v", err)
	}
	if findConv(got) != nil {
		t.Fatalf("排除集里的智能体的会话不应被领取：%+v", got)
	}

	// 置在途、推进水位：之后没有新消息就不应再领到
	if marked, err := repo.ClaimMemoryMark(ctx, conv.ID, msg2, time.Now().UTC()); err != nil || !marked {
		t.Fatalf("置在途标记失败: %v marked=%v", err, marked)
	}
	if _, err := repo.FinishMemoryExtraction(ctx, conv.ID, msg2, true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatalf("水位推进后的领取查询应可执行: %v", err)
	}
	if findConv(got) != nil {
		t.Fatalf("水位已推进，本会话不应再领到：%+v", got)
	}

	// 追加一条更新的消息并刷新空闲时间：应再次领到，until 推进到新消息
	msg3 := idgen.NewID()
	m3 := &Message{
		ID: msg3, ConversationID: conv.ID, UserID: userID,
		Role: "user", Content: "追加消息", Status: "completed",
		CreatedAt: past.Add(5 * time.Minute),
	}
	if err := repo.InsertMessage(ctx, m3); err != nil {
		t.Fatal(err)
	}
	past2 := time.Now().UTC().Add(-12 * time.Minute)
	if err := repo.UpdateConversation(ctx, conv, map[string]any{"last_message_at": past2}); err != nil {
		t.Fatal(err)
	}
	got, err = repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatalf("追加消息后的领取查询应可执行: %v", err)
	}
	row = findConv(got)
	if row == nil || row.LatestMessageID != msg3 {
		t.Fatalf("应再次领到且 until=%s，got %+v", msg3, got)
	}
}

// TestClaimMemoryClaimedAtAndStuckRelease P2-1 的真库回归：领取写入
// memory_extract_claimed_at；「卡住」判定按领取时间而不是消息年龄——
// 刚领取的会话即便消息已空闲很久也不算卡住；释放不计失败次数、不推进
// 水位；释放后重投成功的任务能把水位推进（修复前会反复重复抽取）。
func TestClaimMemoryClaimedAtAndStuckRelease(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过领取 SQL 集成测试")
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

	ctx := context.Background()
	repo := NewRepo(db)
	svc := NewService(repo, nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
	userID := idgen.NewID()
	past := time.Now().UTC().Add(-2 * time.Hour) // 消息已经空闲很久

	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "领取时间回归", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })
	msgID := idgen.NewID()
	if err := repo.InsertMessage(ctx, &Message{
		ID: msgID, ConversationID: conv.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "领取时间回归消息", Status: "completed", CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}

	// 领取：claimed_at 写入
	rows, err := repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	var row *MemoryClaimRow
	for i := range rows {
		if rows[i].ID == conv.ID {
			row = &rows[i]
		}
	}
	if row == nil {
		t.Fatal("应领到本会话")
	}
	if marked, err := repo.ClaimMemoryMark(ctx, conv.ID, row.LatestMessageID, time.Now().UTC()); err != nil || !marked {
		t.Fatalf("领取标记失败: %v marked=%v", err, marked)
	}
	var claimed sql.NullTime
	if err := db.Raw(`SELECT memory_extract_claimed_at FROM conversations WHERE id = ?`, conv.ID).
		Scan(&claimed).Error; err != nil {
		t.Fatal(err)
	}
	if !claimed.Valid {
		t.Fatal("领取后 memory_extract_claimed_at 应被写入")
	}

	// 刚领取的会话不算卡住（修复前按消息年龄判定，这里会被判卡住）
	stuck, err := repo.ListMemoryStuck(ctx, time.Now().UTC().Add(-30*time.Minute), 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range stuck {
		if id == conv.ID {
			t.Fatal("刚领取的会话不应被判卡住（判定按领取时间，不按消息年龄）")
		}
	}

	// 领取时间退回 1 小时前：判卡住并释放；释放不计失败、不推进水位
	if err := db.Exec(`UPDATE conversations SET memory_extract_claimed_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Hour), conv.ID).Error; err != nil {
		t.Fatal(err)
	}
	n, err := svc.ReleaseStuckMemoryExtractions(ctx, time.Now().UTC().Add(-30*time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("应释放 1 条卡住任务: %d %v", n, err)
	}
	var c Conversation
	if err := db.Where("id = ?", conv.ID).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	if c.MemoryExtractScheduledUntil != nil || c.MemoryExtractClaimedAt != nil {
		t.Fatalf("释放后应清掉在途标记与领取时间: %+v", c)
	}
	if c.MemoryExtractFailures != 0 || c.MemoryExtractNextAttemptAt != nil {
		t.Fatalf("释放不应记失败次数或退避: %+v", c)
	}

	// 释放后重投成功：水位照样推进（修复前在途标记没了就推进不了）
	if _, err := repo.FinishMemoryExtraction(ctx, conv.ID, msgID, true, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("id = ?", conv.ID).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	if c.MemoryExtractedUntil == nil || *c.MemoryExtractedUntil != msgID {
		t.Fatalf("释放后成功的任务应推进水位到 %s，got %v", msgID, c.MemoryExtractedUntil)
	}
}

// TestReopenMemorySkipsBacklog 决定 22 的真库回归：会话关闭记忆期间说过
// 的话，重新打开时不补抽取——打开时把已抽取水位推到当时最新一条消息，
// 之后的新消息才参与抽取。
func TestReopenMemorySkipsBacklog(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过重开记忆的集成测试")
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

	ctx := context.Background()
	repo := NewRepo(db)
	// Update 只走会话表与消息表，不需要任何跨模块网关
	svc := NewService(repo, &fakeAgents{brief: AgentBriefDTO{ID: testAgentID}}, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
	userID := idgen.NewID()
	past := time.Now().UTC().Add(-time.Hour)

	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "重开记忆回归", MemoryEnabled: false,
		CreatedAt: past, UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })

	closedMsg := idgen.NewID() // 关闭期间说的话
	time.Sleep(2 * time.Millisecond)
	if err := repo.InsertMessage(ctx, &Message{
		ID: closedMsg, ConversationID: conv.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "关闭期间说的不想被记住的话", Status: "completed", CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}

	// 重新打开记忆：水位推到当时最新一条
	if _, err := svc.Update(ctx, userID, conv.ID, UpdateRequest{MemoryEnabled: boolPtr(true)}); err != nil {
		t.Fatalf("重开记忆失败: %v", err)
	}
	var c Conversation
	if err := db.Where("id = ?", conv.ID).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	if !c.MemoryEnabled || c.MemoryExtractedUntil == nil || *c.MemoryExtractedUntil != closedMsg {
		t.Fatalf("重开时应把水位推到最新一条消息 %s，got %+v", closedMsg, c)
	}

	// 关闭期间的消息不会被领取：水位之后没有新消息时领取不到本会话
	rows, err := repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == conv.ID {
			t.Fatal("关闭期间的消息不应被领取抽取")
		}
	}

	// 重开之后说的新话：正常领取，且 until 是新消息
	time.Sleep(2 * time.Millisecond)
	openMsg := idgen.NewID()
	now := time.Now().UTC().Add(-15 * time.Minute)
	if err := repo.InsertMessage(ctx, &Message{
		ID: openMsg, ConversationID: conv.ID, UserID: userID,
		Role: "user", Content: "重开之后说的话", Status: "completed", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateConversation(ctx, conv, map[string]any{"last_message_at": now}); err != nil {
		t.Fatal(err)
	}
	rows, err = repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got *MemoryClaimRow
	for i := range rows {
		if rows[i].ID == conv.ID {
			got = &rows[i]
		}
	}
	if got == nil || got.LatestMessageID != openMsg {
		t.Fatalf("重开后应正常领取新消息且 until=%s，got %+v", openMsg, rows)
	}
	// 抽取区间不含关闭期间的消息：after 已在 closedMsg
	msgs, err := svc.MessagesBetween(ctx, conv.ID, *c.MemoryExtractedUntil, got.LatestMessageID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.ID == closedMsg {
			t.Fatal("关闭期间的消息不应出现在抽取区间里")
		}
	}
}

// TestClaimMemoryCandidatesHugeExcludeSet 排除集真库回归（P3 修复）：
// 排除集改成单个 uuid[] 参数（<> ALL）后，关闭记忆的智能体数量超过驱动
// 65535 个绑定参数上限时领取 SQL 仍能执行——修复前排除集逐个绑定成
// NOT IN 列表，超过上限直接报错、全体抽取停摆。
func TestClaimMemoryCandidatesHugeExcludeSet(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过大排除集的集成测试")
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

	ctx := context.Background()
	repo := NewRepo(db)
	userID := idgen.NewID()
	past := time.Now().UTC().Add(-30 * time.Minute)

	// 批量造 65600 个关闭记忆的智能体（超过 65535 参数上限），真库一行
	// SQL 写入，用固定前缀方便清理
	const bulkDisabled = 65600
	if err := db.Exec(`INSERT INTO agents (id, user_id, name, memory_enabled)
		SELECT gen_random_uuid(), ?, 'bulk-disabled-' || g, FALSE
		FROM generate_series(1, ?) g`, userID, bulkDisabled).Error; err != nil {
		t.Fatalf("批量造关闭记忆的智能体失败: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Exec(`DELETE FROM agents WHERE name LIKE 'bulk-disabled-%'`).Error
	})

	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: idgen.NewID(),
		Title: "大排除集回归", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })
	msgID := idgen.NewID()
	if err := repo.InsertMessage(ctx, &Message{
		ID: msgID, ConversationID: conv.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "大排除集回归消息", Status: "completed", CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}

	var ids []string
	if err := db.Raw(`SELECT id FROM agents WHERE name LIKE 'bulk-disabled-%'`).Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != bulkDisabled {
		t.Fatalf("应造出 %d 个排除智能体，得到 %d", bulkDisabled, len(ids))
	}
	rows, err := repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 200, ids)
	if err != nil {
		t.Fatalf("超过 65535 个绑定参数的排除集应可执行（修复前 NOT IN 展开直接报错）: %v", err)
	}
	// 本会话的智能体不在排除集里：大排除集不应破坏排除语义之外的正常领取
	found := false
	for _, r := range rows {
		if r.ID == conv.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("不在排除集里的会话应被领取：%+v", rows)
	}
	// 对照：排除集只含一个 ID 时排除语义照常生效
	rows, err = repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 200, []string{conv.AgentID})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == conv.ID {
			t.Fatal("排除集里的智能体的会话不应被领取")
		}
	}
}

// TestPushMemoryWatermarksForAgentSQL 智能体记忆开关切换推水位的真库回归：
// 该智能体全部会话的水位推到各自最新一条消息、在途标记与领取时间清掉；
// 其他智能体的会话不动；推完后没有新消息就不会再被领取。
func TestPushMemoryWatermarksForAgentSQL(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过水位推进的集成测试")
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

	ctx := context.Background()
	repo := NewRepo(db)
	svc := NewService(repo, nil, nil, nil, nil, nil, nil, nil, nil, zerolog.Nop(), nil)
	userID := idgen.NewID()
	agent := idgen.NewID()
	otherAgent := idgen.NewID()
	past := time.Now().UTC().Add(-time.Hour)

	conv := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: agent,
		Title: "水位推进回归", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, conv.ID) })
	other := &Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: otherAgent,
		Title: "别的智能体", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := repo.CreateConversation(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.DeleteConversation(ctx, userID, other.ID) })

	msg1 := idgen.NewID()
	time.Sleep(2 * time.Millisecond)
	msg2 := idgen.NewID()
	for _, id := range []string{msg1, msg2} {
		if err := repo.InsertMessage(ctx, &Message{
			ID: id, ConversationID: conv.ID, UserID: userID, IsRoot: id == msg1,
			Role: "user", Content: "水位回归消息 " + id, Status: "completed", CreatedAt: past,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.InsertMessage(ctx, &Message{
		ID: idgen.NewID(), ConversationID: other.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "别的会话的消息", Status: "completed", CreatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	// 模拟一个已领取在途的任务（until 是较旧的消息）
	if _, err := repo.ClaimMemoryMark(ctx, conv.ID, msg1, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	affected, err := svc.PushMemoryWatermarksForAgent(ctx, agent)
	if err != nil {
		t.Fatal(err)
	}
	if affected != 1 {
		t.Fatalf("应只影响本智能体的 1 个会话: %d", affected)
	}
	var c Conversation
	if err := db.Where("id = ?", conv.ID).First(&c).Error; err != nil {
		t.Fatal(err)
	}
	if c.MemoryExtractedUntil == nil || *c.MemoryExtractedUntil != msg2 {
		t.Fatalf("水位应推到最新一条消息 %s，got %v", msg2, c.MemoryExtractedUntil)
	}
	if c.MemoryExtractScheduledUntil != nil || c.MemoryExtractClaimedAt != nil {
		t.Fatalf("在途标记与领取时间应清掉: %+v", c)
	}
	// 其他智能体的会话不动
	var oc Conversation
	if err := db.Where("id = ?", other.ID).First(&oc).Error; err != nil {
		t.Fatal(err)
	}
	if oc.MemoryExtractedUntil != nil {
		t.Fatalf("其他智能体的会话不应被推进: %v", oc.MemoryExtractedUntil)
	}
	// 水位之后没有新消息：领取不到本会话
	rows, err := repo.ClaimMemoryCandidates(ctx, time.Now().UTC().Add(-10*time.Minute), 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == conv.ID {
			t.Fatal("水位已推到最新，本会话不应再被领取")
		}
	}
}
