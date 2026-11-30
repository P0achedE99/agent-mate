package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 从消息提取媒体引用的纯函数口径（本地自动保存的登记范围）：
 * 附件图片/视频与生图/生视频产物（同一 attachments 形状）都登记；
 * 文档附件不算；服务端已标记 expired 的不作为可下载引用、单独归入过期清单。
 */
class MediaReferenceExtractorTest {

    private fun attachment(
        fileId: String,
        mime: String?,
        expiresAt: String? = null,
        expired: Boolean = false,
    ) = MessageAttachment(
        fileId = fileId,
        fileName = "$fileId.bin",
        mimeType = mime,
        sizeBytes = 1024L,
        expiresAt = expiresAt,
        expired = expired,
    )

    private fun message(vararg attachments: MessageAttachment) = ChatMessage(
        id = "m-1",
        conversationId = "c-1",
        role = MessageRole.ASSISTANT,
        content = "",
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = attachments.toList(),
        status = MessageStatus.COMPLETED,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = "2026-01-01T00:00:00Z",
    )

    @Test
    fun `图片与视频附件都登记为对应类型且带上声明大小`() {
        val refs = MediaReferenceExtractor.mediaReferences(
            message(
                attachment("img-1", "image/png", expiresAt = "2026-01-08T00:00:00Z"),
                attachment("vid-1", "video/mp4", expiresAt = "2026-01-08T00:00:00Z"),
            ),
        )
        assertEquals(2, refs.size)
        assertEquals(MediaKind.IMAGE, refs.first { it.fileId == "img-1" }.kind)
        assertEquals(MediaKind.VIDEO, refs.first { it.fileId == "vid-1" }.kind)
        // 声明大小随引用带出：登记时用它预判单文件是否超容量上限
        assertEquals(1024L, refs[0].sizeBytes)
    }

    @Test
    fun `文档附件不算媒体`() {
        val refs = MediaReferenceExtractor.mediaReferences(
            message(
                attachment("doc-1", "application/pdf"),
                attachment("doc-2", "text/plain"),
                attachment("doc-3", null),
            ),
        )
        assertTrue(refs.isEmpty())
    }

    @Test
    fun `已过期的不作为可下载引用但归入过期清单`() {
        val msg = message(
            attachment("gone-1", "image/png", expired = true),
            attachment("live-1", "image/png"),
        )
        val refs = MediaReferenceExtractor.mediaReferences(msg)
        assertEquals(listOf("live-1"), refs.map { it.fileId })
        val expired = MediaReferenceExtractor.expiredMediaReferences(msg)
        assertEquals(listOf("gone-1"), expired.map { it.fileId })
        assertTrue(expired.all { it.expired })
    }

    @Test
    fun `MIME 大小写与空白都能识别`() {
        assertEquals(MediaKind.IMAGE, MediaReferenceExtractor.kindForMime("IMAGE/JPEG"))
        assertEquals(MediaKind.VIDEO, MediaReferenceExtractor.kindForMime(" video/quicktime "))
        assertNull(MediaReferenceExtractor.kindForMime("application/octet-stream"))
        assertNull(MediaReferenceExtractor.kindForMime(null))
    }

    @Test
    fun `批量提取按文件 ID 去重且只含媒体`() {
        val messages = listOf(
            message(attachment("img-1", "image/png"), attachment("doc-1", "application/pdf")),
            message(attachment("img-1", "image/png"), attachment("vid-1", "video/mp4")),
        )
        val refs = MediaReferenceExtractor.mediaReferencesOf(messages)
        assertEquals(listOf("img-1", "vid-1"), refs.map { it.fileId })
        // 按消息删除本地文件时文档 ID 也算（删除按实际存在的登记行收敛）
        assertEquals(
            listOf("img-1", "doc-1", "vid-1"),
            MediaReferenceExtractor.allReferencedFileIds(messages),
        )
    }

    @Test
    fun `网络约束决策：图片任何网络、视频随开关`() {
        assertEquals(
            NetworkRequirement.CONNECTED,
            networkRequirementFor(MediaKind.IMAGE, videoUnmeteredOnly = false),
        )
        assertEquals(
            NetworkRequirement.CONNECTED,
            networkRequirementFor(MediaKind.IMAGE, videoUnmeteredOnly = true),
        )
        assertEquals(
            NetworkRequirement.CONNECTED,
            networkRequirementFor(MediaKind.VIDEO, videoUnmeteredOnly = false),
        )
        assertEquals(
            NetworkRequirement.UNMETERED,
            networkRequirementFor(MediaKind.VIDEO, videoUnmeteredOnly = true),
        )
    }
}
