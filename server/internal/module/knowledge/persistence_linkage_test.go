package knowledge

import (
	"context"
	"errors"
	"sort"
	"testing"
)

// 知识库与文件模块的「长期保留」联动：上传来源的文档入库时标记源文件
// 不过期（MarkPersistent），删除 / 换源文档后不再被引用的源文件写回保留期
// （ReleasePersistent）。同一文件被多个文档引用时保留长期保留状态。
func TestSourceFilePersistenceLinkage(t *testing.T) {
	fx := newIngestFixture(t)
	fx.addUploadFile("01990000-0000-7000-8000-000000000b01", "k/a.txt", "a.txt", []byte("内容一"))
	ctx := context.Background()

	// 建档：源文件被标记长期保留
	doc := fx.createDoc(t, "01990000-0000-7000-8000-000000000b01", "文档一")
	if len(fx.files.marks) != 1 || fx.files.marks[0] != "01990000-0000-7000-8000-000000000b01" {
		t.Fatalf("建档应标记源文件长期保留，得到 %v", fx.files.marks)
	}

	// 建档失败路径（标记失败）：整体失败，不留下引用过期源文件的文档行
	fx2 := newIngestFixture(t)
	fx2.addUploadFile("01990000-0000-7000-8000-000000000b02", "k/b.txt", "b.txt", []byte("内容二"))
	fx2.files.markErr = errors.New("标记失败")
	if _, err := fx2.svc.CreateDocumentFromFile(ctx, fx2.userID, fx2.kb.ID,
		CreateDocumentRequest{FileID: "01990000-0000-7000-8000-000000000b02"}); err == nil {
		t.Fatal("标记失败时建档应失败")
	}
	_, total, err := fx2.st.ListDocs(ctx, fx2.kb.ID, DocListFilter{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("标记失败时不应留下文档行，得到 %d 条", total)
	}

	// 删除文档：无其他引用 → 撤销长期保留
	if err := fx.svc.DeleteDocument(ctx, fx.userID, fx.kb.ID, doc.ID); err != nil {
		t.Fatalf("删除文档失败: %v", err)
	}
	if len(fx.files.releases) != 1 || fx.files.releases[0] != "01990000-0000-7000-8000-000000000b01" {
		t.Fatalf("删除后应撤销源文件长期保留，得到 %v", fx.files.releases)
	}

	// 同一文件被两个文档引用：删掉其中一个不撤销
	fx3 := newIngestFixture(t)
	fx3.addUploadFile("01990000-0000-7000-8000-000000000b03", "k/c.txt", "c.txt", []byte("内容三"))
	d1 := fx3.createDoc(t, "01990000-0000-7000-8000-000000000b03", "文档三甲")
	d2 := fx3.createDoc(t, "01990000-0000-7000-8000-000000000b03", "文档三乙")
	fx3.files.marks = nil
	if err := fx3.svc.DeleteDocument(ctx, fx3.userID, fx3.kb.ID, d1.ID); err != nil {
		t.Fatalf("删除文档失败: %v", err)
	}
	if len(fx3.files.releases) != 0 {
		t.Fatalf("同一文件仍被其他文档引用时不应撤销长期保留，得到 %v", fx3.files.releases)
	}
	// 第二个引用也删掉后撤销
	if err := fx3.svc.DeleteDocument(ctx, fx3.userID, fx3.kb.ID, d2.ID); err != nil {
		t.Fatalf("删除文档失败: %v", err)
	}
	if len(fx3.files.releases) != 1 {
		t.Fatalf("最后一个引用删除后应撤销长期保留，得到 %v", fx3.files.releases)
	}
}

// 换源文档的联动：新源文件标记长期保留，旧源文件在无其他引用时撤销。
func TestReplaceDocumentPersistenceLinkage(t *testing.T) {
	fx := newIngestFixture(t)
	oldID := "01990000-0000-7000-8000-000000000b04"
	newID := "01990000-0000-7000-8000-000000000b05"
	fx.addUploadFile(oldID, "k/old.txt", "old.txt", []byte("旧内容"))
	fx.addUploadFile(newID, "k/new.txt", "new.txt", []byte("新内容"))
	ctx := context.Background()

	doc := fx.createDoc(t, oldID, "换源文档")
	fx.files.marks = nil
	updated, err := fx.svc.ReplaceDocument(ctx, fx.userID, fx.kb.ID, doc.ID,
		ReplaceDocumentRequest{FileID: newID})
	if err != nil {
		t.Fatalf("换源失败: %v", err)
	}
	if len(fx.files.marks) != 1 || fx.files.marks[0] != newID {
		t.Fatalf("换源应标记新源文件长期保留，得到 %v", fx.files.marks)
	}
	if len(fx.files.releases) != 1 || fx.files.releases[0] != oldID {
		t.Fatalf("换源应撤销旧源文件的长期保留，得到 %v", fx.files.releases)
	}
	if updated.FileID == nil || *updated.FileID != newID {
		t.Fatalf("文档的源文件应已切换，得到 %v", updated.FileID)
	}
}

// 换源在保存文档阶段失败：新文件的长期保留必须撤销（对比清分块阶段已有的
// 补偿），文档保持原状仍引用旧文件；换源就是它自己时不撤销。
func TestReplaceDocumentSaveFailedReleasesNewFile(t *testing.T) {
	fx := newIngestFixture(t)
	oldID := "01990000-0000-7000-8000-000000000b08"
	newID := "01990000-0000-7000-8000-000000000b09"
	fx.addUploadFile(oldID, "k/r-old.txt", "r-old.txt", []byte("旧内容"))
	fx.addUploadFile(newID, "k/r-new.txt", "r-new.txt", []byte("新内容"))
	ctx := context.Background()

	doc := fx.createDoc(t, oldID, "保存失败的换源")
	// SaveDoc 失败：假存储按文档 ID 拒绝保存
	fx.st.saveErrOn[doc.ID] = errDocGone
	if _, err := fx.svc.ReplaceDocument(ctx, fx.userID, fx.kb.ID, doc.ID,
		ReplaceDocumentRequest{FileID: newID}); err == nil {
		t.Fatal("保存失败时换源应失败")
	}
	if len(fx.files.releases) != 1 || fx.files.releases[0] != newID {
		t.Fatalf("保存失败应撤销新文件的长期保留，得到 %v", fx.files.releases)
	}

	// 换源就是它自己：保存失败也不撤销（文档没换成，文件仍被引用）
	fx2 := newIngestFixture(t)
	fx2.addUploadFile(oldID, "k/r-same.txt", "r-same.txt", []byte("同源内容"))
	sameDoc := fx2.createDoc(t, oldID, "同源换源")
	fx2.st.saveErrOn[sameDoc.ID] = errDocGone
	if _, err := fx2.svc.ReplaceDocument(ctx, fx2.userID, fx2.kb.ID, sameDoc.ID,
		ReplaceDocumentRequest{FileID: oldID}); err == nil {
		t.Fatal("保存失败时换源应失败")
	}
	if len(fx2.files.releases) != 0 {
		t.Fatalf("换源是同一文件时不应撤销长期保留，得到 %v", fx2.files.releases)
	}
}

// 删除整个知识库要撤销库内源文件的长期保留——不撤销会留下「不过期、计入
// 额度、又清不掉」的孤儿文件（知识库的入口已随库删除）。
func TestDeleteKBReleasesSourceFiles(t *testing.T) {
	fx := newIngestFixture(t)
	f1 := "01990000-0000-7000-8000-000000000b0a"
	f2 := "01990000-0000-7000-8000-000000000b0b"
	fx.addUploadFile(f1, "k/del1.txt", "del1.txt", []byte("删除库一"))
	fx.addUploadFile(f2, "k/del2.txt", "del2.txt", []byte("删除库二"))
	ctx := context.Background()
	fx.createDoc(t, f1, "删除库文档一")
	fx.createDoc(t, f2, "删除库文档二")
	fx.files.marks = nil

	if err := fx.svc.DeleteKB(ctx, fx.userID, fx.kb.ID, false); err != nil {
		t.Fatalf("删除知识库失败: %v", err)
	}
	if len(fx.files.releases) != 2 {
		t.Fatalf("删库应撤销两个源文件的长期保留，得到 %v", fx.files.releases)
	}
	got := append([]string(nil), fx.files.releases...)
	sort.Strings(got)
	if got[0] != f1 || got[1] != f2 {
		t.Fatalf("撤销清单应为两个源文件，得到 %v", got)
	}
}

// 两个知识库引用同一文件：删掉其中一个库仍保持长期保留（文件还被另一个库
// 引用），删掉第二个库才撤销——绝不能留下既不过期、计入额度、又清不掉的
// 孤儿文件。
func TestDeleteKBSharedFileKeepsPersistent(t *testing.T) {
	fx := newIngestFixture(t)
	shared := "01990000-0000-7000-8000-000000000b0c"
	fx.addUploadFile(shared, "k/shared.txt", "shared.txt", []byte("被两个库引用"))
	ctx := context.Background()
	fx.createDoc(t, shared, "库一文档")
	kb2, err := fx.svc.CreateKB(ctx, fx.userID, KnowledgeBaseCreateRequest{Name: "库二"})
	if err != nil {
		t.Fatalf("建第二个库失败: %v", err)
	}
	if _, err := fx.svc.CreateDocumentFromFile(ctx, fx.userID, kb2.ID,
		CreateDocumentRequest{FileID: shared, Title: "库二文档"}); err != nil {
		t.Fatalf("库二建档失败: %v", err)
	}
	fx.files.marks = nil

	// 删库一：文件仍被库二引用，保持长期保留
	if err := fx.svc.DeleteKB(ctx, fx.userID, fx.kb.ID, false); err != nil {
		t.Fatalf("删除库一失败: %v", err)
	}
	if len(fx.files.releases) != 0 {
		t.Fatalf("另一库仍引用同一文件时不应撤销长期保留，得到 %v", fx.files.releases)
	}
	// 删库二：最后一个引用消失，撤销
	if err := fx.svc.DeleteKB(ctx, fx.userID, kb2.ID, false); err != nil {
		t.Fatalf("删除库二失败: %v", err)
	}
	if len(fx.files.releases) != 1 || fx.files.releases[0] != shared {
		t.Fatalf("最后一个引用删除后应撤销长期保留，得到 %v", fx.files.releases)
	}
}
