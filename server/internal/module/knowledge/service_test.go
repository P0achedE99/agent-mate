package knowledge

import (
	"context"
	"testing"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

const (
	uidA = "11111111-1111-1111-1111-111111111111" // 库所有者
	uidB = "33333333-3333-3333-3333-333333333333" // 其他用户
	// fakeProviderID 与 fakes_test.go 的 defaultModels 保持一致（uuid 形式，
	// 集成测试要直写真实库的 uuid 列）。
	fakeProviderID = "99999999-9999-9999-9999-999999999999"
)

func TestCreateKBDefaultsAndExplicitEmbedding(t *testing.T) {
	st := newFakeStore()
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})

	// 不给 embedding：取默认渠道 + 第一个向量模型，维度探测锁定
	dto, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{Name: "默认向量"})
	if err != nil {
		t.Fatalf("建库失败: %v", err)
	}
	if dto.Embedding.ProviderID != fakeProviderID || dto.Embedding.Model != "embed-1" || dto.Embedding.Dims != 4 {
		t.Fatalf("默认向量解析不对: %+v", dto.Embedding)
	}
	if dto.Visibility != VisibilityPrivate || !dto.Rerank || !dto.IsOwner {
		t.Fatalf("默认值不对: %+v", dto)
	}
	if dto.Chunking.ChunkSize != DefaultChunkSize || dto.Chunking.Overlap != DefaultOverlap {
		t.Fatalf("分块默认值不对: %+v", dto.Chunking)
	}
	if dto.Chunking.Separator != DefaultSeparator {
		t.Fatalf("分隔符默认值不对: %q", dto.Chunking.Separator)
	}

	// 显式指定渠道与模型
	dto2, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{
		Name:      "显式向量",
		Embedding: &EmbeddingSettingRequest{ProviderID: fakeProviderID, Model: "embed-1"},
		Rerank:    boolPtr(false),
	})
	if err != nil {
		t.Fatalf("显式建库失败: %v", err)
	}
	if dto2.Rerank {
		t.Fatalf("rerank=false 应生效")
	}

	// 只给一半 → 422
	if _, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{
		Name:      "半份向量",
		Embedding: &EmbeddingSettingRequest{ProviderID: fakeProviderID},
	}); err == nil || errs.From(err).Code != 12100 {
		t.Fatalf("半份 embedding 应 422/12100: %v", err)
	}
	// 不存在的渠道 → 422
	if _, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{
		Name:      "坏渠道",
		Embedding: &EmbeddingSettingRequest{ProviderID: "nope", Model: "embed-1"},
	}); err == nil || errs.From(err).Code != 12100 {
		t.Fatalf("不存在的渠道应 422/12100: %v", err)
	}
	// 没有向量渠道可用 → 422
	none := newTestService(newFakeStore(), nil, nil, nil, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})
	if _, err := none.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{Name: "没渠道"}); err == nil || errs.From(err).Code != 12100 {
		t.Fatalf("无向量渠道应 422/12100: %v", err)
	}
	// 非法分块配置 → 422（overlap >= chunk_size）
	if _, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{
		Name:     "坏分块",
		Chunking: &ChunkingRequest{ChunkSize: intPtr(200), Overlap: intPtr(200)},
	}); err == nil || errs.From(err).Code != 12100 {
		t.Fatalf("overlap >= chunk_size 应 422: %v", err)
	}
}

func TestKBAccessMatrix(t *testing.T) {
	st := newFakeStore()
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})
	kb := newPrivateKB(t, svc, uidA)

	// 私有库：他人读/写均 404
	if _, err := svc.GetKB(context.Background(), uidB, kb.ID); errs.From(err).HTTP != 404 {
		t.Fatalf("他人读私有库应 404")
	}
	if _, err := svc.UpdateKB(context.Background(), uidB, kb.ID, KnowledgeBaseUpdateRequest{Name: strPtr2("改名")}); errs.From(err).HTTP != 404 {
		t.Fatalf("他人写私有库应 404")
	}
	// 改成共享：他人可读，写仍 404
	kbRow, _ := st.GetKB(context.Background(), kb.ID)
	kbRow.Visibility = VisibilityShared
	if err := st.SaveKB(context.Background(), kbRow); err != nil {
		t.Fatalf("改共享失败: %v", err)
	}
	if _, err := svc.GetKB(context.Background(), uidB, kb.ID); err != nil {
		t.Fatalf("他人读共享库应成功: %v", err)
	}
	if _, err := svc.UpdateKB(context.Background(), uidB, kb.ID, KnowledgeBaseUpdateRequest{Name: strPtr2("改名")}); errs.From(err).HTTP != 404 {
		t.Fatalf("他人写共享库应 404")
	}
}

