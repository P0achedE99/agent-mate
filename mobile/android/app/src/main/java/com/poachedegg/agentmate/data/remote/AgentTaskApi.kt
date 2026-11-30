package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentTaskActionRequest
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateRequest
import com.poachedegg.agentmate.data.remote.dto.AgentTaskDetailDto
import com.poachedegg.agentmate.data.remote.dto.AgentTaskListDto
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/**
 * 自主任务接口（契约 agent-task 组）：下达目标（异步执行）、列表 / 详情 /
 * 步骤、暂停（排队中直接置 paused；运行中置「请求暂停」标记，执行侧轮间
 * 收口）、恢复（可附指示并放宽轮数 / 费用上限）、取消、删除（仅终态）。
 * 业务码：14100 参数、14101 不允许派发、14102 / 14105 并发或每日上限（429）、
 * 14104 当前状态不允许该操作。
 */
interface AgentTaskApi {

    @GET("agent-tasks")
    suspend fun listAgentTasks(
        @Query("status") status: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<AgentTaskListDto>

    @POST("agent-tasks")
    suspend fun createAgentTask(@Body body: AgentTaskCreateRequest): ApiEnvelope<AgentTaskDetailDto>

    @GET("agent-tasks/{agentTaskId}")
    suspend fun getAgentTask(@Path("agentTaskId") agentTaskId: String): ApiEnvelope<AgentTaskDetailDto>

    /** 只允许删终态任务；非终态 409/14104，204 无响应体（Response<Unit> 接空响应体） */
    @DELETE("agent-tasks/{agentTaskId}")
    suspend fun deleteAgentTask(@Path("agentTaskId") agentTaskId: String): retrofit2.Response<Unit>

    @GET("agent-tasks/{agentTaskId}/steps")
    suspend fun listAgentTaskSteps(
        @Path("agentTaskId") agentTaskId: String,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<com.poachedegg.agentmate.data.remote.dto.AgentTaskStepListDto>

    @POST("agent-tasks/{agentTaskId}/pause")
    suspend fun pauseAgentTask(
        @Path("agentTaskId") agentTaskId: String,
        @Body body: AgentTaskActionRequest,
    ): ApiEnvelope<AgentTaskDetailDto>

    @POST("agent-tasks/{agentTaskId}/resume")
    suspend fun resumeAgentTask(
        @Path("agentTaskId") agentTaskId: String,
        @Body body: AgentTaskActionRequest,
    ): ApiEnvelope<AgentTaskDetailDto>

    @POST("agent-tasks/{agentTaskId}/cancel")
    suspend fun cancelAgentTask(@Path("agentTaskId") agentTaskId: String): ApiEnvelope<AgentTaskDetailDto>
}
