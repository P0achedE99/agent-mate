package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentCloneRequest
import com.poachedegg.agentmate.data.remote.dto.AgentCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentDto
import com.poachedegg.agentmate.data.remote.dto.AgentFamiliarityDto
import com.poachedegg.agentmate.data.remote.dto.AgentPage
import com.poachedegg.agentmate.data.remote.dto.AgentUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import kotlinx.serialization.json.JsonObject
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/** 智能体接口：列表、详情、新建、修改、删除、克隆、熟悉度 */
interface AgentApi {

    @GET("agents")
    suspend fun listAgents(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<AgentPage>

    @GET("agents/{agentId}")
    suspend fun getAgent(@Path("agentId") agentId: String): ApiEnvelope<AgentDto>

    /** 查看智能体对当前用户的熟悉度（内置智能体也可查） */
    @GET("agents/{agentId}/familiarity")
    suspend fun getFamiliarity(@Path("agentId") agentId: String): ApiEnvelope<AgentFamiliarityDto>

    @POST("agents")
    suspend fun createAgent(@Body body: AgentCreateRequest): ApiEnvelope<AgentDto>

    @PATCH("agents/{agentId}")
    suspend fun updateAgent(
        @Path("agentId") agentId: String,
        @Body body: AgentUpdateRequest,
    ): ApiEnvelope<AgentDto>

    /** 清除头像需要显式携带 avatar_file_id=null，explicitNulls=false 会省略，故走手工 JSON */
    @PATCH("agents/{agentId}")
    suspend fun updateAgentRaw(
        @Path("agentId") agentId: String,
        @Body body: JsonObject,
    ): ApiEnvelope<AgentDto>

    @DELETE("agents/{agentId}")
    suspend fun deleteAgent(
        @Path("agentId") agentId: String,
        @Query("force") force: Boolean? = null,
    ): ApiEnvelope<Unit?>

    @POST("agents/{agentId}/clone")
    suspend fun cloneAgent(
        @Path("agentId") agentId: String,
        @Body body: AgentCloneRequest,
    ): ApiEnvelope<AgentDto>
}
