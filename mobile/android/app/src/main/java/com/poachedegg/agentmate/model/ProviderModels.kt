package com.poachedegg.agentmate.model

/**
 * 服务渠道：渠道类型与能力的字符串值与后端契约一致
 * （openai_compatible / anthropic / gemini / deepseek_tools；
 * chat / embedding / rerank / asr / tts / search / fetch / ocr / image_generation / video_generation）。
 */
enum class ProviderType(val wire: String) {
    OPENAI_COMPATIBLE("openai_compatible"),
    ANTHROPIC("anthropic"),
    GEMINI("gemini"),
    DEEPSEEK_TOOLS("deepseek_tools"),
}

enum class ProviderCapability(val wire: String) {
    CHAT("chat"),
    EMBEDDING("embedding"),
    RERANK("rerank"),
    ASR("asr"),
    TTS("tts"),
    SEARCH("search"),
    FETCH("fetch"),
    OCR("ocr"),
    IMAGE_GENERATION("image_generation"),
    VIDEO_GENERATION("video_generation"),
}

/** 渠道可用的模型 */
data class ProviderModel(
    val modelId: String,
    val displayName: String,
    val capabilities: List<ProviderCapability>,
)

/** 服务渠道（读取时密钥只有脱敏掩码） */
data class Provider(
    val id: String,
    val name: String,
    val type: ProviderType,
    val baseUrl: String,
    val apiKeyMasked: String,
    val capabilities: List<ProviderCapability>,
    val models: List<ProviderModel>,
    /** 该渠道语音合成的默认音色 ID（stella / tide）；null 表示未配置 */
    val speechVoice: String? = null,
    val createdAt: String,
    val updatedAt: String,
)

/** 连通性测试结果 */
data class ProviderTestResult(
    val success: Boolean,
    val capability: ProviderCapability,
    val modelId: String,
    val durationMs: Long,
    val errorMessage: String?,
    val testedAt: String,
)

/** 新建/修改渠道的表单值；apiKey 为空表示修改时保持原密钥 */
data class ProviderForm(
    val name: String,
    val type: ProviderType,
    val baseUrl: String,
    val apiKey: String,
    val capabilities: List<ProviderCapability>,
    /** 每个模型一行「model_id|显示名」；显示名可省略，缺省取 model_id */
    val modelLines: List<String>,
    /** 语音合成的默认音色 ID（stella / tide）；null = 不设置（更新时清除） */
    val speechVoice: String? = null,
)
