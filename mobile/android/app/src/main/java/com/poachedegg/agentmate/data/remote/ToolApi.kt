package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.PageData
import com.poachedegg.agentmate.data.remote.dto.ToolDto
import retrofit2.http.GET
import retrofit2.http.Query

/** 自定义工具接口：智能体编辑页勾选「custom:<工具ID>」引用时的清单来源 */
interface ToolApi {

    @GET("tools")
    suspend fun listTools(
        @Query("q") q: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<PageData<ToolDto>>
}
