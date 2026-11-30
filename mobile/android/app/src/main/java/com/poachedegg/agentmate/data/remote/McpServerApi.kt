package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.McpServerDto
import com.poachedegg.agentmate.data.remote.dto.PageData
import retrofit2.http.GET
import retrofit2.http.Query

/** MCP 服务器接口：编辑页按服务器分组勾选「mcp:<服务器ID>:<工具名>」引用时的清单来源 */
interface McpServerApi {

    @GET("mcp-servers")
    suspend fun listMcpServers(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<PageData<McpServerDto>>
}
