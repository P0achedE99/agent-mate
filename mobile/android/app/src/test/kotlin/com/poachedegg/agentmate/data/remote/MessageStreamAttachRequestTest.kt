package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepositoryImpl
import com.poachedegg.agentmate.model.ChatEvent
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 接入进行中的回答（契约 E7）的请求形状：GET
 * /conversations/{id}/messages/{messageId}/stream，Accept 必须 text/event-stream，
 * 续传时带 Last-Event-ID；事件解码与发送流共用一套。
 */
class MessageStreamAttachRequestTest {

    private lateinit var server: MockWebServer
    private lateinit var repo: ConversationRepositoryImpl

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val base = server.url("/api/v1/").toString()
        val json = TestRetrofit.json
        val sse = SseClient(OkHttpClient())
        repo = ConversationRepositoryImpl(
            chatApi = TestRetrofit.chatApi(base),
            fileApi = TestRetrofit.fileApi(base),
            sseClient = sse,
            json = json,
            baseUrl = base,
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    /** 一条完整的小事件流：从 message.start 到 message.done */
    private fun sseBody(): String = buildString {
        append("id: 1\nevent: message.start\ndata: {\"message_id\":\"m-9\",\"model\":\"test-model\"}\n\n")
        append("id: 2\nevent: message.delta\ndata: {\"delta\":\"你好\"}\n\n")
        append("id: 3\nevent: message.done\ndata: {\"message_id\":\"m-9\",\"finish_reason\":\"stop\"}\n\n")
    }

    private fun response() = MockResponse.Builder()
        .code(200)
        .setHeader("Content-Type", "text/event-stream")
        .body(sseBody())
        .build()

    @Test
    fun `接入请求是 GET 且路径与头正确`() = runBlocking {
        server.enqueue(response())
        val events = mutableListOf<ChatEvent>()

        val outcome = repo.openChatStream(
            ChatStreamRequest.Attach(conversationId = "c-1", messageId = "m-9"),
            lastEventId = null,
        ) { events.add(it) }

        assertTrue(outcome.reachedEnd)
        assertEquals("m-9", (events.first() as ChatEvent.MessageStart).messageId)
        assertEquals("你好", events.filterIsInstance<ChatEvent.MessageDelta>().joinToString("") { it.delta })
        assertEquals(ChatEvent.MessageDone("m-9", "stop"), events.last())

        val recorded = server.takeRequest()
        assertEquals("GET", recorded.method)
        assertEquals("/api/v1/conversations/c-1/messages/m-9/stream", recorded.url.encodedPath)
        assertEquals("text/event-stream", recorded.headers["Accept"])
        assertNull(recorded.headers["Last-Event-ID"])
        Unit
    }

    @Test
    fun `接入续传请求带 Last-Event-ID`() = runBlocking {
        server.enqueue(response())

        val outcome = repo.openChatStream(
            ChatStreamRequest.Attach(conversationId = "c-1", messageId = "m-9"),
            lastEventId = "2",
        ) { }

        assertTrue(outcome.reachedEnd)
        val recorded = server.takeRequest()
        assertEquals("2", recorded.headers["Last-Event-ID"])
        Unit
    }
}
