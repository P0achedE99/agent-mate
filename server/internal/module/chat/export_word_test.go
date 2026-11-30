// export_word_test.go：对话导出 Word 的单元与 handler 测试。zip 结构、
// document.xml 合法性与关键内容都在测试里解包校验，不依赖真实 Word。
package chat

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

// exportFixture 是一次导出测试的会话与消息装置。
type exportFixture struct {
	svc   *Service
	store *fakeStore
	conv  *Conversation
}

// newExportFixture 建一个属于测试用户的会话，并按主链插入 4 条消息、
// 分叉分支插入 1 条兄弟消息：
//
//	u1(我) → a1(助手, Markdown) → u2(我) → a2(助手, 带工具与附件)  ← 当前分支
//	                                  └→ b1(兄弟分支，不应出现在导出里)
//
// 当前分支的锚点取 ID 最大（最新）的消息 a2，b1 的 ID 排在链中但不在
// a2 的父链上，用来验证导出只含当前分支。
func newExportFixture(t *testing.T) *exportFixture {
	t.Helper()
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	fx := &exportFixture{svc: svc, store: st}
	now := time.Now().UTC()
	fx.conv = &Conversation{ID: testID(500), UserID: testUserID, AgentID: testAgentID,
		Title: "周报&整理<script>", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateConversation(context.Background(), fx.conv); err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	insert := func(id int, parent *string, role, content string, extra func(*Message)) *Message {
		m := &Message{ID: testID(id), ConversationID: fx.conv.ID, UserID: testUserID,
			ParentMessageID: parent, Role: role, Content: content,
			Status: StatusCompleted, Origin: OriginChat,
			CreatedAt: now.Add(time.Duration(id) * time.Minute)}
		if extra != nil {
			extra(m)
		}
		if err := st.InsertMessage(context.Background(), m); err != nil {
			t.Fatalf("插消息失败: %v", err)
		}
		return m
	}
	u1 := insert(501, nil, RoleUser, "帮我整理一份周报，要点：1 < 2 & 记录\x01完整", nil)
	u1.IsRoot = true
	markdown := "# 一级标题\n\n" +
		"这是**重点**与*斜体*、`inline_code`、~~划线~~，链接见 [文档](https://example.com/a)。\n\n" +
		"## 二级标题\n\n" +
		"- 苹果\n- 香蕉\n  - 大香蕉\n\n" +
		"1. 第一步\n2. 第二步\n\n" +
		"> 引用一句名言\n\n" +
		"```go\nfmt.Println(\"你好\")\n```\n\n" +
		"| 名称 | 数量 |\n| --- | --- |\n| 苹果 | 3 |\n| 香蕉 | 5 |\n\n" +
		"图片：![截图](https://example.com/pic.png)\n\n" +
		"结尾段落 <b>HTML</b> 标签与裸链接 https://example.com/x。"
	a1 := insert(502, &u1.ID, RoleAssistant, markdown, nil)
	u2 := insert(504, &a1.ID, RoleUser, "再补充工具调用与附件的展示", nil)
	// 当前分支叶子（ID 最大的消息）
	insert(505, &u2.ID, RoleAssistant, "已完成，工具结果见过程。",
		func(m *Message) {
			okFlag := true
			summary := "找到 3 条记录"
			mime := "application/pdf"
			size := int64(2048)
			m.ToolCalls = ToolCallRecords{{CallID: "call-1", ToolName: "web_search",
				Success: &okFlag, ResultSummary: &summary}}
			m.Attachments = AttachmentList{{FileID: testID(600), FileName: "报告.pdf",
				MimeType: &mime, SizeBytes: &size}}
		})
	// 分叉分支：叶子的兄弟回答（ID 503 排在链中但不在叶子的父链上）
	insert(503, &u2.ID, RoleAssistant, "这是分叉分支的回答，不应导出。", nil)
	return fx
}

// readDocumentXML 解包导出产物，返回部件名集合与 document.xml 原文。
func readDocumentXML(t *testing.T, data []byte) (map[string]bool, string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("导出产物不是合法 zip: %v", err)
	}
	names := map[string]bool{}
	var doc string
	for _, f := range zr.File {
		names[f.Name] = true
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("打开 document.xml 失败: %v", err)
			}
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(rc)
			_ = rc.Close()
			doc = buf.String()
		}
	}
	return names, doc
}

