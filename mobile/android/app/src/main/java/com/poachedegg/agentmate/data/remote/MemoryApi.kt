package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.MemoryClearResultDto
import com.poachedegg.agentmate.data.remote.dto.MemoryCreateRequest
import com.poachedegg.agentmate.data.remote.dto.MemoryListDto
import com.poachedegg.agentmate.data.remote.dto.MemorySettingsDto
import com.poachedegg.agentmate.data.remote.dto.MemorySettingsUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.MemorySourceDto
import com.poachedegg.agentmate.data.remote.dto.MemoryDto
import com.poachedegg.agentmate.data.remote.dto.MemoryUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.UserProfileDto
import com.poachedegg.agentmate.data.remote.dto.UserProfileRegenerateRequest
import com.poachedegg.agentmate.data.remote.dto.UserProfileUpdateRequest
import okhttp3.ResponseBody
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.PATCH
import retrofit2.http.POST
import retrofit2.http.PUT
import retrofit2.http.Path
import retrofit2.http.Query
import retrofit2.http.Streaming

/**
 * 长期记忆接口（契约 memory 组）。导出接口的响应不是统一响应包而是 JSON 文件，
 * 用 @Streaming 的 ResponseBody 原样取回，由仓库层落盘。
 */
interface MemoryApi {

    @GET("memories")
    suspend fun listMemories(
        @Query("type") type: String? = null,
        @Query("status") status: String? = null,
        @Query("q") q: String? = null,
        @Query("pinned") pinned: Boolean? = null,
        /** 记忆池过滤（T1 记忆池）：不传为全局池，传自建智能体 ID 为其独立池 */
        @Query("agent_id") agentId: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<MemoryListDto>

    @POST("memories")
    suspend fun createMemory(@Body body: MemoryCreateRequest): ApiEnvelope<MemoryDto>

    @PATCH("memories/{memoryId}")
    suspend fun updateMemory(
        @Path("memoryId") memoryId: String,
        @Body body: MemoryUpdateRequest,
    ): ApiEnvelope<MemoryDto>

    @DELETE("memories/{memoryId}")
    suspend fun deleteMemory(@Path("memoryId") memoryId: String): ApiEnvelope<Unit?>

    @POST("memories/clear")
    suspend fun clearMemories(): ApiEnvelope<MemoryClearResultDto>

    /** 导出生效中的记忆：JSON 文件下载（Content-Disposition 附件），非统一响应包 */
    @Streaming
    @GET("memories/export")
    suspend fun exportMemories(): Response<ResponseBody>

    @GET("memories/{memoryId}/source")
    suspend fun getMemorySource(@Path("memoryId") memoryId: String): ApiEnvelope<MemorySourceDto>

    @GET("memory/settings")
    suspend fun getMemorySettings(): ApiEnvelope<MemorySettingsDto>

    @PUT("memory/settings")
    suspend fun updateMemorySettings(
        @Body body: MemorySettingsUpdateRequest,
    ): ApiEnvelope<MemorySettingsDto>

    /** 用户画像（T1）：Markdown 纯文本，尚未生成时 content 为空串 */
    @GET("memory/profile")
    suspend fun getProfile(): ApiEnvelope<UserProfileDto>

    /** 手动修正画像：source 置为 manual，每日整理不再覆盖 */
    @PUT("memory/profile")
    suspend fun updateProfile(@Body body: UserProfileUpdateRequest): ApiEnvelope<UserProfileDto>

    /** 立即重新生成画像；source=manual 时需 force=true，否则 409/11606 */
    @POST("memory/profile/regenerate")
    suspend fun regenerateProfile(@Body body: UserProfileRegenerateRequest): ApiEnvelope<UserProfileDto>
}
