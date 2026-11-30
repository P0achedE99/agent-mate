package registry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 装配层集成用例（接线点 1 的验收）：接上真实解析器后，用程序生成的最小
// PDF 走通「上传 → 解析 → 分块 → 向量化 → 入库 → 检索命中」整条链路。
// 向量化用假渠道（关键词定向的确定向量，不连任何模型服务）；存储用真实
// PostgreSQL（含 pgvector）。设置 AGENTMATE_TEST_PG_DSN 才执行，与知识库
// 模块的集成测试共用一个测试库（迁移全集一致）。
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_knowledge?sslmode=disable' \
//	  go test ./internal/module/registry -run TestWiringPDFIngest
func TestWiringPDFIngestAndSearch(t *testing.T) {
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过 PDF 摄取链路集成测试")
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

	// ---- 装配：真实仓储 + 假文件/对象/向量渠道 + 接线后的真实解析器 ----
	pdf := minimalTestPDF(pdfPageContent("AgentMate knowledge wiring fixture.",
		strings.Repeat("quantum flux capacity notes for the retrieval test. ", 6)))
	files := &wiringFileSource{payload: map[string][]byte{"01962000-0000-7000-8000-00000000c001": pdf}}
	models := &wiringModels{dims: 4, keyword: "quantum"}
	svc := knowledge.NewService(
		knowledge.NewRepo(db),
		files,
		&wiringObjectStore{files: files},
		models,
		nil, // 抓取渠道：本用例只测上传来源
		nil, // OCR 渠道：正常文本解析不走回退
		docparseSourceParser{},
		nil, // 同步通道
		nil, // 智能体挂载网关：本用例不删库
		&wiringMQ{tasks: map[string]int{}},
		zerolog.Nop(),
	)

	ctx := context.Background()
	userID := idgen.NewID()
	noRerank := false

	// 1. 建库（假渠道探测维度）
	kb, err := svc.CreateKB(ctx, userID, knowledge.KnowledgeBaseCreateRequest{
		Name: "wiring-pdf-" + idgen.NewID()[:8],
	})
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	t.Cleanup(func() { _ = svc.DeleteKB(context.Background(), userID, kb.ID, true) })

	// 2. 上传来源建文档（假文件网关提供对象）
	doc, err := svc.CreateDocumentFromFile(ctx, userID, kb.ID, knowledge.CreateDocumentRequest{
		FileID: "01962000-0000-7000-8000-00000000c001",
		Title:  "接线验收 PDF",
	})
	if err != nil {
		t.Fatalf("建文档失败: %v", err)
	}

	// 3. 消费一条摄取任务：解析 → 分块 → 向量化 → 入库
	body, _ := json.Marshal(map[string]any{"document_id": doc.ID, "attempt": 0})
	if err := svc.HandleIngestTask(ctx, body); err != nil {
		t.Fatalf("摄取任务失败: %v", err)
	}

	// 4. 文档应 ready 且有分块（解析与分块真的走通了）
	got, err := svc.GetDocument(ctx, userID, kb.ID, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != knowledge.StatusReady {
		t.Fatalf("摄取后文档应 ready，得到 %s（错误码 %v：%v）", got.Status, got.ErrorCode, got.ErrorMessage)
	}
	if got.ChunkCount <= 0 {
		t.Fatalf("文档应有分块，得到 %d", got.ChunkCount)
	}

	// 5. 检索命中：查询词命中 PDF 里的文字
	hits, err := svc.Search(ctx, userID, []string{kb.ID}, knowledge.SearchRequest{
		Query:  "quantum flux",
		TopK:   5,
		Rerank: &noRerank,
	})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("应至少命中一条分块")
	}
	found := false
	for _, h := range hits {
		if strings.Contains(h.Content, "quantum") {
			found = true
		}
	}
	if !found {
		t.Fatalf("命中的分块应含 PDF 里的文字: %+v", hits)
	}
}

// ---- 假文件源与对象存储 ----

// wiringFileSource 是 knowledge.FileSource 的假实现：按 ID 返回一个
// document 用途的 PDF 文件元数据（对象内容在内存里）。
type wiringFileSource struct {
	payload  map[string][]byte
	marks    []string
	releases []string
}

func (f *wiringFileSource) GetDocumentFile(_ context.Context, _, fileID string) (knowledge.DocumentFileMeta, error) {
	if _, ok := f.payload[fileID]; !ok {
		return knowledge.DocumentFileMeta{}, errors.New("文件不存在")
	}
	return knowledge.DocumentFileMeta{
		ID:        fileID,
		ObjectKey: "documents/" + fileID,
		FileName:  "wiring-fixture.pdf",
		MimeType:  "application/pdf",
		SizeBytes: int64(len(f.payload[fileID])),
		Purpose:   "document",
	}, nil
}

// MarkPersistent / ReleasePersistent 是「长期保留」开关的记录式假实现
// （FileSource 接口要求；本用例断言不了文件表，只记录调用）。
func (f *wiringFileSource) MarkPersistent(_ context.Context, _, fileID string) error {
	f.marks = append(f.marks, fileID)
	return nil
}

func (f *wiringFileSource) ReleasePersistent(_ context.Context, _, fileID string) error {
	f.releases = append(f.releases, fileID)
	return nil
}

// wiringObjectStore 是 knowledge.ObjectStore 的假实现：按对象键取回内存
// 里的文件内容。
type wiringObjectStore struct{ files *wiringFileSource }

func (o *wiringObjectStore) GetObject(_ context.Context, key string, w io.Writer) (int64, error) {
	fileID := strings.TrimPrefix(key, "documents/")
	data, ok := o.files.payload[fileID]
	if !ok {
		return 0, errors.New("对象不存在")
	}
	n, err := w.Write(data)
	return int64(n), err
}

// wiringModels 是 knowledge.EmbedModelGateway 的假实现：向量按查询词是否
// 含关键词定向（含命中词的分量为 1），排序完全可预测；无重排序渠道。
type wiringModels struct {
	dims    int
	keyword string
}

func (m *wiringModels) embedOf(text string) []float32 {
	v := make([]float32, m.dims)
	if strings.Contains(strings.ToLower(text), m.keyword) {
		v[0] = 1
	}
	return v
}

func (m *wiringModels) EmbedderFor(_ context.Context, _ string) (llm.Embedder, string, string, error) {
	return m, "99999999-9999-9999-9999-999999999999", "embed-1", nil
}

func (m *wiringModels) EmbedderForModel(_ context.Context, _, _ string, _ string) (llm.Embedder, error) {
	return m, nil
}

func (m *wiringModels) RerankerFor(_ context.Context, _ string) (llm.Reranker, string, string, error) {
	return nil, "", "", errors.New("没有配置重排序渠道")
}

// Embed 实现 llm.Embedder（wiringModels 自身充当 embedder）。
func (m *wiringModels) Embed(_ context.Context, _ string, input []string) ([][]float32, *llmtypes.Usage, error) {
	out := make([][]float32, 0, len(input))
	for _, t := range input {
		out = append(out, m.embedOf(t))
	}
	return out, nil, nil
}

// wiringMQ 是 knowledge.MQPublisher 的假实现：记录排队任务，供断言。
type wiringMQ struct{ tasks map[string]int }

func (m *wiringMQ) Publish(_ context.Context, _ string, body []byte) error {
	var t struct {
		DocumentID string `json:"document_id"`
	}
	if err := json.Unmarshal(body, &t); err == nil {
		m.tasks[t.DocumentID]++
	}
	return nil
}
