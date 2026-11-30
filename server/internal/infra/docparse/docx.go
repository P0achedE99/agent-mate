package docparse

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// extractDOCX 解析 docx：整份文档算第 1 页，按正文顺序输出段落与表格；
// 标题样式段落（heading N / Title）加对应层级的井号前缀。
func extractDOCX(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	zr, err := openZip(r, size)
	if err != nil {
		return nil, err
	}
	g := &zipGuard{}
	styleNames, err := readDOCXStyles(zr, g) // styleId → 标准样式名，可缺失
	if err != nil {
		return nil, err
	}

	f := zipEntry(zr, "word/document.xml")
	if f == nil {
		return nil, fmt.Errorf("%w：docx 缺少正文 document.xml", ErrCorrupted)
	}
	lines := make([]string, 0, 256)
	w := &ooxmlWalker{
		pElem: "p", tElem: "t", tblElem: "tbl", trElem: "tr", tcElem: "tc", tabElem: "tab", brElem: "br",
		emit:   func(line string) { lines = append(lines, line) },
		budget: &charBudget{}, // 正文逐行累计，超限立即中断（整份 docx 算一页，终点检查太晚）
	}
	w.onElement = func(wl *ooxmlWalker, name string, attrs []xml.Attr) {
		if name == "pStyle" {
			// pStyle 在段落开头出现，先记下样式，段落结束时换算标题前缀。
			wl.curStyle = attrVal(attrs, "val")
		}
	}
	w.stylePrefix = func(wl *ooxmlWalker) string {
		return docxHeadingPrefix(wl.curStyle, styleNames)
	}

	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	if err := w.walk(ctx, rc); err != nil {
		return nil, err
	}
	return &Document{Kind: KindDOCX, Pages: []Page{{Text: strings.Join(lines, "\n")}}}, nil
}

// headingRe 匹配内置标题样式的标准名「heading 1」～「heading 9」。
// Word 中文版界面上叫「标题 1」，但 styles.xml 里 w:name 存的仍是标准名 heading 1。
var headingRe = regexp.MustCompile(`(?i)^heading\s*([1-9])$`)

// docxHeadingPrefix 样式（优先 styles.xml 里的标准名，退化看 styleId）映射井号前缀。
func docxHeadingPrefix(styleID string, styleNames map[string]string) string {
	if styleID == "" {
		return ""
	}
	name := styleID
	if v, ok := styleNames[styleID]; ok && v != "" {
		name = v
	}
	if strings.EqualFold(strings.TrimSpace(name), "title") {
		return "# "
	}
	if m := headingRe.FindStringSubmatch(strings.TrimSpace(name)); m != nil {
		return strings.Repeat("#", int(m[1][0]-'0')) + " "
	}
	return ""
}

// readDOCXStyles 读 styles.xml 建立 styleId → 标准样式名映射；文件缺失不算损坏。
func readDOCXStyles(zr *zip.Reader, g *zipGuard) (map[string]string, error) {
	names := make(map[string]string)
	f := zipEntry(zr, "word/styles.xml")
	if f == nil {
		return names, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	d := xml.NewDecoder(rc)
	cur := ""
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			return names, nil // 样式表解析到一半失败只影响标题识别，不算文档损坏
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "style":
				cur = attrVal(t.Attr, "styleId")
			case "name":
				if cur != "" {
					names[cur] = attrVal(t.Attr, "val")
				}
			}
		case xml.EndElement:
			if t.Name.Local == "style" {
				cur = ""
			}
		}
	}
}
