package chat

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// mustOpenGorm 打开集成测试用的 GORM 连接。
func mustOpenGorm(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// 附件提取文本缓存的集成测试（迁移 000031）：需要真实 PostgreSQL，
// 设置 AGENTMATE_TEST_PG_DSN 才会执行，未设置则跳过（不连开发库）。
// 验证四件事：迁移 up → down → up 可重复；提取结果落库后可读回
// （元数据列与 content / page_offsets）；重复 upsert 覆盖提取列并保留
// 摘要列；未引用清理只删「已无任何消息附件引用」的记录，仍被引用的保留。
func TestAttachmentTextMigrationAndPersistence(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过附件提取缓存集成测试")
	}
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开数据库连接失败: %v", err)
	}
	defer sqlDB.Close()
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}

	execFile := func(name string) {
		t.Helper()
		// 本文件在 internal/module/chat 下，迁移目录在仓库 server/migrations：
		// 相对路径从这里数是三级
		raw, err := os.ReadFile("../../../migrations/" + name)
		if err != nil {
			t.Fatalf("读取迁移文件 %s 失败: %v", name, err)
		}
		if _, err := sqlDB.Exec(string(raw)); err != nil {
			t.Fatalf("执行迁移文件 %s 失败: %v", name, err)
		}
	}
	tableExists := func() bool {
		t.Helper()
		var exists bool
		if err := sqlDB.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'attachment_texts')`,
		).Scan(&exists); err != nil {
			t.Fatalf("查询表存在性失败: %v", err)
		}
		return exists
	}

	// up → down → up 可重复：down 删表，up 重建后仍可正常写入
	if !tableExists() {
		t.Fatal("迁移到最新后 attachment_texts 应存在")
	}
	execFile("000031_attachment_texts.down.sql")
	if tableExists() {
		t.Fatal("回滚后 attachment_texts 应删除")
	}
	execFile("000031_attachment_texts.up.sql")
	if !tableExists() {
		t.Fatal("重新迁移后 attachment_texts 应存在")
	}

	repo := NewRepo(mustOpenGorm(t, dsn))
	ctx := context.Background()
	userID := idgen.NewID()
	fileID := idgen.NewID()

	// 落库与读回：元数据经 GetAttachmentText（不带正文），正文与偏移直接查列
	rec := &AttachmentText{
		FileID:        fileID,
		UserID:        userID,
		Kind:          "pdf",
		PageCount:     3,
		CharCount:     42,
		Content:       "第一页\n\n----- 第 2 页 -----\n\n第二页\n\n----- 第 3 页 -----\n\n第三页",
		PageOffsets:   PageOffsets{{Page: 1, Start: 0, End: 3}, {Page: 2, Start: 24, End: 27}, {Page: 3, Start: 48, End: 51}},
		SummaryStatus: AttachmentSummaryNone,
	}
	if err := repo.UpsertAttachmentText(ctx, rec); err != nil {
		t.Fatalf("提取缓存写入失败: %v", err)
	}
	row, err := repo.GetAttachmentText(ctx, userID, fileID)
	if err != nil || row == nil {
		t.Fatalf("提取缓存读回失败: row=%v err=%v", row, err)
	}
	if row.Kind != "pdf" || row.PageCount != 3 || row.CharCount != 42 {
		t.Fatalf("元数据读回不对: %+v", row)
	}
	if row.Content != "" {
		t.Fatalf("命中读取不应拉回正文列，得到 %d 字", len(row.Content))
	}
	var (
		content  string
		offsets  PageOffsets
		summary  *string
		summaryS string
	)
	if err := repo.db.Raw(
		`SELECT content, page_offsets, summary, summary_status FROM attachment_texts WHERE file_id = ?`,
		fileID,
	).Row().Scan(&content, &offsets, &summary, &summaryS); err != nil {
		t.Fatalf("正文读回失败: %v", err)
	}
	if content != rec.Content {
		t.Fatalf("正文读回不一致: %q", content)
	}
	if len(offsets) != 3 || offsets[2].Page != 3 || offsets[2].End != 51 {
		t.Fatalf("分页偏移读回不对: %+v", offsets)
	}
	if summary != nil || summaryS != AttachmentSummaryNone {
		t.Fatalf("摘要列初值不对: summary=%v status=%s", summary, summaryS)
	}

	// 重复 upsert 覆盖提取列、保留摘要列（模拟下一棒已生成摘要后再重新提取）
	if err := repo.db.Exec(
		`UPDATE attachment_texts SET summary = ?, summary_status = 'ready' WHERE file_id = ?`,
		"旧的摘要", fileID,
	).Error; err != nil {
		t.Fatal(err)
	}
	rec2 := &AttachmentText{
		FileID:      fileID,
		UserID:      userID,
		Kind:        "pdf",
		PageCount:   4,
		CharCount:   50,
		Content:     "重新提取的全文",
		PageOffsets: PageOffsets{{Page: 1, Start: 0, End: 7}},
	}
	if err := repo.UpsertAttachmentText(ctx, rec2); err != nil {
		t.Fatalf("二次 upsert 失败: %v", err)
	}
	row, _ = repo.GetAttachmentText(ctx, userID, fileID)
	if row == nil || row.PageCount != 4 {
		t.Fatalf("二次 upsert 应覆盖提取列: %+v", row)
	}
	if err := repo.db.Raw(
		`SELECT summary, summary_status FROM attachment_texts WHERE file_id = ?`,
		fileID,
	).Row().Scan(&summary, &summaryS); err != nil {
		t.Fatal(err)
	}
	if summary == nil || *summary != "旧的摘要" || summaryS != "ready" {
		t.Fatalf("二次 upsert 不应覆盖摘要列: summary=%v status=%s", summary, summaryS)
	}

	// 未引用清理：无消息引用的记录应被删除
	n, err := repo.DeleteUnreferencedAttachmentTexts(ctx, userID, []string{fileID})
	if err != nil || n != 1 {
		t.Fatalf("清理应删除 1 行: n=%d err=%v", n, err)
	}
	if row, _ := repo.GetAttachmentText(ctx, userID, fileID); row != nil {
		t.Fatal("清理后记录应不存在")
	}

	// 被消息引用的记录保留（正例）：插一条引用该文件的消息，清理不应删它；
	// 消息删除后同一口径的清理才生效
	refFile := idgen.NewID()
	if err := repo.UpsertAttachmentText(ctx, &AttachmentText{
		FileID:        refFile,
		UserID:        userID,
		Kind:          "txt",
		Content:       "仍被引用的全文",
		PageOffsets:   PageOffsets{{Page: 1, Start: 0, End: 7}},
		SummaryStatus: AttachmentSummaryNone,
	}); err != nil {
		t.Fatalf("被引用记录写入失败: %v", err)
	}
	msgID := idgen.NewID()
	attachmentsJSON := fmt.Sprintf(`[{"file_id": %q, "file_name": "ref.txt"}]`, refFile)
	// 参数化语句走 gorm：gorm 负责把 ? 改写成 $n（pgx 原生不认 ?）
	if err := repo.db.Exec(
		`INSERT INTO messages (id, conversation_id, user_id, role, content, attachments, status)
		 VALUES (?, ?, ?, 'user', '', ?::jsonb, 'completed')`,
		msgID, idgen.NewID(), userID, attachmentsJSON,
	).Error; err != nil {
		t.Fatalf("插入引用消息失败: %v", err)
	}
	if n, err := repo.DeleteUnreferencedAttachmentTexts(ctx, userID, []string{refFile}); err != nil || n != 0 {
		t.Fatalf("被消息引用的记录不应被清理: n=%d err=%v", n, err)
	}
	if row, _ := repo.GetAttachmentText(ctx, userID, refFile); row == nil {
		t.Fatal("被消息引用的记录应保留")
	}
	if err := repo.db.Exec(`DELETE FROM messages WHERE id = ?`, msgID).Error; err != nil {
		t.Fatalf("删除引用消息失败: %v", err)
	}
	if n, err := repo.DeleteUnreferencedAttachmentTexts(ctx, userID, []string{refFile}); err != nil || n != 1 {
		t.Fatalf("引用消失后清理应删除 1 行: n=%d err=%v", n, err)
	}
	if row, _ := repo.GetAttachmentText(ctx, userID, refFile); row != nil {
		t.Fatal("引用消失后记录应不存在")
	}
}
