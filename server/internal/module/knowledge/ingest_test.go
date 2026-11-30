package knowledge

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// ingestFixture 是流水线测试的公共装置：库、文件源、对象存储、模型、
// 解析器与队列全部就绪，返回给用例按需覆盖。
type ingestFixture struct {
	svc     *Service
	st      *fakeStore
	files   *fakeFiles
	objects *fakeObjects
	models  *fakeModels
	parser  *fakeParser
	ocr     *fakeOCR
	events  *fakeEvents
	mq      *fakeMQ
	kb      KnowledgeBaseDTO
	userID  string
}

func newIngestFixture(t *testing.T) *ingestFixture {
	t.Helper()
	st := newFakeStore()
	files := &fakeFiles{files: map[string]DocumentFileMeta{}}
	objects := &fakeObjects{data: map[string][]byte{}}
	models := defaultModels()
	parser := &fakeParser{}
	ocr := &fakeOCR{hasChan: false}
	events := &fakeEvents{}
	mq := &fakeMQ{}
	svc := newTestService(st, files, objects, models, nil, ocr, parser, events, nil, mq)
	userID := "11111111-1111-1111-1111-111111111111"
	kb := newPrivateKB(t, svc, userID)
	return &ingestFixture{
		svc: svc, st: st, files: files, objects: objects, models: models,
		parser: parser, ocr: ocr, events: events, mq: mq, kb: kb, userID: userID,
	}
}

// addUploadFile 往假文件源里放一个 document 用途的文件。
func (fx *ingestFixture) addUploadFile(fileID, key, name string, data []byte) {
	fx.files.files[fileID] = DocumentFileMeta{
		ID: fileID, ObjectKey: key, FileName: name, MimeType: "text/plain", SizeBytes: int64(len(data)), Purpose: "document",
	}
	fx.objects.data[key] = data
}

// createDoc 走真实的服务入口建一个 upload 文档并排队。
func (fx *ingestFixture) createDoc(t *testing.T, fileID, title string) KnowledgeDocumentDTO {
	t.Helper()
	dto, err := fx.svc.CreateDocumentFromFile(context.Background(), fx.userID, fx.kb.ID, CreateDocumentRequest{
		FileID: fileID, Title: title,
	})
	if err != nil {
		t.Fatalf("建文档失败: %v", err)
	}
	if dto.Status != StatusPending {
		t.Fatalf("新文档应为 pending: %s", dto.Status)
	}
	return dto
}

// runIngest 直接驱动一次摄取（等价于消费一条队列消息）。
func (fx *ingestFixture) runIngest(t *testing.T, docID string) error {
	t.Helper()
	return fx.svc.HandleIngestTask(context.Background(), mustJSON(t, ingestTask{DocumentID: docID, Attempt: 1}))
}

func TestIngestUploadToReadyToSearch(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "cats.txt", []byte("关于猫的习性描述，正文若干。"))
	dto := fx.createDoc(t, fileID, "")
	// 队列已有一条任务
	if fx.mq.published() != 1 {
		t.Fatalf("建文档应排队一条任务，got %d", fx.mq.published())
	}
	// 消费
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	doc, err := fx.st.GetDoc(context.Background(), dto.ID)
	if err != nil || doc == nil {
		t.Fatalf("读文档失败: %v", err)
	}
	if doc.Status != StatusReady {
		t.Fatalf("文档应就绪: %s (%v)", doc.Status, doc.ErrorCode)
	}
	if doc.ChunkCount <= 0 || doc.TokenCount <= 0 || doc.CharCount <= 0 {
		t.Fatalf("计数应已回填: %+v", doc)
	}
	if doc.ProcessedAt == nil {
		t.Fatalf("processed_at 应已写入")
	}
	// 分块已入库（含向量）
	rows := fx.st.chunks[doc.ID]
	if len(rows) == 0 {
		t.Fatalf("分块应入库")
	}
	for _, c := range rows {
		if len(c.Embedding) != fx.kb.Embedding.Dims {
			t.Fatalf("分块向量维度不对: %d", len(c.Embedding))
		}
	}
	// 全链路：检索命中
	fx.models.reranker = nil
	hits, err := fx.svc.Search(context.Background(), fx.userID, []string{fx.kb.ID}, SearchRequest{Query: "猫"})
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	if len(hits) == 0 || hits[0].DocumentID != doc.ID {
		t.Fatalf("上传→就绪→检索命中链路不通: %+v", hits)
	}
	// 事件：进度与终态至少各一次
	if fx.events.count("knowledge_document.updated") == 0 {
		t.Fatalf("应发布文档变更事件")
	}
}

