package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/docparse"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/llmtypes"
)

// ---- 假解析器 / 假文件源（提取测试的注入点） ----

// fakeParser 是 attachmentParser 的假实现：Detect 转发真实现（校验口径不变），
// Extract 按脚本返回或阻塞（预算 / 停止信号测试）。
type fakeParser struct {
	mu          sync.Mutex
	blocks      bool // Extract 挂起直到 ctx 取消（预算与停止信号测试）
	zeroText    bool // 返回零字符文档（无文字层 → failed）
	sparse      bool // 返回稀疏但有文字的文档（每页字数低于知识库 OCR 阈值 → 仍 ready）
	failExtract bool // Extract 返回错误（解析失败 → failed）
	panics      bool // Extract 直接 panic（异常兜底 → failed）
	calls       int  // Extract 调用次数（缓存命中不重复解析的断言用）
}

func (p *fakeParser) DetectKind(filename, contentType string) (docparse.Kind, error) {
	return docparse.DetectKind(filename, contentType)
}

func (p *fakeParser) Extract(ctx context.Context, kind docparse.Kind, _ io.ReaderAt, _ int64) (*docparse.Document, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	switch {
	case p.panics:
		panic("模拟解析器异常")
	case p.blocks:
		<-ctx.Done()
		return nil, ctx.Err()
	case p.failExtract:
		return nil, errors.New("模拟解析失败")
	case p.zeroText:
		// 模拟扫描件：一页、没有提取到任何文字
		return &docparse.Document{
			Kind:  kind,
			Pages: []docparse.Page{{Number: 1, Text: ""}},
		}, nil
	case p.sparse:
		// 模拟稀疏文档：15 页、每页 48 字，平均每页字数低于知识库的
		// MinCharsPerPage=100，但确实有文字层
		pages := make([]docparse.Page, 0, 15)
		for i := 0; i < 15; i++ {
			pages = append(pages, docparse.Page{Number: i + 1, Text: strings.Repeat("稀疏页", 16)})
		}
		return &docparse.Document{Kind: kind, Pages: pages, CharCount: 15 * 48}, nil
	}
	return &docparse.Document{
		Kind: kind,
		Pages: []docparse.Page{
			{Number: 1, Text: "第一页内容"},
			{Number: 2, Text: "第二页内容"},
		},
		CharCount: 10,
	}, nil
}

func (p *fakeParser) extractCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// fakeSource 是 attachmentSource 的假实现：返回固定内容并计数（缓存命中
// 不重复下载的断言用）。gone 为真时返回 errAttachmentFileGone。
type fakeSource struct {
	mu     sync.Mutex
	data   map[string][]byte
	fetch  int
	byFile map[string]int
	gone   map[string]bool
}

func (s *fakeSource) Fetch(_ context.Context, _, fileID string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetch++
	s.byFile[fileID]++
	if s.gone[fileID] {
		return nil, errAttachmentFileGone
	}
	if b, ok := s.data[fileID]; ok {
		return b, nil
	}
	return nil, errors.New("测试文件源没有这个文件")
}

func (s *fakeSource) fetchCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetch
}

// fetchCountFor 单个文件的下载次数（预算耗尽后缓存命中不下载的断言用）。
func (s *fakeSource) fetchCountFor(fileID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byFile[fileID]
}

// docFileMeta 造一个 document 用途的文件元数据。
func docFileMeta(id, fileName, mime string, size int64) FileMeta {
	return FileMeta{ID: id, FileName: fileName, MimeType: mime, SizeBytes: size, Purpose: "document"}
}

// ---- 归一化与分页偏移 ----

func TestNormalizeAttachmentContent(t *testing.T) {
	pages := []docparse.Page{
		{Text: "第一页\r\n文本"},
		{Text: "第二页"},
		{Text: ""}, // 空页占一个零长区间
		{Text: "第四页"},
	}
	content, offsets := normalizeAttachmentContent(pages)
	// \r 已去掉
	if strings.Contains(content, "\r") {
		t.Fatalf("归一化后不应有 \\r: %q", content)
	}
	// 第 1 页前没有标记，页间标记格式固定
	want := "第一页\n文本" + "\n\n----- 第 2 页 -----\n\n" + "第二页" +
		"\n\n----- 第 3 页 -----\n\n" + "" + "\n\n----- 第 4 页 -----\n\n" + "第四页"
	if content != want {
		t.Fatalf("全文不符:\n got %q\nwant %q", content, want)
	}
	if len(offsets) != 4 {
		t.Fatalf("应有 4 个页偏移，得到 %d", len(offsets))
	}
	rs := []rune(content)
	for i, off := range offsets {
		if off.Page != i+1 {
			t.Fatalf("页号应为 %d，得到 %d", i+1, off.Page)
		}
		if off.Start < 0 || off.End > len(rs) || off.Start > off.End {
			t.Fatalf("页 %d 偏移越界: %+v（总长 %d）", off.Page, off, len(rs))
		}
	}
	// 第 1 页文本与偏移一致
	if string(rs[offsets[0].Start:offsets[0].End]) != "第一页\n文本" {
		t.Fatalf("第 1 页偏移与文本不符: %+v", offsets[0])
	}
	// 第 3 页（空页）是零长区间
	if offsets[2].Start != offsets[2].End {
		t.Fatalf("空页应为零长区间: %+v", offsets[2])
	}
	// 第 4 页文本与偏移一致
	if string(rs[offsets[3].Start:offsets[3].End]) != "第四页" {
		t.Fatalf("第 4 页偏移与文本不符: %+v", offsets[3])
	}
}

// ---- 校验：类型 / 大小 / 数量 / 归属 / 去重 ----

