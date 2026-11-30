package docparse

import (
	"errors"
	"strings"
	"testing"
)

func TestExtractPPTXTwoSlides(t *testing.T) {
	doc, err := extractBytes(t, KindPPTX, buildPPTX())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 2 {
		t.Fatalf("幻灯片页数 = %d，期望 2", len(doc.Pages))
	}
	// 页序来自 presentation.xml 的 sldIdLst：slide2.xml 排第一。
	want1 := strings.Join([]string{
		"# 下一步计划",
		"指标 | 目标",
		"营收 | 100",
	}, "\n")
	if got := doc.Pages[0].Text; got != want1 {
		t.Fatalf("第 1 页（slide2.xml）文本 =\n%q\n期望\n%q", got, want1)
	}
	want2 := strings.Join([]string{
		"# 季度总结",
		"第一页要点一",
		"第一页要点二",
	}, "\n")
	if got := doc.Pages[1].Text; got != want2 {
		t.Fatalf("第 2 页（slide1.xml）文本 =\n%q\n期望\n%q", got, want2)
	}
}

func TestExtractPPTXSuspicious(t *testing.T) {
	old := MinCharsPerPage
	MinCharsPerPage = 200
	defer func() { MinCharsPerPage = old }()
	// 每页平均字符数远低于调高后的阈值 → 疑似扫描件。
	doc, err := extractBytes(t, KindPPTX, buildPPTX())
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Suspicious() {
		t.Fatal("平均每页字符数低于阈值时应判为疑似扫描件")
	}
}

func TestExtractPPTXCorrupted(t *testing.T) {
	raw := buildPPTX()
	_, err := extractBytes(t, KindPPTX, raw[:len(raw)/2])
	if !isCorruptedOrTooLarge(err) {
		t.Fatalf("截断 pptx 期望 ErrCorrupted，得到 %v", err)
	}
}

// isCorruptedOrTooLarge 截断的 zip 在极端情况下可能落进任一防护错误，两者都算「明确拒绝」。
func isCorruptedOrTooLarge(err error) bool {
	return errors.Is(err, ErrCorrupted) || errors.Is(err, ErrTooLarge)
}
