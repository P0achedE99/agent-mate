package knowledge

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SourceParser 是源文档解析的能力接口：把一种格式的文档转成带页码的纯文本。
// 真实的多格式解析器（pdf/docx/xlsx/pptx/html）由独立任务提供并在装配层
// 注入；未注入时本模块用内置纯文本解析器（只认 txt、md、csv）。
// kind 的取值与 docparse 约定一致：pdf|docx|xlsx|pptx|txt|md|html|csv。
type SourceParser interface {
	// Extract 解析只读随机访问源，返回逐页文本与可疑标记。
	Extract(ctx context.Context, kind string, r io.ReaderAt, size int64) (*ParsedSource, error)
}

// ParsedSource 是解析结果。
type ParsedSource struct {
	// Pages 是逐页文本；Number 从 1 开始，不分页的格式只有一页。
	Pages []ParsedPage
	// CharCount 是全部文本的字符数（rune 计）。
	CharCount int
	// Suspicious 为真表示解析器怀疑内容是扫描件（文本量异常少、编码异常
	// 或格式本身以图为主），调用方应走 OCR 回退。
	Suspicious bool
	// Warnings 是给日志的解析警告（不外发）。
	Warnings []string
}

// ParsedPage 是单页文本。
type ParsedPage struct {
	Number int
	Text   string
}

// builtinParser 是内置纯文本解析器：只认 txt、md、csv；其余类型给出明确
// 的「暂不支持的格式」错误——真实的解析器由另一个任务实现，汇合时接线。
type builtinParser struct{}

// BuiltinParser 返回内置纯文本解析器实例。
func BuiltinParser() SourceParser { return builtinParser{} }

// Extract 实现 SourceParser。
func (builtinParser) Extract(ctx context.Context, kind string, r io.ReaderAt, size int64) (*ParsedSource, error) {
	switch kind {
	case KindTXT, KindMD, KindCSV:
	default:
		return nil, errUnsupportedFormat.WithDetail("内置解析器只支持纯文本类型，收到 " + kind)
	}
	data, err := io.ReadAll(io.NewSectionReader(r, 0, size))
	if err != nil {
		return nil, err
	}
	text := normalizeNewlines(string(data))
	charCount := utf8.RuneCountInString(text)
	src := &ParsedSource{
		Pages:     []ParsedPage{{Number: 1, Text: text}},
		CharCount: charCount,
	}
	// 可打印比例过低或几乎没有文本时标记可疑：纯文本类型出现这种情况
	// 通常是扫描件被改了扩展名或编码异常，交给 OCR 回退判定。
	if charCount > 0 && printableRatio(text) < 0.7 {
		src.Suspicious = true
		src.Warnings = append(src.Warnings, "可打印字符占比过低，疑似扫描件或编码异常")
	}
	return src, nil
}

// normalizeNewlines 统一换行为 \n（分块按 \n 定位标题行与页偏移）。
func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// printableRatio 计算可打印字符（含空白与全部非控制 rune）占比。
func printableRatio(s string) float64 {
	runes := []rune(s)
	if len(runes) == 0 {
		return 1
	}
	printable := 0
	for _, r := range runes {
		if !unicode.IsControl(r) || r == '\n' || r == '\t' {
			printable++
		}
	}
	return float64(printable) / float64(len(runes))
}

// kindFromFileName 把文件名映射成摄取 kind（与契约 KnowledgeDocument.kind
// 一致）。内部先取最后一段的扩展名，调用方传完整文件名即可；json 当纯文本
// 处理。老版 Office 格式（doc/xls/ppt）与未知扩展名都返回错误：解析器只认
// OOXML，把 .doc 映射成 docx 只会把「处理时才失败」提前成一条含糊的损坏
// 报错，创建文档时就应拒收并指路新格式。
func kindFromFileName(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	switch ext {
	case "pdf":
		return "pdf", nil
	case "docx":
		return "docx", nil
	case "xlsx":
		return "xlsx", nil
	case "pptx":
		return "pptx", nil
	case KindTXT, "json", "log":
		return KindTXT, nil
	case KindMD:
		return KindMD, nil
	case KindCSV:
		return KindCSV, nil
	case "html", "htm":
		return "html", nil
	default:
		return "", fmt.Errorf("扩展名 %q 没有对应的摄取类型", ext)
	}
}

// kindFromContentType 按响应的 Content-Type 猜 URL 文档的 kind（直连抓取
// 没有文件名可用）。识别不了的按 html 处理。
func kindFromContentType(contentType string) string {
	ct := strings.ToLower(contentType)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	switch {
	case strings.HasPrefix(ct, "text/plain"):
		return KindTXT
	case strings.Contains(ct, "markdown"):
		return KindMD
	case strings.Contains(ct, "csv"):
		return KindCSV
	default:
		return "html"
	}
}
