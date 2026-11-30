package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 知识库（契约 knowledge 组，规划书 N14）的传输对象，字段与
 * server/api/openapi.yaml 一一对应。status / stage / visibility / kind 以
 * 字符串承载，换算到领域枚举集中在本文件。领域模型也放在本文件
 * （与自动化 AutomationDtos.kt 同一套安排）。
 */

/** 知识库内各处理状态的文档数（契约必填四键，防御性给默认值） */
@Serializable
data class KnowledgeDocumentStatusCountsDto(
    val pending: Int = 0,
    val processing: Int = 0,
    val ready: Int = 0,
    val failed: Int = 0,
)

/**
 * 一个知识库。除 id / name 外全部给默认值：智能体能力清单只取 id / name
 * （同一 DTO 复用），其余字段按需读取；未知字段靠 ignoreUnknownKeys 忽略。
 */
@Serializable
data class KnowledgeBaseDto(
    val id: String,
    val name: String,
    val description: String = "",
    val visibility: String = "private",
    @SerialName("is_owner") val isOwner: Boolean = true,
    val rerank: Boolean = true,
    @SerialName("document_count") val documentCount: Int = 0,
    @SerialName("chunk_count") val chunkCount: Int = 0,
    @SerialName("document_status_counts") val documentStatusCounts: KnowledgeDocumentStatusCountsDto =
        KnowledgeDocumentStatusCountsDto(),
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("updated_at") val updatedAt: String = "",
)