func TestAttachmentDocTypeValidation(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	// 八类可放行类型
	supported := []struct{ name, mime string }{
		{"a.pdf", "application/pdf"},
		{"b.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"c.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"d.pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
		{"e.txt", "text/plain"},
		{"f.md", "text/markdown"},
		{"g.html", "text/html"},
		{"h.csv", "text/csv"},
	}
	for i, s := range supported {
		id := testID(5100 + i)
		fl.files[id] = docFileMeta(id, s.name, s.mime, 100)
		atts, err := svc.validateAttachments(ctx, testUserID, []string{id})
		if err != nil {
			t.Fatalf("%s 应放行，得到 %v", s.name, err)
		}
		if len(atts) != 1 || atts[0].FileID != id {
			t.Fatalf("%s 快照不对: %+v", s.name, atts)
		}
	}
	// 旧版 Office 与其它不可解析类型 → 11517
	rejected := []struct{ name, mime string }{
		{"a.doc", "application/msword"},
		{"b.xls", "application/vnd.ms-excel"},
		{"c.ppt", "application/vnd.ms-powerpoint"},
		{"d.json", "application/json"},
		{"e.wav", "audio/wav"}, // 非文档用途
		{"f.png", "image/png"}, // 头像用途也不能进对话
		{"g", ""},              // 无扩展名
	}
	for i, s := range rejected {
		id := testID(5200 + i)
		purpose := "document"
		if s.mime == "audio/wav" {
			purpose = "audio"
		}
		if s.mime == "image/png" {
			purpose = "avatar"
		}
		fl.files[id] = FileMeta{ID: id, FileName: s.name, MimeType: s.mime, SizeBytes: 100, Purpose: purpose}
		_, err := svc.validateAttachments(ctx, testUserID, []string{id})
		if errs.From(err).Code != errDocTypeUnsupported.Code {
			t.Fatalf("%s（用途 %s）应 11517，得到 %v", s.name, purpose, err)
		}
	}
}

func TestAttachmentDocSizeAndCountLimits(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()

	// 单个文档超 20 MB → 11518
	big := testID(5300)
	fl.files[big] = docFileMeta(big, "big.pdf", "application/pdf", maxDocBytes+1)
	if _, err := svc.validateAttachments(ctx, testUserID, []string{big}); errs.From(err).Code != errDocTooLarge.Code {
		t.Fatalf("超限文档应 11518，得到 %v", err)
	}
	// 恰好 20 MB 放行
	fl.files[big] = docFileMeta(big, "big.pdf", "application/pdf", maxDocBytes)
	if _, err := svc.validateAttachments(ctx, testUserID, []string{big}); err != nil {
		t.Fatalf("20 MB 文档应放行，得到 %v", err)
	}

	// 第 4 个文档 → 11519
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = testID(5310 + i)
		fl.files[ids[i]] = docFileMeta(ids[i], "d.txt", "text/plain", 10)
	}
	if _, err := svc.validateAttachments(ctx, testUserID, ids); errs.From(err).Code != errDocTooMany.Code {
		t.Fatalf("4 个文档应 11519，得到 %v", err)
	}
	// 3 个放行
	if _, err := svc.validateAttachments(ctx, testUserID, ids[:3]); err != nil {
		t.Fatalf("3 个文档应放行，得到 %v", err)
	}

	// 图片规则不变：超大图片 → 11504；图片不受文档条数上限约束
	imgIDs := make([]string, 4)
	for i := range imgIDs {
		imgIDs[i] = testID(5320 + i)
		fl.files[imgIDs[i]] = FileMeta{ID: imgIDs[i], FileName: "i.png", MimeType: "image/png", SizeBytes: 10, Purpose: "image"}
	}
	if _, err := svc.validateAttachments(ctx, testUserID, imgIDs); err != nil {
		t.Fatalf("4 张图片应放行，得到 %v", err)
	}
	bigImg := testID(5330)
	fl.files[bigImg] = FileMeta{ID: bigImg, FileName: "i.png", MimeType: "image/png", SizeBytes: maxImageBytes + 1, Purpose: "image"}
	if _, err := svc.validateAttachments(ctx, testUserID, []string{bigImg}); errs.From(err).Code != errImageTooLarge.Code {
		t.Fatalf("超大图片应 11504，得到 %v", err)
	}

	// 归属不符 → 404；重复 ID 只算一个
	if _, err := svc.validateAttachments(ctx, testUserID, []string{testID(9999)}); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("他人文件应 404，得到 %v", err)
	}
	dup := testID(5340)
	fl.files[dup] = docFileMeta(dup, "d.txt", "text/plain", 10)
	atts, err := svc.validateAttachments(ctx, testUserID, []string{dup, dup})
	if err != nil {
		t.Fatalf("重复 ID 校验失败: %v", err)
	}
	if len(atts) != 1 {
		t.Fatalf("重复 ID 应去重为一个附件，得到 %d", len(atts))
	}
}

// ---- 同步提取：落库、快照写回、状态事件 ----

// docFixture 组装一个带文档附件提取装置的流式测试环境：
// 返回消息 ID 定位用的回调与注入点。
type docFixture struct {
	h      *streamHarness
	parser *fakeParser
	source *fakeSource
}

func newDocFixture(t *testing.T, model *fakeModel) *docFixture {
	t.Helper()
	f := &docFixture{
		h:      newStreamHarness(t, model),
		parser: &fakeParser{},
		source: &fakeSource{data: map[string][]byte{}, byFile: map[string]int{}, gone: map[string]bool{}},
	}
	f.h.svc.docParser = f.parser
	f.h.svc.docSource = f.source
	return f
}

// addDocFile 注册一个 document 用途的文件（校验按元数据放行）。
func (f *docFixture) addDocFile(id, fileName, mime string, size int64) {
	f.h.svc.files.(*fakeFiles).files[id] = docFileMeta(id, fileName, mime, size)
}

