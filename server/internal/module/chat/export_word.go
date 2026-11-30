// export_word.go：对话导出 Word（.docx）。
//
// 端点 GET /api/v1/conversations/{conversationId}/export?format=docx。
// .docx 是 ZIP 打包的 OOXML，本文件用标准库 archive/zip 手写最小部件集
// （[Content_Types].xml、_rels/.rels、docProps、word/document.xml、
// word/styles.xml 及 document 的 rels），不引入第三方 docx 依赖；
// Markdown → Word 结构的转换在 export_word_md.go。
package chat

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/resp"
)

// 导出业务错误：号段沿用 chat 模块的 11500-11599（11524 之后未占用）。
var (
	// errExportFormat 是 format 参数的校验拒绝：目前只支持 docx。
	errExportFormat = errs.New(11525, http.StatusUnprocessableEntity,
		"暂不支持导出为这种格式，目前只支持 docx")
	// 生成失败按成因区分文案（业务码同为 11526、HTTP 500；说明只讲后果，
	// 不带内部细节）。契约以「生成失败」总述这三类，示例文案与写失败一致。
	errExportTimeout     = errs.New(11526, http.StatusInternalServerError, "导出超时，请减少会话内容后重试")
	errExportTooLarge    = errs.New(11526, http.StatusInternalServerError, "导出文档太大，请减少会话内容后重试")
	errExportWriteFailed = errs.New(11526, http.StatusInternalServerError, "导出文档生成失败，请稍后重试")
)

// 导出安全上限（任务口径）：单次最多导出的消息条数、生成超时、产物与
// 正文体量。
const (
	exportFormatDocx  = "docx"
	exportMaxMessages = 5000
	exportTimeout     = 30 * time.Second
	exportMaxBytes    = 64 << 20
	// docxContentType 是 .docx 的 MIME 类型（OOXML Word 主文档）。
	docxContentType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
)

// exportZone 是导出文档里给用户看的时间所用的时区：与统计等处的口径一致，
// 按 UTC+8 呈现并标注（文档元数据里的创建时间仍按规范用 UTC）。
var exportZone = time.FixedZone("UTC+8", 8*3600)

// ExportWord 生成当前用户某会话「当前分支」的 .docx 导出文档，返回文件名
// 与文件字节。format 目前只支持 docx；会话不存在或不属于本人 404。
func (s *Service) ExportWord(ctx context.Context, userID, conversationID, format string) (string, []byte, error) {
	if format != exportFormatDocx {
		return "", nil, errExportFormat
	}
	conv, err := s.mustGetConversation(ctx, userID, conversationID)
	if err != nil {
		return "", nil, err
	}
	// 生成虽有上限保护，也不能超过请求自身的超时与取消
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	chain, total, err := s.branchChainTruncated(ctx, conversationID)
	if err != nil {
		return "", nil, errs.ErrInternal.WithDetail("查询消息失败: " + err.Error())
	}
	data, err := buildConversationDocx(ctx, conv, chain, total)
	if err != nil {
		return "", nil, err
	}
	return docxFileName(conv.Title), data, nil
}