/** 知识库分页数据 */
@Serializable
data class KnowledgeBaseListDto(
    val list: List<KnowledgeBaseDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 新建知识库请求体（手机首版不指定向量渠道与分块配置，缺省由服务端取默认） */
@Serializable
data class KnowledgeBaseCreateRequest(
    val name: String,
    val description: String? = null,
    val visibility: String? = null,
)

/** 一个知识库文档 */
@Serializable
data class KnowledgeDocumentDto(
    val id: String,
    @SerialName("knowledge_base_id") val knowledgeBaseId: String,
    val title: String,
    @SerialName("source_type") val sourceType: String,
    @SerialName("source_url") val sourceUrl: String? = null,
    @SerialName("file_id") val fileId: String? = null,
    val filename: String,
    @SerialName("content_type") val contentType: String = "",
    @SerialName("size_bytes") val sizeBytes: Long = 0,
    val kind: String,
    val status: String,
    val stage: String? = null,
    val progress: Int = 0,
    @SerialName("error_code") val errorCode: String? = null,
    @SerialName("error_message") val errorMessage: String? = null,
    @SerialName("ocr_applied") val ocrApplied: Boolean = false,
    @SerialName("page_count") val pageCount: Int = 0,
    @SerialName("chunk_count") val chunkCount: Int = 0,
    @SerialName("token_count") val tokenCount: Long = 0,
    @SerialName("char_count") val charCount: Long = 0,
    val attempts: Int = 0,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    @SerialName("processed_at") val processedAt: String? = null,
)

/** 文档分页数据 */
@Serializable
data class KnowledgeDocumentListDto(
    val list: List<KnowledgeDocumentDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 上传文档（把已上传的文件加入知识库）请求体 */
@Serializable
data class KnowledgeDocumentCreateRequest(
    @SerialName("file_id") val fileId: String,
    val title: String? = null,
)

/** 一个分块 */
@Serializable
data class KnowledgeChunkDto(
    val id: String,
    @SerialName("knowledge_base_id") val knowledgeBaseId: String,
    @SerialName("document_id") val documentId: String,
    @SerialName("chunk_index") val chunkIndex: Int,
    val content: String,
    val page: Int? = null,
    val section: String? = null,
    @SerialName("token_count") val tokenCount: Long = 0,
)

/** 分块分页数据 */
@Serializable
data class KnowledgeChunkListDto(
    val list: List<KnowledgeChunkDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

// ---- 领域模型 ----

enum class KnowledgeBaseVisibility(val wire: String) {
    PRIVATE("private"),
    SHARED("shared");

    companion object {
        fun fromWire(value: String): KnowledgeBaseVisibility =
            entries.firstOrNull { it.wire == value } ?: PRIVATE
    }
}

enum class KnowledgeDocumentStatus(val wire: String) {
    PENDING("pending"),
    PROCESSING("processing"),
    READY("ready"),
    FAILED("failed");

    companion object {
        fun fromWire(value: String): KnowledgeDocumentStatus =
            entries.firstOrNull { it.wire == value } ?: PENDING
    }
}

/** 处理阶段：只在 processing 期间有值 */
enum class KnowledgeDocumentStage(val wire: String) {
    PARSE("parse"),
    OCR("ocr"),
    CHUNK("chunk"),
    EMBED("embed"),
    INDEX("index");

    companion object {
        fun fromWire(value: String?): KnowledgeDocumentStage? =
            value?.let { v -> entries.firstOrNull { it.wire == v } }
    }
}

enum class KnowledgeDocumentKind(val wire: String) {
    PDF("pdf"),
    DOCX("docx"),
    XLSX("xlsx"),
    PPTX("pptx"),
    TXT("txt"),
    MD("md"),
    HTML("html"),
    CSV("csv"),
    URL("url");

    companion object {
        fun fromWire(value: String): KnowledgeDocumentKind =
            entries.firstOrNull { it.wire == value } ?: TXT
    }
}

enum class KnowledgeDocumentSource(val wire: String) {
    UPLOAD("upload"),
    URL("url");

    companion object {
        fun fromWire(value: String): KnowledgeDocumentSource =
            entries.firstOrNull { it.wire == value } ?: UPLOAD
    }
}

/** 一个知识库（时间均为带时区 ISO-8601 原文，展示时换算本地时区） */
data class KnowledgeBase(
    val id: String,
    val name: String,
    val description: String,
    val visibility: KnowledgeBaseVisibility,
    val isOwner: Boolean,
    val rerank: Boolean,
    val documentCount: Int,
    val chunkCount: Int,
    val statusCounts: KnowledgeDocumentStatusCounts,
    val updatedAt: String,
)

/** 知识库内各处理状态的文档数（领域侧） */
data class KnowledgeDocumentStatusCounts(
    val pending: Int = 0,
    val processing: Int = 0,
    val ready: Int = 0,
    val failed: Int = 0,
) {
    val processingTotal: Int get() = pending + processing
}

/** 一个知识库文档 */
data class KnowledgeDocument(
    val id: String,
    val knowledgeBaseId: String,
    val title: String,
    val source: KnowledgeDocumentSource,
    val sourceUrl: String?,
    val filename: String,
    val contentType: String,
    val sizeBytes: Long,
    val kind: KnowledgeDocumentKind,
    val status: KnowledgeDocumentStatus,
    val stage: KnowledgeDocumentStage?,
    val progress: Int,
    val errorMessage: String?,
    val ocrApplied: Boolean,
    val pageCount: Int,
    val chunkCount: Int,
    val tokenCount: Long,
    val charCount: Long,
    val attempts: Int,
    val createdAt: String,
    val updatedAt: String,
)

/** 文档分页 */
data class KnowledgeDocumentPage(
    val items: List<KnowledgeDocument>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 一个分块 */
data class KnowledgeChunk(
    val id: String,
    val documentId: String,
    val chunkIndex: Int,
    val content: String,
    val page: Int?,
    val section: String?,
    val tokenCount: Long,
)

/** 分块分页 */
data class KnowledgeChunkPage(
    val items: List<KnowledgeChunk>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 知识库分页 */
data class KnowledgeBasePage(
    val items: List<KnowledgeBase>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 新建知识库的领域入参 */
data class KnowledgeBaseCreateInput(
    val name: String,
    val description: String,
    val shared: Boolean,
)

// ---- DTO → 领域模型换算 ----

fun KnowledgeBaseDto.toDomain() = KnowledgeBase(
    id = id,
    name = name,
    description = description,
    visibility = KnowledgeBaseVisibility.fromWire(visibility),
    isOwner = isOwner,
    rerank = rerank,
    documentCount = documentCount,
    chunkCount = chunkCount,
    statusCounts = KnowledgeDocumentStatusCounts(
        pending = documentStatusCounts.pending,
        processing = documentStatusCounts.processing,
        ready = documentStatusCounts.ready,
        failed = documentStatusCounts.failed,
    ),
    updatedAt = updatedAt,
)

fun KnowledgeBaseListDto.toDomain() = KnowledgeBasePage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

/** 知识库列表接口沿用通用 PageData 包装（字段名 page_size），换算与专用 ListDto 同形 */
fun PageData<KnowledgeBaseDto>.toDomain() = KnowledgeBasePage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = page_size,
)

fun KnowledgeDocumentDto.toDomain() = KnowledgeDocument(
    id = id,
    knowledgeBaseId = knowledgeBaseId,
    title = title,
    source = KnowledgeDocumentSource.fromWire(sourceType),
    sourceUrl = sourceUrl,
    filename = filename,
    contentType = contentType,
    sizeBytes = sizeBytes,
    kind = KnowledgeDocumentKind.fromWire(kind),
    status = KnowledgeDocumentStatus.fromWire(status),
    stage = KnowledgeDocumentStage.fromWire(stage),
    progress = progress,
    errorMessage = errorMessage,
    ocrApplied = ocrApplied,
    pageCount = pageCount,
    chunkCount = chunkCount,
    tokenCount = tokenCount,
    charCount = charCount,
    attempts = attempts,
    createdAt = createdAt,
    updatedAt = updatedAt,
)

fun KnowledgeDocumentListDto.toDomain() = KnowledgeDocumentPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun KnowledgeChunkDto.toDomain() = KnowledgeChunk(
    id = id,
    documentId = documentId,
    chunkIndex = chunkIndex,
    content = content,
    page = page,
    section = section,
    tokenCount = tokenCount,
)

fun KnowledgeChunkListDto.toDomain() = KnowledgeChunkPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)