func TestIngestIdempotentReplaceChunks(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文内容，只有一段。"))
	dto := fx.createDoc(t, fileID, "")
	// 同一文档连续消费两次（重复投递场景）
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("第一次摄取失败: %v", err)
	}
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("第二次摄取（幂等重放）失败: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	rows := fx.st.chunks[doc.ID]
	if len(rows) == 0 || len(rows) != doc.ChunkCount {
		t.Fatalf("重复消费只应有一套分块: rows=%d doc=%d", len(rows), doc.ChunkCount)
	}
	if doc.Attempts != 1 {
		t.Fatalf("重放不应再领取: attempts=%d", doc.Attempts)
	}
}

func TestIngestClaimMutex(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	// 手动领取一次后，再次领取必须失败（多实例互斥）
	ok, err := fx.st.ClaimDoc(context.Background(), dto.ID)
	if err != nil || !ok {
		t.Fatalf("首次领取应成功: %v %v", ok, err)
	}
	ok2, err := fx.st.ClaimDoc(context.Background(), dto.ID)
	if err != nil {
		t.Fatalf("领取出错: %v", err)
	}
	if ok2 {
		t.Fatalf("processing 状态不允许二次领取")
	}
}

func TestIngestUnsupportedFormatPermanent(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "doc.docx", []byte{0x50, 0x4b}) // docx kind
	dto := fx.createDoc(t, fileID, "")
	// docx 不在内置解析器支持范围（解析器也没接）→ 永久失败，不自动重试
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusFailed {
		t.Fatalf("不支持的格式应永久失败: %s", doc.Status)
	}
	if doc.ErrorCode == nil || *doc.ErrorCode != DocErrUnsupportedFormat {
		t.Fatalf("error_code 应为 unsupported_format: %v", doc.ErrorCode)
	}
	if doc.NextAttemptAt != nil {
		t.Fatalf("永久失败不应安排自动重试")
	}
	if doc.ProcessedAt == nil {
		t.Fatalf("失败定格也应写 processed_at")
	}
	// 中文错误信息，不含文件内容
	if doc.ErrorMessage == nil || *doc.ErrorMessage == "" {
		t.Fatalf("应有中文错误说明")
	}
	// 手动重试成功走通：换成内置解析器认识的格式内容后 retry
	fx.addUploadFile(fileID, "k2", "fixed.txt", []byte("修复后的正文内容。"))
	r, err := fx.svc.RetryDocument(context.Background(), fx.userID, fx.kb.ID, doc.ID)
	if err != nil {
		t.Fatalf("手动重试失败: %v", err)
	}
	if r.Status != StatusPending {
		t.Fatalf("重试后应为 pending")
	}
	if doc2, _ := fx.st.GetDoc(context.Background(), doc.ID); doc2.Attempts != 0 {
		t.Fatalf("手动重试应清零 attempts")
	}
}

func TestIngestTransientRetrySchedule(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	// 对象存储读不到 → 源获取失败是瞬时失败 → 排期自动重试
	delete(fx.objects.data, "k1")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusPending {
		t.Fatalf("瞬时失败应退回 pending: %s", doc.Status)
	}
	if doc.NextAttemptAt == nil || !doc.NextAttemptAt.After(time.Now().UTC()) {
		t.Fatalf("应安排未来的重试时间: %v", doc.NextAttemptAt)
	}
	if doc.Attempts != 1 {
		t.Fatalf("attempts 应为 1: %d", doc.Attempts)
	}
	// 把重试时间拨到过去，周期任务应把它重新排队
	doc.NextAttemptAt = &time.Time{}
	past := time.Now().UTC().Add(-time.Minute)
	doc.NextAttemptAt = &past
	if err := fx.st.SaveDoc(context.Background(), doc); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	if err := fx.svc.RunRequeuePass(context.Background()); err != nil {
		t.Fatalf("周期任务失败: %v", err)
	}
	if fx.mq.published() < 2 {
		t.Fatalf("周期任务应重新排队（建文档 1 次 + 回收 1 次），got %d", fx.mq.published())
	}
}