// branchChainTruncated 取当前分支的消息（时间正序），并把链截到导出上限。
// 截断必须发生在取整行之前：64 MB 产物上限只约束压缩结果，拦不住上游内存；
// 链上消息数超过数据库绑定参数上限（65535）时整行查询也会直接失败——先截
// 到 5000 两个问题都不存在。「当前分支」与组装上下文同一口径：锚最新一条
// 消息，沿父链回溯到根。
func (s *Service) branchChainTruncated(ctx context.Context, conversationID string) ([]Message, int, error) {
	links, err := s.st.ListMessageLinks(ctx, conversationID)
	if err != nil {
		return nil, 0, err
	}
	if len(links) == 0 {
		return nil, 0, nil
	}
	// walkChain 产出叶→根（时间倒序），反转成时间正序后截前 N 条（ID 是
	// uuid v7，升序即时间序）
	ids := walkChain(links, buildLinkIndex(links), &links[len(links)-1])
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	total := len(ids)
	if total > exportMaxMessages {
		ids = ids[:exportMaxMessages]
	}
	rows, err := s.st.ListMessagesByIDs(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// exportConversation GET /conversations/:conversationId/export?format=docx
// 响应是文件本体（不经统一响应壳）；错误仍走统一错误壳。
func (h *Handler) exportConversation(c *gin.Context) {
	userID, ok := userIDOf(c)
	if !ok {
		return
	}
	filename, data, err := h.svc.ExportWord(c.Request.Context(), userID,
		c.Param("conversationId"), c.Query("format"))
	if err != nil {
		resp.AbortErr(c, err)
		return
	}
	c.Header("Content-Disposition", contentDisposition(convExportName(filename)))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, docxContentType, data)
}

// ---- 响应头与文件名 ----

// exportASCIIFallbackName 是标题不 ASCII 时的 filename 兜底名（契约承诺
// 响应恒带一个可直接保存的 ASCII filename）。
const exportASCIIFallbackName = "conversation-export.docx"

// convExportName 把导出文件名换算成响应头用的基础名（去掉扩展名）。
func convExportName(filename string) string {
	return strings.TrimSuffix(filename, ".docx")
}

// contentDisposition 构造 attachment 头：filename 恒为 ASCII 兜底（标题
// 本身是纯 ASCII 时即清洗后的标题），filename* 恒为清洗后的标题（RFC 5987
// 百分号编码）。名字来自 docxFileName（已剔除引号、控制字符与路径分隔符），
// 拼进带引号的参数与百分号编码都不会引入注入面。
func contentDisposition(baseName string) string {
	name := baseName + ".docx"
	ascii := exportASCIIFallbackName
	if isASCII(name) {
		ascii = name
	}
	return `attachment; filename="` + ascii + `"; filename*=UTF-8''` + percentEncodeFilename(name)
}

// isASCII 判断字符串是否只含可见 ASCII（docxFileName 已剔除控制字符）。
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// percentEncodeFilename 按 RFC 5987 对 UTF-8 文件名做百分号编码：保留
// unreserved 字符，其余逐字节编码。
func percentEncodeFilename(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0F])
		}
	}
	return b.String()
}

// docxFileName 由会话标题生成下载文件名：剔除 Windows / OOXML 非法字符与
// 控制字符，避开保留设备名，截断长度，空标题回退固定名。
func docxFileName(title string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			return -1
		}
		if r < 0x20 || r == 0x7F {
			return -1
		}
		return r
	}, title)
	cleaned = strings.Trim(strings.TrimSpace(cleaned), ". ")
	// 60 个字符的标题对文件系统足够安全，剩余空间给后缀
	if runes := []rune(cleaned); len(runes) > 60 {
		cleaned = string(runes[:60])
	}
	// Windows 保留设备名（CON、NUL、COM1…）不能直接当文件名：加前缀绕开
	if isWindowsReservedName(cleaned) {
		cleaned = "_" + cleaned
	}
	if cleaned == "" {
		cleaned = "对话导出"
	}
	return cleaned + ".docx"
}

// isWindowsReservedName 判断（去扩展名后的）基础名是否是 Windows 保留
// 设备名（大小写不敏感）。
func isWindowsReservedName(base string) bool {
	dot := strings.IndexByte(base, '.')
	if dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	}
	return false
}

// ---- 文本安全 ----

