package docparse

import (
	"fmt"
	"strings"
)

// extKind 扩展名 → 类型（小写、含点）。
var extKind = map[string]Kind{
	".pdf":  KindPDF,
	".docx": KindDOCX,
	".xlsx": KindXLSX,
	".pptx": KindPPTX,
	".txt":  KindTXT,
	".md":   KindMD,
	// .markdown 是部分编辑器与静态站点生成器的习惯写法。
	".markdown": KindMD,
	".html":     KindHTML,
	".htm":      KindHTML,
	".csv":      KindCSV,
}

// ctKind Content-Type 主类型 → 类型。
var ctKind = map[string]Kind{
	"application/pdf": KindPDF,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   KindDOCX,
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         KindXLSX,
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": KindPPTX,
	"text/plain":            KindTXT,
	"text/markdown":         KindMD,
	"text/x-markdown":       KindMD,
	"text/html":             KindHTML,
	"application/xhtml+xml": KindHTML,
	"text/csv":              KindCSV,
	// 部分老客户端用这两个写法发 CSV。
	"text/comma-separated-values": KindCSV,
	"application/csv":             KindCSV,
}

// detectKind 扩展名优先，其次 Content-Type（去掉分号后的参数再比较）。
func detectKind(filename, contentType string) (Kind, error) {
	if k, ok := extKind[extOf(filename)]; ok {
		return k, nil
	}
	if ct := contentType; ct != "" {
		if i := strings.IndexByte(ct, ';'); i >= 0 {
			ct = ct[:i]
		}
		if k, ok := ctKind[strings.ToLower(strings.TrimSpace(ct))]; ok {
			return k, nil
		}
	}
	return "", fmt.Errorf("%w：无法从文件名与 Content-Type 识别文件类型", ErrUnsupportedKind)
}

// extOf 取小写扩展名（含点）。自己实现而不是用 path/filepath.Ext，
// 因为用户上传的文件名可能混用 / 与 \ 两种分隔符。
func extOf(filename string) string {
	i := strings.LastIndexAny(filename, `./\`)
	if i >= 0 && filename[i] == '.' && i+1 < len(filename) {
		return strings.ToLower(filename[i:])
	}
	return ""
}
