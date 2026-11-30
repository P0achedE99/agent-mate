package knowledge

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（含 pgvector，跑全量迁移到最新）。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 才会执行，例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:15433/agentmate_test_knowledge?sslmode=disable' \
//	  go test ./internal/module/knowledge -run Int
//
// 数据库用专用测试库（不要指向 5433 的开发库）。手写 SQL 覆盖面：
// 建表与形状约束、表达式 HNSW 部分索引、向量查询、中文 tsquery、
// 事务整体替换分块、领取互斥、迁移 up/down 成对。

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
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过知识库集成测试")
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

func TestIntMigrationCreatesTables(t *testing.T) {
	db := setupInt(t)
	for _, table := range []string{"knowledge_bases", "knowledge_documents", "knowledge_chunks"} {
		var n int64
		if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = ?`, table).
			Scan(&n).Error; err != nil || n != 1 {
			t.Fatalf("表 %s 应存在: n=%d err=%v", table, n, err)
		}
	}
	// 形状约束生效：非法 overlap 拒绝
	userID := idgen.NewID()
	if err := db.Exec(`INSERT INTO knowledge_bases
		(id, user_id, name, description, visibility, embedding_provider_id, embedding_model,
		 embedding_dims, chunk_config, rerank, created_at, updated_at)
		VALUES (?, ?, '坏配置', '', 'private', ?, 'm', 4,
		        '{"strategy":"fixed","chunk_size":200,"overlap":300,"separator":"\n\n"}'::jsonb,
		        TRUE, now(), now())`,
		idgen.NewID(), userID, idgen.NewID()).Error; err == nil {
		t.Fatalf("overlap >= chunk_size 应被形状约束拒绝")
	}
}

func TestIntPartialIndexes(t *testing.T) {
	db := setupInt(t)
	var names []string
	if err := db.Raw(`SELECT indexname FROM pg_indexes WHERE tablename = 'knowledge_chunks'`).
		Scan(&names).Error; err != nil {
		t.Fatalf("查询索引失败: %v", err)
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{
		"idx_knowledge_chunks_doc",
		"idx_knowledge_chunks_kb_dims",
		"idx_knowledge_chunks_embedding_hnsw",
		"idx_knowledge_chunks_tsv",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("缺索引 %s，实际: %s", want, joined)
		}
	}
	// 文档表的部分索引
	var docIdx []string
	if err := db.Raw(`SELECT indexname FROM pg_indexes WHERE tablename = 'knowledge_documents'`).
		Scan(&docIdx).Error; err != nil {
		t.Fatalf("查询索引失败: %v", err)
	}
	docJoined := strings.Join(docIdx, ",")
	if !strings.Contains(docJoined, "idx_knowledge_documents_retry_due") ||
		!strings.Contains(docJoined, "idx_knowledge_documents_stuck") {
		t.Fatalf("文档表缺部分索引: %s", docJoined)
	}
}

// intKB 是集成用例的一套装置：真实 Repo + 假网关（模型/文件/对象）。
type intKB struct {
	svc    *Service
	repo   *Repo
	kbID   string
	userID string
}

func newIntKB(t *testing.T, db *gorm.DB) *intKB {
	t.Helper()
	fx := newIngestFixture(t)
	repo := NewRepo(db)
	svc := NewService(repo, fx.files, fx.objects, fx.models, nil, fx.ocr, fx.parser, &fakeEvents{}, nil, &fakeMQ{}, testLogger())
	dto, err := svc.CreateKB(context.Background(), fx.userID, KnowledgeBaseCreateRequest{Name: "集成-" + idgen.NewID()[:8]})
	if err != nil {
		t.Fatalf("建库失败: %v detail=%s", err, errs.From(err).Detail())
	}
	return &intKB{svc: svc, repo: repo, kbID: dto.ID, userID: fx.userID}
}

func TestIntVectorSearch(t *testing.T) {
	db := setupInt(t)
	ik := newIntKB(t, db)
	ctx := context.Background()
	// 直接落两套分块：一套与查询同向、一套正交
	a, b := idgen.NewID(), idgen.NewID()
	if err := ik.repo.CreateDoc(ctx, &KnowledgeDocument{
		ID: a, KnowledgeBaseID: ik.kbID, UserID: ik.userID, Title: "近文档",
		SourceType: SourceUpload, Kind: KindTXT, Status: StatusReady, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	if err := ik.repo.CreateDoc(ctx, &KnowledgeDocument{
		ID: b, KnowledgeBaseID: ik.kbID, UserID: ik.userID, Title: "远文档",
		SourceType: SourceUpload, Kind: KindTXT, Status: StatusReady, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	query := Vector{1, 0, 0, 0}
	for _, row := range []struct {
		docID string
		vec   Vector
	}{{a, Vector{1, 0, 0, 0}}, {b, Vector{0, 1, 0, 0}}} {
		if err := ik.repo.ReplaceChunks(ctx, &KnowledgeDocument{
			ID: row.docID, KnowledgeBaseID: ik.kbID, UserID: ik.userID, PageCount: 1, TokenCount: 3, CharCount: 10,
		}, []KnowledgeChunk{{
			ID: idgen.NewID(), KnowledgeBaseID: ik.kbID, DocumentID: row.docID, UserID: ik.userID,
			ChunkIndex: 0, Content: "正文内容", TokenCount: 3,
			Embedding: row.vec, EmbeddingDims: 4, CreatedAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatalf("写分块失败: %v", err)
		}
	}
	hits, err := ik.repo.VectorSearch(ctx, ik.kbID, 4, query, 5)
	if err != nil {
		t.Fatalf("向量检索失败: %v", err)
	}
	if len(hits) != 2 || hits[0].KnowledgeChunk.DocumentID != a {
		t.Fatalf("向量检索排序不对: %+v", hits)
	}
	if hits[0].Similarity < 0.99 {
		t.Fatalf("相似度应为 1: %v", hits[0].Similarity)
	}
	// 带维度条件：不存在的维度没有结果
	if got, _ := ik.repo.VectorSearch(ctx, ik.kbID, 1024, make(Vector, 1024), 5); len(got) != 0 {
		t.Fatalf("维度过滤应生效")
	}
	// 检索服务全链路（向量 + 关键词）
	hitsAll, err := ik.svc.Search(ctx, ik.userID, []string{ik.kbID}, SearchRequest{Query: "正文", Rerank: boolPtr(false)})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hitsAll) != 2 {
		t.Fatalf("检索应返回两块: %d", len(hitsAll))
	}
}

func TestIntKeywordTsQuery(t *testing.T) {
	db := setupInt(t)
	ik := newIntKB(t, db)
	ctx := context.Background()
	docID := idgen.NewID()
	if err := ik.repo.CreateDoc(ctx, &KnowledgeDocument{
		ID: docID, KnowledgeBaseID: ik.kbID, UserID: ik.userID, Title: "中文检索",
		SourceType: SourceUpload, Kind: KindTXT, Status: StatusReady, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	// 两个分块需要共存（ReplaceChunks 是整体替换，逐个写会互删），这里直写 SQL
	rows := []KnowledgeChunk{
		{ID: idgen.NewID(), KnowledgeBaseID: ik.kbID, DocumentID: docID, UserID: ik.userID,
			ChunkIndex: 0, Content: "量子计算机的原理", TokenCount: 7, Embedding: Vector{1, 0, 0, 0}, EmbeddingDims: 4, CreatedAt: time.Now().UTC()},
		{ID: idgen.NewID(), KnowledgeBaseID: ik.kbID, DocumentID: docID, UserID: ik.userID,
			ChunkIndex: 1, Content: "完全无关的一段文字", TokenCount: 8, Embedding: Vector{0, 1, 0, 0}, EmbeddingDims: 4, CreatedAt: time.Now().UTC()},
	}
	for i := range rows {
		if err := db.Exec(`INSERT INTO knowledge_chunks
			(id, knowledge_base_id, document_id, user_id, chunk_index, content, page, section,
			 token_count, embedding, embedding_dims, search_tsv, created_at)
			VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?::vector, ?, to_tsvector('simple', ?), now())`,
			rows[i].ID, rows[i].KnowledgeBaseID, rows[i].DocumentID, rows[i].UserID, rows[i].ChunkIndex,
			rows[i].Content, rows[i].TokenCount, rows[i].Embedding, rows[i].EmbeddingDims,
			SegmentText(rows[i].Content)).Error; err != nil {
			t.Fatalf("直写分块失败: %v", err)
		}
	}
	// 中文双字切分检索：「量子计算」命中第一块
	hits, err := ik.repo.KeywordSearch(ctx, ik.kbID, BuildTsQuery(BigramTokens("量子计算")), 5)
	if err != nil {
		t.Fatalf("关键词检索失败: %v", err)
	}
	if len(hits) != 1 || hits[0].KnowledgeChunk.Content != "量子计算机的原理" {
		t.Fatalf("中文 tsquery 检索不对: %+v", hits)
	}
	// 「量子计算机」也命中（全部双字词元 量子/子计/计算/算机/机的 都在正文里）
	hits, err = ik.repo.KeywordSearch(ctx, ik.kbID, BuildTsQuery(BigramTokens("量子计算机")), 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("多词元 AND 检索不对: %d %v", len(hits), err)
	}
	// 「计算原理」切出跨词词元「算原」（正文里没有），AND 语义下不命中——
	// 这是双字切分 + 短查询 AND 的既定取舍（长查询自动放宽为 OR）
	hits, err = ik.repo.KeywordSearch(ctx, ik.kbID, BuildTsQuery(BigramTokens("计算原理")), 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("跨词词元 AND 不命中才算对: %d %v", len(hits), err)
	}
	// 不相关查询无命中
	hits, err = ik.repo.KeywordSearch(ctx, ik.kbID, BuildTsQuery(BigramTokens("完全无关")), 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("应有 1 块命中: %d %v", len(hits), err)
	}
	hits, err = ik.repo.KeywordSearch(ctx, ik.kbID, BuildTsQuery(BigramTokens("猫猫狗狗")), 5)
	if err != nil || len(hits) != 0 {
		t.Fatalf("无关查询不应命中: %d %v", len(hits), err)
	}
}

func TestIntClaimMutexAndReplaceChunks(t *testing.T) {
	db := setupInt(t)
	ik := newIntKB(t, db)
	ctx := context.Background()
	docID := idgen.NewID()
	if err := ik.repo.CreateDoc(ctx, &KnowledgeDocument{
		ID: docID, KnowledgeBaseID: ik.kbID, UserID: ik.userID, Title: "领取与替换",
		SourceType: SourceUpload, Kind: KindTXT, Status: StatusPending, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	// 领取互斥
	ok1, err := ik.repo.ClaimDoc(ctx, docID)
	if err != nil || !ok1 {
		t.Fatalf("首次领取应成功: %v %v", ok1, err)
	}
	ok2, err := ik.repo.ClaimDoc(ctx, docID)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if ok2 {
		t.Fatalf("第二次领取应失败（互斥）")
	}
	doc, _ := ik.repo.GetDoc(ctx, docID)
	if doc.Attempts != 1 {
		t.Fatalf("领取应累加 attempts: %d", doc.Attempts)
	}
	// 事务整体替换分块：写一套再替换成另一套，旧块必须消失
	write := func(n int) {
		t.Helper()
		rows := make([]KnowledgeChunk, n)
		for i := range rows {
			rows[i] = KnowledgeChunk{
				ID: idgen.NewID(), KnowledgeBaseID: ik.kbID, DocumentID: docID, UserID: ik.userID,
				ChunkIndex: i, Content: fmt.Sprintf("分块 %d", i), TokenCount: 3,
				Embedding: Vector{1, 0, 0, 0}, EmbeddingDims: 4, CreatedAt: time.Now().UTC(),
			}
		}
		doc.PageCount, doc.TokenCount, doc.CharCount = 1, 3*n, 9*n
		if err := ik.repo.ReplaceChunks(ctx, doc, rows); err != nil {
			t.Fatalf("替换分块失败: %v", err)
		}
	}
	write(3)
	got, total, err := ik.repo.ListChunksByDoc(ctx, docID, 0, 100)
	if err != nil || total != 3 || len(got) != 3 {
		t.Fatalf("应有 3 块: %d %d %v", total, len(got), err)
	}
	write(1)
	_, total, _ = ik.repo.ListChunksByDoc(ctx, docID, 0, 100)
	if total != 1 {
		t.Fatalf("整体替换后应只剩 1 块: %d", total)
	}
	doc, _ = ik.repo.GetDoc(ctx, docID)
	if doc.Status != StatusReady || doc.ChunkCount != 1 || doc.ProcessedAt == nil {
		t.Fatalf("替换后文档应就绪: %s %d", doc.Status, doc.ChunkCount)
	}
}

func TestIntMigrationDownUp(t *testing.T) {
	db := setupInt(t)
	intMu.Lock()
	defer intMu.Unlock()
	var current int
	if err := db.Raw(`SELECT version FROM schema_migrations`).Scan(&current).Error; err != nil {
		t.Fatalf("读版本失败: %v", err)
	}
	if current != 17 {
		t.Skipf("当前库版本是 %d（并行迁移已推进），跳过 000017 的 down/up 用例", current)
	}
	// down：等价于 000017 的 down（migrations 包只暴露 Up）
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS knowledge_chunks`,
		`DROP TABLE IF EXISTS knowledge_documents`,
		`DROP TABLE IF EXISTS knowledge_bases`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("回滚失败: %v", err)
		}
	}
	if err := db.Exec(`UPDATE schema_migrations SET version = ?, dirty = false`, 16).Error; err != nil {
		t.Fatalf("回拨版本失败: %v", err)
	}
	// up：重放到最新，表应恢复
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("取连接失败: %v", err)
	}
	if err := migrations.Up(sqlDB); err != nil {
		t.Fatalf("重放迁移失败: %v", err)
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM information_schema.tables WHERE table_name = 'knowledge_chunks'`).
		Scan(&n).Error; err != nil || n != 1 {
		t.Fatalf("重放后 knowledge_chunks 应存在: n=%d err=%v", n, err)
	}
}