func TestListKBScope(t *testing.T) {
	st := newFakeStore()
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})
	kbA := newPrivateKB(t, svc, uidA)
	shared, err := svc.CreateKB(context.Background(), uidA, KnowledgeBaseCreateRequest{
		Name: "共享库", Visibility: VisibilityShared,
	})
	if err != nil {
		t.Fatalf("建共享库失败: %v", err)
	}
	_ = kbA
	// uidA 的 all：两个
	if _, total, err := svc.ListKBs(context.Background(), uidA, ScopeAll, "", 1, 20); err != nil || total != 2 {
		t.Fatalf("all 应有 2 个: %d %v", total, err)
	}
	// uidA 的 shared：0（shared 指别人的共享库）
	if _, total, _ := svc.ListKBs(context.Background(), uidA, ScopeShared, "", 1, 20); total != 0 {
		t.Fatalf("自己的 shared 视角应为 0: %d", total)
	}
	// uidB 的 all：只有共享库，且 is_owner=false
	list, total, err := svc.ListKBs(context.Background(), uidB, ScopeAll, "", 1, 20)
	if err != nil || total != 1 {
		t.Fatalf("uidB all 应有 1 个: %d %v", total, err)
	}
	if list[0].ID != shared.ID || list[0].IsOwner {
		t.Fatalf("uidB 看到共享库且非所有者: %+v", list[0])
	}
	// scope 非法 → 12100
	if _, _, err := svc.ListKBs(context.Background(), uidA, "everything", "", 1, 20); errs.From(err).Code != 12100 {
		t.Fatalf("非法 scope 应 12100: %v", err)
	}
	// q 过滤
	if _, total, _ := svc.ListKBs(context.Background(), uidA, ScopeAll, "共享", 1, 20); total != 1 {
		t.Fatalf("q 过滤应命中 1 个: %d", total)
	}
}

func TestUpdateKBEmbeddingReindex(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("关于猫的正文。"))
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	before := fx.mq.published()
	// 换向量模型设置（同渠道的另一个模型）→ 清空分块、全部文档回 pending、重新排队
	updated, err := fx.svc.UpdateKB(context.Background(), fx.userID, fx.kb.ID, KnowledgeBaseUpdateRequest{
		Embedding: &EmbeddingSettingRequest{ProviderID: fakeProviderID, Model: "embed-2"},
	})
	if err != nil {
		t.Fatalf("改库失败: %v", err)
	}
	if updated.DocumentStatusCounts.Pending != 1 || updated.ChunkCount != 0 {
		t.Fatalf("响应应反映重建状态: %+v", updated.DocumentStatusCounts)
	}
	if fx.mq.published() != before+1 {
		t.Fatalf("重建应排队一条任务: %d -> %d", before, fx.mq.published())
	}
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	if doc.Status != StatusPending || doc.Attempts != 0 {
		t.Fatalf("文档应回 pending 且清零: %s %d", doc.Status, doc.Attempts)
	}
	// 仅改名不触发重建
	before = fx.mq.published()
	if _, err := fx.svc.UpdateKB(context.Background(), fx.userID, fx.kb.ID, KnowledgeBaseUpdateRequest{
		Name: strPtr2("新名字"),
	}); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if fx.mq.published() != before {
		t.Fatalf("改名不应触发重建")
	}
	// 空 PATCH → 422
	if _, err := fx.svc.UpdateKB(context.Background(), fx.userID, fx.kb.ID, KnowledgeBaseUpdateRequest{}); errs.From(err).Code != 12100 {
		t.Fatalf("空 PATCH 应 422: %v", err)
	}
}