// xmlSafeText 剔除 OOXML 不允许的字符（C0 控制字符除 \t \n \r、C1 区、
// 代理区与 BOM 尾随位）：这些字符混进 XML 会让 Word 报「文件损坏」。
func xmlSafeText(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return !xmlRuneAllowed(r) }) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if xmlRuneAllowed(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// xmlRuneAllowed 判断一个 rune 是否可直接进 XML 1.0 文本。
func xmlRuneAllowed(r rune) bool {
	switch {
	case r == '\t' || r == '\n' || r == '\r':
		return true
	case r < 0x20:
		return false
	case r == 0x7F: // DEL
		return false
	case r >= 0x80 && r <= 0x9F: // C1 控制区
		return false
	case r >= 0xD800 && r <= 0xDFFF: // UTF-16 代理区
		return false
	case r == 0xFFFE || r == 0xFFFF:
		return false
	}
	return true
}

// xmlEscape 做 XML 文本与属性值转义（五个预定义实体）。
func xmlEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---- OOXML 装配 ----

// docxRun 是一个文本 run 的展示属性（正文块渲染后的最小单元）。
type docxRun struct {
	Text   string
	Break  bool // 渲染为 <w:br/>（段内硬换行），Text 忽略
	Bold   bool
	Italic bool
	Strike bool
	Code   bool   // 行内代码 / 代码块正文：等宽字体 + 浅底
	Link   bool   // 链接文字与 URL：蓝色 + 下划线
	Meta   bool   // 辅助小字（时间、附件、工具调用等）
	Color  string // 6 位 RGB（不带 #）；空串用样式默认
}

// limitWriter 是带总量上限的写入器：导出文档超过上限立即失败，避免一条
// 超长会话把内存吃穿。
type limitWriter struct {
	buf bytes.Buffer
	max int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errExportTooLarge
	}
	return l.buf.Write(p)
}

// bodyWriter 是带体量上限的正文缓冲：document.xml 在压缩之前就要有界，
// 不等 zip 阶段才发现超限。
type bodyWriter struct {
	b      strings.Builder
	max    int
	failed bool
}

func (w *bodyWriter) write(s string) {
	if w.failed {
		return
	}
	if w.b.Len()+len(s) > w.max {
		w.failed = true
		return
	}
	w.b.WriteString(s)
}

// result 返回正文与失败原因（超限或上层已记录的取消 / 超时）。
func (w *bodyWriter) result(cause error) (string, error) {
	if cause != nil {
		return "", cause
	}
	if w.failed {
		return "", errExportTooLarge
	}
	return w.b.String(), nil
}

// buildConversationDocx 把会话与当前分支消息装配成 .docx 字节。
func buildConversationDocx(ctx context.Context, conv *Conversation, chain []Message, total int) ([]byte, error) {
	body, err := renderConversationBody(ctx, conv, chain, total)
	if err != nil {
		return nil, err
	}
	lw := &limitWriter{max: exportMaxBytes}
	zw := zip.NewWriter(lw)
	write := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return errExportWriteFailed.WithDetail("创建部件失败: " + err.Error())
		}
		if _, err := io.WriteString(w, content); err != nil {
			if errors.Is(err, errExportTooLarge) {
				return err // 产物超限按超限的口径说
			}
			return errExportWriteFailed.WithDetail("写出部件失败: " + err.Error())
		}
		return nil
	}
	parts := []struct{ name, content string }{
		{"[Content_Types].xml", contentTypesXML()},
		{"_rels/.rels", rootRelsXML()},
		{"docProps/core.xml", corePropsXML(conv.Title)},
		{"docProps/app.xml", appPropsXML()},
		{"word/document.xml", documentXML(body)},
		{"word/_rels/document.xml.rels", documentRelsXML()},
		{"word/styles.xml", stylesXML()},
	}
	for _, p := range parts {
		if err := write(p.name, p.content); err != nil {
			return nil, err
		}
	}
	// zip 的延迟写入让部分错误只在 Close 时浮出（含 limitWriter 的超限错）
	if err := zw.Close(); err != nil {
		if errors.Is(err, errExportTooLarge) {
			return nil, err
		}
		return nil, errExportWriteFailed.WithDetail("收尾 zip 失败: " + err.Error())
	}
	return lw.buf.Bytes(), nil
}

// contentTypesXML 是包级内容类型表：默认扩展名映射 + 各部件的 Override。
func contentTypesXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
		`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
		`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
		`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>` +
		`</Types>`
}

// rootRelsXML 是包根的关系表：指向主文档与文档属性。
func rootRelsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
		`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>` +
		`</Relationships>`
}