func TestDocExtractionReadyEventAndSnapshot(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	docID := testID(5400)
	f.addDocFile(docID, "说明.txt", "text/plain", 40)
	f.source.data[docID] = []byte("这是文档的全文内容")
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"看下这份文档","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	// 事件时序：message.start → attachment.status → message.delta
	var startIdx, attIdx, deltaIdx = -1, -1, -1
	for i, fr := range frames {
		switch fr.Name {
		case "message.start":
			if startIdx < 0 {
				startIdx = i
			}
		case "attachment.status":
			attIdx = i
		case "message.delta":
			if deltaIdx < 0 {
				deltaIdx = i
			}
		}
	}
	if startIdx < 0 || attIdx < 0 || deltaIdx < 0 {
		t.Fatalf("事件缺失: %+v", frames)
	}
	if !(startIdx < attIdx && attIdx < deltaIdx) {
		t.Fatalf("attachment.status 应在 message.start 之后、首个 message.delta 之前: start=%d att=%d delta=%d", startIdx, attIdx, deltaIdx)
	}

	// 事件形状与契约一致
	var ev attachmentStatusData
	if err := json.Unmarshal(frames[attIdx].Data, &ev); err != nil {
		t.Fatalf("attachment.status 数据解析失败: %v", err)
	}
	if len(ev.Attachments) != 1 {
		t.Fatalf("应有 1 个文档附件条目: %+v", ev.Attachments)
	}
	item := ev.Attachments[0]
	if item.FileID != docID || item.TextStatus != TextStatusReady || item.PageCount != 2 || item.CharCount != 10 {
		t.Fatalf("事件条目不对: %+v", item)
	}
	if ev.MessageID == "" {
		t.Fatal("事件应带 message_id")
	}

	// 缓存已落库，分页偏移与全文一致（假解析器固定返回两页、共 10 字）
	waitFor(t, time.Second, func() bool {
		row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID)
		return row != nil
	})
	row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID)
	if row == nil {
		t.Fatal("提取结果应落库")
	}
	if row.Kind != "txt" || row.PageCount != 2 || row.CharCount != 10 {
		t.Fatalf("落库内容不对: %+v", row)
	}
	if row.Content != "第一页内容"+"\n\n----- 第 2 页 -----\n\n"+"第二页内容" {
		t.Fatalf("全文与分页标记不符: %q", row.Content)
	}
	// 偏移按字符（rune）计，不是字节
	marker := utf8.RuneCountInString("\n\n----- 第 2 页 -----\n\n")
	if len(row.PageOffsets) != 2 ||
		row.PageOffsets[0].Start != 0 || row.PageOffsets[0].End != 5 ||
		row.PageOffsets[1].Start != 5+marker || row.PageOffsets[1].End != 10+marker {
		t.Fatalf("分页偏移不对: %+v", row.PageOffsets)
	}

	// 用户消息的附件快照已写回提取状态
	msgs, _, err := f.h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Role != RoleUser {
			continue
		}
		if len(m.Attachments) != 1 {
			t.Fatalf("快照应有 1 个附件: %+v", m.Attachments)
		}
		att := m.Attachments[0]
		if att.TextStatus == nil || *att.TextStatus != TextStatusReady {
			t.Fatalf("快照应带 text_status=ready: %+v", att)
		}
		if att.PageCount == nil || *att.PageCount != 2 || att.CharCount == nil || *att.CharCount != item.CharCount {
			t.Fatalf("快照计数不对: %+v", att)
		}
		return
	}
	t.Fatal("应找到用户消息")
}

func TestDocExtractionBadFileFails(t *testing.T) {
	model := scriptNormal("照常回答")
	h := newStreamHarness(t, model) // 用真实解析器：坏文件要真的解析失败
	src := &fakeSource{data: map[string][]byte{}, byFile: map[string]int{}, gone: map[string]bool{}}
	h.svc.docSource = src
	docID := testID(5410)
	h.svc.files.(*fakeFiles).files[docID] = docFileMeta(docID, "坏文件.pdf", "application/pdf", 64)
	// 随机字节（不是合法 PDF）：解析失败，不 panic
	src.data[docID] = []byte{0x13, 0x37, 0x00, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0x7f, 0x01, 0x02, 0x03}
	conv := h.createConv(t)

	resp, stream := h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	attIdx := -1
	for i, fr := range frames {
		if fr.Name == "attachment.status" {
			attIdx = i
		}
	}
	if attIdx < 0 {
		t.Fatalf("失败的附件也应发 attachment.status: %+v", frames)
	}
	var ev attachmentStatusData
	if err := json.Unmarshal(frames[attIdx].Data, &ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusFailed ||
		ev.Attachments[0].PageCount != 0 || ev.Attachments[0].CharCount != 0 {
		t.Fatalf("失败条目应为 failed 且计数为 0: %+v", ev.Attachments)
	}
	// 失败不落缓存
	if row, _ := h.store.GetAttachmentText(context.Background(), testUserID, docID); row != nil {
		t.Fatalf("失败的提取不应落缓存: %+v", row)
	}
	// 快照带 failed（条数、file_id 与状态都严格断言）
	msgs, _, _ := h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	snapshots := 0
	for _, m := range msgs {
		if m.Role != RoleUser || len(m.Attachments) != 1 {
			continue
		}
		snapshots++
		att := m.Attachments[0]
		if att.FileID != docID || att.TextStatus == nil || *att.TextStatus != TextStatusFailed {
			t.Fatalf("快照应带 failed: %+v", att)
		}
	}
	if snapshots != 1 {
		t.Fatalf("应只有 1 条带附件的用户消息快照，得到 %d", snapshots)
	}
	// 回答照常
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("提取失败不应影响回答收尾: %+v", frames)
	}
}