// assertValidXML 用标准库解析器走一遍，验证是合法 XML。
func assertValidXML(t *testing.T, doc string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			t.Fatalf("document.xml 不是合法 XML: %v", err)
		}
	}
}

func TestExportWordDocumentStructure(t *testing.T) {
	fx := newExportFixture(t)
	filename, data, err := fx.svc.ExportWord(context.Background(), testUserID, fx.conv.ID, "docx")
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}

	// 文件名：标题清洗后接 .docx
	if filename != "周报&整理script.docx" {
		t.Fatalf("文件名清洗不符合预期: %q", filename)
	}

	names, doc := readDocumentXML(t, data)

	// zip 部件齐全
	for _, part := range []string{
		"[Content_Types].xml", "_rels/.rels", "docProps/core.xml", "docProps/app.xml",
		"word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml",
	} {
		if !names[part] {
			t.Fatalf("缺少部件 %s，实际部件: %v", part, names)
		}
	}
	assertValidXML(t, doc)

	// 文档头：标题（转义后）+ 导出时间与消息数（当前分支 4 条）
	if !strings.Contains(doc, "周报&amp;整理&lt;script&gt;") {
		t.Fatalf("标题应转义后出现")
	}
	if !strings.Contains(doc, "共 4 条消息") {
		t.Fatalf("应带消息数说明")
	}

	// 当前分支只含链上消息；兄弟分支内容不出现
	if strings.Contains(doc, "这是分叉分支的回答") {
		t.Fatalf("兄弟分支消息不应导出")
	}
	for _, want := range []string{"帮我整理一份周报", "已完成，工具结果见过程。", "再补充工具调用与附件"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("当前分支消息缺失: %q", want)
		}
	}

	// Markdown 转换：标题、加粗、行内代码、删除线、链接、图片、列表、
	// 引用、代码块、表格
	for _, want := range []string{
		`w:pStyle w:val="Heading1"`, "一级标题",
		`w:pStyle w:val="Heading2"`, "二级标题",
		"<w:b/>", ">重点</w:t>",
		">inline_code</w:t>",
		">划线</w:t>",
		">文档</w:t>", "(https://example.com/a)",
		">[图片: 截图]</w:t>",
		">• </w:t>", ">1. </w:t>", "第一步", "第二步", "大香蕉",
		"引用一句名言",
		"代码 · go", ">fmt.Println(&quot;你好&quot;)</w:t>",
		"<w:tbl>", ">名称</w:t>", ">数量</w:t>",
		"结尾段落 HTML 标签与裸链接", "https://example.com/x",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("文档缺少预期内容: %q", want)
		}
	}
	// Markdown 符号不得原样残留
	for _, gone := range []string{"**", "```", "](", "~~", "<b>"} {
		if strings.Contains(doc, gone) {
			t.Fatalf("Markdown 标记残留: %q", gone)
		}
	}

	// 工具调用行、附件行（含类型与大小）
	if !strings.Contains(doc, "调用了：web_search（找到 3 条记录）") {
		t.Fatalf("缺少工具调用行")
	}
	if !strings.Contains(doc, "附件：报告.pdf（application/pdf，2 KB）") {
		t.Fatalf("缺少附件行")
	}

	// 角色行：我 / 助手
	if !strings.Contains(doc, "我 · ") || !strings.Contains(doc, "助手 · ") {
		t.Fatalf("缺少角色行")
	}

	// 控制字符被剔除（\x01 不在文档里）
	if strings.ContainsRune(doc, 0x01) {
		t.Fatalf("控制字符应被剔除")
	}

	// zip 头魔数（PK）
	if !bytes.HasPrefix(data, []byte("PK")) {
		t.Fatalf("产物应以 PK 魔数开头")
	}
}

