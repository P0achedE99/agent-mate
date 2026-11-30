package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 智能体的模型配置。内置智能体 provider_id 为空串（运行时取该用户的默认对话渠道），
 * 用户新建或修改时必须给出具体渠道 ID。
 */
@Serializable
data class AgentModelConfigDto(
    @SerialName("provider_id") val providerId: String,
    @SerialName("model_id") val modelId: String,
    val temperature: Double = 0.7,
    @SerialName("top_p") val topP: Double = 1.0,
    @SerialName("max_output_tokens") val maxOutputTokens: Int = 4096,
)

/** 智能体 */
@Serializable
data class AgentDto(
    val id: String,
    val name: String,
    val description: String,
    @SerialName("avatar_file_id") val avatarFileId: String? = null,
    @SerialName("avatar_url") val avatarUrl: String? = null,
    /** 主题色（形如 #fdd450，服务端设置头像时提取；清头像时置空，不允许手动设置） */
    @SerialName("theme_color") val themeColor: String? = null,
    /** 系统提示词里声明的变量名（服务端解析回显，只读） */
    val variables: List<String> = emptyList(),
    @SerialName("system_prompt") val systemPrompt: String,
    @SerialName("model_config") val modelConfig: AgentModelConfigDto,
    val greeting: String = "",
    @SerialName("suggested_questions") val suggestedQuestions: List<String> = emptyList(),
    @SerialName("enabled_tools") val enabledTools: List<String> = emptyList(),
    @SerialName("knowledge_base_ids") val knowledgeBaseIds: List<String> = emptyList(),
    @SerialName("memory_enabled") val memoryEnabled: Boolean = true,
    /** 记忆范围（global/isolated，契约缺省 global） */
    @SerialName("memory_scope") val memoryScope: String = "global",
    /** 回复语气（契约三态：null = 跟随用户偏好；未知取值由领域层兜底） */
    val tone: String? = null,
    /** tone 为 custom 时的语气描述，其余恒为空串 */
    @SerialName("tone_custom") val toneCustom: String = "",
    @SerialName("allow_subagent") val allowSubagent: Boolean = false,
    @SerialName("is_builtin") val isBuiltin: Boolean,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 新建智能体请求：除名称外均可省略并取默认值 */
@Serializable
data class AgentCreateRequest(
    val name: String,
    val description: String? = null,
    @SerialName("avatar_file_id") val avatarFileId: String? = null,
    @SerialName("system_prompt") val systemPrompt: String? = null,
    @SerialName("model_config") val modelConfig: AgentModelConfigDto? = null,
    val greeting: String? = null,
    @SerialName("suggested_questions") val suggestedQuestions: List<String>? = null,
    @SerialName("enabled_tools") val enabledTools: List<String>? = null,
    @SerialName("knowledge_base_ids") val knowledgeBaseIds: List<String>? = null,
    @SerialName("memory_enabled") val memoryEnabled: Boolean? = null,
    @SerialName("memory_scope") val memoryScope: String? = null,
    /** 回复语气 wire 值；null 表示跟随用户偏好（explicitNulls=false 下省略即跟随） */
    val tone: String? = null,
    /** tone 为 custom 时的语气描述，其余传空串（服务端归一，不报错） */
    @SerialName("tone_custom") val toneCustom: String = "",
    @SerialName("allow_subagent") val allowSubagent: Boolean? = null,
)

/** 修改智能体请求：至少提供一项；内置智能体不可修改 */
@Serializable
data class AgentUpdateRequest(
    val name: String? = null,
    val description: String? = null,
    @SerialName("avatar_file_id") val avatarFileId: String? = null,
    @SerialName("system_prompt") val systemPrompt: String? = null,
    @SerialName("model_config") val modelConfig: AgentModelConfigDto? = null,
    val greeting: String? = null,
    @SerialName("suggested_questions") val suggestedQuestions: List<String>? = null,
    @SerialName("enabled_tools") val enabledTools: List<String>? = null,
    @SerialName("knowledge_base_ids") val knowledgeBaseIds: List<String>? = null,
    @SerialName("memory_enabled") val memoryEnabled: Boolean? = null,
    @SerialName("memory_scope") val memoryScope: String? = null,
    /**
     * 回复语气 wire 值。契约三态：不传 = 不修改、null = 改回跟随用户偏好。
     * 编辑页是整对象提交，改回「跟随」必须显式携带 null——仓库层用 JsonNull
     * 注入（explicitNulls=false 会把 null 字段整个省略，见 AgentRepositoryImpl）。
     */
    val tone: String? = null,
    /** tone 为 custom 时的语气描述，其余传空串（服务端归一，不报错） */
    @SerialName("tone_custom") val toneCustom: String = "",
    @SerialName("allow_subagent") val allowSubagent: Boolean? = null,
)

/** 克隆智能体请求：name 缺省为「原名称 - 副本」 */
@Serializable
data class AgentCloneRequest(
    val name: String? = null,
)

/**
 * 生成并更换智能体头像的请求（契约 AgentAvatarGenerateRequest）：
 * 只有一段画面描述，构图约束由服务端补齐。prompt 1–500 字，本地先行截断。
 */
@Serializable
data class AgentAvatarGenerateRequest(
    val prompt: String,
)

typealias AgentPage = PageData<AgentDto>

/** 熟悉度的原始指标（契约 AgentFamiliarityMetrics，字段都必返） */
@Serializable
data class AgentFamiliarityMetricsDto(
    @SerialName("memories_own") val memoriesOwn: Long = 0,
    @SerialName("memories_shared") val memoriesShared: Long = 0,
    @SerialName("profile_ready") val profileReady: Boolean = false,
    val conversations: Long = 0,
    val messages: Long = 0,
    @SerialName("first_chatted_at") val firstChattedAt: String? = null,
    @SerialName("last_active_at") val lastActiveAt: String? = null,
)

/**
 * 熟悉度（契约 AgentFamiliarity）。level 与 tips 按字符串接，转枚举在仓库
 * 层做——服务端后续新增枚举值时老版本 App 不至于反序列化整包失败。
 */
@Serializable
data class AgentFamiliarityDto(
    val score: Int = 0,
    val level: String = "stranger",
    val metrics: AgentFamiliarityMetricsDto = AgentFamiliarityMetricsDto(),
    val tips: List<String> = emptyList(),
)
