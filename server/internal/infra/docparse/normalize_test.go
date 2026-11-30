package docparse

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestTidyText(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  行首空白\t\n行尾空白  \r\n", "行首空白\n行尾空白"},
		{"a\n\n\n\n\nb", "a\n\nb"},   // 连续空行压成一个空行
		{"a\n \n\t\nb", "a\n\nb"},    // 空白行也算空行
		{"\n\n\n中间\n\n\n", "中间"},     // 整体去首尾
		{"全角　空格　", "全角　空格"},          // 中间的全角空格不动，行尾的去掉
		{"段落一\n\n段落二", "段落一\n\n段落二"}, // 正常空行保留
	}
	for _, c := range cases {
		if got := tidyText(c.in); got != c.want {
			t.Fatalf("tidyText(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

func TestJoinRecord(t *testing.T) {
	got := joinRecord([]string{" 名称 ", "数\n量", "a  b"})
	want := "名称 | 数 量 | a b"
	if got != want {
		t.Fatalf("joinRecord = %q，期望 %q", got, want)
	}
}

func TestCompactInline(t *testing.T) {
	if got := compactInline("  x\n y\tz  "); got != "x y z" {
		t.Fatalf("compactInline = %q", got)
	}
}

func TestDecodeText(t *testing.T) {
	t.Run("UTF8 BOM", func(t *testing.T) {
		if got := decodeText([]byte("\xEF\xBB\xBF中文")); got != "中文" {
			t.Fatalf("decodeText = %q", got)
		}
	})
	t.Run("GB18030", func(t *testing.T) {
		enc := simplifiedchinese.GB18030.NewEncoder()
		gbk, err := enc.Bytes([]byte("中文内容，测试。"))
		if err != nil {
			t.Fatal(err)
		}
		if got := decodeText(gbk); got != "中文内容，测试。" {
			t.Fatalf("decodeText(GB18030) = %q", got)
		}
	})
	t.Run("UTF16LE BOM", func(t *testing.T) {
		units := utf16.Encode([]rune("中文"))
		raw := []byte{0xFF, 0xFE}
		for _, u := range units {
			var b [2]byte
			binary.LittleEndian.PutUint16(b[:], u)
			raw = append(raw, b[:]...)
		}
		if got := decodeText(raw); got != "中文" {
			t.Fatalf("decodeText(UTF-16LE) = %q", got)
		}
	})
	t.Run("plain UTF8", func(t *testing.T) {
		if got := decodeText([]byte("hello 世界")); got != "hello 世界" {
			t.Fatalf("decodeText = %q", got)
		}
	})
}

// bytesReader 是测试里的 io.ReaderAt 源，等价于 bytes.Reader 但名字更直白。
func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
