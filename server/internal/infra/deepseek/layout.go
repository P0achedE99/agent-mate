package deepseek

import (
	"regexp"
	"strings"
)

// 版面标记的形态：短标签（<｜ref｜>、<|box|>、<｜/ref｜> 等）与紧跟其后的
// 0-1000 归一化坐标四元组（(12,34,567,890) 或 [12, 34, 567, 890]）。
// 正则预编译为包级变量，避免每次调用重复编译。
var (
	// layoutTagRe 匹配开/闭/自闭合版面标签（如 <｜ref｜>、<｜/ref｜>、<|box|>）。
	// 标签名限 24 个字母数字下划线连字符，防止把含这些字符的正文误当标签吞掉；
	// 全角与半角管道都支持。
	layoutTagRe = regexp.MustCompile(`<([｜|])/?[a-zA-Z0-9_-]{0,24}([｜|])>`)
	// layoutCoordRe 匹配四元组坐标。
	layoutCoordRe = regexp.MustCompile(`[(\[]\s*\d{1,4}\s*,\s*\d{1,4}\s*,\s*\d{1,4}\s*,\s*\d{1,4}\s*[)\]]`)
	// layoutBlankRe 把剥除标记后产生的连续空行压成一个段落间隔。
	layoutBlankRe = regexp.MustCompile(`\n{3,}`)
)

// StripLayoutMarks 剥掉逐页识别文本里的版面标记，只留可读文字。
// 富版面识别的文本可能带 <｜ref｜>标题<｜/ref｜><｜box｜>(12,34,567,890) 这类
// 标注：标签剥掉但标签内的文字（如引用的标题）保留，坐标整体删除。
// 处理是纯文本操作，不做语义还原；坐标用「四个 1 到 4 位整数的括号组」识别，
// 正文里恰好出现的同类字串（如矩阵片段）也会被删——这是刻意取舍，
// 调用方若需保留原文请直接用页面的 Text 字段。
func StripLayoutMarks(s string) string {
	if s == "" {
		return ""
	}
	s = layoutTagRe.ReplaceAllString(s, "")
	s = layoutCoordRe.ReplaceAllString(s, "")
	s = layoutBlankRe.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
