package deepseek

import (
	"context"
)

// maxASRBytes 语音识别的单文件上限：8 MiB。
const maxASRBytes = 8 << 20

// SpeechRequest 语音识别入参。Audio 必填，一次上传整段音频：
// 16 位 PCM WAV 或 Ogg Opus，最大 8 MiB、最长 120 秒（时长由上游校验）。
// Filename 可选，默认 audio.wav；传 .ogg/.opus 文件名时按 Ogg 声明类型。
// 不支持流式，也没有语种参数（服务端自动识别 21 种语言）。
type SpeechRequest struct {
	Audio    []byte
	Filename string
}

// SpeechResult 语音识别结果。
type SpeechResult struct {
	RequestID  string
	Text       string
	DurationMS int64
}

// asrWire 是上游响应的传输形态。
type asrWire struct {
	RequestID  string `json:"request_id"`
	Text       string `json:"text"`
	DurationMS int64  `json:"duration_ms"`
}

// RecognizeSpeech 识别整段语音。每账号同时最多 50 个请求，客户端已按此限并发。
func (c *Client) RecognizeSpeech(ctx context.Context, req SpeechRequest) (*SpeechResult, error) {
	if len(req.Audio) == 0 {
		return nil, c.set.invalidParams.WithDetail("音频内容不能为空")
	}
	if len(req.Audio) > maxASRBytes {
		return nil, c.set.invalidParams.WithDetail("音频超过 8 MiB 上限")
	}
	filename := req.Filename
	if filename == "" {
		filename = "audio.wav"
	}
	release, err := c.acquire(ctx, c.limits.asr)
	if err != nil {
		return nil, err
	}
	defer release()
	var wire asrWire
	if err := c.postForm(ctx, "/v1/tools/asr", nil, "file", filename, fileContentType(filename), req.Audio, &wire); err != nil {
		return nil, err
	}
	c.report(ctx, UsageRecord{
		BusinessType: BizASR,
		Quantity:     float64(wire.DurationMS) / 1000,
		Unit:         UnitSeconds,
		RequestID:    wire.RequestID,
	})
	return &SpeechResult{
		RequestID:  wire.RequestID,
		Text:       wire.Text,
		DurationMS: wire.DurationMS,
	}, nil
}
