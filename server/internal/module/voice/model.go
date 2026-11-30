// Package voice 是语音模块：语音识别（上传录音得文字）与语音合成（文字转
// 音频流）两个对上游网关的无状态代理接口。渠道与密钥由 providers 模块管理，
// 本模块经其 service 的窄接口按能力解析默认渠道；用量经 usagex 异步落库。
// 「边生成边朗读」（订阅消息事件流、按句切分合成）与「语音通话」是对话接入
// 的后续任务，不在本模块当前范围内。
package voice

import (
	"net/http"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/deepseek"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 业务错误码号段 132xx（编排者分配）。HTTP 状态：校验类 422、音频超限 413；
// 缺对应能力的渠道按任务口径返回 422 并说明需要配置的能力。
// 对外说明点名具体字段，内部细节只经 WithDetail 进日志。
var (
	errInvalidAudio    = errs.New(13200, http.StatusUnprocessableEntity, "音频文件 file 不合法：仅支持 16 位 PCM WAV 或 Ogg Opus 格式")
	errAudioTooLarge   = errs.New(13201, http.StatusRequestEntityTooLarge, "音频文件 file 超过 8 MiB 上限，请压缩或分段后重试")
	errAudioTooLong    = errs.New(13202, http.StatusUnprocessableEntity, "录音超过 120 秒上限，请在静音处分段后逐段上传")
	errNoASRChannel    = errs.New(13203, http.StatusUnprocessableEntity, "当前没有可用的语音识别渠道，请先在服务渠道里配置带语音识别（asr）能力的渠道")
	errNoTTSChannel    = errs.New(13204, http.StatusUnprocessableEntity, "当前没有可用的语音合成渠道，请先在服务渠道里配置带语音合成（tts）能力的渠道")
	errInvalidText     = errs.New(13205, http.StatusUnprocessableEntity, "字段 text 不合法：长度须在 1 到 5000 字之间")
	errInvalidVoice    = errs.New(13206, http.StatusUnprocessableEntity, "字段 voice 不合法，应为 stella 或 tide")
	errInvalidFormat   = errs.New(13207, http.StatusUnprocessableEntity, "字段 format 不合法，应为 opus 或 pcm")
	errInvalidLanguage = errs.New(13208, http.StatusUnprocessableEntity, "字段 language 不合法，应为 zh、en 或 auto")
	errInvalidRequest  = errs.New(13209, http.StatusUnprocessableEntity, "请求体不合法")
)

// Transcription 对应契约 Transcription。上游识别网关不支持指定语种也
// 不回传语种，language 恒为 null；上游未给出时长时 duration_ms 为 null。
type Transcription struct {
	Text       string  `json:"text"`
	Language   *string `json:"language"`
	DurationMS *int64  `json:"duration_ms"`
}

// SpeechRequest 对应契约 SpeechSynthesisRequest。voice 为空表示「未指定」：
// 服务端用解析到的渠道配置的默认音色（providers 的 speech_voice），渠道也没
// 配置时才回退内置缺省 stella——「未指定」与「指定 stella」是两种语义，
// 不能在绑定层把空值折叠成 stella。format 缺省时按契约取 opus（见
// ResolvedFormat）。
type SpeechRequest struct {
	Text   string `json:"text" binding:"required"`
	Voice  string `json:"voice" binding:"omitempty,oneof=stella tide"`
	Format string `json:"format" binding:"omitempty,oneof=opus pcm"`
}

// effectiveVoice 取合成生效音色：请求指定优先；未指定（空串）用渠道配置的
// 默认音色；渠道也未配置再回退内置缺省 stella。channelVoice 来自渠道解析
// 结果（providers 的 speech_voice 列）。
func effectiveVoice(requested, channelVoice string) string {
	if requested != "" {
		return requested
	}
	if channelVoice != "" {
		return channelVoice
	}
	return deepseek.VoiceStella
}

// ResolvedFormat 取生效格式：空值按契约默认 opus。不能沿用网关的默认
// （网关流式默认 pcm），两处默认值必须在本模块定死。
func (r SpeechRequest) ResolvedFormat() string {
	if r.Format == "" {
		return "opus"
	}
	return r.Format
}

// validateSpeechRequest 校验合成入参：text 按 rune 计 1–5000 字，
// voice 与 format 必须在契约取值内（空值表示未指定，合法）。
func validateSpeechRequest(req SpeechRequest) error {
	n := len([]rune(req.Text))
	if n < 1 || n > maxTextRunes {
		return errInvalidText
	}
	switch req.Voice {
	case "", deepseek.VoiceStella, deepseek.VoiceTide:
	default:
		return errInvalidVoice
	}
	switch req.Format {
	case "", "opus", "pcm":
	default:
		return errInvalidFormat
	}
	return nil
}

// VoiceOption 对应契约 VoiceOption：内置音色固定两种（上游只有 stella
// 与 tide），名称用中文；description 可缺省，故用指针。
type VoiceOption struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

// VoiceListData 是 GET /voice/voices 成功响应的 data。
type VoiceListData struct {
	Voices []VoiceOption `json:"voices"`
}

// voiceOptions 是对外音色清单。音色 ID 与网关常量一字不差，
// 中文名为本模块对两种音色的固定译名。
var voiceOptions = []VoiceOption{
	withDesc(deepseek.VoiceStella, "星遥", "女声，自然亲切，适合朗读与日常对话"),
	withDesc(deepseek.VoiceTide, "潮汐", "男声，沉稳清晰，适合播报与内容讲解"),
}

// withDesc 构造带描述的音色项。
func withDesc(id, name, desc string) VoiceOption {
	return VoiceOption{ID: id, Name: name, Description: &desc}
}
