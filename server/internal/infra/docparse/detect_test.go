package docparse

import (
	"errors"
	"testing"
)

func TestDetectKindByExt(t *testing.T) {
	cases := []struct {
		filename string
		want     Kind
	}{
		{"a.pdf", KindPDF}, {"报告.PDF", KindPDF},
		{"a.docx", KindDOCX}, {"a.xlsx", KindXLSX}, {"a.pptx", KindPPTX},
		{"a.txt", KindTXT}, {"a.TXT", KindTXT},
		{"a.md", KindMD}, {"a.markdown", KindMD},
		{"a.html", KindHTML}, {"a.htm", KindHTML},
		{"a.csv", KindCSV},
		{"/path/to/图片.png.txt", KindTXT}, // 取最后一个扩展名
		{`C:\temp\合同.docx`, KindDOCX},    // Windows 反斜杠路径
	}
	for _, c := range cases {
		got, err := DetectKind(c.filename, "")
		if err != nil || got != c.want {
			t.Fatalf("DetectKind(%q) = (%v, %v)，期望 %v", c.filename, got, err, c.want)
		}
	}
}

func TestDetectKindByContentType(t *testing.T) {
	cases := []struct {
		ct   string
		want Kind
	}{
		{"application/pdf", KindPDF},
		{"application/pdf; charset=binary", KindPDF},
		{"application/vnd.openxmlformats-officedocument.wordprocessingml.document", KindDOCX},
		{"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", KindXLSX},
		{"application/vnd.openxmlformats-officedocument.presentationml.presentation", KindPPTX},
		{"text/plain", KindTXT},
		{"text/plain; charset=utf-8", KindTXT},
		{"text/markdown", KindMD},
		{"text/x-markdown", KindMD},
		{"text/html", KindHTML},
		{"application/xhtml+xml", KindHTML},
		{"text/csv", KindCSV},
		{"application/csv", KindCSV},
		{"application/octet-stream; charset=binary", ""},
	}
	for _, c := range cases {
		got, err := DetectKind("", c.ct)
		if c.want == "" {
			if !errors.Is(err, ErrUnsupportedKind) {
				t.Fatalf("DetectKind(%q) 期望 ErrUnsupportedKind，得到 (%v, %v)", c.ct, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("DetectKind(%q) = (%v, %v)，期望 %v", c.ct, got, err, c.want)
		}
	}
}

func TestDetectKindExtWinsOverContentType(t *testing.T) {
	// 扩展名优先：.md 即使被误标为 text/plain 也按 md 处理。
	got, err := DetectKind("notes.md", "text/plain")
	if err != nil || got != KindMD {
		t.Fatalf("扩展名应优先，得到 (%v, %v)", got, err)
	}
}

func TestDetectKindUnknown(t *testing.T) {
	for _, c := range []struct{ name, ct string }{
		{"a.exe", ""}, {"a", "application/octet-stream"}, {"", ""}, {"a.doc", ""},
	} {
		_, err := DetectKind(c.name, c.ct)
		if !errors.Is(err, ErrUnsupportedKind) {
			t.Fatalf("DetectKind(%q,%q) 期望 ErrUnsupportedKind，得到 %v", c.name, c.ct, err)
		}
	}
}

func TestExtractUnsupportedKind(t *testing.T) {
	_, err := Extract(t.Context(), Kind("epub"), bytesReader([]byte("x")), 1)
	if !errors.Is(err, ErrUnsupportedKind) {
		t.Fatalf("未知类型期望 ErrUnsupportedKind，得到 %v", err)
	}
}