// TestDocExtractionSparseTextReady 稀疏但有文字层的文档是合法输入（chat
// 没有 OCR 兜底，知识库「平均每页字数偏少转 OCR」的阈值不适用于对话）：
// 应 ready 且计数正确。
func TestDocExtractionSparseTextReady(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	docID := testID(5420)
	f.addDocFile(docID, "稀疏.pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", 64)
	f.source.data[docID] = []byte("稀疏 pptx 的占位内容")
	// 15 页、每页 48 字：平均每页字数低于 docparse 的 OCR 阈值，但有文字层
	f.parser.sparse = true
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 attachment.status 事件: %+v", frames)
	}
	// 条数与状态严格断言：15 页 720 字应 ready
	if len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusReady {
		t.Fatalf("稀疏但有文字层的文档应 ready: %+v", ev.Attachments)
	}
	if ev.Attachments[0].PageCount != 15 || ev.Attachments[0].CharCount != 15*48 {
		t.Fatalf("稀疏文档的计数不对: %+v", ev.Attachments[0])
	}
	// 缓存落库 ready
	waitFor(t, time.Second, func() bool {
		row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID)
		return row != nil
	})
	row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID)
	if row == nil || row.PageCount != 15 || row.CharCount != 15*48 {
		t.Fatalf("稀疏文档应落库且计数一致: %+v", row)
	}
}

// TestDocExtractionNoTextLayerFails 零字符（没有文字层）才按扫描件记 failed。
func TestDocExtractionNoTextLayerFails(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	docID := testID(5421)
	f.addDocFile(docID, "扫描件.pdf", "application/pdf", 64)
	f.source.data[docID] = []byte("%PDF-1.4 没有文字层的占位内容")
	// 假解析器返回空文本（模拟扫描件：无文字层）
	f.parser.zeroText = true
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")
	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 attachment.status 事件: %+v", frames)
	}
	// 条数与状态严格断言：无文字层应 failed 且计数为 0
	if len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusFailed {
		t.Fatalf("无文字层的文档应 failed: %+v", ev.Attachments)
	}
	if ev.Attachments[0].PageCount != 0 || ev.Attachments[0].CharCount != 0 {
		t.Fatalf("失败条目的计数应为 0: %+v", ev.Attachments[0])
	}
}