func TestDeleteKBMountProtection(t *testing.T) {
	fx := newIngestFixture(t)
	mounts := &fakeMounts{count: 2}
	events := &fakeEvents{}
	mq := &fakeMQ{}
	svc := newTestService(fx.st, fx.files, fx.objects, fx.models, nil, fx.ocr, fx.parser, events, mounts, mq)
	kb := newPrivateKB(t, svc, fx.userID)

	// 未接线时不做保护
	if err := fx.svc.DeleteKB(context.Background(), fx.userID, kb.ID, false); err != nil {
		t.Fatalf("未接线删除应成功: %v", err)
	}
	// 重建一个库再测保护
	kb2 := newPrivateKB(t, svc, fx.userID)
	if err := svc.DeleteKB(context.Background(), fx.userID, kb2.ID, false); err == nil {
		t.Fatalf("被挂载且未带 cascade 应 409")
	} else {
		be := errs.From(err)
		if be.Code != 12101 || be.HTTP != 409 {
			t.Fatalf("应 409/12101: %d/%d", be.Code, be.HTTP)
		}
		if data, ok := be.Payload().(KBInUseData); !ok || data.AgentCount != 2 {
			t.Fatalf("data 应带 agent_count=2: %+v", be.Payload())
		}
	}
	// cascade=true：先取消挂载再删
	if err := svc.DeleteKB(context.Background(), fx.userID, kb2.ID, true); err != nil {
		t.Fatalf("级联删除失败: %v", err)
	}
	if mounts.unmounted != 1 || mounts.count != 0 {
		t.Fatalf("应取消挂载: %+v", mounts)
	}
	if row, _ := fx.st.GetKB(context.Background(), kb2.ID); row != nil {
		t.Fatalf("库应已删除")
	}
}

func TestDeleteKBCleansDocsAndChunks(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("关于猫的正文。"))
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	if err := fx.svc.DeleteKB(context.Background(), fx.userID, fx.kb.ID, false); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if row, _ := fx.st.GetKB(context.Background(), fx.kb.ID); row != nil {
		t.Fatalf("库应已删除")
	}
	// 文档与分块一并清理
	if len(fx.st.docs) != 0 || len(fx.st.chunks) != 0 {
		t.Fatalf("文档与分块应一并清理: %d %d", len(fx.st.docs), len(fx.st.chunks))
	}
}

func TestDocumentLifecycle409s(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")

	// pending 状态重试 → 409/12103（只有 failed 才能手动重试）
	if _, err := fx.svc.RetryDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID); errs.From(err).Code != 12103 {
		t.Fatalf("非 failed 重试应 12103: %v", err)
	}
	// pending 状态可 reindex
	if _, err := fx.svc.ReindexDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID); err != nil {
		t.Fatalf("reindex 失败: %v", err)
	}
	// processing 状态：reindex/replace/delete 均 409/12102
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	doc.Status = StatusProcessing
	if err := fx.st.SaveDoc(context.Background(), doc); err != nil {
		t.Fatalf("置状态失败: %v", err)
	}
	if _, err := fx.svc.ReindexDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID); errs.From(err).Code != 12102 {
		t.Fatalf("processing reindex 应 12102: %v", err)
	}
	fileID2 := idgen.NewID()
	fx.addUploadFile(fileID2, "k2", "b.txt", []byte("正文2。"))
	if _, err := fx.svc.ReplaceDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID, ReplaceDocumentRequest{FileID: fileID2}); errs.From(err).Code != 12102 {
		t.Fatalf("processing replace 应 12102: %v", err)
	}
	if err := fx.svc.DeleteDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID); errs.From(err).Code != 12102 {
		t.Fatalf("processing delete 应 12102: %v", err)
	}
	// processing 状态删除被拒后文档仍在
	if got, _ := fx.st.GetDoc(context.Background(), dto.ID); got == nil {
		t.Fatalf("文档不应被删除")
	}
}

func TestReplaceDocument(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "old.md", []byte("旧正文内容。"))
	dto := fx.createDoc(t, fileID, "")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	fileID2 := idgen.NewID()
	fx.addUploadFile(fileID2, "k2", "new.md", []byte("新正文内容，关于狗。"))
	after, err := fx.svc.ReplaceDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID, ReplaceDocumentRequest{FileID: fileID2})
	if err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if after.ID != dto.ID || after.Title != dto.Title {
		t.Fatalf("替换应保留文档 ID 与标题")
	}
	if after.Status != StatusPending || after.Filename != "new.md" {
		t.Fatalf("替换后应 pending 且换文件: %+v", after)
	}
	if after.ChunkCount != 0 {
		t.Fatalf("旧分块应清零")
	}
	// url 来源文档不能 replace
	urlDoc, err := fx.svc.CreateDocumentFromURL(context.Background(), fx.userID, fx.kb.ID, CreateDocumentFromURLRequest{URL: "https://example.com/x"})
	if err != nil {
		t.Fatalf("建 URL 文档失败: %v", err)
	}
	if _, err := fx.svc.ReplaceDocument(context.Background(), fx.userID, fx.kb.ID, urlDoc.ID, ReplaceDocumentRequest{FileID: fileID2}); errs.From(err).HTTP != 422 {
		t.Fatalf("url 来源 replace 应 422: %v", err)
	}
}

