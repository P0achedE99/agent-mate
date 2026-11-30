package registry

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 装配层用例（接线点 1）：docparse → knowledge.SourceParser 的适配器。
// 类型/错误换算的正确性在这里用内存样本验证；PDF 走完整摄取与检索链路的
// 真库回归见 wiring_ingest_int_test.go。

// TestDocparseAdapterShapes 纯文本样本：页换算、字符数、警告透传。
func TestDocparseAdapterShapes(t *testing.T) {
	p := docparseSourceParser{}
	src, txt := "一段没有页的纯文本内容", "一段没有页的纯文本内容"
	got, err := p.Extract(context.Background(), "txt", bytes.NewReader([]byte(src)), int64(len(src)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pages) != 1 || got.Pages[0].Number != 1 || got.Pages[0].Text != txt {
		t.Fatalf("纯文本应解析成单页: %+v", got.Pages)
	}
	if got.CharCount != len([]rune(txt)) || got.Suspicious {
		t.Fatalf("字符数与可疑标记不对: %d %v", got.CharCount, got.Suspicious)
	}

	// 不支持的类型：转成知识库的 422/12100（摄取流水线靠这个码判永久失败）
	_, err = p.Extract(context.Background(), "url", bytes.NewReader([]byte("x")), 1)
	be := errs.From(err)
	if be.HTTP != 422 || be.Code != 12100 {
		t.Fatalf("不支持的类型应 422/12100: %d/%d %v", be.HTTP, be.Code, err)
	}
}

// TestDocparseAdapterPDF 程序生成的最小 PDF 能被适配器解析出页文本
// （解析细节由 docparse 自己的用例覆盖，这里验证接线没有把字节流截断或换错类型）。
func TestDocparseAdapterPDF(t *testing.T) {
	p := docparseSourceParser{}
	pdf := minimalTestPDF(pdfPageContent("AgentMate wiring fixture.",
		strings.Repeat("quantum flux capacity notes. ", 9)))
	got, err := p.Extract(context.Background(), "pdf", bytes.NewReader(pdf), int64(len(pdf)))
	if err != nil {
		t.Fatalf("生成的 PDF 应可解析: %v", err)
	}
	if len(got.Pages) != 1 || got.Pages[0].Number != 1 {
		t.Fatalf("应解析出一页: %+v", got.Pages)
	}
	if !strings.Contains(got.Pages[0].Text, "quantum") {
		t.Fatalf("页文本应含 PDF 里的文字: %q", got.Pages[0].Text)
	}
	if got.Suspicious {
		t.Fatalf("内容充足的一页 PDF 不应标记可疑: %+v", got)
	}
}

// ---- 最小 PDF 夹具（与 docparse 测试夹具同构：内容流不压缩、单页单字体）----

// pdfPageContent 生成一页的内容流：每个元素一行文字，位置逐行下移。
func pdfPageContent(lines ...string) string {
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

// minimalTestPDF 生成 xref 偏移正确、内容流未压缩的最小 PDF。
func minimalTestPDF(pageContents ...string) []byte {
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
