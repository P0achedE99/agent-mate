package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.data.remote.SseEventDecoder
import com.poachedegg.agentmate.data.remote.SseParser
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.FinishReason
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 知识库引用流式展示的纯逻辑链路：SSE `knowledge.hit` 帧 → 领域事件 →
 * 草稿引用（去重、保序、序号连续）→ 收尾快照。组合层（Compose）无法在 JVM 上测，
 * 界面文案口径见 ChatScreenLogicTest，收尾以落库为准见 ChatViewModelTest。
 */
class KnowledgeCitationTest {

    /** 与 NetworkModule 提供的 Json 配置一致（ignoreUnknownKeys + explicitNulls=false） */
    private val json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = true
    }

    private fun decodeKnowledgeHit(data: String): ChatEvent? =
        SseEventDecoder.decodeChat(json, SseParser.Frame(id = "1", event = "knowledge.hit", data = data))

    private fun kbChunk(
        chunkId: String,
        title: String,
        pageNumber: Int? = null,
        snippet: String? = "片段正文",
    ) = Citation(
        title = title,
        url = null,
        snippet = snippet,
        knowledgeBaseId = "kb-1",
        documentId = "doc-$chunkId",
        chunkId = chunkId,
        pageNumber = pageNumber,
    )

    @Test
    fun `解码 knowledge_hit 携带 knowledge_base_id 与页码`() {
        val event = decodeKnowledgeHit(
            """{"chunks":[
                {"title":"部署手册","url":null,"snippet":"第一步……","page_number":3,
                 "document_id":"doc-a","chunk_id":"chunk-a","knowledge_base_id":"kb-1"},
                {"title":"操作指南","url":null,"snippet":"第二步……","page_number":null,
                 "document_id":"doc-b","chunk_id":"chunk-b","knowledge_base_id":"kb-1"}
            ]}""",
        )
        assertTrue(event is ChatEvent.KnowledgeHit)
        val chunks = (event as ChatEvent.KnowledgeHit).chunks
        assertEquals(2, chunks.size)
        assertEquals("kb-1", chunks[0].knowledgeBaseId)
        assertEquals("chunk-a", chunks[0].chunkId)
        assertEquals(3, chunks[0].pageNumber)
        assertNull(chunks[1].pageNumber)
    }

    @Test
    fun `同一分块两次事件只保留一条且序号连续`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-1", "test-model"))
        val firstHit = decodeKnowledgeHit(
            """{"chunks":[
                {"title":"部署手册","url":null,"snippet":"第一步","page_number":3,
                 "chunk_id":"chunk-a","knowledge_base_id":"kb-1"},
                {"title":"操作指南","url":null,"snippet":"第二步","page_number":null,
                 "chunk_id":"chunk-b","knowledge_base_id":"kb-1"}
            ]}""",
        )!!
        session.apply(firstHit)
        // 工具再次命中同一分块（片段略有差异也不追加）：去重后序号才与正文 [n] 对得上
        session.apply(
            decodeKnowledgeHit(
                """{"chunks":[
                    {"title":"部署手册","url":null,"snippet":"第一步（更新）","page_number":3,
                     "chunk_id":"chunk-a","knowledge_base_id":"kb-1"}
                ]}""",
            )!!,
        )
        session.apply(ChatEvent.MessageDone("m-1", FinishReason.STOP))

        val snap = session.snapshot("conv-1")
        assertEquals(listOf("chunk-a", "chunk-b"), snap.citations.map { it.chunkId })
        // 序号 = 列表下标 + 1，去重后必须连续
        assertEquals(listOf(1, 2), snap.citations.indices.map { it + 1 })
        assertEquals("第一步", snap.citations[0].snippet)
    }

    @Test
    fun `自动命中在前工具命中在后`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-1", "test-model"))
        // 自动召回：正文开始前的 knowledge.hit
        session.apply(ChatEvent.KnowledgeHit(listOf(kbChunk("auto-1", "自动召回文档"))))
        // 知识库工具：生成中途再次命中
        session.apply(ChatEvent.ToolCall("c-1", "knowledge_search", "{}"))
        session.apply(ChatEvent.KnowledgeHit(listOf(kbChunk("tool-1", "工具命中文档"))))
        session.apply(ChatEvent.ToolResult("c-1", true, "已完成"))
        session.apply(ChatEvent.MessageDelta("结论见引用"))
        session.apply(ChatEvent.MessageDone("m-1", FinishReason.STOP))

        val snap = session.snapshot("conv-1")
        assertEquals(listOf("auto-1", "tool-1"), snap.citations.map { it.chunkId })
        assertEquals("自动召回文档", snap.citations[0].title)
        assertEquals("工具命中文档", snap.citations[1].title)
    }

    @Test
    fun `命中事件到达即出现在草稿快照里`() {
        val session = ChatStreamSession()
        session.apply(ChatEvent.MessageStart("m-1", "test-model"))
        session.apply(ChatEvent.KnowledgeHit(listOf(kbChunk("chunk-1", "部署手册", pageNumber = 5))))
        // 正文尚未开始，引用卡片也应可见
        val snap = session.snapshot("conv-1")
        assertEquals("", snap.content)
        assertEquals(1, snap.citations.size)
        assertEquals("部署手册", snap.citations[0].title)
        assertEquals(5, snap.citations[0].pageNumber)
    }

    @Test
    fun `chunk_id为空按url去重_两者皆空保底追加`() {
        val session = ChatStreamSession()
        val web = Citation(title = "网页一", url = "https://a.example/1", snippet = null)
        // chunk_id 为空：按 url 去重，同网址只留一条
        session.apply(ChatEvent.KnowledgeHit(listOf(web, web.copy(snippet = "换个片段"))))
        assertEquals(listOf("网页一"), session.snapshot("conv-1").citations.map { it.title })

        // 两者皆空：没有去重键，保底逐条追加
        val noId1 = Citation(title = "无标识一", url = null, snippet = null)
        val noId2 = Citation(title = "无标识二", url = null, snippet = null)
        session.apply(ChatEvent.KnowledgeHit(listOf(noId1, noId2, noId1)))
        assertEquals(
            listOf("网页一", "无标识一", "无标识二", "无标识一"),
            session.snapshot("conv-1").citations.map { it.title },
        )
    }
}
