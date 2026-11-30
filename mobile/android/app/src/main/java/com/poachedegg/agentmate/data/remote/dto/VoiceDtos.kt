package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.Serializable

/** 语音识别结果（契约 Transcription：language 上游不回传，恒为 null） */
@Serializable
data class TranscriptionDto(
    val text: String,
    val language: String? = null,
)

/**
 * 语音合成请求（契约 SpeechSynthesisRequest；朗读统一请求 PCM，AudioTrack 可直接播放）。
 * voice 为 null 表示「未指定，跟随渠道默认音色」；项目 Json 配置
 * explicitNulls=false 会把 null 字段整个省略，不会序列化出 "voice": null。
 */
@Serializable
data class SpeechSynthesisRequestDto(
    val text: String,
    val voice: String? = null,
    val format: String,
)

/** 音色选项（契约 VoiceOption：当前固定 stella「星遥」、tide「潮汐」两种） */
@Serializable
data class VoiceOptionDto(
    val id: String,
    val name: String,
    val description: String? = null,
)

/** 音色清单（契约 VoiceListResponse 的 data） */
@Serializable
data class VoiceListDto(
    val voices: List<VoiceOptionDto> = emptyList(),
)