func TestIngestOCRFallback(t *testing.T) {
	fx := newIngestFixture(t)
	// 解析器标记可疑（文本量异常）；OCR 渠道按页给文字
	fx.parser.pages = []ParsedPage{{Number: 1, Text: "扫"}}
	fx.parser.suspicious = true
	fx.ocr.hasChan = true
	fx.ocr.pages = []OCRPage{{Number: 1, Text: "OCR 识别出的完整正文，关于猫的内容。"}}
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "scan.txt", []byte("占位二进制\x00\x01"))
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusReady {
		t.Fatalf("OCR 回退后应就绪: %s (%v)", doc.Status, doc.ErrorCode)
	}
	if !doc.OCRApplied {
		t.Fatalf("ocr_applied 应为真")
	}
	if fx.ocr.calls != 1 {
		t.Fatalf("OCR 应被调用一次: %d", fx.ocr.calls)
	}
	// 短文档在有 OCR 渠道时仍然走 OCR（不放行自有文字）
	if fx.ocr.calls != 1 {
		t.Fatalf("可疑短文档应仍走 OCR 一次: %d", fx.ocr.calls)
	}
}

// TestIngestShortDocReadyWithoutOCR 不足 100 字的短文档（docx 恒为 1 页，
// 幻灯片导出的 PDF、单页备忘都会中招「平均每页字符数」规则）在没有 OCR
// 渠道时保留自己提取到的文字、正常就绪，不再落成需要 OCR 的永久失败。
func TestIngestShortDocReadyWithoutOCR(t *testing.T) {
	fx := newIngestFixture(t)
	fx.parser.pages = []ParsedPage{{Number: 1, Text: "一页不到一百字的备忘。"}}
	fx.parser.suspicious = true // 平均每页字符数低于阈值，被判可疑
	fx.ocr.hasChan = false
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "memo.docx", []byte{0x50, 0x4b})
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusReady {
		t.Fatalf("短文档无 OCR 渠道应正常就绪: %s (%v)", doc.Status, doc.ErrorCode)
	}
	if doc.OCRApplied {
		t.Fatalf("没有 OCR 渠道不应标记 ocr_applied")
	}
	if doc.CharCount != len([]rune("一页不到一百字的备忘。")) {
		t.Fatalf("应保留自己提取到的文字: %d", doc.CharCount)
	}
}

// TestIngestPureScanFailsWithoutOCR 完全提取不到文字（纯图片型 PDF）且
// 没有 OCR 渠道：永久失败并说明需要配置带 OCR 能力的渠道。
func TestIngestPureScanFailsWithoutOCR(t *testing.T) {
	fx := newIngestFixture(t)
	fx.parser.pages = []ParsedPage{{Number: 1, Text: ""}} // 一页纯图片，0 字符
	fx.parser.suspicious = true
	fx.ocr.hasChan = false
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "scan.pdf", []byte{0x25, 0x50, 0x44, 0x46})
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusFailed || doc.ErrorCode == nil || *doc.ErrorCode != DocErrOCRRequired {
		t.Fatalf("零文字无 OCR 渠道应永久失败 ocr_required: %s %v", doc.Status, doc.ErrorCode)
	}
	if doc.ErrorMessage == nil || !strings.Contains(*doc.ErrorMessage, "OCR") {
		t.Fatalf("错误说明应提到需要配置 OCR 渠道: %v", doc.ErrorMessage)
	}
}

