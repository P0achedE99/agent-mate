package docparse

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// withLimits 临时调小防护上限，返回恢复函数。构造越界样本用，避免测试生成 GB 级数据。
func withLimits(t *testing.T, entries int, entryBytes, totalBytes int64) {
	t.Helper()
	oldEntries, oldEntry, oldTotal := zipMaxEntries, zipMaxEntryBytes, zipMaxTotalBytes
	zipMaxEntries, zipMaxEntryBytes, zipMaxTotalBytes = entries, entryBytes, totalBytes
	t.Cleanup(func() {
		zipMaxEntries, zipMaxEntryBytes, zipMaxTotalBytes = oldEntries, oldEntry, oldTotal
	})
}

func TestOpenZipNotAZip(t *testing.T) {
	_, err := openZip(bytes.NewReader([]byte("this is not a zip file")), 22)
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("非 zip 内容期望 ErrCorrupted，得到 %v", err)
	}
	_, err = openZip(bytes.NewReader(nil), 0)
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("空文件期望 ErrCorrupted，得到 %v", err)
	}
}

func TestOpenZipTruncated(t *testing.T) {
	full := buildDOCX(docxP("", "内容"))
	cut := full[:len(full)/2]
	_, err := openZip(bytes.NewReader(cut), int64(len(cut)))
	if !errors.Is(err, ErrCorrupted) {
		t.Fatalf("截断的 zip 期望 ErrCorrupted，得到 %v", err)
	}
}

func TestOpenZipTooManyEntries(t *testing.T) {
	withLimits(t, 2, 1<<20, 1<<30)
	files := map[string]string{
		"word/document.xml": "x",
		"word/styles.xml":   "y",
		"extra1.xml":        "z",
	}
	_, err := openZip(bytes.NewReader(zipFromFiles(files)), int64(len(zipFromFiles(files))))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("条目数超限期望 ErrTooLarge，得到 %v", err)
	}
}

// TestZipBombEntry 单条目解压超限：把单条上限调小，条目实际 10KB，读取途中必须报错而不是撑内存。
func TestZipBombEntry(t *testing.T) {
	withLimits(t, 100, 1000, 1<<30)
	big := strings.Repeat("0123456789", 1000) // 10KB
	raw := zipFromFiles(map[string]string{"word/document.xml": big})
	_, err := Extract(t.Context(), KindDOCX, bytes.NewReader(raw), int64(len(raw)))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zip 炸弹（单条目超限）期望 ErrTooLarge，得到 %v", err)
	}
}

// TestZipBombTotal 累计解压超限：多个小条目加起来超过总量上限。
func TestZipBombTotal(t *testing.T) {
	withLimits(t, 100, 1<<20, 1500)
	big := strings.Repeat("a", 1000)
	raw := zipFromFiles(map[string]string{
		"word/document.xml": big,
		"word/styles.xml":   big,
	})
	_, err := Extract(t.Context(), KindDOCX, bytes.NewReader(raw), int64(len(raw)))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("zip 炸弹（总量超限）期望 ErrTooLarge，得到 %v", err)
	}
}
