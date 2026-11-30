package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.KnowledgeBaseApi
import com.poachedegg.agentmate.data.remote.McpServerApi
import com.poachedegg.agentmate.data.remote.ToolApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.PageData
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseDto
import com.poachedegg.agentmate.data.remote.dto.McpServerDto
import com.poachedegg.agentmate.data.remote.dto.McpServerToolDto
import com.poachedegg.agentmate.data.remote.dto.ToolDto
import kotlinx.serialization.json.Json
import javax.inject.Inject
import javax.inject.Singleton

/** 自定义工具勾选项（编辑页展示用，密钥等字段不取） */
data class CustomTool(
    val id: String,
    val displayName: String,
    val description: String,
)

/** MCP 服务器及其最近一次发现到的工具（勾选按服务器分组展示） */
data class McpServer(
    val id: String,
    val name: String,
    val tools: List<McpServerTool>,
)

/** 一台 MCP 服务器上发现到的一个工具 */
data class McpServerTool(
    val name: String,
    val description: String?,
)

/** 可挂载的知识库（scope=all 已由服务端过滤成自己的 + shared） */
data class KnowledgeBase(
    val id: String,
    val name: String,
)

/** 智能体能力清单仓库：编辑页三个勾选列表（自定义工具 / MCP / 知识库）的数据来源 */
interface AgentCapabilityRepository {

    /** 当前用户的自定义工具，全部取回（分页拉满） */
    suspend fun listCustomTools(): Result<List<CustomTool>>

    /** 当前用户的 MCP 服务器及各自已发现的工具，全部取回（分页拉满） */
    suspend fun listMcpServers(): Result<List<McpServer>>

    /** 当前用户可挂载的知识库（自己的 + shared），全部取回（分页拉满） */
    suspend fun listKnowledgeBases(): Result<List<KnowledgeBase>>
}

@Singleton
class AgentCapabilityRepositoryImpl @Inject constructor(
    private val toolApi: ToolApi,
    private val mcpServerApi: McpServerApi,
    private val knowledgeBaseApi: KnowledgeBaseApi,
    private val json: Json,
) : AgentCapabilityRepository {

    override suspend fun listCustomTools(): Result<List<CustomTool>> = runCatching {
        fetchAllPages { page -> toolApi.listTools(page = page, pageSize = PAGE_SIZE_MAX) }
            .map { it.toDomain() }
    }

    override suspend fun listMcpServers(): Result<List<McpServer>> = runCatching {
        fetchAllPages { page -> mcpServerApi.listMcpServers(page = page, pageSize = PAGE_SIZE_MAX) }
            .map { it.toDomain() }
    }

    override suspend fun listKnowledgeBases(): Result<List<KnowledgeBase>> = runCatching {
        fetchAllPages { page ->
            knowledgeBaseApi.listKnowledgeBases(page = page, pageSize = PAGE_SIZE_MAX)
        }.map { it.toDomain() }
    }

    /** 按 total 续页取全：只取第 1 页会漏掉分页后面的条目；空页兜底防死循环 */
    private suspend fun <T : Any> fetchAllPages(
        call: suspend (page: Int) -> ApiEnvelope<PageData<T>>,
    ): List<T> {
        val all = mutableListOf<T>()
        var page = FIRST_PAGE
        while (true) {
            val data = unwrap(json) { call(page) }
            all += data.list
            if (all.size >= data.total || data.list.isEmpty()) break
            page += 1
        }
        return all
    }

    private fun ToolDto.toDomain() = CustomTool(
        id = id,
        displayName = displayName,
        description = description,
    )

    private fun McpServerDto.toDomain() = McpServer(
        id = id,
        name = name,
        tools = tools.map { it.toDomain() },
    )

    private fun McpServerToolDto.toDomain() = McpServerTool(
        name = name,
        description = description,
    )

    private fun KnowledgeBaseDto.toDomain() = KnowledgeBase(
        id = id,
        name = name,
    )

    private companion object {
        const val FIRST_PAGE = 1
        const val PAGE_SIZE_MAX = 100
    }
}
