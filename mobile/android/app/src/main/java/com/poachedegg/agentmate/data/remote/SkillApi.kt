package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentSkillsMountDto
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.SkillCreateRequest
import com.poachedegg.agentmate.data.remote.dto.SkillDto
import com.poachedegg.agentmate.data.remote.dto.SkillPage
import com.poachedegg.agentmate.data.remote.dto.SkillUpdateRequest
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.POST
import retrofit2.http.PUT
import retrofit2.http.Path
import retrofit2.http.Query

/** 技能包接口：列表（分页、关键词过滤）、创建、详情、整份更新、删除、智能体挂载清单 */
interface SkillApi {

    @GET("skills")
    suspend fun listSkills(
        @Query("q") q: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<SkillPage>

    @POST("skills")
    suspend fun createSkill(@Body body: SkillCreateRequest): ApiEnvelope<SkillDto>

    @GET("skills/{skillId}")
    suspend fun getSkill(@Path("skillId") skillId: String): ApiEnvelope<SkillDto>

    @PUT("skills/{skillId}")
    suspend fun updateSkill(
        @Path("skillId") skillId: String,
        @Body body: SkillUpdateRequest,
    ): ApiEnvelope<SkillDto>

    /** 删除成功契约是 204 无响应体：用 Response<Unit> 接（声明 ApiEnvelope 会在空响应体上抛错） */
    @DELETE("skills/{skillId}")
    suspend fun deleteSkill(@Path("skillId") skillId: String): Response<Unit>

    /** 查看智能体当前挂载的技能包 ID 清单（按挂载顺序）；内置智能体 404 */
    @GET("agents/{agentId}/skills")
    suspend fun listAgentSkills(@Path("agentId") agentId: String): ApiEnvelope<AgentSkillsMountDto>

    /** 整体替换智能体的挂载清单，返回替换后的清单（按挂载顺序） */
    @PUT("agents/{agentId}/skills")
    suspend fun replaceAgentSkills(
        @Path("agentId") agentId: String,
        @Body body: AgentSkillsMountDto,
    ): ApiEnvelope<AgentSkillsMountDto>
}