func TestCanAccessAndNames(t *testing.T) {
	st := newFakeStore()
	models := defaultModels()
	svc := newTestService(st, nil, nil, models, nil, nil, nil, &fakeEvents{}, nil, &fakeMQ{})
	kb := newPrivateKB(t, svc, uidA)

	ok, err := svc.CanAccess(context.Background(), uidA, kb.ID)
	if err != nil || !ok {
		t.Fatalf("所有者可访问: %v %v", ok, err)
	}
	ok, _ = svc.CanAccess(context.Background(), uidB, kb.ID)
	if ok {
		t.Fatalf("他人不可访问私有库")
	}
	ok, _ = svc.CanAccess(context.Background(), uidA, "not-a-uuid")
	if ok {
		t.Fatalf("非法 ID 应不可访问")
	}
	names, err := svc.Names(context.Background(), uidA, []string{kb.ID, "44444444-4444-4444-4444-444444444444"})
	if err != nil {
		t.Fatalf("Names 失败: %v", err)
	}
	// 访问不到的库被过滤掉、不返回空串占位：导出文档的
	// knowledge_base_names 不应出现空字符串
	if len(names) != 1 || names[0] != kb.Name {
		t.Fatalf("Names 应只包含访问得到的库名: %v", names)
	}
}

func TestListDocumentsFilterAndCounts(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "alpha.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "alpha 文档")
	fileID2 := idgen.NewID()
	fx.addUploadFile(fileID2, "k2", "beta.txt", []byte("正文。"))
	dto2 := fx.createDoc(t, fileID2, "beta 文档")
	if err := fx.runIngest(t, dto.ID); err != nil {
		t.Fatalf("摄取失败: %v", err)
	}
	// status 过滤
	if _, total, _ := fx.svc.ListDocuments(context.Background(), fx.userID, fx.kb.ID, StatusReady, "", 1, 20); total != 1 {
		t.Fatalf("ready 应 1 个")
	}
	if _, total, _ := fx.svc.ListDocuments(context.Background(), fx.userID, fx.kb.ID, StatusPending, "", 1, 20); total != 1 {
		t.Fatalf("pending 应 1 个")
	}
	// q 过滤
	if _, total, _ := fx.svc.ListDocuments(context.Background(), fx.userID, fx.kb.ID, "", "alpha", 1, 20); total != 1 {
		t.Fatalf("q 过滤应命中 alpha")
	}
	if dto2.ID == "" {
		t.Fatalf("sanity")
	}
	// status 非法 → 12100
	if _, _, err := fx.svc.ListDocuments(context.Background(), fx.userID, fx.kb.ID, "weird", "", 1, 20); errs.From(err).Code != 12100 {
		t.Fatalf("非法 status 应 12100: %v", err)
	}
}

func TestReindexKBQueuesAll(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	fileID2 := idgen.NewID()
	fx.addUploadFile(fileID2, "k2", "b.txt", []byte("正文。"))
	fx.createDoc(t, fileID2, "")
	before := fx.mq.published()
	queued, err := fx.svc.ReindexKB(context.Background(), fx.userID, fx.kb.ID)
	if err != nil {
		t.Fatalf("重建失败: %v", err)
	}
	if queued != 2 {
		t.Fatalf("应排队 2 条: %d", queued)
	}
	if fx.mq.published() != before+2 {
		t.Fatalf("队列应新增 2 条: %d", fx.mq.published())
	}
	if dto.ID == "" {
		t.Fatalf("sanity")
	}
}

func TestMissedPublishRecoveredByJob(t *testing.T) {
	fx := newIngestFixture(t)
	fileID := idgen.NewID()
	fx.addUploadFile(fileID, "k1", "a.txt", []byte("正文。"))
	dto := fx.createDoc(t, fileID, "")
	// 模拟建文档后发布失败：清掉队列记录并回拨文档时间
	fx.mq.mu.Lock()
	fx.mq.bodies = nil
	fx.mq.mu.Unlock()
	doc, _ := fx.st.GetDoc(context.Background(), dto.ID)
	old := time.Now().UTC().Add(-5 * time.Minute)
	doc.UpdatedAt = old
	if err := fx.st.SaveDoc(context.Background(), doc); err != nil {
		t.Fatalf("回拨失败: %v", err)
	}
	if err := fx.svc.RunRequeuePass(context.Background()); err != nil {
		t.Fatalf("周期任务失败: %v", err)
	}
	if fx.mq.published() != 1 {
		t.Fatalf("漏发布的文档应被兜底排队: %d", fx.mq.published())
	}
}

func boolPtr(b bool) *bool     { return &b }
func strPtr2(s string) *string { return &s }
