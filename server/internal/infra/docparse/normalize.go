package docparse

import (
	"strings"
)

// spaceCutset 行首尾要剥掉的空白，含全角空格（中文文档常见）。
const spaceCutset = " \t\r\f\v\u00a0\u3000"

// tidyText 规整提取到的原始文本：每行去首尾空白、连续空行压成一个空行、整体去首尾空白。
// 分块器依赖这里产出的稳定格式。
func tidyText(s string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = strings.Trim(ln, spaceCutset)
	}
	out := strings.Join(lines, "\n")
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	return strings.Trim(out, "\n"+spaceCutset)
}

// joinRecord 把一行记录的单元格用「 | 」连接；单元格内部的换行压成空格，
// 保证一条记录始终占一行。
func joinRecord(cells []string) string {
	for i, c := range cells {
		cells[i] = compactInline(c)
	}
	return strings.Join(cells, " | ")
}

// compactInline 把单元格/行内文本压成单行：换行与连续空白压成一个空格，去首尾空白。
// 用 Fields 而不是逐字符替换，是为了把源码缩进、制表符一并清掉。
func compactInline(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