func TestIngestDimMismatchPermanent(t *testing.T) {
	fx := newIngestFixture(t)
	// 模型维度与库锁定维度不一致：建库后再换一个 8 维模型
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	fx.models.embedder = &fakeEmbedder{dims: 8, keywordDims: []string{"猫", "狗"}}
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusFailed || doc.ErrorCode == nil || *doc.ErrorCode != DocErrDimMismatch {
		t.Fatalf("维度不一致应永久失败: %s %v", doc.Status, doc.ErrorCode)
	}
	if doc.ErrorMessage == nil || !strings.Contains(*doc.ErrorMessage, "维") {
		t.Fatalf("错误说明应包含维度信息: %v", doc.ErrorMessage)
	}
}

func TestIngestStuckProcessingRequeue(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	// 手动把文档置成「卡了很久的 processing」
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	doc.Status = StatusProcessing
	doc.Attempts = 1
	doc.UpdatedAt = time.Now().UTC().Add(-20 * time.Minute)
	if err := fx.st.SaveDoc(context.Background(), doc); err != nil {
		t.Fatalf("置状态失败: %v", err)
	}
	if err := fx.svc.RunRequeuePass(context.Background()); err != nil {
		t.Fatalf("周期任务失败: %v", err)
	}
	got, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if got.Status != StatusPending {
		t.Fatalf("卡住的文档应被回收为 pending: %s", got.Status)
	}
	if got.NextAttemptAt == nil {
		t.Fatalf("回收应安排重试时间")
	}
	// 额度耗尽的卡住文档 → failed
	doc2, _ := fx.st.GetDoc(context.Background(), dto.ID)
	doc2.Status = StatusProcessing
	doc2.Attempts = maxAutoRetries + 1 // 已重试 3 次
	doc2.UpdatedAt = time.Now().UTC().Add(-20 * time.Minute)
	if err := fx.st.SaveDoc(context.Background(), doc2); err != nil {
		t.Fatalf("置状态失败: %v", err)
	}
	if err := fx.svc.RunRequeuePass(context.Background()); err != nil {
		t.Fatalf("周期任务失败: %v", err)
	}
	got2, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if got2.Status != StatusFailed {
		t.Fatalf("额度耗尽应置 failed: %s", got2.Status)
	}
}

func TestIngestURLSource(t *testing.T) {
	fx := newIngestFixture(t)
	// 配置抓取渠道（返回 Markdown）
	fetch := &fakeFetch{hasChan: true, title: "网页标题", content: "# 抓取的正文\n\n关于狗的内容。"}
	events := &fakeEvents{}
	mq := &fakeMQ{}
	svc := newTestService(fx.st, fx.files, fx.objects, fx.models, fetch, fx.ocr, fx.parser, events, nil, mq)
	dto, err := svc.CreateDocumentFromURL(context.Background(), fx.userID, fx.kb.ID, CreateDocumentFromURLRequest{
		URL: "https://example.com/post/1",
	})
	if err != nil {
		t.Fatalf("建 URL 文档失败: %v", err)
	}
	if dto.Filename != "1" {
		t.Fatalf("url 来源 filename 应取路径 slug: %q", dto.Filename)
	}
	if err := svc.HandleIngestTask(context.Background(), mustJSON(t, ingestTask{DocumentID: dto.ID, Attempt: 1})); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusReady {
		t.Fatalf("URL 文档应就绪: %s (%v)", doc.Status, doc.ErrorCode)
	}
	if doc.Title != "网页标题" {
		t.Fatalf("标题应补成网页标题: %q", doc.Title)
	}
	if doc.Kind != KindURL {
		t.Fatalf("kind 应为 url: %s", doc.Kind)
	}
}

