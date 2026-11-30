package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AgentAvatarGenerateRequest
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import kotlinx.serialization.json.JsonObject
import retrofit2.http.Body
import retrofit2.http.POST
import retrofit2.http.Path

/**
 * 生成头像接口（契约 agents/{id}/avatar/generate）。独立成接口是为了走派生的
 * 90 秒读超时客户端——服务端同步等待约 50 秒，60 秒的业务客户端会在服务端
 * 正常等待时把请求掐断。
 *
 * data 按 HTTP 状态二选一：200 是更新后的智能体（AgentDto 形状），202 是
 * {job_id, status:"pending"}——两者都是 JSON 对象，这里收成 JsonObject，
 * 由仓库层按形状判别后解析。
 */
interface AgentAvatarApi {

    @POST("agents/{agentId}/avatar/generate")
    suspend fun generateAvatar(
        @Path("agentId") agentId: String,
        @Body body: AgentAvatarGenerateRequest,
    ): ApiEnvelope<JsonObject>
}
