package deepseek

import (
	"context"
)

// maxOCRBytes 文字识别的单文件上限：100 MiB。
const maxOCRBytes = 100 << 20

// DocumentPurpose 文字识别的处理目的。
type DocumentPurpose string

const (
	// PurposeTextRecognition 没有图片的 Word、PPT 直接提取文字，其余逐页识别。
	PurposeTextRecognition DocumentPurpose = "text_recognition"
	// PurposeRichLayoutRecognition 全部逐页识别（保留版面结构，文本可能带版面标记）。
	PurposeRichLayoutRecognition DocumentPurpose = "rich_layout_recognition"
)

// DocumentRequest 文字识别入参。File 与 Purpose 都必填；上游只接受这两个
// 字段，多传会返回 400，客户端因此也只发这两个字段。
// Filename 建议传真实文件名（含扩展名），上游依赖它判断文件格式；
// 支持 PDF、Word、PowerPoint、PNG、JPEG、WebP、GIF、BMP、TIFF，
// 最大 100 MiB、最多 1000 页、上传须在 120 秒内完成（由上游校验）。
type DocumentRequest struct {
	File     []byte
	Filename string
	Purpose  DocumentPurpose
}

// DocumentPage 单页识别结果。Index 从 0 起；FinishReason 为 stop（识别完成）
// 或 length（达到该页长度上限被截断）。
type DocumentPage struct {
	Index        int
	Text         string
	FinishReason string
}

// DocumentUsage 识别用量。上游未给出稳定字段契约，按常见 token 三元组宽松承接，
// 业务计费请以 PageCount 为准。
type DocumentUsage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	TotalTokens  int64 `json:"total_tokens,omitempty"`
}

// DocumentResult 识别结果。逐页识别的 Text 可能含版面标记，
// 可用 StripLayoutMarks 剥掉只留文字。
type DocumentResult struct {
	ID        string
	Object    string
	Created   int64
	Purpose   DocumentPurpose
	PageCount int
	Pages     []DocumentPage
	Usage     DocumentUsage
}

// ocrWire / ocrPageWire 是上游响应的传输形态。
type ocrWire struct {
	ID        string    `json:"id"`
	Object    string    `json:"object"`
	Created   int64     `json:"created"`
	Purpose   string    `json:"purpose"`
	PageCount int       `json:"page_count"`
	Pages     []ocrPage `json:"pages"`
	Usage     ocrUsage  `json:"usage"`
}

type ocrPage struct {
	Index        int    `json:"index"`
	Text         string `json:"text"`
	FinishReason string `json:"finish_reason"`
}

type ocrUsage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

// RecognizeDocument 识别文档文字。同步接口：识别期间上游持续发送换行符保活，
// 响应体整体是合法 JSON，客户端直接整体读取解析。每账号同时最多 15 个识别，
// 客户端已按此限并发。
func (c *Client) RecognizeDocument(ctx context.Context, req DocumentRequest) (*DocumentResult, error) {
	if len(req.File) == 0 {
		return nil, c.set.invalidParams.WithDetail("文件内容不能为空")
	}
	if len(req.File) > maxOCRBytes {
		return nil, c.set.invalidParams.WithDetail("文件超过 100 MiB 上限")
	}
	switch req.Purpose {
	case PurposeTextRecognition, PurposeRichLayoutRecognition:
	default:
		return nil, c.set.invalidParams.WithDetail("purpose 须为 text_recognition 或 rich_layout_recognition")
	}
	filename := req.Filename
	if filename == "" {
		filename = "file.pdf"
	}
	release, err := c.acquire(ctx, c.limits.ocr)
	if err != nil {
		return nil, err
	}
	defer release()
	var wire ocrWire
	if err := c.postForm(ctx, "/v1/tools/ocr", []formField{{name: "purpose", value: string(req.Purpose)}},
		"file", filename, fileContentType(filename), req.File, &wire); err != nil {
		return nil, err
	}
	result := &DocumentResult{
		ID:        wire.ID,
		Object:    wire.Object,
		Created:   wire.Created,
		Purpose:   DocumentPurpose(wire.Purpose),
		PageCount: wire.PageCount,
		Usage:     DocumentUsage(wire.Usage),
		Pages:     make([]DocumentPage, 0, len(wire.Pages)),
	}
	for _, p := range wire.Pages {
		result.Pages = append(result.Pages, DocumentPage{
			Index:        p.Index,
			Text:         p.Text,
			FinishReason: p.FinishReason,
		})
	}
	// 上游缺 page_count 时按实际页数兜底
	if result.PageCount == 0 && len(result.Pages) > 0 {
		result.PageCount = len(result.Pages)
	}
	c.report(ctx, UsageRecord{
		BusinessType: BizOCR,
		Quantity:     float64(result.PageCount),
		Unit:         UnitPages,
		RequestID:    result.ID,
	})
	return result, nil
}