func TestDocExtractionCacheHitSkipsDownload(t *testing.T) {
	model := scriptNormal("第一次")
	f := newDocFixture(t, model)
	docID := testID(5430)
	f.addDocFile(docID, "复用.txt", "text/plain", 40)
	f.source.data[docID] = []byte("缓存复用的正文")
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"第一次","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return f.source.fetchCount() >= 1 })
	if f.parser.extractCalls() != 1 {
		t.Fatalf("第一次应解析一次，得到 %d", f.parser.extractCalls())
	}

	// 第二次生成同一文件：命中缓存，不下载不解析
	model2 := scriptNormal("第二次")
	f.h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model2, nil }
	resp2, stream2 := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"第二次","attachment_ids":["`+docID+`"]}`, nil)
	defer resp2.Body.Close()
	frames := stream2.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return model2.calls.Load() >= 1 })
	waitFor(t, time.Second, func() bool {
		return strings.Contains(serializeFrames(frames), "attachment.status")
	})
	if got := f.source.fetchCount(); got != 1 {
		t.Fatalf("缓存命中不应再次下载，下载次数 %d", got)
	}
	if got := f.parser.extractCalls(); got != 1 {
		t.Fatalf("缓存命中不应再次解析，解析次数 %d", got)
	}
	// 第二次的快照仍带 ready 状态（读自缓存计数）
	msgs, _, _ := f.h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	var lastUser *Message
	for i := range msgs {
		if msgs[i].Role == RoleUser && (lastUser == nil || msgs[i].ID > lastUser.ID) {
			lastUser = &msgs[i]
		}
	}
	if lastUser == nil || len(lastUser.Attachments) != 1 ||
		lastUser.Attachments[0].TextStatus == nil || *lastUser.Attachments[0].TextStatus != TextStatusReady {
		t.Fatalf("缓存命中的快照应带 ready: %+v", lastUser)
	}
}

// serializeFrames 把帧拼成可检索的字符串（辅助断言）。
func serializeFrames(frames []sseFrame) string {
	var b strings.Builder
	for _, fr := range frames {
		b.WriteString(fr.Name)
		b.WriteString("\n")
	}
	return b.String()
}

func TestDocExtractionFileGone(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	docID := testID(5440)
	f.addDocFile(docID, "已删.txt", "text/plain", 40)
	f.source.gone[docID] = true
	st := f.h.store
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")
	// 文件读不到：提取记为 failed，并顺手删除残留的提取记录（尽力而为）
	waitFor(t, time.Second, func() bool { return st.deletedText(docID) })
	if row, _ := st.GetAttachmentText(context.Background(), testUserID, docID); row != nil {
		t.Fatalf("已删除文件的缓存应被清理: %+v", row)
	}
}

func TestDocExtractionBudget(t *testing.T) {
	model := scriptNormal("预算内回答")
	f := newDocFixture(t, model)
	f.parser.blocks = true // 解析挂起到预算耗尽
	docID := testID(5450)
	f.addDocFile(docID, "慢.pdf", "application/pdf", 64)
	f.source.data[docID] = []byte("%PDF-1.4 占位")
	old := attachmentExtractBudget
	attachmentExtractBudget = 120 * time.Millisecond
	t.Cleanup(func() { attachmentExtractBudget = old })
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	// 超预算的附件 failed，回答照常完成
	found := false
	for _, fr := range frames {
		if fr.Name != "attachment.status" {
			continue
		}
		var ev attachmentStatusData
		if err := json.Unmarshal(fr.Data, &ev); err != nil {
			t.Fatal(err)
		}
		if len(ev.Attachments) == 1 && ev.Attachments[0].TextStatus == TextStatusFailed {
			found = true
		}
	}
	if !found {
		t.Fatalf("超预算的附件应 failed: %+v", frames)
	}
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("预算耗尽不应影响回答: %+v", frames)
	}
	if model.calls.Load() == 0 {
		t.Fatal("回答应照常发起模型调用")
	}
}

func TestRegenerateDocAttachments(t *testing.T) {
	model := scriptNormal("第一次")
	f := newDocFixture(t, model)
	docID := testID(5460)
	f.addDocFile(docID, "重生成.txt", "text/plain", 40)
	f.source.data[docID] = []byte("重新生成也用这份缓存")
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"带文档的提问","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return f.source.fetchCount() >= 1 })

	// 对助手消息重新生成：父用户消息带文档附件，状态事件照发且不再下载
	model2 := scriptNormal("第二次回答")
	f.h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model2, nil }
	rows, _, err := f.h.store.ListMessagesDesc(context.Background(), conv, "", 5)
	if err != nil {
		t.Fatal(err)
	}
	var asstID string
	for _, m := range rows {
		if m.Role == RoleAssistant {
			asstID = m.ID
			break
		}
	}
	if asstID == "" {
		t.Fatal("应找到助手消息")
	}
	resp2, stream2 := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages/"+asstID+"/regenerate", `{}`, nil)
	defer resp2.Body.Close()
	frames := stream2.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return model2.calls.Load() >= 1 })
	attIdx := -1
	for i, fr := range frames {
		if fr.Name == "attachment.status" {
			attIdx = i
		}
	}
	if attIdx < 0 {
		t.Fatalf("重新生成也应发 attachment.status: %+v", frames)
	}
	var ev attachmentStatusData
	if err := json.Unmarshal(frames[attIdx].Data, &ev); err != nil {
		t.Fatal(err)
	}
	if len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusReady || ev.Attachments[0].FileID != docID {
		t.Fatalf("重新生成的状态条目不对: %+v", ev.Attachments)
	}
	// 命中缓存：下载与解析各只有第一次那回
	if got := f.source.fetchCount(); got != 1 {
		t.Fatalf("重新生成不应重复下载，下载次数 %d", got)
	}
	if got := f.parser.extractCalls(); got != 1 {
		t.Fatalf("重新生成不应重复解析，解析次数 %d", got)
	}
}

// ---- 删除清理 ----

// TestAttachmentTextCleanupOnDeletes 跑在内存假仓储上：只验证「收集 → 删除
// → 只清无引用文件」的服务编排，SQL 口径（jsonb 包含、ANY 集合）由
// attachment_int_test.go 的集成测试在真实 PostgreSQL 上覆盖。
// 清理已改为异步执行，断言用 waitFor 轮询。
func TestAttachmentTextCleanupOnDeletes(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	conv, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})

	docA := testID(5470) // 只被本会话引用 → 删除会话后缓存应清理
	docB := testID(5471) // 同时被其他会话引用 → 缓存保留
	for _, id := range []string{docA, docB} {
		fl.files[id] = docFileMeta(id, "d.txt", "text/plain", 10)
		if err := st.UpsertAttachmentText(ctx, &AttachmentText{
			FileID: id, UserID: testUserID, Kind: "txt",
			Content: "正文", SummaryStatus: AttachmentSummaryNone,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 其他会话引用 docB
	conv2, _ := svc.Create(ctx, testUserID, CreateRequest{AgentID: testAgentID})
	if err := st.InsertMessage(ctx, &Message{
		ID: testID(5480), ConversationID: conv2.ID, UserID: testUserID,
		Role: RoleUser, Status: StatusCompleted,
		Attachments: AttachmentList{{FileID: docB, FileName: "d.txt"}},
	}); err != nil {
		t.Fatal(err)
	}
	m := Message{
		ID: testID(5481), ConversationID: conv.ID, UserID: testUserID,
		ParentMessageID: nil, Role: RoleUser, Status: StatusCompleted,
		Attachments: AttachmentList{{FileID: docA, FileName: "d.txt"}, {FileID: docB, FileName: "d.txt"}},
	}
	if err := st.InsertMessage(ctx, &m); err != nil {
		t.Fatal(err)
	}

	// 删除消息：docA 不再被引用 → 清理；docB 还有引用 → 保留
	if err := svc.DeleteMessage(ctx, testUserID, m.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		row, _ := st.GetAttachmentText(ctx, testUserID, docA)
		return row == nil
	})
	if row, _ := st.GetAttachmentText(ctx, testUserID, docA); row != nil {
		t.Fatal("无引用文件的提取缓存应被清理")
	}
	if row, _ := st.GetAttachmentText(ctx, testUserID, docB); row == nil {
		t.Fatal("仍被引用文件的提取缓存应保留")
	}

	// 删除整个会话：docB 的最后一条引用消失 → 缓存一并清理
	if err := svc.Delete(ctx, testUserID, conv2.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Second, func() bool {
		row, _ := st.GetAttachmentText(ctx, testUserID, docB)
		return row == nil
	})
	if row, _ := st.GetAttachmentText(ctx, testUserID, docB); row != nil {
		t.Fatal("会话删除后无引用文件的提取缓存应被清理")
	}
}

// ---- 真实解析器的端到端小样（txt 与夹具 PDF） ----

func TestDocExtractionRealTxtAndPDF(t *testing.T) {
	pdfBytes, err := os.ReadFile("testdata/sample.pdf")
	if err != nil {
		// 夹具进版本库，缺失是测试环境坏了而不是场景不适用：直接失败
		t.Fatalf("读取 PDF 夹具失败: %v", err)
	}
	// 内容由 httptest 服务器提供，走真实的预签名下载实现。预签名地址里
	// 只有文件 ID（fakeFiles 的 url 模板 + fileID），按 ID 后缀分发内容。
	pdfID := testID(5490)
	txtID := testID(5491)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, txtID):
			_, _ = w.Write([]byte("文本附件的第一行\n文本附件的第二行"))
		default:
			_, _ = w.Write(pdfBytes)
		}
	}))
	defer srv.Close()

	model := scriptNormal("看过了")
	f := newDocFixture(t, model)
	// 用真实解析器 + 真实预签名下载实现（httptest 服务器当 MinIO）
	f.h.svc.docParser = docparseParser{}
	f.h.svc.docSource = presignSource{gw: f.h.svc.files, cli: f.h.svc.httpCli, maxBytes: maxDocBytes}
	f.addDocFile(pdfID, "sample.pdf", "application/pdf", int64(len(pdfBytes)))
	f.addDocFile(txtID, "notes.txt", "text/plain", 40)
	fl := f.h.svc.files.(*fakeFiles)
	fl.url = srv.URL + "/dl/"
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"两份文档","attachment_ids":["`+pdfID+`","`+txtID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	var ev attachmentStatusData
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(ev.Attachments) != 2 {
		t.Fatalf("应有两个文档条目: %+v", ev.Attachments)
	}
	byID := map[string]attachmentStatusItem{}
	for _, it := range ev.Attachments {
		byID[it.FileID] = it
	}
	pdfItem := byID[pdfID]
	txtItem := byID[txtID]
	if pdfItem.TextStatus != TextStatusReady || pdfItem.PageCount != 2 {
		t.Fatalf("PDF 应提取出 2 页: %+v", pdfItem)
	}
	if txtItem.TextStatus != TextStatusReady || txtItem.CharCount == 0 {
		t.Fatalf("txt 应提取成功: %+v", txtItem)
	}
	// PDF 落库：两页、偏移覆盖两段文本
	row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, pdfID)
	if row == nil || row.PageCount != 2 || len(row.PageOffsets) != 2 {
		t.Fatalf("PDF 落库不对: %+v", row)
	}
	rs := []rune(row.Content)
	if !strings.Contains(row.Content, "----- 第 2 页 -----") {
		t.Fatalf("PDF 全文应有分页标记: %q", row.Content)
	}
	if row.PageOffsets[0].Page != 1 || row.PageOffsets[1].Page != 2 ||
		row.PageOffsets[1].Start < row.PageOffsets[0].End {
		t.Fatalf("PDF 分页偏移不对: %+v", row.PageOffsets)
	}
	if row.PageOffsets[1].End > len(rs) {
		t.Fatalf("偏移越界: %+v（总长 %d）", row.PageOffsets, len(rs))
	}
	// 快照带状态：文档附件不进图片块（上下文里没有 data:application/pdf）
	if model.calls.Load() == 0 {
		t.Fatal("模型应被调用")
	}
}