func TestIngestURLDirectBlockedBySSRF(t *testing.T) {
	fx := newIngestFixture(t)
	// 无抓取渠道：直连抓取内网地址被 netguard 拒绝（瞬时失败落库，不外打）
	events := &fakeEvents{}
	mq := &fakeMQ{}
	svc := newTestService(fx.st, fx.files, fx.objects, fx.models, nil, fx.ocr, fx.parser, events, nil, mq)
	dto, err := svc.CreateDocumentFromURL(context.Background(), fx.userID, fx.kb.ID, CreateDocumentFromURLRequest{
		URL: "http://127.0.0.1:8080/secret",
	})
	if err != nil {
		t.Fatalf("建 URL 文档失败: %v", err)
	}
	if err := svc.HandleIngestTask(context.Background(), mustJSON(t, ingestTask{DocumentID: dto.ID, Attempt: 1})); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusPending && doc.Status != StatusFailed {
		t.Fatalf("SSRF 拒绝应落为可重试或失败状态: %s", doc.Status)
	}
}

func TestIngestMissingFile(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	// 文件源里没有这个文件（已被删除）：建文档直接 404
	if _, err := fx.svc.CreateDocumentFromFile(context.Background(), fx.userID, fx.kb.ID,
		CreateDocumentRequest{FileID: fileID}); err == nil {
		t.Fatalf("文件不存在时建文档应 404")
	} else if errs.From(err).HTTP != 404 {
		t.Fatalf("应 404: %d", errs.From(err).HTTP)
	}
	// 已经入库的 pending 文档在处理时对象被删 → 按瞬时失败退回 pending
	fileID2 := idgen.NewID()
	fx.addUploadFile(fileID2, "k1", "a.txt", []byte("正文。"))
	dto2 := fx.createDoc(t, fileID2, "")
	delete(fx.objects.data, "k1")
	if err := fx.runIngest(t, dto2.ID); err != nil {
		t.Fatalf("摄取返回错误: %v", err)
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto2.ID)
	if doc.Status != StatusPending || doc.ErrorCode == nil || *doc.ErrorCode != DocErrSourceFetchFailed {
		t.Fatalf("对象读取失败应按瞬时失败处理: %s %v", doc.Status, doc.ErrorCode)
	}
}

// mustJSON 序列化摄取任务消息。
func mustJSON(t *testing.T, v ingestTask) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	return b
}

// EmbedderForModel 的三类配置缺口都按永久失败收口，文案各说各的：
// 没有任何可用向量渠道（11205）、库绑定的渠道已删或不归本人（404，升级前
// 绑定全局渠道的知识库正是这种）、渠道/模型失去向量能力（ErrChannelNoEmbed）。
func TestIngestEmbedConfigGapPermanent(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "没有任何可用向量渠道",
			err:  errs.New(11205, 404, "还没有可用的模型渠道，请先到「服务渠道」完成配置"),
			want: "还没有可用的向量渠道，请先到「服务渠道」配置具备向量能力的渠道，再重新处理该文档",
		},
		{
			name: "绑定的渠道不存在或不归本人",
			err:  errs.ErrNotFound,
			want: "知识库绑定的向量渠道已不可用，请到知识库设置更换向量渠道后重新处理该文档",
		},
		{
			name: "渠道失去向量能力",
			err:  ErrChannelNoEmbed.WithDetail("该渠道类型不支持向量能力"),
			want: "知识库绑定的向量渠道已不可用，请到知识库设置更换向量渠道后重新处理该文档",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newIngestFixture(t)
			fileID := idgen.NewID()
			fx.addUploadFile(fileID, "k1", "doc.txt", []byte("向量渠道配置缺口的正文内容。"))
			dto := fx.createDoc(t, fileID, "")
			fx.models.embedErr = tc.err
			if err := fx.runIngest(t, dto.ID); err != nil {
				t.Fatalf("摄取返回错误: %v", err)
			}
			doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
			if doc.Status != StatusFailed {
				t.Fatalf("配置缺口应永久失败: %s", doc.Status)
			}
			if doc.ErrorCode == nil || *doc.ErrorCode != DocErrEmbedFailed {
				t.Fatalf("error_code 应为 embedding_failed: %v", doc.ErrorCode)
			}
			if doc.NextAttemptAt != nil {
				t.Fatalf("配置缺口不应安排自动重试")
			}
			if doc.ErrorMessage == nil || *doc.ErrorMessage != tc.want {
				t.Fatalf("文案不符: got %v want %q", doc.ErrorMessage, tc.want)
			}
		})
	}
}
