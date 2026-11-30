package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageAttachment

/**
 * 从一条消息里提取媒体引用的纯函数（JVM 单测固化口径）：附件里 MIME 带
 * image 或 video 前缀的项、生图 / 生视频产物挂回的附件（与服务端同一形状，
 * 都走 attachments）都算媒体；文档附件（application 等）不算；服务端已标
 * expired 的不作为可下载引用，单独归入过期清单（只标状态不发下载）。
 */
object MediaReferenceExtractor {

    /** 可下载的媒体引用；文档附件与服务端已过期的都不在其中 */
    fun mediaReferences(message: ChatMessage): List<MediaReference> =
        message.attachments.mapNotNull { it.toReference()?.takeIf { ref -> !ref.expired } }

    /** 一批消息里的可下载媒体引用（跨消息按文件 ID 去重） */
    fun mediaReferencesOf(messages: List<ChatMessage>): List<MediaReference> =
        messages.flatMap { mediaReferences(it) }.distinctBy { it.fileId }

    /** 服务端已过期并被清理的媒体引用（expired = true）：只标 expired 状态，不发下载 */
    fun expiredMediaReferences(message: ChatMessage): List<MediaReference> =
        message.attachments.mapNotNull { it.toReference()?.takeIf { ref -> ref.expired } }

    /** 一批消息里引用到的全部附件文件 ID（含文档）：按消息/会话删除本地文件时用 */
    fun allReferencedFileIds(messages: List<ChatMessage>): List<String> =
        messages.flatMap { message -> message.attachments.map { it.fileId } }.distinct()

    private fun MessageAttachment.toReference(): MediaReference? {
        val kind = kindForMime(mimeType) ?: return null
        return MediaReference(
            fileId = fileId,
            kind = kind,
            mime = mimeType,
            sizeBytes = sizeBytes,
            expired = expired,
        )
    }

    /** MIME → 媒体类型；文档与未知类型返回 null（不保存） */
    fun kindForMime(mime: String?): MediaKind? {
        val value = mime?.lowercase()?.trim() ?: return null
        return when {
            value.startsWith("image/") -> MediaKind.IMAGE
            value.startsWith("video/") -> MediaKind.VIDEO
            else -> null
        }
    }
}