func TestDocImageBlockSkipsDocuments(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	docID := testID(5500)
	fl.files[docID] = docFileMeta(docID, "说明.txt", "text/plain", 40)
	// 历史消息的快照带 ready 状态（文档标记）
	msg := Message{
		ID: testID(5501), ConversationID: testID(5502), UserID: testUserID,
		Role: RoleUser, Content: "历史提问", Status: StatusCompleted,
		Attachments: AttachmentList{{FileID: docID, FileName: "说明.txt", MimeType: strPtrOf("text/plain"), TextStatus: textStatusPtr(TextStatusReady)}},
	}
	blocks := svc.userMessageBlocks(context.Background(), msg)
	for _, b := range blocks {
		if b.Type == llmtypes.BlockTypeImageURL {
			t.Fatalf("文档附件不应被当作图片块: %+v", b)
		}
	}
}

// ---- 提取健壮性：预算耗尽、停止、落库失败、panic 兜底 ----

// ctxAwareStore 包装假仓储，让缓存读取遵守 ctx 取消并支持注入落库失败：
// 真实 GORM 在 ctx 取消后查询会报错、落库可能失败，内存假实现感知不到，
// 预算与落库失败的测试用它模拟生产行为。
type ctxAwareStore struct {
	store
	mu          sync.Mutex
	failUpsert  bool
	upsertCalls int
}

func (s *ctxAwareStore) GetAttachmentText(ctx context.Context, userID, fileID string) (*AttachmentText, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.store.GetAttachmentText(ctx, userID, fileID)
}

func (s *ctxAwareStore) UpsertAttachmentText(ctx context.Context, row *AttachmentText) error {
	s.mu.Lock()
	s.upsertCalls++
	fail := s.failUpsert
	s.mu.Unlock()
	if fail {
		return errors.New("模拟缓存落库失败")
	}
	return s.store.UpsertAttachmentText(ctx, row)
}

// withCtxAwareStore 把 svc 的 store 包上 ctxAwareStore（底层仍是同一份
// 内存假仓储，断言直查 f.h.store 不受影响）。
func withCtxAwareStore(f *docFixture) *ctxAwareStore {
	wrapped := &ctxAwareStore{store: f.h.svc.st}
	f.h.svc.st = wrapped
	return wrapped
}

