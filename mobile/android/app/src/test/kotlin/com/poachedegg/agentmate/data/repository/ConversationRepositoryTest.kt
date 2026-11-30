package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.ChatApi
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

/**
 * 会话仓库单测：JSON 端点的请求形状与解析、错误包中文说明原样上抛、
 * MockWebServer 推 SSE 事件序列（含 error/ping/半包/多行 data）与 Last-Event-ID 续传。
 */
class ConversationRepositoryTest {

    private lateinit var server: MockWebServer
    private lateinit var repo: ConversationRepository

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        val json = TestRetrofit.json
        repo = ConversationRepositoryImpl(
            chatApi = TestRetrofit.chatApi(server.url("/api/v1/").toString()),
            fileApi = TestRetrofit.retrofit(server.url("/api/v1/").toString()).create(FileApi::class.java),
            sseClient = SseClient(OkHttpClient()),
            json = json,
            baseUrl = server.url("/api/v1/").toString(),
        )
    }

    @After
    fun tearDown() {
        server.close()
    }

    private val conversationJson = """
        {"id":"conv-1","agent_id":"a-1","agent":{"id":"a-1","name":"通用助手","avatar_file_id":null},
         "title":"新对话","pinned":true,"archived":false,"last_message_at":null,
         "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","folder_id":null}
    """.trimIndent()

    private fun RecordedRequest.jsonBody(): kotlinx.serialization.json.JsonObject =
        TestRetrofit.json.parseToJsonElement(body!!.utf8()).jsonObject

    // ---- 会话列表 ----

    @Test
    fun `列表带搜索与筛选参数并按接口顺序返回`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[$conversationJson],"total":1,"page":1,"page_size":20}}""",
            ).build(),
        )

        val page = repo.listConversations(page = 1, pageSize = 20, search = "周报", pinned = true, archived = false).getOrThrow()

        assertEquals(1, page.conversations.size)
        assertTrue(page.conversations[0].pinned)
        assertFalse(page.hasMore)
        val recorded = server.takeRequest()
        assertEquals("/api/v1/conversations?page=1&page_size=20&search=%E5%91%A8%E6%8A%A5&pinned=true&archived=false", recorded.target)
    }

    @Test
    fun `total 超过一页时 hasMore 为真`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[$conversationJson],"total":30,"page":1,"page_size":20}}""",
            ).build(),
        )
        val page = repo.listConversations(page = 1, pageSize = 20).getOrThrow()
        assertTrue(page.hasMore)
    }

    // ---- 会话增删改 ----

    @Test
    fun `新建会话请求体按契约序列化`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.createConversation("a-1").getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/conversations", recorded.target)
        assertEquals("a-1", recorded.jsonBody()["agent_id"]!!.jsonPrimitive.content)
    }

    @Test
    fun `重命名置顶归档分别只带对应字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.updateConversation("conv-1", title = "新的名字").getOrThrow()
        assertEquals("""{"title":"新的名字"}""", server.takeRequest().body!!.utf8())

        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.updateConversation("conv-1", pinned = false).getOrThrow()
        assertEquals("""{"pinned":false}""", server.takeRequest().body!!.utf8())

        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.updateConversation("conv-1", archived = true).getOrThrow()
        assertEquals("""{"archived":true}""", server.takeRequest().body!!.utf8())
    }

    @Test
    fun `移出文件夹显式携带 folder_id null`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.moveConversationToFolder("conv-1", null).getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("PATCH", recorded.method)
        assertEquals("""{"folder_id":null}""", recorded.body!!.utf8())
    }

    @Test
    fun `删除会话走 DELETE 路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.deleteConversation("conv-1").getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/conversations/conv-1", recorded.target)
    }

    @Test
    fun `E1 删除消息走 DELETE 路径`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.deleteMessage("m-1").getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("DELETE", recorded.method)
        assertEquals("/api/v1/messages/m-1", recorded.target)
    }

    @Test
    fun `E2 批量删除请求体与响应解析`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":{"deleted":3}}""").build())
        val result = repo.batchDeleteConversations(listOf("a", "b", "c")).getOrThrow()
        assertEquals(3, result.deleted)
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/conversations/batch-delete", recorded.target)
        assertEquals(listOf("a", "b", "c"), recorded.jsonBody()["ids"]!!.jsonArray.map { it.jsonPrimitive.content })
    }

    @Test
    fun `停止生成请求体为空对象`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.stopGeneration("conv-1").getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("/api/v1/conversations/conv-1/stop", recorded.target)
        assertEquals("{}", recorded.body!!.utf8())
    }

    // ---- 敏感操作确认（F6）----

    @Test
    fun `确认回答请求体与路径按契约_204 成功无响应体`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(204).build())
        repo.confirmToolCall("conv-1", "call-9", approve = true).getOrThrow()
        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/conversations/conv-1/tool-calls/call-9/confirm", recorded.target)
        assertEquals("""{"approve":true}""", recorded.body!!.utf8())

        server.enqueue(MockResponse.Builder().code(204).build())
        repo.confirmToolCall("conv-1", "call-9", approve = false).getOrThrow()
        assertEquals("""{"approve":false}""", server.takeRequest().body!!.utf8())
    }

    @Test
    fun `确认回答的 409 与 404 按错误包解析出业务码与中文说明`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409).body(
                """{"code":11520,"message":"该确认已回答过，不能重复回答","data":null}""",
            ).build(),
        )
        try {
            repo.confirmToolCall("conv-1", "call-9", approve = true).getOrThrow()
            fail("应当抛出 ApiException")
        } catch (e: ApiException) {
            assertEquals(11520, e.businessCode)
            assertEquals(409, e.httpStatus)
            assertEquals("该确认已回答过，不能重复回答", e.message)
        }

        server.enqueue(
            MockResponse.Builder().code(404).body(
                """{"code":11521,"message":"该确认已失效","data":null}""",
            ).build(),
        )
        try {
            repo.confirmToolCall("conv-1", "call-9", approve = true).getOrThrow()
            fail("应当抛出 ApiException")
        } catch (e: ApiException) {
            assertEquals(11521, e.businessCode)
            assertEquals(404, e.httpStatus)
            assertEquals("该确认已失效", e.message)
        }
    }

    @Test
    fun `反馈请求体按契约取 none 与 like`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.rateMessage("m-1", FeedbackRating.NONE).getOrThrow()
        assertEquals("""{"rating":"none"}""", server.takeRequest().body!!.utf8())

        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.rateMessage("m-1", FeedbackRating.LIKE).getOrThrow()
        assertEquals("""{"rating":"like"}""", server.takeRequest().body!!.utf8())
    }

    @Test
    fun `E4 切换智能体带 agent_id 字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":$conversationJson}""").build())
        repo.updateConversation("conv-1", agentId = "a-2").getOrThrow()
        assertEquals("""{"agent_id":"a-2"}""", server.takeRequest().body!!.utf8())
    }

    // ---- 文件夹（E3） ----

    @Test
    fun `文件夹增删改查`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[{"id":"f-1","name":"工作","conversation_count":2,
                   "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]}}""",
            ).build(),
        )
        val folders = repo.listFolders().getOrThrow()
        assertEquals("工作", folders.single().name)
        assertEquals("/api/v1/folders", server.takeRequest().target)

        server.enqueue(
            MockResponse.Builder().code(201).body(
                """{"code":0,"message":"ok","data":{"id":"f-2","name":"学习","conversation_count":0,
                   "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}""",
            ).build(),
        )
        repo.createFolder("学习").getOrThrow()
        val created = server.takeRequest()
        assertEquals("""{"name":"学习"}""", created.body!!.utf8())
        assertEquals("POST", created.method)

        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"id":"f-1","name":"工作资料","conversation_count":2,
                   "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}}""",
            ).build(),
        )
        repo.renameFolder("f-1", "工作资料").getOrThrow()
        val renamed = server.takeRequest()
        assertEquals("PATCH", renamed.method)
        assertEquals("/api/v1/folders/f-1", renamed.target)

        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body("""{"code":0,"message":"ok","data":null}""").build())
        repo.deleteFolder("f-1").getOrThrow()
        assertEquals("DELETE", server.takeRequest().method)
    }

    @Test
    fun `上传图片与预签名地址`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201).body(
                """{"code":0,"message":"ok","data":{"id":"file-1","file_name":"img.jpg","mime_type":"image/jpeg",
                   "size_bytes":100,"purpose":"image","created_at":"2026-01-01T00:00:00Z"}}""",
            ).build(),
        )
        val fileId = repo.uploadImage(byteArrayOf(1, 2, 3), "img.jpg", "image/jpeg").getOrThrow()
        assertEquals("file-1", fileId)
        assertEquals("/api/v1/files", server.takeRequest().target)

        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"url":"https://minio/presigned","expires_at":"2026-01-01T01:00:00Z"}}""",
            ).build(),
        )
        assertEquals("https://minio/presigned", repo.presignedUrl("file-1").getOrThrow())
        assertEquals("/api/v1/files/file-1/url", server.takeRequest().target)
    }

    @Test
    fun `上传文档 purpose 为 document 且带文件名`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(201).body(
                """{"code":0,"message":"ok","data":{"id":"file-9","file_name":"手册.pdf","mime_type":"application/pdf",
                   "size_bytes":3,"purpose":"document","created_at":"2026-01-01T00:00:00Z"}}""",
            ).build(),
        )
        val fileId = repo.uploadDocument(byteArrayOf(1, 2, 3), "手册.pdf", "application/pdf").getOrThrow()
        assertEquals("file-9", fileId)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/files", recorded.target)
        val text = recorded.body!!.utf8()
        assertTrue(text.contains("filename=\"手册.pdf\""))
        assertTrue(text.contains("name=\"purpose\""))
        assertTrue(text.contains("document"))
    }

    // ---- 取消异常不被 runCatching 吞掉 ----

    @Test
    fun `列表请求被取消时取消异常原样抛出`() = runBlocking {
        var rethrown = false
        var swallowed: Result<*>? = null
        // 服务端不回响应，请求挂在在途；随后取消调用方 Job，模拟刷新被新刷新顶掉
        val job = launch(Dispatchers.Unconfined) {
            try {
                swallowed = repo.listConversations(page = 1, pageSize = 20)
            } catch (e: CancellationException) {
                rethrown = true
            }
        }
        job.cancel()
        withTimeout(10_000) { job.join() }
        assertTrue("取消异常应原样抛出，而不是被 runCatching 吞成失败结果", rethrown)
        assertNull("取消时不应把取消异常包装成 Result.failure 返回", swallowed)
    }

    // ---- 错误包中文说明原样上抛 ----

    @Test
    fun `业务码非零时中文说明原样抛到界面层`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409).body(
                """{"code":40903,"message":"上一条回复还在生成中，请稍候或先停止生成","data":null}""",
            ).build(),
        )
        try {
            repo.stopGeneration("conv-1").getOrThrow()
            fail("应当抛出 ApiException")
        } catch (e: ApiException) {
            assertEquals(40903, e.businessCode)
            assertEquals("上一条回复还在生成中，请稍候或先停止生成", e.message)
        }
    }

    // ---- 流式：完整事件序列 ----

    private fun fullStreamBody(): String = """
        id: 1
        event: message.start
        data: {"message_id":"m-9","model":"deepseek-chat"}

        id: 2
        event: thinking.delta
        data: {"delta":"让我"}

        id: 3
        event: thinking.delta
        data: {"delta":"想想"}

        id: 4
        event: message.delta
        data: {"delta":"今天"}

        id: 5
        event: message.delta
        data: {"delta":"天气"}

        id: 6
        event: message.delta
        data: {"delta":"不错"}

        id: 7
        event: tool.call
        data: {"call_id":"c-1","tool_name":"web_search","arguments":{"query":"天气"}}

        id: 8
        event: tool.result
        data: {"call_id":"c-1","success":true,"summary":"已获取搜索结果"}

        id: 9
        event: usage
        data: {"input_tokens":812,"output_tokens":326,"cost":"0.0021"}

        id: 10
        event: message.done
        data: {"message_id":"m-9","finish_reason":"stop"}

    """.trimIndent() + "\n"

    @Test
    fun `发送消息流式解析完整事件序列`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body(fullStreamBody()).build())

        val events = mutableListOf<ChatEvent>()
        val outcome = repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好", parentMessageId = "m-8"),
            lastEventId = null,
        ) { events += it }

        // 正文增量按序拼接
        val content = events.filterIsInstance<ChatEvent.MessageDelta>().joinToString("") { it.delta }
        assertEquals("今天天气不错", content)
        assertEquals(2, events.filterIsInstance<ChatEvent.ThinkingDelta>().size)
        val toolCall = events.filterIsInstance<ChatEvent.ToolCall>().single()
        assertEquals("web_search", toolCall.toolName)
        val toolResult = events.filterIsInstance<ChatEvent.ToolResult>().single()
        assertTrue(toolResult.success)
        val usage = events.filterIsInstance<ChatEvent.Usage>().single()
        assertEquals(812L, usage.inputTokens)
        val done = events.filterIsInstance<ChatEvent.MessageDone>().single()
        assertEquals(FinishReason.STOP, done.finishReason)
        assertTrue(outcome.reachedEnd)
        assertEquals("10", outcome.lastEventId)

        val recorded = server.takeRequest()
        assertEquals("POST", recorded.method)
        assertEquals("/api/v1/conversations/conv-1/messages", recorded.target)
        assertEquals("text/event-stream", recorded.headers["Accept"])
        assertNull(recorded.headers["Last-Event-ID"])
        val body = TestRetrofit.json.parseToJsonElement(recorded.body!!.utf8()).jsonObject
        assertEquals("你好", body["content"]!!.jsonPrimitive.content)
        assertEquals("m-8", body["parent_message_id"]!!.jsonPrimitive.content)
    }

    @Test
    fun `重新生成请求不带请求体字段`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body(fullStreamBody()).build())
        repo.openChatStream(
            ChatStreamRequest.Regenerate(conversationId = "conv-1", messageId = "m-9"),
            lastEventId = null,
        ) {}
        val recorded = server.takeRequest()
        assertEquals("/api/v1/conversations/conv-1/messages/m-9/regenerate", recorded.target)
        assertEquals("text/event-stream", recorded.headers["Accept"])
        assertEquals("{}", recorded.body!!.utf8())
    }

    @Test
    fun `续传请求带 Last-Event-ID 头`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body(fullStreamBody()).build())
        repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
            lastEventId = "42",
        ) {}
        assertEquals("42", server.takeRequest().headers["Last-Event-ID"])
    }

    @Test
    fun `error 事件也是正常终止`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "text/event-stream")
                .body(
                """
                id: 1
                event: message.start
                data: {"message_id":"m-9","model":"deepseek-chat"}

                id: 2
                event: error
                data: {"code":11510,"message":"模型服务错误"}

                """.trimIndent() + "\n",
            ).build(),
        )
        val events = mutableListOf<ChatEvent>()
        val outcome = repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
            lastEventId = null,
        ) { events += it }
        assertTrue(outcome.reachedEnd)
        assertEquals("模型服务错误", events.filterIsInstance<ChatEvent.ErrorEvent>().single().message)
    }

    @Test
    fun `ping 心跳被忽略且流仍按 done 终止`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "text/event-stream")
                .body(
                """
                event: ping
                data: {}

                id: 1
                event: message.start
                data: {"message_id":"m-9","model":"deepseek-chat"}

                id: 2
                event: message.done
                data: {"message_id":"m-9","finish_reason":"cancelled"}

                """.trimIndent() + "\n",
            ).build(),
        )
        val events = mutableListOf<ChatEvent>()
        val outcome = repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
            lastEventId = null,
        ) { events += it }
        assertFalse(events.any { it is ChatEvent.Ping })
        assertTrue(outcome.reachedEnd)
        assertEquals(FinishReason.CANCELLED, events.filterIsInstance<ChatEvent.MessageDone>().single().finishReason)
    }

    @Test
    fun `data 拆成多行仍能拼回原样解析`() = runBlocking {
        // 契约允许把一个 data 拆成多个 data 行，规范按换行拼接后应得到原 JSON
        val body = "id: 1\nevent: message.delta\ndata: {\"delta\":\"断线\",\ndata: \"ok\":true}\n\n" +
            "id: 2\nevent: message.done\ndata: {\"message_id\":\"m-9\",\"finish_reason\":\"stop\"}\n\n"
        server.enqueue(MockResponse.Builder().code(200).setHeader("Content-Type", "text/event-stream").body(body).build())

        val events = mutableListOf<ChatEvent>()
        val outcome = repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
            lastEventId = null,
        ) { events += it }

        assertEquals(2, events.size)
        assertEquals("断线", events.filterIsInstance<ChatEvent.MessageDelta>().single().delta)
        assertTrue(outcome.reachedEnd)
        assertEquals("2", outcome.lastEventId)
    }

    @Test
    fun `开流前的 409 会话锁抛中文业务异常`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(409).body(
                """{"code":11501,"message":"这个会话正在生成回答，请稍候或先停止","data":null}""",
            ).build(),
        )
        try {
            repo.openChatStream(
                ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
                lastEventId = null,
            ) {}
            fail("应当抛出 ApiException")
        } catch (e: ApiException) {
            assertEquals(11501, e.businessCode)
            assertEquals("这个会话正在生成回答，请稍候或先停止", e.message)
        }
    }

    @Test
    fun `流断在半路时报告未终止与最后事件ID供续传`() = runBlocking {
        // 服务端在 delta 后直接关流，没有 message.done/error
        server.enqueue(
            MockResponse.Builder().code(200)
                .setHeader("Content-Type", "text/event-stream")
                .body(
                """
                id: 1
                event: message.start
                data: {"message_id":"m-9","model":"deepseek-chat"}

                id: 2
                event: message.delta
                data: {"delta":"写到一半"}

                """.trimIndent() + "\n",
            ).build(),
        )
        val outcome = repo.openChatStream(
            ChatStreamRequest.Send(conversationId = "conv-1", content = "你好"),
            lastEventId = null,
        ) {}
        assertFalse(outcome.reachedEnd)
        assertEquals("2", outcome.lastEventId)
    }

    // ---- 消息历史分页 ----

    @Test
    fun `建会话提交提示词变量初值`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"code":0,"message":"ok","data":{"id":"c-9","agent_id":"a-1","agent":{"id":"a-1","name":"A"},
               "title":"t","pinned":false,"archived":false,"variables":{"k":"v"},
               "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}""",
        ).build())
        repo.createConversation("a-1", variables = mapOf("k" to "v")).getOrThrow()
        val body = TestRetrofit.json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("v", body["variables"]!!.jsonObject["k"]!!.jsonPrimitive.content)
    }

    @Test
    fun `会话变量整体替换传空对象`() = runBlocking {
        server.enqueue(MockResponse.Builder().code(200).body(
            """{"code":0,"message":"ok","data":{"id":"c-9","agent_id":"a-1","agent":{"id":"a-1","name":"A"},
               "title":"t","pinned":false,"archived":false,"variables":{},
               "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}}""",
        ).build())
        repo.updateConversation("c-9", variables = emptyMap()).getOrThrow()
        assertEquals("""{"variables":{}}""", server.takeRequest().body!!.utf8())
    }

    @Test
    fun `消息历史游标分页解析`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """
                {"code":0,"message":"ok","data":{"has_more":true,"list":[
                  {"id":"m-3","conversation_id":"conv-1","parent_message_id":"m-2","role":"assistant",
                   "content":"回答","reasoning_content":null,"tool_calls":[],"citations":[],"attachments":[],
                   "status":"completed","usage":{"input_tokens":10,"output_tokens":5,"cost":null},
                   "model":"deepseek-chat","error_message":null,"created_at":"2026-01-01T00:02:00Z","rating":"none"},
                  {"id":"m-2","conversation_id":"conv-1","parent_message_id":null,"role":"user",
                   "content":"提问","reasoning_content":null,"tool_calls":[],"citations":[],"attachments":[],
                   "status":"completed","usage":null,"model":null,"error_message":null,
                   "created_at":"2026-01-01T00:01:00Z","rating":"none"}]}}
                """.trimIndent(),
            ).build(),
        )
        val page = repo.listMessages("conv-1", beforeId = null, limit = 2).getOrThrow()

        assertTrue(page.hasMore)
        assertEquals(2, page.messages.size)
        // 倒序：最新在前
        assertEquals("m-3", page.messages[0].id)
        assertEquals(MessageRole.ASSISTANT, page.messages[0].role)
        assertEquals(MessageStatus.COMPLETED, page.messages[0].status)
        assertEquals(10L, page.messages[0].usage?.inputTokens)
        assertNull(page.messages[0].usage?.cost)
        assertEquals("conv-1", page.messages[1].conversationId)
        assertEquals(MessageRole.USER, page.messages[1].role)

        val recorded = server.takeRequest()
        assertEquals("/api/v1/conversations/conv-1/messages?limit=2", recorded.target)

        // 取更早一页：before_id = 本页最旧一条
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"has_more":false,"list":[]}}""",
            ).build(),
        )
        repo.listMessages("conv-1", beforeId = page.messages.last().id, limit = 2).getOrThrow()
        assertEquals("/api/v1/conversations/conv-1/messages?before_id=m-2&limit=2", server.takeRequest().target)
    }
}
