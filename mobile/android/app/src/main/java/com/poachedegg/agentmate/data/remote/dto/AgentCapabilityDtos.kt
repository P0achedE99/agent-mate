package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 智能体能力勾选相关的传输对象：自定义工具、MCP 服务器（含已发现的工具）。
 * 知识库的 DTO 在 KnowledgeDtos.kt（完整字段），这里只消费 id / name。
 */
@Serializable
data class ToolDto(
    val id: String,
    /** 显示名（name 是给模型看的标识符，界面展示用 display_name） */
    @SerialName("display_name") val displayName: String,
    val description: String = "",
)

/** MCP 服务器最近一次发现到的一个工具 */
@Serializable
data class McpServerToolDto(
    val name: String,
    val description: String? = null,
)

@Serializable
data class McpServerDto(
    val id: String,
    val name: String,
    val tools: List<McpServerToolDto> = emptyList(),
)