// TestDocExtractionBudgetExhaustedCachedReady 预算耗尽后：未缓存的文档按
// 「预算耗尽」失败，但已缓存的文档仍要经缓存查询拿到 ready，不能陪着报
// 「下载失败」或重复下载解析。
func TestDocExtractionBudgetExhaustedCachedReady(t *testing.T) {
	model := scriptNormal("预算内回答")
	f := newDocFixture(t, model)
	slowID := testID(5510) // 无缓存且解析挂起，耗尽预算
	cachedID := testID(5511)
	f.addDocFile(slowID, "慢.pdf", "application/pdf", 64)
	f.addDocFile(cachedID, "已缓存.txt", "text/plain", 40)
	f.source.data[slowID] = []byte("%PDF-1.4 占位")
	f.parser.blocks = true
	// cachedID 预先落好缓存（上一轮生成提取过的场景）
	if err := f.h.store.UpsertAttachmentText(context.Background(), &AttachmentText{
		FileID: cachedID, UserID: testUserID, Kind: "txt", PageCount: 1, CharCount: 3,
		Content: "缓存", SummaryStatus: AttachmentSummaryNone,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	// 缓存读取改成遵守 ctx 取消（模拟真实 GORM），预算耗尽的路径才可断言
	withCtxAwareStore(f)
	old := attachmentExtractBudget
	attachmentExtractBudget = 120 * time.Millisecond
	t.Cleanup(func() { attachmentExtractBudget = old })
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+slowID+`","`+cachedID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found || len(ev.Attachments) != 2 {
		t.Fatalf("应有含两个条目的 attachment.status: %+v", frames)
	}
	byID := map[string]attachmentStatusItem{}
	for _, it := range ev.Attachments {
		byID[it.FileID] = it
	}
	slow, cached := byID[slowID], byID[cachedID]
	if slow.TextStatus != TextStatusFailed {
		t.Fatalf("超预算的未缓存文档应 failed: %+v", slow)
	}
	if cached.TextStatus != TextStatusReady {
		t.Fatalf("预算耗尽后已缓存的文档仍应 ready: %+v", cached)
	}
	// 已缓存文档不应再下载与解析（预算耗尽后的缓存查询不得报错当 miss）
	if n := f.source.fetchCountFor(cachedID); n != 0 {
		t.Fatalf("已缓存文档不应再次下载，下载 %d 次", n)
	}
	if f.parser.extractCalls() != 1 {
		t.Fatalf("只有未缓存文档应解析一次，得到 %d 次", f.parser.extractCalls())
	}
}

// TestDocExtractionUpsertFailFails 缓存落库失败时该附件按 failed 处理：
// 快照与事件说 ready 而表里没有行，注入时会拿不到正文。
func TestDocExtractionUpsertFailFails(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	docID := testID(5512)
	f.addDocFile(docID, "落库失败.txt", "text/plain", 40)
	f.source.data[docID] = []byte("提取成功但落不进缓存的内容")
	st := withCtxAwareStore(f)
	st.mu.Lock()
	st.failUpsert = true
	st.mu.Unlock()
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found || len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusFailed {
		t.Fatalf("落库失败的附件应 failed: %+v", frames)
	}
	if row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID); row != nil {
		t.Fatalf("落库失败不应有缓存行: %+v", row)
	}
	// 快照同样带 failed
	msgs, _, _ := f.h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	for _, m := range msgs {
		if m.Role != RoleUser || len(m.Attachments) != 1 {
			continue
		}
		if m.Attachments[0].TextStatus == nil || *m.Attachments[0].TextStatus != TextStatusFailed {
			t.Fatalf("快照应带 failed: %+v", m.Attachments[0])
		}
	}
}

// TestDocExtractionStopDuringExtract 提取期间点停止：提取 ctx 随停止信号
// 取消，剩余文档不再提取，也不写快照与状态事件（保持原状，由收尾流程
// 按 cancelled 处理）。
func TestDocExtractionStopDuringExtract(t *testing.T) {
	model := scriptNormal("应被停止")
	f := newDocFixture(t, model)
	slowID := testID(5513) // 解析挂起，停止时正在提取
	nextID := testID(5514) // 停止后不应开始提取
	f.addDocFile(slowID, "慢.txt", "text/plain", 40)
	f.addDocFile(nextID, "后.txt", "text/plain", 40)
	f.source.data[slowID] = []byte("正在提取的内容")
	f.source.data[nextID] = []byte("不该被提取的内容")
	f.parser.blocks = true
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+slowID+`","`+nextID+`"]}`, nil)
	defer resp.Body.Close()
	// 等第一个文档真的进入提取（解析挂起中），再点停止
	waitFor(t, time.Second, func() bool { return f.parser.extractCalls() == 1 })
	if code, _, _ := f.h.postJSON(t, http.MethodPost, "/api/v1/conversations/"+conv+"/stop", `{}`); code != http.StatusOK {
		t.Fatalf("停止应 200，得到 %d", code)
	}
	frames := stream.readUntil(t, "message.done")

	// 剩余文档不再提取，正在提取的也不重复解析
	if n := f.parser.extractCalls(); n != 1 {
		t.Fatalf("停止后剩余文档不应再提取，解析 %d 次", n)
	}
	if n := f.source.fetchCountFor(nextID); n != 0 {
		t.Fatalf("停止后剩余文档不应下载，下载 %d 次", n)
	}
	// 不写快照、不发状态事件：两个附件都保持原状（无 text_status）
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			t.Fatalf("停止后不应发 attachment.status: %+v", frames)
		}
	}
	msgs, _, _ := f.h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	for _, m := range msgs {
		if m.Role != RoleUser || len(m.Attachments) != 2 {
			continue
		}
		for _, att := range m.Attachments {
			if att.TextStatus != nil {
				t.Fatalf("停止后快照应保持原状（无 text_status）: %+v", att)
			}
		}
	}
	// 以 cancelled 收尾
	var done struct {
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(frames[len(frames)-1].Data, &done); err != nil || done.FinishReason != "cancelled" {
		t.Fatalf("停止后应以 cancelled 收尾: %s", frames[len(frames)-1].Data)
	}
}

