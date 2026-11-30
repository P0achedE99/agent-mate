/**
 * 语音接口（voice 组）：识别（multipart 上传转文字）、合成（返回流式音频的
 * 原始 Response，由调用方边收边播）与音色清单。
 *
 * 合成接口刻意不把响应体读掉：朗读统一请求 pcm 裸流（24 kHz 16 位单声道），
 * 浏览器用 Web Audio 直接解码播放；opus 是无容器裸包，浏览器无法直接解码，
 * 客户端不用。这里返回未消费的 Response，流式读取交给 lib/audio/speech。
 */
import { apiGet, apiRequest } from './client'
import type { components } from './schema'

type TranscriptionDto = components['schemas']['Transcription']
type VoiceOptionDto = components['schemas']['VoiceOption']

/** 识别结果：文字 + 上游语种（恒为 null）+ 音频时长（毫秒，上游未给时 null） */
export interface TranscriptionResult {
  text: string
  language: string | null
  durationMs: number | null
}

/** 预留的语种提示参数；上游自动检测，当前不影响结果 */
export type TranscriptionLanguage = components['schemas']['TranscriptionLanguage']

export type SpeechVoiceId = components['schemas']['VoiceOption']['id']

/** 音色（当前固定 stella「星遥」与 tide「潮汐」两种） */
export interface SpeechVoice {
  id: SpeechVoiceId
  name: string
  description: string | null
}

/** 语音识别：上传一段 16 位 PCM WAV（≤120 秒、≤8 MiB），返回识别文字 */
export async function apiTranscribe(
  file: Blob,
  language?: TranscriptionLanguage,
  signal?: AbortSignal,
): Promise<TranscriptionResult> {
  const form = new FormData()
  form.append('file', file, 'recording.wav')
  if (language) form.append('language', language)
  // multipart 不手工设 Content-Type：边界由浏览器生成。
  // signal 透传给 fetch：离开页面 / 卸载时取消在途识别，不留后台请求
  const dto = await apiRequest<TranscriptionDto>('/voice/transcriptions', {
    method: 'POST',
    body: form,
    ...(signal ? { signal } : {}),
  })
  return {
    text: dto.data?.text ?? '',
    language: dto.data?.language ?? null,
    durationMs: dto.data?.duration_ms ?? null,
  }
}

export interface SpeechSynthesisInput {
  /** 单段文本，按字符计 1–5000 */
  text: string
  /** 音色；省略 = 未指定——服务端用该用户合成渠道配置的默认音色，渠道也没配时用 stella */
  voice?: SpeechVoiceId
  /** 朗读统一用 pcm 裸流（Web Audio 可直接播）；opus 留给非浏览器场景 */
  format?: 'opus' | 'pcm'
}

/**
 * 语音合成：POST 文本，返回流式音频的原始 Response（body 未读）。
 * 错误（401 续期重放、429 限流、422 校验）仍由 apiRequest 统一成 ApiError。
 * signal 透传给 fetch：停止朗读时中断在途请求，不再继续消耗合成额度。
 */
export async function apiSynthesizeSpeech(
  input: SpeechSynthesisInput,
  signal?: AbortSignal,
): Promise<Response> {
  const { response } = await apiRequest<undefined>('/voice/speech', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      text: input.text,
      // 未指定音色就不下发 voice：显式指定与未指定是两种语义（指定时请求优先于渠道默认）
      ...(input.voice ? { voice: input.voice } : {}),
      format: input.format ?? 'pcm',
    }),
    ...(signal ? { signal } : {}),
  })
  return response
}

/** 音色清单：返回可用的音色（无需翻页） */
export async function apiListVoices(): Promise<SpeechVoice[]> {
  const data = await apiGet<{ voices: VoiceOptionDto[] }>('/voice/voices')
  return (data.voices ?? []).map((voice) => ({
    id: voice.id,
    name: voice.name,
    description: voice.description ?? null,
  }))
}
