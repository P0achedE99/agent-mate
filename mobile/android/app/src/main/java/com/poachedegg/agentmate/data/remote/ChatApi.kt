package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.BatchDeleteConversationsRequest
import com.poachedegg.agentmate.data.remote.dto.BatchDeleteResultDto
import com.poachedegg.agentmate.data.remote.dto.ConversationCreateRequest
import com.poachedegg.agentmate.data.remote.dto.ConversationDto
import com.poachedegg.agentmate.data.remote.dto.ConversationUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.ConversationUsageSummaryDto
import com.poachedegg.agentmate.data.remote.dto.FolderCreateRequest
import com.poachedegg.agentmate.data.remote.dto.FolderDto
import com.poachedegg.agentmate.data.remote.dto.FolderListData
import com.poachedegg.agentmate.data.remote.dto.FolderUpdateRequest
import com.poachedegg.agentmate.data.remote.dto.MessageFeedbackRequest
import com.poachedegg.agentmate.data.remote.dto.MessagePageDto
import com.poachedegg.agentmate.data.remote.dto.PageData
import com.poachedegg.agentmate.data.remote.dto.SendMessageRequest
import com.poachedegg.agentmate.data.remote.dto.StopGenerationRequest
import com.poachedegg.agentmate.data.remote.dto.ToolCallConfirmRequest
import kotlinx.serialization.json.JsonObject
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

/** 会话与消息的 JSON 接口；流式接口（发送/重新生成/同步通道）走 SseClient */
interface ChatApi {

    @GET("conversations")
    suspend fun listConversations(
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
        @Query("search") search: String? = null,
        @Query("pinned") pinned: Boolean? = null,
        @Query("archived") archived: Boolean? = null,
        @Query("folder_id") folderId: String? = null,
    ): ApiEnvelope<PageData<ConversationDto>>

    @POST("conversations")
    suspend fun createConversation(@Body body: ConversationCreateRequest): ApiEnvelope<ConversationDto>

    @GET("conversations/{conversationId}")
    suspend fun getConversation(@Path("conversationId") conversationId: String): ApiEnvelope<ConversationDto>

    /** 取或建主对话（T1 主对话）：尚不存在时创建并返回，始终 200 */
    @GET("conversations/main")
    suspend fun getMainConversation(): ApiEnvelope<ConversationDto>

    /** 会话费用汇总（usage-billing）：实时聚合本地用量，cost 为十进制字符串或 null */
    @GET("usage/conversations/{conversationId}/summary")
    suspend fun getUsageSummary(
        @Path("conversationId") conversationId: String,
    ): ApiEnvelope<ConversationUsageSummaryDto>

    @PATCH("conversations/{conversationId}")
    suspend fun updateConversation(
        @Path("conversationId") conversationId: String,
        @Body body: ConversationUpdateRequest,
    ): ApiEnvelope<ConversationDto>

    /** folder_id 显式传 null（移出文件夹）时用手工 JSON，绕过 explicitNulls=false 的省略 */
    @PATCH("conversations/{conversationId}")
    suspend fun updateConversationRaw(
        @Path("conversationId") conversationId: String,
        @Body body: JsonObject,
    ): ApiEnvelope<ConversationDto>

    @DELETE("conversations/{conversationId}")
    suspend fun deleteConversation(@Path("conversationId") conversationId: String): ApiEnvelope<Unit?>

    /** E2：批量删除会话（1 到 50 个） */
    @POST("conversations/batch-delete")
    suspend fun batchDeleteConversations(@Body body: BatchDeleteConversationsRequest): ApiEnvelope<BatchDeleteResultDto>

    /** E3：文件夹列表（不分页，创建时间正序） */
    @GET("folders")
    suspend fun listFolders(): ApiEnvelope<FolderListData>

    @POST("folders")
    suspend fun createFolder(@Body body: FolderCreateRequest): ApiEnvelope<FolderDto>

    @PATCH("folders/{folderId}")
    suspend fun updateFolder(@Path("folderId") folderId: String, @Body body: FolderUpdateRequest): ApiEnvelope<FolderDto>

    @DELETE("folders/{folderId}")
    suspend fun deleteFolder(@Path("folderId") folderId: String): ApiEnvelope<Unit?>

    @GET("conversations/{conversationId}/messages")
    suspend fun listMessages(
        @Path("conversationId") conversationId: String,
        @Query("before_id") beforeId: String? = null,
        @Query("limit") limit: Int? = null,
    ): ApiEnvelope<MessagePageDto>

    /**
     * 运行轨迹（调试模式）：返回这条助手消息一次生成的过程记录。
     * 调试模式当前关闭、生成时未记录、消息不存在 / 非本人一律 404（业务码
     * 10004），调用方统一按「这条消息没有运行轨迹」呈现，不区分具体原因。
     */
    @GET("conversations/{conversationId}/messages/{messageId}/trace")
    suspend fun getMessageTrace(
        @Path("conversationId") conversationId: String,
        @Path("messageId") messageId: String,
    ): ApiEnvelope<com.poachedegg.agentmate.data.remote.dto.MessageTraceDto>

    /**
     * 导出会话为 Word（契约 conversations 组）：响应是 .docx 字节流而非统一
     * 响应包，文件名在 Content-Disposition（ASCII filename + RFC 5987 的
     * filename*）。@Streaming 必不可少：没有它 Retrofit 会把整个文件读进内存
     * 才返回，大文件（上限 64 MB）必须流式落盘。
     */
    @Streaming
    @GET("conversations/{conversationId}/export")
    suspend fun exportConversation(
        @Path("conversationId") conversationId: String,
        @Query("format") format: String = "docx",
    ): Response<ResponseBody>

    @POST("conversations/{conversationId}/stop")
    suspend fun stopGeneration(
        @Path("conversationId") conversationId: String,
        @Body body: StopGenerationRequest,
    ): ApiEnvelope<Unit?>

    /**
     * F6：回答敏感操作确认。204 无响应体（成功没有响应包），所以用原始
     * ResponseBody 让 Retrofit 走内建转换；错误状态（409 已回答过 / 404 已失效）
     * 由仓库层按统一错误包解析成 ApiException。
     */
    @POST("conversations/{conversationId}/tool-calls/{callId}/confirm")
    suspend fun confirmToolCall(
        @Path("conversationId") conversationId: String,
        @Path("callId") callId: String,
        @Body body: ToolCallConfirmRequest,
    ): Response<ResponseBody>

    @PUT("messages/{messageId}/feedback")
    suspend fun rateMessage(
        @Path("messageId") messageId: String,
        @Body body: MessageFeedbackRequest,
    ): ApiEnvelope<Unit?>

    /** E1：删除消息及其全部后代 */
    @DELETE("messages/{messageId}")
    suspend fun deleteMessage(@Path("messageId") messageId: String): ApiEnvelope<Unit?>
}
