package knowledge

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 接线审查修复的模块内用例：解析失败的哨兵分类、老版 Office 格式在创建
// 文档时被拒收（422）、预览接口把解析失败统一成 422。

// TestSentinelClassification 同为 12100 的三种解析失败要能被哨兵比对区分开
// （只比业务码会把「格式不支持」「损坏」「超限」误判成同一种），其余未知
// 错误按普通解析失败归类。
func TestSentinelClassification(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantCode  string
		wantToast string
	}{
		{"格式不支持", ErrUnsupportedFormat.WithDetail("x"), DocErrUnsupportedFormat, "暂不支持该文档格式，请转换为支持的格式后重试"},
		{"文件损坏", ErrParseCorrupted.WithDetail("x"), DocErrParseFailed, "文档无法解析，可能已损坏或受密码保护"},
		{"超过上限", ErrParseTooLarge.WithDetail("x"), DocErrParseFailed, "文档超过解析上限（最多 1000 页、总文本量 800 万字符），请拆分后再导入"},
	}
	for _, tc := range cases {
		fail := classifyParseFailure(tc.err)
		if fail.code != tc.wantCode || fail.msg != tc.wantToast {
			t.Fatalf("%s: 归类为 (%s, %s)，期望 (%s, %s)", tc.name, fail.code, fail.msg, tc.wantCode, tc.wantToast)
		}
	}
	// 未知错误（I/O 等）：普通解析失败
	fail := classifyParseFailure(io.ErrUnexpectedEOF)
	if fail.code != DocErrParseFailed || fail.msg != "文档解析失败，文件可能已损坏" {
		t.Fatalf("未知错误应按普通解析失败归类: %+v", fail)
	}
	// 哨兵互相之间不得误判
	if businessSentinelIs(ErrParseCorrupted, ErrUnsupportedFormat) ||
		businessSentinelIs(ErrParseTooLarge, ErrParseCorrupted) {
		t.Fatal("同码不同义的失败不能被哨兵比对误判")
	}
}

// TestKindFromFileName 老版 Office 格式（doc/xls/ppt）不再映射成 OOXML 的
// kind——解析器只认 OOXML，映射只会把失败推迟成含糊的损坏报错；创建文档
// 时就应拒收。
func TestKindFromFileName(t *testing.T) {
	for name, want := range map[string]string{
		"a.pdf": "pdf", "b.docx": "docx", "c.xlsx": "xlsx", "d.pptx": "pptx",
		"e.txt": "txt", "f.json": "txt", "g.log": "txt", "h.md": "md",
		"i.csv": "csv", "j.html": "html", "k.htm": "html",
	} {
		got, err := kindFromFileName(name)
		if err != nil || got != want {
			t.Fatalf("%s 应映射成 %s，得到 (%q, %v)", name, want, got, err)
		}
	}
	for _, name := range []string{"old.doc", "old.xls", "old.ppt", "unknown.xyz"} {
		if _, err := kindFromFileName(name); err == nil {
			t.Fatalf("%s 应返回错误（创建文档时拒收）", name)
		}
	}
}

// TestCreateDocumentRejectsLegacyOffice .doc/.xls/.ppt 在创建文档时就被
// 拒收（422），不要等到处理时才以「文件损坏」失败。
func TestCreateDocumentRejectsLegacyOffice(t *testing.T) {
	fx := newIngestFixture(t)
	for _, name := range []string{"旧文档.doc", "旧表格.xls", "旧幻灯.ppt"} {
		fileID := idgen.NewID()
		fx.addUploadFile(fileID, "k-"+name, name, []byte{0xD0, 0xCF, 0x11, 0xE0})
		_, err := fx.svc.CreateDocumentFromFile(context.Background(), fx.userID, fx.kb.ID,
			CreateDocumentRequest{FileID: fileID})
		be := errs.From(err)
		if be.HTTP != 422 || be.Code != 12100 {
			t.Fatalf("%s 创建时应 422/12100: %d/%d %v", name, be.HTTP, be.Code, err)
		}
		if !strings.Contains(be.UserMsg, "docx") {
			t.Fatalf("说明应指路新格式: %q", be.UserMsg)
		}
	}
	// 换源文件同样拒收
	base := idgen.NewID()
	fx.addUploadFile(base, "k-base", "ok.txt", []byte("正文。"))
	dto, err := fx.svc.CreateDocumentFromFile(context.Background(), fx.userID, fx.kb.ID,
		CreateDocumentRequest{FileID: base})
	if err != nil {
		t.Fatal(err)
	}
	legacy := idgen.NewID()
	fx.addUploadFile(legacy, "k-legacy", "老文件.doc", []byte{0xD0, 0xCF})
	if _, err := fx.svc.ReplaceDocument(context.Background(), fx.userID, fx.kb.ID, dto.ID,
		ReplaceDocumentRequest{FileID: legacy}); errs.From(err).HTTP != 422 {
		t.Fatalf("换源成 .doc 应 422: %v", err)
	}
}

// brokenParser 是必然解析失败的假解析器（模拟未知 I/O 类失败，非业务错误）。
type brokenParser struct{}

func (brokenParser) Extract(_ context.Context, _ string, _ io.ReaderAt, _ int64) (*ParsedSource, error) {
	return nil, io.ErrUnexpectedEOF
}

// fixedErrParser 固定返回指定错误的假解析器。
type fixedErrParser struct{ err error }

func (p *fixedErrParser) Extract(_ context.Context, _ string, _ io.ReaderAt, _ int64) (*ParsedSource, error) {
	return nil, p.err
}

// TestPreviewParseFailureUnprocessableEntity 预览的解析失败统一 422：
// 文件损坏给出中文说明，未知解析错误也不再落成 500。
func TestPreviewParseFailureUnprocessableEntity(t *testing.T) {
	run := func(t *testing.T, parser SourceParser) error {
		t.Helper()
		// 装置与 ingestFixture 相同，但解析器按用例注入（fixture 的
		// parser 字段是具体类型，装不下任意假解析器）
		st := newFakeStore()
		files := &fakeFiles{files: map[string]DocumentFileMeta{}}
		objects := &fakeObjects{data: map[string][]byte{"k1": bytes.Repeat([]byte{0x50, 0x4b}, 32)}}
		svc := newTestService(st, files, objects, defaultModels(),
			nil, nil, parser, &fakeEvents{}, nil, &fakeMQ{})
		userID := "11111111-1111-1111-1111-111111111111"
		kb := newPrivateKB(t, svc, userID)
		fileID := idgen.NewID()
		// 预览先查文件元数据再下载：放一个 document 用途的文件让流程走到解析
		files.files[fileID] = DocumentFileMeta{
			ID: fileID, ObjectKey: "k1", FileName: "broken.docx",
			MimeType:  "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			SizeBytes: 64, Purpose: "document",
		}
		_, err := svc.PreviewChunks(context.Background(), userID, kb.ID,
			PreviewChunksRequest{FileID: &fileID})
		return err
	}
	if err := run(t, &fixedErrParser{err: ErrParseCorrupted.WithDetail("损坏")}); errs.From(err).HTTP != 422 {
		t.Fatalf("损坏文件预览应 422: %v", err)
	}
	if err := run(t, brokenParser{}); errs.From(err).HTTP != 422 {
		t.Fatalf("未知解析错误也应统一 422: %v", err)
	}
}
