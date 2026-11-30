package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.remote.dto.AttachmentDto
import com.poachedegg.agentmate.data.remote.dto.CitationDto
import com.poachedegg.agentmate.data.remote.dto.toDomain
import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.model.withAttachmentStatuses
import com.poachedegg.agentmate.ui.chat.ChatStreamSession
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * attachment.status 事件的解码与状态应用：SSE 帧 → 领域事件 → 并进消息附件
 * （按 file_id 就地覆盖，图片与顺序不动）；消息 DTO 三个文档字段的映射一并覆盖。
 */
class AttachmentStatusDecodeTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decode(event: String, data: String): ChatEvent? =
        SseEventDecoder.decodeChat(json, SseParser.Frame(id = "1", event = event, data = data))

    @Test
    fun `解码 attachment_status 带消息ID与各附件状态`() {
        val event = decode(
            "attachment.status",
            """{"message_id":"m-u1","attachments":[
                {"file_id":"f-1","text_status":"ready","page_count":3,"char_count":1200},
                {"file_id":"f-2","text_status":"failed","page_count":0,"char_count":0}
            ]}""",
        )
        assertTrue(event is ChatEvent.AttachmentStatus)
        val status = event as ChatEvent.AttachmentStatus
        assertEquals("m-u1", status.messageId)
        assertEquals(2, status.statuses.size)
        assertEquals("f-1", status.statuses[0].fileId)
        assertEquals(AttachmentTextStatus.READY, status.statuses[0].textStatus)
        assertEquals(3, status.statuses[0].pageCount)
        assertEquals(1200L, status.statuses[0].charCount)
        assertEquals(AttachmentTextStatus.FAILED, status.statuses[1].textStatus)
    }

    @Test
    fun `未知 text_status 的条目被丢弃不影响其余`() {
        val event = decode(
            "attachment.status",
            """{"message_id":"m-u1","attachments":[
                {"file_id":"f-1","text_status":"processing"},
                {"file_id":"f-2","text_status":"ready","page_count":1,"char_count":10}
            ]}""",
        )
        val status = event as ChatEvent.AttachmentStatus
        assertEquals(listOf("f-2"), status.statuses.map { it.fileId })
    }

    @Test
    fun `attachment_status 不在同步通道事件表里`() {
        assertNull(decodeSyncAttachment())
    }

    private fun decodeSyncAttachment(): SyncEvent? =
        SseEventDecoder.decodeSync(json, SseParser.Frame(id = "1", event = "attachment.status", data = "{}"))

    @Test
    fun `事件并入消息附件按 file_id 覆盖且图片与顺序不动`() {
        val image = attachment("img-1", mimeType = "image/jpeg")
        val doc1 = attachment("f-1")
        val doc2 = attachment("f-2")
        val message = messageOf(attachments = listOf(image, doc1, doc2))
        val updated = message.withAttachmentStatuses(
            listOf(
                com.poachedegg.agentmate.model.AttachmentStatusUpdate("f-2", AttachmentTextStatus.READY, pageCount = 5, charCount = 800),
                com.poachedegg.agentmate.model.AttachmentStatusUpdate("f-1", AttachmentTextStatus.FAILED),
            ),
        )
        // 顺序保持，图片未被触碰，文档条目就地覆盖
        assertEquals(listOf("img-1", "f-1", "f-2"), updated.attachments.map { it.fileId })
        assertNull(updated.attachments[0].textStatus)
        assertEquals(AttachmentTextStatus.FAILED, updated.attachments[1].textStatus)
        assertEquals(AttachmentTextStatus.READY, updated.attachments[2].textStatus)
        assertEquals(5, updated.attachments[2].pageCount)
        assertEquals(800L, updated.attachments[2].charCount)
    }

    @Test
    fun `事件里没有的条目保持原样`() {
        val doc = attachment("f-1").copy(textStatus = AttachmentTextStatus.READY, pageCount = 2)
        val message = messageOf(attachments = listOf(doc))
        val updated = message.withAttachmentStatuses(
            listOf(com.poachedegg.agentmate.model.AttachmentStatusUpdate("f-other", AttachmentTextStatus.FAILED)),
        )
        assertEquals(doc, updated.attachments.single())
    }

    @Test
    fun `折算器忽略 attachment_status 不影响助手草稿`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-a1", "test-model"))
        session.apply(
            ChatEvent.AttachmentStatus(
                "m-u1",
                listOf(com.poachedegg.agentmate.model.AttachmentStatusUpdate("f-1", AttachmentTextStatus.READY, 1, 10)),
            ),
        )
        session.apply(ChatEvent.MessageDelta("正文"))
        session.apply(ChatEvent.MessageDone("m-a1", FinishReason.STOP))
        val snap = session.snapshot("conv-1")
        assertEquals("正文", snap.content)
        assertTrue(snap.attachments.isEmpty())
    }

    // ---- 消息 DTO 的文档字段映射 ----

    @Test
    fun `AttachmentDto 三个文档字段映射进领域模型`() {
        val dto = AttachmentDto(
            fileId = "f-1",
            fileName = "手册.pdf",
            mimeType = "application/pdf",
            sizeBytes = 2048,
            textStatus = "ready",
            pageCount = 12,
            charCount = 34567,
        )
        val att = dto.toDomain()
        assertEquals(AttachmentTextStatus.READY, att.textStatus)
        assertEquals(12, att.pageCount)
        assertEquals(34567L, att.charCount)
    }

    @Test
    fun `图片附件与未知取值的 text_status 兜底为 null`() {
        val image = AttachmentDto(fileId = "img-1", fileName = "a.jpg", mimeType = "image/jpeg").toDomain()
        assertNull(image.textStatus)
        assertNull(image.pageCount)
        assertNull(image.charCount)

        val dirty = AttachmentDto(fileId = "f-2", fileName = "b.txt", textStatus = "???").toDomain()
        assertNull(dirty.textStatus)
    }

    @Test
    fun `CitationDto 的 file_id 映射进领域模型`() {
        val file = CitationDto(title = "手册.pdf", fileId = "f-1", pageNumber = 2, snippet = "片段").toDomain()
        assertEquals("f-1", file.fileId)
        // 知识库引用与联网引用没有文件 ID
        val kb = CitationDto(title = "文档", knowledgeBaseId = "kb-1").toDomain()
        assertNull(kb.fileId)
    }

    // ---- 小工厂 ----

    private fun attachment(fileId: String, mimeType: String? = null) = com.poachedegg.agentmate.model.MessageAttachment(
        fileId = fileId,
        fileName = "$fileId.name",
        mimeType = mimeType,
        sizeBytes = null,
    )

    private fun messageOf(attachments: List<com.poachedegg.agentmate.model.MessageAttachment>) = ChatMessage(
        id = "m-u1",
        conversationId = "conv-1",
        role = MessageRole.USER,
        content = "问题",
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = attachments,
        status = MessageStatus.COMPLETED,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = "2026-01-01T00:00:00Z",
    )
}
