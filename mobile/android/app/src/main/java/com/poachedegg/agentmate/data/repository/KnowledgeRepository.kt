package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.KnowledgeBaseApi
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateRequest
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBasePage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunkPage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentCreateRequest
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentPage
import com.poachedegg.agentmate.data.remote.dto.toDomain
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.RequestBody.Companion.toRequestBody
import retrofit2.Response
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 知识库仓库（规划书 N14）：知识库的分页列表 / 新建 / 详情 / 删除（可级联
 * 取消智能体挂载）、文档分页列表、文件上传（POST /files，purpose=document）
 * 与加入知识库、文档详情与删除、分块分页。处理进度靠客户端轮询文档列表
 * （网站端走同步通道推送，手机首版不订阅）。
 */
interface KnowledgeRepository {

    suspend fun list(page: Int, pageSize: Int): Result<KnowledgeBasePage>

    suspend fun create(input: KnowledgeBaseCreateInput): Result<KnowledgeBase>

    suspend fun get(kbId: String): Result<KnowledgeBase>

    /**
     * 删除知识库；[cascade] 为 true 时先从挂载它的智能体上取消挂载再删。
     * 仍被挂载且未带 cascade 时失败（ApiException，data.agent_count 是挂载数）。
     */
    suspend fun delete(kbId: String, cascade: Boolean): Result<Unit>

    suspend fun listDocuments(kbId: String, page: Int, pageSize: Int): Result<KnowledgeDocumentPage>

    /** 上传源文件（purpose=document），返回文件 ID；类型与大小上限由服务端校验 */
    suspend fun uploadFile(bytes: ByteArray, fileName: String, mimeType: String): Result<String>

    /** 把已上传的文件加入知识库，返回 status 为 pending 的文档（202） */
    suspend fun addDocument(kbId: String, fileId: String, title: String?): Result<KnowledgeDocument>

    suspend fun getDocument(kbId: String, docId: String): Result<KnowledgeDocument>

    /** 删除文档；处理中的文档失败（ApiException 409/12102） */
    suspend fun deleteDocument(kbId: String, docId: String): Result<Unit>

    suspend fun listChunks(kbId: String, docId: String, page: Int, pageSize: Int): Result<KnowledgeChunkPage>
}

@Singleton
class KnowledgeRepositoryImpl @Inject constructor(
    private val knowledgeBaseApi: KnowledgeBaseApi,
    private val fileApi: com.poachedegg.agentmate.data.remote.FileApi,
    private val json: kotlinx.serialization.json.Json,
) : KnowledgeRepository {

    override suspend fun list(page: Int, pageSize: Int): Result<KnowledgeBasePage> = runCatching {
        unwrap(json) {
            knowledgeBaseApi.listKnowledgeBases(page = page, pageSize = pageSize)
        }.toDomain()
    }

    override suspend fun create(input: KnowledgeBaseCreateInput): Result<KnowledgeBase> = runCatching {
        unwrap(json) {
            knowledgeBaseApi.createKnowledgeBase(
                KnowledgeBaseCreateRequest(
                    name = input.name,
                    description = input.description.takeIf { it.isNotEmpty() },
                    visibility = if (input.shared) "shared" else null,
                ),
            )
        }.toDomain()
    }

    override suspend fun get(kbId: String): Result<KnowledgeBase> = runCatching {
        unwrap(json) { knowledgeBaseApi.getKnowledgeBase(kbId) }.toDomain()
    }

    override suspend fun delete(kbId: String, cascade: Boolean): Result<Unit> = runCatching {
        // 删除返回 204 无响应体，不走统一响应包的解包
        val response = knowledgeBaseApi.deleteKnowledgeBase(kbId, cascade = if (cascade) true else null)
        if (!response.isSuccessful) {
            throw deleteError(response)
        }
        Unit
    }

    override suspend fun listDocuments(
        kbId: String,
        page: Int,
        pageSize: Int,
    ): Result<KnowledgeDocumentPage> = runCatching {
        unwrap(json) {
            knowledgeBaseApi.listDocuments(kbId = kbId, page = page, pageSize = pageSize)
        }.toDomain()
    }

    override suspend fun uploadFile(
        bytes: ByteArray,
        fileName: String,
        mimeType: String,
    ): Result<String> = runCatching {
        val part = MultipartBody.Part.createFormData(
            "file",
            fileName,
            bytes.toRequestBody(mimeType.toMediaType()),
        )
        val purpose = "document".toRequestBody("text/plain".toMediaType())
        unwrap(json) { fileApi.uploadFile(part, purpose) }.id
    }

    override suspend fun addDocument(
        kbId: String,
        fileId: String,
        title: String?,
    ): Result<KnowledgeDocument> = runCatching {
        unwrap(json) {
            knowledgeBaseApi.createDocument(
                kbId = kbId,
                body = KnowledgeDocumentCreateRequest(fileId = fileId, title = title),
            )
        }.toDomain()
    }

    override suspend fun getDocument(kbId: String, docId: String): Result<KnowledgeDocument> = runCatching {
        unwrap(json) { knowledgeBaseApi.getDocument(kbId, docId) }.toDomain()
    }

    override suspend fun deleteDocument(kbId: String, docId: String): Result<Unit> = runCatching {
        val response = knowledgeBaseApi.deleteDocument(kbId, docId)
        if (!response.isSuccessful) {
            throw deleteError(response)
        }
        Unit
    }

    override suspend fun listChunks(
        kbId: String,
        docId: String,
        page: Int,
        pageSize: Int,
    ): Result<KnowledgeChunkPage> = runCatching {
        unwrap(json) {
            knowledgeBaseApi.listChunks(kbId = kbId, docId = docId, page = page, pageSize = pageSize)
        }.toDomain()
    }

    /** 204/非 2xx 的删除错误：错误体仍是统一错误包的形状，解析出中文说明与 data */
    private fun deleteError(response: Response<Unit>): ApiException {
        val parsed = runCatching {
            val text = response.errorBody()?.string()
            if (text.isNullOrBlank()) null else json.decodeFromString<ErrorEnvelope>(text)
        }.getOrNull()
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }
}
