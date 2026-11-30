package docparse

import (
	"bytes"
	"encoding/binary"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// decodeText 把原始字节解成 UTF-8 文本：识别并剥掉 BOM；不是合法 UTF-8 时按 GB18030
// 解码（GB18030 向下兼容 GBK/GB2312，中文用户的旧文档常见），解不开的字节以 U+FFFD 占位。
func decodeText(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}): // UTF-8 BOM
		b = b[3:]
		if utf8.Valid(b) {
			return string(b)
		}
		// 极少见：BOM 之后不是 UTF-8，继续走 GB18030 分支。
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}): // UTF-16 LE BOM
		return utf16Decode(b[2:], binary.LittleEndian)
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}): // UTF-16 BE BOM
		return utf16Decode(b[2:], binary.BigEndian)
	}
	if utf8.Valid(b) {
		return string(b)
	}
	// GB18030 解码器对非法字节序列不报错，直接替换成 U+FFFD。
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b)
	if err != nil {
		return string(b)
	}
	return string(out)
}

// utf16Decode 处理带 UTF-16 BOM 的旧 Windows 文档；半字节尾不完整也按能解多少解多少。
func utf16Decode(b []byte, order binary.ByteOrder) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, order.Uint16(b[i:]))
	}
	return string(utf16.Decode(units))
}
