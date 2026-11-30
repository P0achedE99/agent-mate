package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.MessageAttachment

/**
 * 文档附件的纯逻辑口径（单测直接覆盖）：扩展名白名单与 MIME 过滤、
 * 大小/数量预判、文件大小格式化、文件卡片的读取状态与标题行。
 */

/** 单个文档大小上限：与服务端 11518 口径一致（20 MB），超限本地直接拒绝不发请求 */
const val MAX_DOCUMENT_BYTES: Long = 20L * 1024 * 1024

/** 每条消息文档附件数量上限：与服务端 11519 口径一致（3 个） */
const val MAX_DOCUMENT_COUNT = 3

/** 支持的文档扩展名：与服务端 11517 口径一致（旧版 Office .doc/.xls/.ppt 不收） */
val DOCUMENT_EXTENSIONS: Set<String> = setOf("pdf", "docx", "xlsx", "pptx", "txt", "md", "html", "csv")

/** 系统文件选择器的 MIME 过滤：与扩展名白名单一一对应（markdown 的 MIME 部分选择器不认，靠扩展名兜底） */
val DOCUMENT_MIME_TYPES: Array<String> = arrayOf(
    "application/pdf",
    "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
    "application/vnd.openxmlformats-officedocument.presentationml.presentation",
    "text/plain",
    "text/markdown",
    "text/html",
    "text/csv",
)

/** 文件名里的扩展名（小写）；无扩展名或以点结尾时为 null */
fun fileExtension(fileName: String): String? {
    val dot = fileName.lastIndexOf('.')
    if (dot <= 0 || dot == fileName.length - 1) return null
    return fileName.substring(dot + 1).lowercase()
}

/** 扩展名是否在支持列表内：选中后再校验一次，兜住不认 text/markdown 的选择器 */
fun isSupportedDocument(fileName: String): Boolean =
    fileExtension(fileName) in DOCUMENT_EXTENSIONS

/** 文档是否超过大小上限 */
fun isDocumentTooLarge(sizeBytes: Long): Boolean = sizeBytes > MAX_DOCUMENT_BYTES

/** 待发送文档数是否已到上限 */
fun isDocumentCountExceeded(currentCount: Int): Boolean = currentCount >= MAX_DOCUMENT_COUNT

/** 扩展名对应的上传 MIME；不在白名单内时按二进制流兜底（服务端还会按扩展名再校验） */
fun documentMimeType(fileName: String): String = when (fileExtension(fileName)) {
    "pdf" -> "application/pdf"
    "docx" -> "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
    "xlsx" -> "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
    "pptx" -> "application/vnd.openxmlformats-officedocument.presentationml.presentation"
    "txt" -> "text/plain"
    "md" -> "text/markdown"
    "html" -> "text/html"
    "csv" -> "text/csv"
    else -> "application/octet-stream"
}

/**
 * 文件大小的人类可读格式：B 不带小数，KB/MB 一位小数并去掉尾随的 .0；
 * 上限口径是 MB，所以不再为 GB 设档（20 MB 封顶的文档用不到）。
 */
fun formatFileSize(bytes: Long): String {
    if (bytes < 1024) return "${bytes}B"
    val kb = bytes / 1024.0
    if (kb < 1024) return trimZero(kb) + "KB"
    return trimZero(kb / 1024.0) + "MB"
}

/** 保留一位小数并去掉尾随 .0（1.0 → 1，1.5 → 1.5） */
private fun trimZero(value: Double): String {
    val rounded = Math.round(value * 10) / 10.0
    return if (rounded == Math.floor(rounded)) rounded.toLong().toString() else rounded.toString()
}

/** 附件是不是图片：对话页据此决定渲染缩略图还是文档卡片 */
fun isImageAttachment(attachment: MessageAttachment): Boolean =
    attachment.mimeType?.startsWith("image/") == true

/** 附件是不是视频（生视频产物挂回助手消息）：对话页据此渲染播放器 */
fun isVideoAttachment(attachment: MessageAttachment): Boolean =
    attachment.mimeType?.startsWith("video/") == true

/** 文件卡片的三种读取状态（对应契约 Attachment.text_status 与「还没有结果」） */
sealed interface DocumentCardStatus {
    /** 提取结果未到（刚发送或接入中的回答）：显示「读取中」 */
    data object Reading : DocumentCardStatus

    /** 提取成功：显示「已读取 · N 页」；无页码（如 txt）只显示「已读取」 */
    data class Ready(val pageCount: Int?) : DocumentCardStatus

    /** 提取失败（解析失败/疑似扫描件等）：显示「无法读取」 */
    data object Failed : DocumentCardStatus
}

/** 由附件的提取状态折算卡片状态；失败时页数即使为 0 也不展示 */
fun documentCardStatus(attachment: MessageAttachment): DocumentCardStatus = when (attachment.textStatus) {
    AttachmentTextStatus.READY -> DocumentCardStatus.Ready(pageCount = attachment.pageCount?.takeIf { it > 0 })
    AttachmentTextStatus.FAILED -> DocumentCardStatus.Failed
    null -> DocumentCardStatus.Reading
}

/** 待发送文档：fileId 为 null 表示还在上传；uploadFailed 为 true 时可重试 */
data class PendingDocument(
    val localId: String,
    val fileName: String,
    val sizeBytes: Long,
    val fileId: String? = null,
    val uploadFailed: Boolean = false,
)
