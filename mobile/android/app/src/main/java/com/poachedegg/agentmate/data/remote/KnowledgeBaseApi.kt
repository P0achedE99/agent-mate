package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateRequest
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseDto
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseListDto
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunkListDto
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentCreateRequest
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentDto
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentListDto
import com.poachedegg.agentmate.data.remote.dto.PageData
import retrofit2.Response
import retrofit2.http.Body
import retrofit2.http.DELETE
import retrofit2.http.GET
import retrofit2.http.POST
import retrofit2.http.Path
import retrofit2.http.Query

/**
 * 知识库接口（契约 knowledge 组，规划书 N14）。智能体挂载用的列表也在本
 * 接口：scope=all 由服务端过滤成「自己的 + shared」，与挂载规则一致，
 * 客户端不再自行判断可见性。
 */
interface KnowledgeBaseApi {

    @GET("knowledge-bases")
    suspend fun listKnowledgeBases(
        @Query("scope") scope: String = "all",
        @Query("q") search: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<PageData<KnowledgeBaseDto>>

    @POST("knowledge-bases")
    suspend fun createKnowledgeBase(@Body body: KnowledgeBaseCreateRequest): ApiEnvelope<KnowledgeBaseDto>

    @GET("knowledge-bases/{kbId}")
    suspend fun getKnowledgeBase(@Path("kbId") kbId: String): ApiEnvelope<KnowledgeBaseDto>

    /**
     * 删除知识库：204 无响应体；仍被智能体挂载且未带 cascade 时 409，
     * 错误包 data.agent_count 是挂载它的智能体数
     */
    @DELETE("knowledge-bases/{kbId}")
    suspend fun deleteKnowledgeBase(
        @Path("kbId") kbId: String,
        @Query("cascade") cascade: Boolean? = null,
    ): Response<Unit>

    @GET("knowledge-bases/{kbId}/documents")
    suspend fun listDocuments(
        @Path("kbId") kbId: String,
        @Query("status") status: String? = null,
        @Query("q") search: String? = null,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<KnowledgeDocumentListDto>

    /** 上传文档（文件先经 POST /files 以 purpose=document 上传）：202 返回 pending 文档 */
    @POST("knowledge-bases/{kbId}/documents")
    suspend fun createDocument(
        @Path("kbId") kbId: String,
        @Body body: KnowledgeDocumentCreateRequest,
    ): ApiEnvelope<KnowledgeDocumentDto>

    @GET("knowledge-bases/{kbId}/documents/{docId}")
    suspend fun getDocument(
        @Path("kbId") kbId: String,
        @Path("docId") docId: String,
    ): ApiEnvelope<KnowledgeDocumentDto>

    /** 删除文档：204 无响应体；409/12102 处理中不允许删 */
    @DELETE("knowledge-bases/{kbId}/documents/{docId}")
    suspend fun deleteDocument(
        @Path("kbId") kbId: String,
        @Path("docId") docId: String,
    ): Response<Unit>

    /** 文档分块列表，按 chunk_index 升序 */
    @GET("knowledge-bases/{kbId}/documents/{docId}/chunks")
    suspend fun listChunks(
        @Path("kbId") kbId: String,
        @Path("docId") docId: String,
        @Query("page") page: Int,
        @Query("page_size") pageSize: Int,
    ): ApiEnvelope<KnowledgeChunkListDto>
}
