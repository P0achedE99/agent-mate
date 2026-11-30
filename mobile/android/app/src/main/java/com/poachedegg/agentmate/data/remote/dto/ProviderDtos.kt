package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.JsonElement

/** 渠道类型：OpenAI 兼容 / Anthropic / Gemini / DeepSeek 工具接口 */
@Serializable
enum class ProviderTypeDto {
    @SerialName("openai_compatible") OPENAI_COMPATIBLE,
    @SerialName("anthropic") ANTHROPIC,
    @SerialName("gemini") GEMINI,
    @SerialName("deepseek_tools") DEEPSEEK_TOOLS,
}

/**
 * 渠道能力：chat 对话、embedding 向量、rerank 重排序、asr 语音识别、tts 语音合成、
 * search 联网搜索、fetch 网页抓取、ocr 文字识别、image_generation 图片生成、
 * video_generation 视频生成。
 */
@Serializable
enum class ProviderCapabilityDto {
    @SerialName("chat") CHAT,
    @SerialName("embedding") EMBEDDING,
    @SerialName("rerank") RERANK,
    @SerialName("asr") ASR,
    @SerialName("tts") TTS,
    @SerialName("search") SEARCH,
    @SerialName("fetch") FETCH,
    @SerialName("ocr") OCR,
    @SerialName("image_generation") IMAGE_GENERATION,
    @SerialName("video_generation") VIDEO_GENERATION,
}

/** 渠道可用的模型 */
@Serializable
data class ProviderModelDto(
    @SerialName("model_id") val modelId: String,
    @SerialName("display_name") val displayName: String,
    val capabilities: List<ProviderCapabilityDto>,
)

/** 服务渠道：密钥只在写入时出现，读取仅返回脱敏掩码 */
@Serializable
data class ProviderDto(
    val id: String,
    val name: String,
    val type: ProviderTypeDto,
    @SerialName("base_url") val baseUrl: String,
    @SerialName("api_key_masked") val apiKeyMasked: String,
    val capabilities: List<ProviderCapabilityDto>,
    val models: List<ProviderModelDto> = emptyList(),
    /** 该渠道语音合成的默认音色（stella / tide）；null 表示未配置（回退内置默认 stella） */
    @SerialName("speech_voice") val speechVoice: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 新建渠道请求 */
@Serializable
data class ProviderCreateRequest(
    val name: String,
    val type: ProviderTypeDto,
    @SerialName("base_url") val baseUrl: String,
    @SerialName("api_key") val apiKey: String,
    val capabilities: List<ProviderCapabilityDto>,
    val models: List<ProviderModelDto> = emptyList(),
    /** 默认音色；null 时字段整个省略（契约：可省略，缺省 null），不可传空串 */
    @SerialName("speech_voice") val speechVoice: String? = null,
)

/**
 * 修改渠道请求：至少提供一项；api_key 提供时替换密钥。
 * speech_voice 用 JsonElement 承载：null = 不改（字段省略），JsonNull = 显式清除，
 * JsonPrimitive = 具体值——项目 Json 配置 explicitNulls=false 会把可空字段的
 * Kotlin null 整个省略，表达不了「显式 null 清除」（与 TodoApi 同一先例）。
 */
@Serializable
data class ProviderUpdateRequest(
    val name: String? = null,
    val type: ProviderTypeDto? = null,
    @SerialName("base_url") val baseUrl: String? = null,
    @SerialName("api_key") val apiKey: String? = null,
    val capabilities: List<ProviderCapabilityDto>? = null,
    val models: List<ProviderModelDto>? = null,
    @SerialName("speech_voice") val speechVoice: JsonElement? = null,
)

/** 连通性测试请求：model_id 省略时取渠道下第一个具备该能力的模型 */
@Serializable
data class ProviderTestRequest(
    val capability: ProviderCapabilityDto,
    @SerialName("model_id") val modelId: String? = null,
)

/** 连通性测试结果：success 为 false 表示上游调用失败，详情在 errorMessage */
@Serializable
data class ProviderTestResultDto(
    val success: Boolean,
    val capability: ProviderCapabilityDto,
    @SerialName("model_id") val modelId: String,
    @SerialName("duration_ms") val durationMs: Long,
    @SerialName("error_message") val errorMessage: String? = null,
    @SerialName("tested_at") val testedAt: String,
)

typealias ProviderPage = PageData<ProviderDto>
