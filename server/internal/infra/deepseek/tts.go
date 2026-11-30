package deepseek

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"unicode"
)

// 语音音色。stella 女声（默认）、tide 男声；不支持调语速。
const (
	VoiceStella = "stella"
	VoiceTide   = "tide"
)

// AudioFormat 语音合成的音频格式。
type AudioFormat string

const (
	AudioWAV  AudioFormat = "wav"  // 整段合成默认
	AudioPCM  AudioFormat = "pcm"  // 整段与流式都支持；24kHz 16位单声道裸数据
	AudioOpus AudioFormat = "opus" // 仅流式；无容器的裸包
)

// SpeechSynthesisRequest 整段语音合成入参。Text 必填；Voice 为空取默认音色
// stella；Format 为空取默认 wav；FilterMarkdown 为 nil 取上游默认（true，
// 朗读前去掉 Markdown）。不支持调语速，不支持中断后续传。
type SpeechSynthesisRequest struct {
	Text           string
	Voice          string
	Format         AudioFormat
	FilterMarkdown *bool
}

// SynthesisResult 整段合成结果。
type SynthesisResult struct {
	Audio  []byte
	Format AudioFormat // 与请求一致；上游未说明响应格式时的兜底见 SynthesizeSpeech
	Chars  int         // 计费字符数（本地估算，汉字按 2 计）
}

// ttsQuery 是发往上游的请求体。可选项 omitempty：省略时由上游按默认值处理。
type ttsQuery struct {
	Text           string `json:"text"`
	VoiceID        string `json:"voice_id,omitempty"`
	Format         string `json:"format,omitempty"`
	FilterMarkdown *bool  `json:"filter_markdown,omitempty"`
}

// SynthesizeSpeech 整段合成语音，音频在响应体里流式返回，客户端整体读入后返回。
// 上游错误码：400 无可朗读文本或审核不过、429 并发超限、503 繁忙、504 超时，
// 已分别映射为参数不合法/审核拦截、限流、上游故障、超时类业务错误。
// 每账号同时最多 50 个请求，客户端已按此限并发。
func (c *Client) SynthesizeSpeech(ctx context.Context, req SpeechSynthesisRequest) (*SynthesisResult, error) {
	if err := c.validateStringLen("text", req.Text, 1, 1<<30); err != nil {
		// 只要求非空；上游对超长文本自有校验（400 无可朗读文本），
		// 客户端不自设上限以免误拒（1 万计费字符的限制只约束流式会话）
		return nil, err
	}
	voice := req.Voice
	if voice == "" {
		voice = VoiceStella
	}
	format := req.Format
	if format == "" {
		format = AudioWAV
	}
	if err := c.limits.tts.Acquire(ctx, 1); err != nil {
		return nil, classifyCtx(c.set, err)
	}
	defer c.limits.tts.Release(1)

	body, merr := json.Marshal(ttsQuery{
		Text:           req.Text,
		VoiceID:        voice,
		Format:         string(format),
		FilterMarkdown: req.FilterMarkdown,
	})
	if merr != nil {
		return nil, c.set.invalidParams.WithDetail("请求序列化失败: " + merr.Error())
	}
	resp, err := c.do(ctx, http.MethodPost, c.url("/v1/tools/tts"), "application/json", body)
	if err != nil {
		return nil, err
	}
	audio, err := io.ReadAll(io.LimitReader(resp.Body, defaultAudioLimit+1))
	_ = resp.Body.Close()
	if err != nil {
		return nil, c.set.upstream.WithDetail("读取音频响应失败: " + err.Error())
	}
	if len(audio) > defaultAudioLimit {
		return nil, c.set.upstream.WithDetail("音频响应超过大小上限")
	}
	chars := billableChars(req.Text)
	c.report(ctx, UsageRecord{
		BusinessType: BizTTS,
		Quantity:     float64(chars),
		Unit:         UnitChars,
	})
	return &SynthesisResult{
		Audio:  audio,
		Format: format,
		Chars:  chars,
	}, nil
}

// billableChars 估算计费字符数：汉字按 2 个字符计，其余按 1。上游对全角标点
// 等的精确口径未公开，此估算用于本地预检与用量上报，与账单可能存在少量偏差。
func billableChars(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}