// documentRelsXML 是主文档的关系表：只引用样式表。
func documentRelsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
		`</Relationships>`
}

// corePropsXML 是文档元数据（标题、创建时间）。
func corePropsXML(title string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<dc:title>` + xmlEscape(xmlSafeText(title)) + `</dc:title>` +
		`<dc:creator>AgentMate</dc:creator>` +
		`<cp:lastModifiedBy>AgentMate</cp:lastModifiedBy>` +
		`<dcterms:created xsi:type="dcterms:W3CDTF">` + time.Now().UTC().Format("2006-01-02T15:04:05Z") + `</dcterms:created>` +
		`</cp:coreProperties>`
}

// appPropsXML 是扩展属性（最小集）。
func appPropsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties">` +
		`<Application>AgentMate</Application>` +
		`</Properties>`
}

// documentXML 用装配好的正文组装主文档（A4 页面与常规页边距）。
func documentXML(body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		body +
		`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/>` +
		`<w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720"/></w:sectPr>` +
		`</w:body></w:document>`
}

// runXML 渲染一个 run：rPr 子元素按 OOXML schema 序列排（rFonts、b、i、
// strike、color、sz、szCs、u、shd），文本按 OOXML 惯例展开——\t 进
// <w:tab/>、\n / \r 进 <w:br/>，其余剔除非法字符后转义。
func runXML(r docxRun) string {
	if r.Break {
		return `<w:r><w:br/></w:r>`
	}
	var b strings.Builder
	b.WriteString(`<w:r>`)
	var props strings.Builder
	if r.Code {
		props.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas"/>`)
	}
	if r.Bold {
		props.WriteString(`<w:b/>`)
	}
	if r.Italic {
		props.WriteString(`<w:i/>`)
	}
	if r.Strike {
		props.WriteString(`<w:strike/>`)
	}
	switch {
	case r.Link:
		props.WriteString(`<w:color w:val="0563C1"/>`)
	case r.Color != "":
		props.WriteString(`<w:color w:val="` + xmlEscape(r.Color) + `"/>`)
	}
	if r.Meta {
		props.WriteString(`<w:sz w:val="18"/><w:szCs w:val="18"/>`)
	}
	if r.Link {
		props.WriteString(`<w:u w:val="single"/>`)
	}
	if r.Code {
		props.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="F2F2F2"/>`)
	}
	if p := props.String(); p != "" {
		b.WriteString(`<w:rPr>` + p + `</w:rPr>`)
	}
	appendRunText(&b, r.Text)
	b.WriteString(`</w:r>`)
	return b.String()
}

// appendRunText 写入 run 的文本内容：\t 拆成 <w:tab/>，\n / \r 拆成
// <w:br/>（OOXML 惯例，控制字符原样进 <w:t> 会被部分阅读器吞掉）。
func appendRunText(b *strings.Builder, text string) {
	text = xmlSafeText(text)
	start := 0
	for i := 0; i < len(text); i++ {
		var elem string
		switch text[i] {
		case '\t':
			elem = `<w:tab/>`
		case '\n', '\r':
			elem = `<w:br/>`
		default:
			continue
		}
		if i > start {
			b.WriteString(`<w:t xml:space="preserve">` + xmlEscape(text[start:i]) + `</w:t>`)
		}
		b.WriteString(elem)
		start = i + 1
	}
	if start < len(text) {
		b.WriteString(`<w:t xml:space="preserve">` + xmlEscape(text[start:]) + `</w:t>`)
		return
	}
	if start == 0 {
		// 全空文本：保留空 <w:t> 占位，维持 run 结构完整
		b.WriteString(`<w:t xml:space="preserve"></w:t>`)
	}
}

// runsXML 渲染一组 run。
func runsXML(runs []docxRun) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(runXML(r))
	}
	return b.String()
}

// paraXML 渲染一个段落：styleId 可空（Normal），indent 是左缩进 twips 数，
// 0 表示不缩进。
func paraXML(styleID string, indent int, runs []docxRun) string {
	var b strings.Builder
	b.WriteString(`<w:p>`)
	var props strings.Builder
	if styleID != "" && styleID != "Normal" {
		props.WriteString(`<w:pStyle w:val="` + xmlEscape(styleID) + `"/>`)
	}
	if indent > 0 {
		props.WriteString(`<w:ind w:left="` + itoa(indent) + `"/>`)
	}
	if p := props.String(); p != "" {
		b.WriteString(`<w:pPr>` + p + `</w:pPr>`)
	}
	b.WriteString(runsXML(runs))
	b.WriteString(`</w:p>`)
	return b.String()
}

// itoa 是小整数转字符串（避免为此引 strconv 到多处拼 XML）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

// renderConversationBody 渲染文档正文：标题区 + 每条消息（角色行、正文、
// 工具调用行、附件行）+ 截断注记。逐条消息检查超时与取消；正文体量有上限，
// 超限即失败而不是等压缩阶段。
func renderConversationBody(ctx context.Context, conv *Conversation, chain []Message, total int) (string, error) {
	w := &bodyWriter{max: exportMaxBytes}
	// 文档头：会话标题 + 导出时间与消息数（总数取截断前的链长）
	w.write(paraXML("DocTitle", 0, []docxRun{{Text: conv.Title}}))
	w.write(paraXML("MetaLine", 0, []docxRun{{
		Text: "导出时间：" + time.Now().In(exportZone).Format("2006-01-02 15:04") + "（UTC+8）" +
			" · 共 " + itoa(total) + " 条消息",
	}}))
	for i := range chain {
		if err := ctx.Err(); err != nil {
			// 客户端主动取消原样上抛，不记成导出超时
			if errors.Is(err, context.Canceled) {
				return w.result(err)
			}
			return w.result(errExportTimeout)
		}
		w.write(renderMessage(chain[i]))
	}
	if total > exportMaxMessages {
		w.write(paraXML("MetaLine", 0, []docxRun{{
			Text: "消息较多，仅导出前 " + itoa(exportMaxMessages) + " 条（共 " + itoa(total) + " 条）。",
		}}))
	}
	// Word 要求表格后必须跟段落；保证文档以段落收尾
	w.write(paraXML("Normal", 0, nil))
	return w.result(nil)
}

// roleName 把消息角色映射成给用户看的称呼。
func roleName(role string) string {
	if role == RoleUser {
		return "我"
	}
	return "助手"
}

// renderMessage 渲染一条消息：角色行（我 / 助手 · 时间）、正文（用户消息按
// 纯文本、助手消息按 Markdown）、工具调用行与附件行。思考过程不导出。
func renderMessage(m Message) string {
	var b strings.Builder
	b.WriteString(paraXML("RoleLine", 0, []docxRun{{
		Text: roleName(m.Role) + " · " + m.CreatedAt.In(exportZone).Format("2006-01-02 15:04"),
	}}))
	if m.Role == RoleAssistant {
		b.WriteString(renderMarkdownBlocks(parseMarkdownBlocks(m.Content)))
	} else {
		for _, line := range strings.Split(m.Content, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			b.WriteString(paraXML("Normal", 0, []docxRun{{Text: line}}))
		}
	}
	for _, call := range m.ToolCalls {
		text := "调用了：" + call.ToolName
		if call.ResultSummary != nil && strings.TrimSpace(*call.ResultSummary) != "" {
			text += "（" + *call.ResultSummary + "）"
		}
		b.WriteString(paraXML("MetaLine", 0, []docxRun{{Text: text}}))
	}
	for _, att := range m.Attachments {
		text := "附件：" + att.FileName + "（" + attachmentKindText(att) + attachmentSizeText(att) + "）"
		b.WriteString(paraXML("MetaLine", 0, []docxRun{{Text: text}}))
	}
	return b.String()
}

// attachmentKindText 取附件的类型描述：MIME 类型优先，缺省按未知类型。
func attachmentKindText(att Attachment) string {
	if att.MimeType == nil || strings.TrimSpace(*att.MimeType) == "" {
		return "未知类型"
	}
	return *att.MimeType
}

// attachmentSizeText 取附件大小描述（人性化单位）；未知大小为空串。
func attachmentSizeText(att Attachment) string {
	if att.SizeBytes == nil {
		return ""
	}
	return "，" + formatBytes(*att.SizeBytes)
}

// formatBytes 把字节数转成带单位的可读文本。
func formatBytes(n int64) string {
	switch {
	case n < 1024:
		return itoa(int(n)) + " B"
	case n < 1024*1024:
		return itoa(int(n)/1024) + " KB"
	case n < 1024*1024*1024:
		return itoa(int(n)/(1024*1024)) + " MB"
	default:
		return itoa(int(n)/(1024*1024*1024)) + " GB"
	}
}

// renderMarkdownBlocks 把解析后的 Markdown 块渲染成 Word XML。
// 不认识的块按段落兜底，保证内容不丢。
func renderMarkdownBlocks(blocks []mdBlock) string {
	var b strings.Builder
	for i := range blocks {
		blk := &blocks[i]
		switch blk.Kind {
		case "heading":
			b.WriteString(paraXML("Heading"+itoa(blk.Level), 0, blk.Runs))
		case "paragraph":
			b.WriteString(paraXML("Normal", 0, blk.Runs))
		case "list":
			for _, item := range blk.Items {
				runs := make([]docxRun, 0, len(item.Runs)+1)
				if item.Ordered {
					runs = append(runs, docxRun{Text: itoa(item.No) + ". ", Bold: true})
				} else {
					runs = append(runs, docxRun{Text: "• "})
				}
				runs = append(runs, item.Runs...)
				indent := 360 * (item.Level + 1)
				b.WriteString(paraXML("Normal", indent, runs))
			}
		case "quote":
			b.WriteString(paraXML("Quote", 0, blk.Runs))
		case "code":
			if blk.Lang != "" {
				b.WriteString(paraXML("MetaLine", 0, []docxRun{{Text: "代码 · " + blk.Lang}}))
			}
			for _, line := range strings.Split(blk.Text, "\n") {
				b.WriteString(paraXML("CodeBlock", 0, []docxRun{{Text: line, Code: true}}))
			}
		case "table":
			b.WriteString(renderTable(blk))
			// 表格后补一个空段：Word 对紧邻表格的元素有段落要求
			b.WriteString(paraXML("Normal", 0, nil))
		default:
			if len(blk.Runs) > 0 {
				b.WriteString(paraXML("Normal", 0, blk.Runs))
			}
		}
	}
	return b.String()
}

// renderTable 渲染一个 Word 表格：首行按表头加粗；单元格内容转义后按
// 单段落处理。边框直接写在表格属性上，不依赖额外样式定义。
func renderTable(blk *mdBlock) string {
	var b strings.Builder
	b.WriteString(`<w:tbl><w:tblPr><w:tblW w:w="0" w:type="auto"/>` +
		`<w:tblBorders>` +
		`<w:top w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:left w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:bottom w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:right w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:insideH w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`<w:insideV w:val="single" w:sz="4" w:space="0" w:color="BFBFBF"/>` +
		`</w:tblBorders></w:tblPr>`)
	row := func(cells []string, header bool) {
		b.WriteString(`<w:tr>`)
		for _, cell := range cells {
			b.WriteString(`<w:tc><w:tcPr><w:tcW w:w="0" w:type="auto"/></w:tcPr>`)
			runs := parseInline(cell)
			if header {
				for i := range runs {
					runs[i].Bold = true
				}
			}
			b.WriteString(paraXML("Normal", 0, runs))
			b.WriteString(`</w:tc>`)
		}
		b.WriteString(`</w:tr>`)
	}
	if len(blk.Header) > 0 {
		row(blk.Header, true)
	}
	for _, r := range blk.Rows {
		row(r, false)
	}
	b.WriteString(`</w:tbl>`)
	return b.String()
}

