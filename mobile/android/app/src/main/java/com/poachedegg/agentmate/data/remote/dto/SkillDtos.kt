package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/** 技能包：用户用 Markdown 写的一份说明，可挂载到自建智能体上 */
@Serializable
data class SkillDto(
    val id: String,
    /** 名称 1-60 字；对话运行时按它读取正文 */
    val name: String,
    /** 一句话描述 ≤200 字 */
    val description: String,
    /** Markdown 正文，1-20000 字 */
    val content: String,
    /** 触发词数组（最多 20 个、每个 ≤30 字） */
    val triggers: List<String> = emptyList(),
    /** 停用后不参与匹配与索引，也不能新挂载 */
    val enabled: Boolean,
    /** false 表示创建时元数据走了回退（描述取正文首段、触发词为空） */
    @SerialName("metadata_generated") val metadataGenerated: Boolean,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 创建技能包请求：name 与 content 必填；description / triggers 省略时服务端自动生成一次 */
@Serializable
data class SkillCreateRequest(
    val name: String,
    val content: String,
    val description: String? = null,
    val triggers: List<String>? = null,
)

/**
 * 修改技能包请求（整份更新）：name 与 content 必填；
 * description / triggers / enabled 未出现时保持原值。
 */
@Serializable
data class SkillUpdateRequest(
    val name: String,
    val content: String,
    val description: String? = null,
    val triggers: List<String>? = null,
    val enabled: Boolean? = null,
)

/** 智能体的技能包挂载清单（GET 响应与 PUT 请求体同形；整体替换语义） */
@Serializable
data class AgentSkillsMountDto(
    @SerialName("skill_ids") val skillIds: List<String> = emptyList(),
)

typealias SkillPage = PageData<SkillDto>