func TestExportWordTruncatesAtLimit(t *testing.T) {
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	ctx := context.Background()
	now := time.Now().UTC()
	conv := &Conversation{ID: testID(700), UserID: testUserID, AgentID: testAgentID,
		Title: "长会话", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateConversation(ctx, conv); err != nil {
		t.Fatal(err)
	}
	total := exportMaxMessages + 1
	var parent *string
	for i := 0; i < total; i++ {
		m := &Message{ID: testID(1000000 + i), ConversationID: conv.ID, UserID: testUserID,
			ParentMessageID: parent, Role: RoleUser, Content: "消息",
			Status: StatusCompleted, Origin: OriginChat,
			CreatedAt: now.Add(time.Duration(i) * time.Minute)}
		if err := st.InsertMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
		id := m.ID
		parent = &id
	}
	_, data, err := svc.ExportWord(ctx, testUserID, conv.ID, "docx")
	if err != nil {
		t.Fatalf("导出失败: %v", err)
	}
	_, doc := readDocumentXML(t, data)
	if !strings.Contains(doc, "仅导出前 5000 条（共 5001 条）") {
		t.Fatalf("缺少截断注记")
	}
	// 角色行条数 == 上限（每条导出的消息一个 RoleLine 段）
	if got := strings.Count(doc, `w:pStyle w:val="RoleLine"`); got != exportMaxMessages {
		t.Fatalf("应只导出 %d 条消息，实际 %d 条", exportMaxMessages, got)
	}
}

// exportHandlerHarness 是 handler 测试装置（复用假仓储与固定身份）。
type exportHandlerHarness struct {
	srv    *httptest.Server
	svc    *Service
	store  *fakeStore
	convID string
}

func newExportHandlerHarness(t *testing.T, convUserID string) *exportHandlerHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, ag, ch, fl, mq := defaultFakes()
	svc := newTestService(st, ag, ch, fl, mq, nil)
	h := &exportHandlerHarness{svc: svc, store: st}
	now := time.Now().UTC()
	conv := &Conversation{ID: testID(800), UserID: convUserID, AgentID: testAgentID,
		Title: "中文标题·导出", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateConversation(context.Background(), conv); err != nil {
		t.Fatal(err)
	}
	h.convID = conv.ID
	engine := gin.New()
	handler := NewHandler(svc, streamStubVerifier{userID: testUserID}, zerolog.Nop())
	if err := handler.Mount(engine.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(engine)
	t.Cleanup(h.srv.Close)
	return h
}

// exportGet 以登录身份发一次导出请求。
func exportGet(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer unit-test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	return resp
}

func TestExportWordHandlerOK(t *testing.T) {
	h := newExportHandlerHarness(t, testUserID)
	resp := exportGet(t, h.srv.URL+"/api/v1/conversations/"+h.convID+"/export?format=docx")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("应 200，得到 %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != docxContentType {
		t.Fatalf("Content-Type 不符: %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control 不符: %q", cc)
	}
	disposition := resp.Header.Get("Content-Disposition")
	if !strings.Contains(disposition, "attachment") {
		t.Fatalf("Content-Disposition 应为 attachment: %q", disposition)
	}
	// 契约承诺 ASCII filename 兜底 + RFC 5987 的 filename*（中文标题）
	if !strings.Contains(disposition, `filename="conversation-export.docx"`) {
		t.Fatalf("中文标题应带 ASCII filename 兜底: %q", disposition)
	}
	if !strings.Contains(disposition, "filename*=UTF-8''") {
		t.Fatalf("中文标题应带 filename*: %q", disposition)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("PK")) {
		t.Fatalf("响应体应是 zip 文件")
	}
}

func TestExportWordHandlerASCIIFilename(t *testing.T) {
	h := newExportHandlerHarness(t, testUserID)
	h.store.convs[h.convID].Title = "weekly-report"
	resp := exportGet(t, h.srv.URL+"/api/v1/conversations/"+h.convID+"/export?format=docx")
	defer resp.Body.Close()
	disposition := resp.Header.Get("Content-Disposition")
	// ASCII 标题：filename 即清洗后的标题；filename* 同名（百分号编码不变）
	if !strings.Contains(disposition, `filename="weekly-report.docx"`) {
		t.Fatalf("ASCII 标题应走 filename: %q", disposition)
	}
	if !strings.Contains(disposition, `filename*=UTF-8''weekly-report.docx`) {
		t.Fatalf("filename* 应同给一份: %q", disposition)
	}
}

func TestExportWordHandlerNotFoundAndInvalidFormat(t *testing.T) {
	// 别人的会话：404（不泄露存在性）
	h := newExportHandlerHarness(t, testOtherID)
	resp := exportGet(t, h.srv.URL+"/api/v1/conversations/"+h.convID+"/export?format=docx")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("别人的会话应 404，得到 %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 不存在的会话：404
	resp2 := exportGet(t, h.srv.URL+"/api/v1/conversations/"+testID(999)+"/export?format=docx")
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在的会话应 404，得到 %d", resp2.StatusCode)
	}
	resp2.Body.Close()

	// 非 docx 格式：422 + 11525
	resp3 := exportGet(t, h.srv.URL+"/api/v1/conversations/"+h.convID+"/export?format=pdf")
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("format=pdf 应 422，得到 %d", resp3.StatusCode)
	}
	var env struct {
		Code    float64 `json:"code"`
		Message string  `json:"message"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&env); err != nil {
		t.Fatalf("错误响应不是 JSON: %v", err)
	}
	if env.Code != 11525 {
		t.Fatalf("业务码应 11525，得到 %v", env.Code)
	}
}

func TestDocxFileNameSanitization(t *testing.T) {
	cases := []struct{ in, want string }{
		{"周报整理", "周报整理.docx"},
		{`a/b\c:d*e?f"g<h>i|j`, "abcdefghij.docx"},
		{"  空格标题  ", "空格标题.docx"},
		{"", "对话导出.docx"},
		{"..", "对话导出.docx"},
		{strings.Repeat("长", 80), strings.Repeat("长", 60) + ".docx"},
		// Windows 保留设备名：加前缀绕开（大小写不敏感，含带扩展名的情况）
		{"CON", "_CON.docx"},
		{"nul", "_nul.docx"},
		{"Com1.说明", "_Com1.说明.docx"},
		{"普通 lpt1 会话", "普通 lpt1 会话.docx"}, // 基础名不是纯设备名则不动
	}
	for _, c := range cases {
		if got := docxFileName(c.in); got != c.want {
			t.Fatalf("docxFileName(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

// TestMarkdownP1TechTextPreserved 锁住 P1 修复：技术正文里的箭头、比较符
// 与泛型尖括号不得被标签剥离或实体改写。
func TestMarkdownP1TechTextPreserved(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string // 期望在合并文本里逐字出现；want == "" 表示「原文原样」
	}{
		{"箭头与比较符", "x -> y => z >= 1", ""},
		{"中文夹比较符", "当 a < b 且 c > d 时成立", ""},
		{"孤立小于号", "a < b", ""},
		{"实体解码", "5 &gt; 3 &amp; a &lt; b 及 &quot;x&quot;&#39;y&#39;", "5 > 3 & a < b 及 \"x\"'y'"},
		{"nbsp归一普通空格", "A&nbsp;B", "A B"},
		{"完整标签仍剥离", "<b>加粗</b>保留", "加粗保留"},
	}
	for _, c := range cases {
		runs := parseInline(c.in)
		joined := joinRunText(runs)
		want := c.want
		if want == "" {
			want = c.in
		}
		if !strings.Contains(joined, want) || joined != want {
			t.Fatalf("%s: parseInline(%q) = %q，期望 %q", c.name, c.in, joined, want)
		}
	}
	// 泛型尖括号在行内代码里必须原样保留
	runs := parseInline("泛型 `List<String>` 与 `Map<K,V>`")
	codes := []string{}
	for _, r := range runs {
		if r.Code {
			codes = append(codes, r.Text)
		}
	}
	if len(codes) != 2 || codes[0] != "List<String>" || codes[1] != "Map<K,V>" {
		t.Fatalf("行内代码里的尖括号应原样保留: %v", codes)
	}
	// 标签剥离不越过代码跨度：`<b>` 在反引号里是字面量
	runs = parseInline("字面 `a<b>c` 与 <i>标签</i>")
	for _, r := range runs {
		if r.Code && r.Text != "a<b>c" {
			t.Fatalf("代码跨度内容被改写: %q", r.Text)
		}
	}
}

// joinRunText 把 run 序列的纯文本拼接起来（断言用）。
func joinRunText(runs []docxRun) string {
	var b strings.Builder
	for _, r := range runs {
		if !r.Break {
			b.WriteString(r.Text)
		}
	}
	return b.String()
}

// TestMarkdownListSourceNumbers 锁住 P2 修复：有序列表用源序号，嵌套异类
// 子列表与多行续行都不打断外层编号。
func TestMarkdownListSourceNumbers(t *testing.T) {
	blocks := parseMarkdownBlocks("1. 安装依赖\n   - 步骤 A\n2. 配置环境\n3. 启动")
	if len(blocks) != 1 || blocks[0].Kind != "list" {
		t.Fatalf("应是一个列表块: %+v", blocks)
	}
	items := blocks[0].Items
	if len(items) != 4 {
		t.Fatalf("应有 4 个列表项: %+v", items)
	}
	wantOrdered := []bool{true, false, true, true}
	wantNo := []int{1, 0, 2, 3}
	wantLevel := []int{0, 1, 0, 0}
	for i, it := range items {
		if it.Ordered != wantOrdered[i] || it.No != wantNo[i] || it.Level != wantLevel[i] {
			t.Fatalf("第 %d 项不符: %+v", i, it)
		}
	}
	// 缩进的非列表续行并入上一项
	blocks = parseMarkdownBlocks("1. 安装依赖\n   说明文字\n2. 配置环境")
	if len(blocks) != 1 || blocks[0].Kind != "list" || len(blocks[0].Items) != 2 {
		t.Fatalf("列表块应含两项: %+v", blocks)
	}
	first := blocks[0].Items[0]
	texts := []string{}
	for _, r := range first.Runs {
		if !r.Break {
			texts = append(texts, r.Text)
		}
	}
	if strings.Join(texts, "|") != "安装依赖|说明文字" {
		t.Fatalf("续行应并入第一项: %v", texts)
	}
	if blocks[0].Items[1].No != 2 {
		t.Fatalf("续行后编号应延续源序号: %+v", blocks[0].Items[1])
	}
}

func TestXMLSafetyHelpers(t *testing.T) {
	if got := xmlSafeText("a\x00b\x1fc\x7f" + string(rune(0x85)) + "d\te\n"); got != "abcd\te\n" {
		t.Fatalf("xmlSafeText 结果不符: %q", got)
	}
	if got := xmlEscape(`<a & "b">`); got != "&lt;a &amp; &quot;b&quot;&gt;" {
		t.Fatalf("xmlEscape 结果不符: %q", got)
	}
}

func TestMarkdownInlineParsing(t *testing.T) {
	runs := parseInline("加**粗**与`码`、[链](http://x)及~~删~~")
	texts := make([]string, 0, len(runs))
	for _, r := range runs {
		texts = append(texts, r.Text)
	}
	joined := strings.Join(texts, "|")
	for _, want := range []string{"加", "粗", "与", "码", "链", "(http://x)", "及", "删"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("行内解析缺少 %q: %v", want, texts)
		}
	}
	for _, r := range runs {
		switch r.Text {
		case "粗":
			if !r.Bold {
				t.Fatalf("粗体标记丢失")
			}
		case "码":
			if !r.Code {
				t.Fatalf("行内代码标记丢失")
			}
		case "删":
			if !r.Strike {
				t.Fatalf("删除线标记丢失")
			}
		case "链":
			if !r.Link {
				t.Fatalf("链接样式丢失")
			}
		}
	}
	// snake_case 不当斜体
	runs = parseInline("读 file_name_here 字段")
	for _, r := range runs {
		if r.Italic {
			t.Fatalf("snake_case 不应被解析为斜体: %+v", runs)
		}
	}
	// 裸 URL
	runs = parseInline("见 https://example.com/a?b=1 结束")
	found := false
	for _, r := range runs {
		if r.Text == "https://example.com/a?b=1" && r.Link {
			found = true
		}
	}
	if !found {
		t.Fatalf("裸链接应识别为链接 run: %+v", runs)
	}
	// HTML 标签剥离
	runs = parseInline("<b>仅文字</b>保留")
	for _, r := range runs {
		if strings.Contains(r.Text, "<") || strings.Contains(r.Text, ">") {
			t.Fatalf("HTML 标签应剥离: %+v", runs)
		}
	}
}

func TestMarkdownBlockParsing(t *testing.T) {
	blocks := parseMarkdownBlocks("# 标题\n\n正文一段\n续行\n\n- 甲\n- 乙\n\n1. 一\n2. 二\n\n> 引用\n\n```py\nx = 1\n```\n\n| A | B |\n| --- | --- |\n| 1 | 2 |")
	kinds := make([]string, 0, len(blocks))
	var orderedNo []int
	var unorderedCount int
	for _, b := range blocks {
		kinds = append(kinds, b.Kind)
		if b.Kind == "heading" && b.Level != 1 {
			t.Fatalf("标题级别应为 1: %d", b.Level)
		}
		if b.Kind == "code" && (b.Lang != "py" || b.Text != "x = 1") {
			t.Fatalf("代码块解析不符: %+v", b)
		}
		if b.Kind == "list" {
			// 无序与有序混在同一个松散列表块里（隔空行也连续）
			for _, it := range b.Items {
				if it.Ordered {
					orderedNo = append(orderedNo, it.No)
				} else {
					unorderedCount++
				}
			}
		}
		if b.Kind == "table" {
			if len(b.Header) != 2 || len(b.Rows) != 1 || b.Rows[0][0] != "1" {
				t.Fatalf("表格解析不符: %+v", b)
			}
		}
		if b.Kind == "paragraph" {
			if len(b.Runs) < 3 || !b.Runs[1].Break {
				t.Fatalf("段内硬换行应保留为 Break run: %+v", b.Runs)
			}
		}
	}
	want := []string{"heading", "paragraph", "list", "quote", "code", "table"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("块序列不符: %v", kinds)
	}
	if unorderedCount != 2 {
		t.Fatalf("无序列表项应 2 个: %d", unorderedCount)
	}
	if len(orderedNo) != 2 || orderedNo[0] != 1 || orderedNo[1] != 2 {
		t.Fatalf("有序列表编号不符: %v", orderedNo)
	}
	// 五级及更深的标题按 4 级渲染
	blocks = parseMarkdownBlocks("##### 五级")
	if blocks[0].Kind != "heading" || blocks[0].Level != 4 {
		t.Fatalf("五级标题应按 4 级渲染: %+v", blocks[0])
	}
}

// TestRunTextWhitespaceAndCRLF 锁住 tab / 换行的 OOXML 惯例展开与 CRLF 归一。
func TestRunTextWhitespaceAndCRLF(t *testing.T) {
	var b strings.Builder
	appendRunText(&b, "a\tb\nc")
	out := b.String()
	for _, want := range []string{"<w:tab/>", "<w:br/>", ">a</w:t>", ">b</w:t>", ">c</w:t>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺 %q: %s", want, out)
		}
	}
	if strings.ContainsAny(out, "\t\n\r") {
		t.Fatalf("控制字符不得原样进 <w:t>: %s", out)
	}

	// CRLF 源在块解析前归一：代码块行尾不残留 \r，tab 缩进进 <w:tab/>
	blocks := parseMarkdownBlocks("第一行\r\n第二行\r\n\r\n```sh\r\n\techo hi\r\n```")
	var code *mdBlock
	for i := range blocks {
		if blocks[i].Kind == "code" {
			code = &blocks[i]
		}
	}
	if code == nil || code.Lang != "sh" || code.Text != "\techo hi" {
		t.Fatalf("CRLF 代码块解析不符: %+v", blocks)
	}
	xmlOut := renderMarkdownBlocks(blocks)
	if !strings.Contains(xmlOut, "<w:tab/>") {
		t.Fatalf("代码块里的 tab 应渲染成 <w:tab/>")
	}
	if strings.Contains(xmlOut, "\r") {
		t.Fatalf("文档正文不应残留裸 \\r")
	}
	// 表格单元格里的 \| 是字面竖线，不拆列
	blocks = parseMarkdownBlocks("| A | B |\n| --- | --- |\n| a\\|b | 2 |")
	if len(blocks) != 1 || blocks[0].Kind != "table" {
		t.Fatalf("应解析出一个表格: %+v", blocks)
	}
	row := blocks[0].Rows[0]
	if len(row) != 2 || row[0] != "a|b" || row[1] != "2" {
		t.Fatalf("\\| 应还原成字面竖线: %v", row)
	}
}

// TestExportWordTimesUseUTC8 导出文档里给用户看的时间按 UTC+8 呈现并标注
// （与统计的日界口径一致）：一条 16:30 UTC 的消息应显示为次日 00:30。
func TestExportWordTimesUseUTC8(t *testing.T) {
	at := time.Date(2026, 1, 1, 16, 30, 0, 0, time.UTC) // 即 UTC+8 的 1 月 2 日 00:30
	got := renderMessage(Message{Role: RoleUser, Content: "你好", CreatedAt: at})
	if !strings.Contains(got, "我 · 2026-01-02 00:30") {
		t.Fatalf("角色行应按 UTC+8 显示时间: %s", got)
	}
	body, err := renderConversationBody(context.Background(), &Conversation{Title: "t"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "（UTC+8）") {
		t.Fatalf("导出时间应标注时区: %s", body)
	}
}