// ---- 样式表 ----

// stylesXML 定义文档用到的全部样式：Normal、DocTitle、MetaLine、RoleLine、
// Heading1-4（内置 ID，Word 识别为标题大纲）、Quote、CodeBlock。
// 标题字号按 OOXML 半点单位（w:sz 是 half-points）。
func stylesXML() string {
	const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	heading := func(level int, size int) string {
		id := "Heading" + itoa(level)
		return `<w:style w:type="paragraph" w:styleId="` + id + `">` +
			`<w:name w:val="heading ` + itoa(level) + `"/><w:basedOn w:val="Normal"/>` +
			`<w:pPr><w:keepNext/><w:spacing w:before="240" w:after="80"/></w:pPr>` +
			`<w:rPr><w:b/><w:color w:val="1F3864"/><w:sz w:val="` + itoa(size) + `"/><w:szCs w:val="` + itoa(size) + `"/></w:rPr>` +
			`</w:style>`
	}
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles ` + wNS + `>` +
		`<w:docDefaults><w:rPrDefault><w:rPr>` +
		`<w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:eastAsia="DengXian"/>` +
		`<w:sz w:val="22"/><w:szCs w:val="22"/>` +
		`</w:rPr></w:rPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:styleId="Normal" w:default="1">` +
		`<w:name w:val="Normal"/><w:qFormat/>` +
		`<w:pPr><w:spacing w:after="120"/></w:pPr>` +
		`</w:style>` +
		`<w:style w:type="paragraph" w:styleId="DocTitle">` +
		`<w:name w:val="Doc Title"/><w:basedOn w:val="Normal"/>` +
		`<w:pPr><w:spacing w:before="120" w:after="80"/></w:pPr>` +
		`<w:rPr><w:b/><w:sz w:val="40"/><w:szCs w:val="40"/></w:rPr>` +
		`</w:style>` +
		`<w:style w:type="paragraph" w:styleId="MetaLine">` +
		`<w:name w:val="Meta Line"/><w:basedOn w:val="Normal"/>` +
		`<w:pPr><w:spacing w:after="60"/></w:pPr>` +
		`<w:rPr><w:color w:val="808080"/><w:sz w:val="18"/><w:szCs w:val="18"/></w:rPr>` +
		`</w:style>` +
		`<w:style w:type="paragraph" w:styleId="RoleLine">` +
		`<w:name w:val="Role Line"/><w:basedOn w:val="Normal"/>` +
		`<w:pPr><w:keepNext/><w:spacing w:before="200" w:after="80"/></w:pPr>` +
		`<w:rPr><w:b/><w:color w:val="2E4B8F"/></w:rPr>` +
		`</w:style>` +
		`<w:style w:type="paragraph" w:styleId="Quote">` +
		`<w:name w:val="Quote"/><w:basedOn w:val="Normal"/>` +
		// pPr 子元素按 schema 序列：pBdr → spacing → ind
		`<w:pPr><w:pBdr><w:left w:val="single" w:sz="12" w:space="8" w:color="BFBFBF"/></w:pBdr>` +
		`<w:spacing w:after="80"/><w:ind w:left="360"/></w:pPr>` +
		`<w:rPr><w:i/><w:color w:val="595959"/></w:rPr>` +
		`</w:style>` +
		`<w:style w:type="paragraph" w:styleId="CodeBlock">` +
		`<w:name w:val="Code Block"/><w:basedOn w:val="Normal"/>` +
		// pPr 子元素按 schema 序列：keepLines → shd → spacing → ind
		`<w:pPr><w:keepLines/>` +
		`<w:shd w:val="clear" w:color="auto" w:fill="F5F5F5"/>` +
		`<w:spacing w:before="0" w:after="0"/>` +
		`<w:ind w:left="240" w:right="240"/></w:pPr>` +
		`<w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas"/>` +
		`<w:sz w:val="18"/><w:szCs w:val="18"/></w:rPr>` +
		`</w:style>` +
		heading(1, 32) + heading(2, 28) + heading(3, 24) + heading(4, 22) +
		`</w:styles>`
}