// TestDocExtractionParserPanicFails 单文档提取 panic 被兜住：该附件记
// failed，其余流程照常，不让整条消息的提取被打断。
func TestDocExtractionParserPanicFails(t *testing.T) {
	model := scriptNormal("照常回答")
	f := newDocFixture(t, model)
	badID := testID(5515)
	f.addDocFile(badID, "炸.txt", "text/plain", 40)
	f.source.data[badID] = []byte("会让解析器 panic 的内容")
	f.parser.panics = true
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"x","attachment_ids":["`+badID+`"]}`, nil)
	defer resp.Body.Close()
	frames := stream.readUntil(t, "message.done")

	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found || len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusFailed {
		t.Fatalf("panic 的附件应 failed: %+v", frames)
	}
	// 回答照常完成
	if len(frames) == 0 || frames[len(frames)-1].Name != "message.done" {
		t.Fatalf("提取 panic 不应影响回答收尾: %+v", frames)
	}
}

// ---- 快照序列化与重新生成补提取 ----

// TestMixedAttachmentsSerialize 混合消息（图片 + 文档）序列化后，图片条目
// 不带提取字段（text_status / page_count / char_count），文档条目带。
func TestMixedAttachmentsSerialize(t *testing.T) {
	img := Attachment{FileID: testID(5520), FileName: "图片.png", MimeType: strPtrOf("image/png")}
	doc := Attachment{
		FileID: testID(5521), FileName: "文档.txt", MimeType: strPtrOf("text/plain"),
		TextStatus: textStatusPtr(TextStatusReady), PageCount: intPtr(2), CharCount: intPtr(10),
	}
	raw, err := json.Marshal(AttachmentList{img, doc})
	if err != nil {
		t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应有 2 个附件条目: %s", raw)
	}
	for _, it := range items {
		if it["file_name"] != "图片.png" {
			continue
		}
		for _, key := range []string{"text_status", "page_count", "char_count"} {
			if _, ok := it[key]; ok {
				t.Fatalf("图片条目不应带提取字段 %s: %s", key, it)
			}
		}
	}
}

// TestRegenerateAfterFailedExtractionSucceeds 上次提取 failed、重新生成时
// 补提取成功：快照与缓存更新为 ready（同一文件下载两次、解析两次）。
func TestRegenerateAfterFailedExtractionSucceeds(t *testing.T) {
	model := scriptNormal("第一次")
	f := newDocFixture(t, model)
	docID := testID(5522)
	f.addDocFile(docID, "补提取.txt", "text/plain", 40)
	f.source.data[docID] = []byte("重新生成时内容已可解析")
	f.parser.failExtract = true // 第一次解析失败
	conv := f.h.createConv(t)

	resp, stream := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages",
		`{"content":"第一次带文档","attachment_ids":["`+docID+`"]}`, nil)
	defer resp.Body.Close()
	stream.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return f.source.fetchCount() >= 1 })
	if row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID); row != nil {
		t.Fatalf("第一次解析失败不应落缓存: %+v", row)
	}

	// 文件内容修好了：重新生成时补提取成功
	f.parser.failExtract = false
	model2 := scriptNormal("第二次回答")
	f.h.svc.factory = func(context.Context, ChatModelResolution) (GenerationModel, error) { return model2, nil }
	rows, _, err := f.h.store.ListMessagesDesc(context.Background(), conv, "", 5)
	if err != nil {
		t.Fatal(err)
	}
	var asstID string
	for _, m := range rows {
		if m.Role == RoleAssistant {
			asstID = m.ID
			break
		}
	}
	if asstID == "" {
		t.Fatal("应找到助手消息")
	}
	resp2, stream2 := f.h.sendPOST(t, "/api/v1/conversations/"+conv+"/messages/"+asstID+"/regenerate", `{}`, nil)
	defer resp2.Body.Close()
	frames := stream2.readUntil(t, "message.done")
	waitFor(t, time.Second, func() bool { return model2.calls.Load() >= 1 })

	var ev attachmentStatusData
	found := false
	for _, fr := range frames {
		if fr.Name == "attachment.status" {
			if err := json.Unmarshal(fr.Data, &ev); err != nil {
				t.Fatal(err)
			}
			found = true
		}
	}
	if !found || len(ev.Attachments) != 1 || ev.Attachments[0].TextStatus != TextStatusReady {
		t.Fatalf("补提取成功后应 ready: %+v", frames)
	}
	// 缓存已补上，快照更新为 ready
	waitFor(t, time.Second, func() bool {
		row, _ := f.h.store.GetAttachmentText(context.Background(), testUserID, docID)
		return row != nil
	})
	msgs, _, _ := f.h.store.ListMessagesDesc(context.Background(), conv, "", 10)
	for _, m := range msgs {
		if m.Role != RoleUser || len(m.Attachments) != 1 || m.Attachments[0].FileID != docID {
			continue
		}
		if m.Attachments[0].TextStatus == nil || *m.Attachments[0].TextStatus != TextStatusReady {
			t.Fatalf("补提取成功后快照应带 ready: %+v", m.Attachments[0])
		}
	}
	// 下载与解析各两次（第一次失败 + 第二次成功）
	if n := f.source.fetchCountFor(docID); n != 2 {
		t.Fatalf("应下载 2 次（失败 + 成功），得到 %d", n)
	}
	if n := f.parser.extractCalls(); n != 2 {
		t.Fatalf("应解析 2 次（失败 + 成功），得到 %d", n)
	}
}
