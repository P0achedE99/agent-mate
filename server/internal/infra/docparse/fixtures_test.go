package docparse

import (
	"archive/zip"
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// ---- 通用 zip 夹具 ----

// zipFromFiles 把内存文件按名字排序后拼成一个 zip，保证夹具字节序列确定。
func zipFromFiles(files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			panic(err)
		}
		if _, err := w.Write([]byte(files[name])); err != nil {
			panic(err)
		}
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// ---- docx 夹具 ----

const docxContentTpl = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>%s</w:body></w:document>`

func buildDOCX(body string) []byte {
	return zipFromFiles(map[string]string{
		"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`,
		"word/document.xml":   fmt.Sprintf(docxContentTpl, body),
		"word/styles.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/></w:style>
<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/></w:style>
<w:style w:type="paragraph" w:styleId="1"><w:name w:val="heading 3"/></w:style>
<w:style w:type="paragraph" w:styleId="DocTitle"><w:name w:val="Title"/></w:style>
</w:styles>`,
	})
}

// docxP 一个普通段落；style 非空时带 pStyle。
func docxP(style, text string) string {
	pPr := ""
	if style != "" {
		pPr = fmt.Sprintf(`<w:pPr><w:pStyle w:val="%s"/></w:pPr>`, style)
	}
	return fmt.Sprintf(`<w:p>%s<w:r><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, pPr, text)
}

// docxTable 2 列 × len(rows) 行的表格。
func docxTable(rows [][2]string) string {
	var b strings.Builder
	b.WriteString(`<w:tbl>`)
	for _, r := range rows {
		b.WriteString(`<w:tr><w:tc><w:p><w:r><w:t>` + r[0] + `</w:t></w:r></w:p></w:tc>` +
			`<w:tc><w:p><w:r><w:t>` + r[1] + `</w:t></w:r></w:p></w:tc></w:tr>`)
	}
	b.WriteString(`</w:tbl>`)
	return b.String()
}

// ---- pptx 夹具 ----

// buildPPTX 组装两个幻灯片的 pptx：sldIdLst 先引 rId2 再引 rId1，
// 故 slide2.xml 反而是第 1 页，用于验证顺序来自 presentation.xml 而非文件名。
func buildPPTX() []byte {
	return zipFromFiles(map[string]string{
		"ppt/presentation.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId1"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide2.xml"/></Relationships>`,
		"ppt/slides/slide1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree>
<p:sp><p:nvSpPr><p:cNvPr id="1" name="标题"/><p:nvPr><p:ph type="ctrTitle"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>季度总结</a:t></a:r></a:p></p:txBody></p:sp>
<p:sp><p:nvSpPr><p:cNvPr id="2" name="内容"/><p:nvPr/></p:nvSpPr><p:txBody><a:p><a:r><a:t>第一页要点一</a:t></a:r></a:p><a:p><a:r><a:t>第一页要点二</a:t></a:r></a:p></p:txBody></p:sp>
</p:spTree></p:cSld></p:sld>`,
		"ppt/slides/slide2.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree>
<p:sp><p:nvSpPr><p:cNvPr id="1" name="标题"/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>下一步计划</a:t></a:r></a:p></p:txBody></p:sp>
<a:tbl><a:tr><a:tc><a:txBody><a:p><a:r><a:t>指标</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>目标</a:t></a:r></a:p></a:txBody></a:tc></a:tr><a:tr><a:tc><a:txBody><a:p><a:r><a:t>营收</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>100</a:t></a:r></a:p></a:txBody></a:tc></a:tr></a:tbl>
</p:spTree></p:cSld></p:sld>`,
	})
}

// ---- xlsx 夹具 ----

// buildXLSX 组装两个工作表的 xlsx：sheet1 有共享字符串、数字与日期（样式 s=1，内置格式 14），
// sheet2 有内嵌字符串、布尔与错误值。
func buildXLSX() []byte {
	return zipFromFiles(map[string]string{
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><workbookPr date1904="0"/><sheets><sheet name="库存" sheetId="1" r:id="rId1"/><sheet name="销售" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="4" uniqueCount="4"><si><t>名称</t></si><si><t>苹果</t></si><si><t>香蕉</t></si><si><t>入库日期</t></si></sst>`,
		"xl/styles.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><fonts count="1"><font/></fonts><fills count="1"><fill/></fills><borders count="1"><border/></borders><cellStyleXfs count="1"><xf numFmtId="0"/></cellStyleXfs><cellXfs count="2"><xf numFmtId="0" xfId="0"/><xf numFmtId="14" xfId="0" applyNumberFormat="1"/></cellXfs></styleSheet>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>3</v></c></row>
<row r="2"><c r="A2" t="s"><v>1</v></c><c r="B2"><v>42</v></c><c r="C2" s="1"><v>45344</v></c></row>
<row r="3"><c r="A3" t="s"><v>2</v></c><c r="B3"><v>7.5</v></c><c r="C3" s="1"><v>45357</v></c></row>
</sheetData></worksheet>`,
		"xl/worksheets/sheet2.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
<row r="1"><c r="A1" t="inlineStr"><is><t>区域</t></is></c><c r="B1" t="b"><v>1</v></c></row>
<row r="2"><c r="A2" t="inlineStr"><is><t>华东</t></is></c><c r="B2" t="e"><v>#DIV/0!</v></c></row>
</sheetData></worksheet>`,
	})
}

// ---- PDF 夹具 ----

// pdfTextContent 生成一页的内容流：每个元素一行文字，位置逐行下移。
func pdfTextContent(lines ...string) string {
	var b strings.Builder
	b.WriteString("BT\n/F1 12 Tf\n")
	for i, ln := range lines {
		if i == 0 {
			b.WriteString("72 720 Td\n")
		} else {
			b.WriteString("0 -16 Td\n")
		}
		fmt.Fprintf(&b, "(%s) Tj\n", ln)
	}
	b.WriteString("ET\n")
	return b.String()
}

// minimalPDF 生成内容流未压缩的最小 PDF；每个元素是一页的内容流，
// 空字符串表示没有任何文本操作符的页面（模拟扫描件）。
func minimalPDF(pageContents ...string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	var offsets []int
	add := func(body string) {
		offsets = append(offsets, buf.Len())
		buf.WriteString(body)
	}
	n := len(pageContents)
	fontNum := 3 + 2*n
	kids := make([]string, n)
	for i := 0; i < n; i++ {
		kids[i] = fmt.Sprintf("%d 0 R", 3+2*i)
	}
	add("1 0 obj\n<</Type /Catalog /Pages 2 0 R>>\nendobj\n")
	add(fmt.Sprintf("2 0 obj\n<</Type /Pages /Kids [%s] /Count %d>>\nendobj\n", strings.Join(kids, " "), n))
	for i, content := range pageContents {
		pageNum := 3 + 2*i
		contNum := pageNum + 1
		add(fmt.Sprintf("%d 0 obj\n<</Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources <</Font <</F1 %d 0 R>>>> /Contents %d 0 R>>\nendobj\n", pageNum, fontNum, contNum))
		add(fmt.Sprintf("%d 0 obj\n<</Length %d>>\nstream\n%s\nendstream\nendobj\n", contNum, len(content), content))
	}
	add(fmt.Sprintf("%d 0 obj\n<</Type /Font /Subtype /Type1 /BaseFont /Helvetica>>\nendobj\n", fontNum))
	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", fontNum+1)
	buf.WriteString("0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<</Size %d /Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", fontNum+1, xrefOff)
	return buf.Bytes()
}
