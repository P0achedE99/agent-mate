package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.remote.ChatApi
import com.poachedegg.agentmate.data.remote.FileApi
import com.poachedegg.agentmate.data.remote.SseClient
import com.poachedegg.agentmate.data.remote.TestRetrofit
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runTest
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 离线感知读取的仓库单测：在线成功 → 返回 Online 并写穿缓存；网络类失败
 * （IOException）→ 返回 Offline 附最近缓存；瞬时服务端故障（限流 429 / 5xx）
 * → 同口径退缓存并标记 serverBusy；确定性业务错误（401 / 403 / 404）→
 * 不读缓存、按 ApiException 进 Failure。缓存用记录型假实现，可断言读写次数。
 */
class ConversationOfflineRepositoryTest {

    /** 记录型假缓存：可脚本化离线读取返回，可断言写穿与读取次数 */
    private class RecordingCacheStore : ConversationCacheStore {
        val putConversationCalls = mutableListOf<Int>()
        val putMessageCalls = mutableListOf<Pair<String, Int>>()
        var readConversationCalls = 0
        var readMessagesCalls = 0
        var cachedPage: com.poachedegg.agentmate.model.ConversationPage? = null
        var cachedMessages: MessagePage? = null
        var cachedConversation: Conversation? = null

        override suspend fun putConversations(conversations: List<Conversation>) {
            putConversationCalls += conversations.size
        }

        override suspend fun putMessages(conversationId: String, messages: List<ChatMessage>) {
            putMessageCalls += conversationId to messages.size
        }

        override suspend fun onSyncEvent(event: SyncEvent) = Unit
        override suspend fun clearAll() = Unit
        override suspend fun hasCachedContent(): Boolean = cachedPage != null
        override suspend fun readEntryConversation(): Conversation? = cachedConversation

        override suspend fun readConversations(
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
            search: String?,
        ): com.poachedegg.agentmate.model.ConversationPage? {
            readConversationCalls++
            return cachedPage
        }

        override suspend fun readConversation(conversationId: String): Conversation? {
            readConversationCalls++
            return cachedConversation
        }

        override suspend fun readMainConversation(): Conversation? {
            readConversationCalls++
            return cachedConversation
        }

        override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? {
            readMessagesCalls++
            return cachedMessages
        }
    }

    private lateinit var server: MockWebServer
    private lateinit var repo: ConversationRepositoryImpl
    private val cache = RecordingCacheStore()

    @Before
    fun setUp() {
        server = MockWebServer()
        server.start()
        repo = ConversationRepositoryImpl(
            chatApi = TestRetrofit.chatApi(server.url("/api/v1/").toString()),
            fileApi = TestRetrofit.retrofit(server.url("/api/v1/").toString()).create(FileApi::class.java),
            sseClient = SseClient(OkHttpClient()),
            json = TestRetrofit.json,
            baseUrl = server.url("/api/v1/").toString(),
            cacheStore = cache,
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

    private val messageJson = """
        {"id":"m-1","conversation_id":"conv-1","parent_message_id":null,"role":"user","content":"你好",
         "status":"completed","created_at":"2026-01-01T00:00:01Z"}
    """.trimIndent()

    @Test
    fun `在线成功返回 Online 并写穿会话缓存`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[$conversationJson],"total":1,"page":1,"page_size":20}}""",
            ).build(),
        )

        val data = repo.listConversationsData(page = 1, pageSize = 20)

        assertTrue(data is ConversationData.Online)
        assertEquals(1, (data as ConversationData.Online).value.conversations.size)
        // 写穿恰好发生一次（一页会话整批入库）
        assertEquals(listOf(1), cache.putConversationCalls)
        assertEquals(0, cache.readConversationCalls) // 在线路径不读缓存
    }

    @Test
    fun `在线成功返回 Online 并写穿消息缓存`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[$messageJson],"has_more":false}}""",
            ).build(),
        )

        val data = repo.listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Online)
        assertEquals(1, (data as ConversationData.Online).value.messages.size)
        assertEquals(listOf("conv-1" to 1), cache.putMessageCalls)
        assertEquals(0, cache.readMessagesCalls)
    }

    /** 断网形态的仓库：指向确定无人监听的端口，任何请求都抛 IOException */
    private fun offlineRepo(): ConversationRepositoryImpl = ConversationRepositoryImpl(
        chatApi = TestRetrofit.chatApi("http://127.0.0.1:1/"),
        fileApi = TestRetrofit.retrofit("http://127.0.0.1:1/").create(FileApi::class.java),
        sseClient = SseClient(OkHttpClient()),
        json = TestRetrofit.json,
        baseUrl = "http://127.0.0.1:1/",
        cacheStore = cache,
    )

    @Test
    fun `网络类失败回落缓存返回 Offline`() = runTest {
        cache.cachedMessages = MessagePage(
            messages = listOf(
                ChatMessage(
                    id = "m-c", conversationId = "conv-1", role = com.poachedegg.agentmate.model.MessageRole.USER,
                    content = "缓存内容", reasoningContent = null, toolCalls = emptyList(), citations = emptyList(),
                    attachments = emptyList(), status = com.poachedegg.agentmate.model.MessageStatus.COMPLETED,
                    usage = null, model = null, errorMessage = null, parentMessageId = null, createdAt = "2026-01-01T00:00:00Z",
                ),
            ),
            hasMore = false,
        )

        val data = offlineRepo().listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Offline)
        val offline = data as ConversationData.Offline
        assertEquals(listOf("m-c"), offline.cached!!.messages.map { it.id })
        assertEquals(1, cache.readMessagesCalls)
        assertEquals(0, cache.putMessageCalls.size)
    }

    @Test
    fun `网络类失败且无缓存时 Offline 携带 null`() = runTest {
        cache.cachedMessages = null

        val data = offlineRepo().listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Offline)
        assertEquals(null, (data as ConversationData.Offline).cached)
    }

    @Test
    fun `401 业务错误不读缓存按 Failure 抛出`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(401).body("""{"code":401,"message":"登录已过期"}""").build(),
        )
        val data = repo.listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Failure)
        val error = (data as ConversationData.Failure).error
        assertTrue(error is com.poachedegg.agentmate.data.remote.ApiException)
        assertEquals(401, (error as com.poachedegg.agentmate.data.remote.ApiException).httpStatus)
        assertEquals(0, cache.readMessagesCalls) // 业务错误不回落缓存
        assertEquals(0, cache.putMessageCalls.size)
    }

    @Test
    fun `403 业务错误不读缓存`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(403).body("""{"code":403,"message":"无权访问"}""").build(),
        )
        val data = repo.listConversationsData(page = 1, pageSize = 20)

        assertTrue(data is ConversationData.Failure)
        assertTrue((data as ConversationData.Failure).error is com.poachedegg.agentmate.data.remote.ApiException)
        assertEquals(0, cache.readConversationCalls)
    }

    @Test
    fun `429 限流按瞬时故障退缓存并标记服务器繁忙`() = runTest {
        cache.cachedMessages = MessagePage(emptyList(), hasMore = false)

        server.enqueue(
            MockResponse.Builder().code(429).body("""{"code":429,"message":"请求太频繁了，请稍后再试"}""").build(),
        )
        val data = repo.listMessagesData("conv-1", null, 20)

        // 限流是「服务器可达但暂时拒绝」：退缓存给最近内容，界面自动退避重试，
        // 不再把整页打成业务错误（历史缺陷：冷启动撞上限流就整页报错卡死）
        assertTrue(data is ConversationData.Offline)
        val offline = data as ConversationData.Offline
        assertTrue(offline.serverBusy)
        assertNotNull(offline.cached)
        assertEquals(1, cache.readMessagesCalls)
        assertEquals(0, cache.putMessageCalls.size)
    }

    @Test
    fun `5xx 服务端错误同口径退缓存并标记服务器繁忙`() = runTest {
        cache.cachedMessages = null

        server.enqueue(
            MockResponse.Builder().code(500).body("""{"code":500,"message":"服务器开小差了"}""").build(),
        )
        val data = repo.listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Offline)
        assertTrue((data as ConversationData.Offline).serverBusy)
        assertEquals(null, data.cached)
    }

    @Test
    fun `404 确定性错误仍按 Failure 不读缓存`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(404).body("""{"code":404,"message":"会话不存在"}""").build(),
        )
        val data = repo.listMessagesData("conv-1", null, 20)

        assertTrue(data is ConversationData.Failure)
        assertEquals(0, cache.readMessagesCalls)
    }

    @Test
    fun `getConversationData 离线回落单会话缓存`() = runTest {
        val cached = com.poachedegg.agentmate.model.Conversation(
            id = "conv-1",
            agentId = "a-1",
            agent = com.poachedegg.agentmate.model.AgentBrief(id = "a-1", name = "通用助手", avatarFileId = null),
            title = "缓存标题",
            pinned = false,
            archived = false,
            lastMessageAt = null,
            createdAt = "2026-01-01T00:00:00Z",
            updatedAt = "2026-01-01T00:00:00Z",
        )
        cache.cachedConversation = cached

        val data = offlineRepo().getConversationData("conv-1")

        assertTrue(data is ConversationData.Offline)
        assertEquals("缓存标题", (data as ConversationData.Offline).cached!!.title)
    }

    /** 恢复态假实现：active=true 且有网（networkLost=false） */
    private class FakeRecoveryOfflineMode : com.poachedegg.agentmate.data.network.OfflineMode {
        private val flow = MutableStateFlow(true)
        private val lost = MutableStateFlow(false)
        override val active: StateFlow<Boolean> = flow
        override val networkLost: StateFlow<Boolean> = lost
        override suspend fun enterRecoveryIfCacheUsable(): Boolean = true
        override fun exitRecovery() {
            flow.value = false
        }
        override fun markServerUnreachable() {
            flow.value = true
        }
    }

    private class FakeNetStatus(private val online: Boolean) : com.poachedegg.agentmate.data.network.NetworkStatus {
        private val flow = MutableStateFlow(online)
        override val isOnline: StateFlow<Boolean> = flow
    }

    @Test
    fun `恢复态先试网络成功返回 Online 且不读缓存`() = runBlocking {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":{"list":[$conversationJson],"total":1,"page":1,"page_size":20}}""",
            ).build(),
        )
        val repo = ConversationRepositoryImpl(
            chatApi = TestRetrofit.chatApi(server.url("/api/v1/").toString()),
            fileApi = TestRetrofit.retrofit(server.url("/api/v1/").toString()).create(FileApi::class.java),
            sseClient = SseClient(OkHttpClient()),
            json = TestRetrofit.json,
            baseUrl = server.url("/api/v1/").toString(),
            cacheStore = cache,
            networkStatus = FakeNetStatus(online = true),
            offlineMode = FakeRecoveryOfflineMode(),
        )

        val data = repo.listConversationsData(page = 1, pageSize = 20)

        // 恢复态不快速路径：先试网络成功即 Online，缓存读取零次
        assertTrue(data is ConversationData.Online)
        assertEquals(0, cache.readConversationCalls)
    }

    @Test
    fun `恢复态网络失败退缓存返回 Offline`() = runBlocking {
        cache.cachedPage = com.poachedegg.agentmate.model.ConversationPage(emptyList(), 0, false)
        val repo = ConversationRepositoryImpl(
            chatApi = TestRetrofit.chatApi("http://127.0.0.1:1/"),
            fileApi = TestRetrofit.retrofit("http://127.0.0.1:1/").create(FileApi::class.java),
            sseClient = SseClient(OkHttpClient()),
            json = TestRetrofit.json,
            baseUrl = "http://127.0.0.1:1/",
            cacheStore = cache,
            networkStatus = FakeNetStatus(online = true),
            offlineMode = FakeRecoveryOfflineMode(),
        )

        val data = repo.listConversationsData(page = 1, pageSize = 20)

        // 先试网络失败（短超时内 IOException）：退缓存并保持离线结果
        assertTrue(data is ConversationData.Offline)
        assertEquals(1, cache.readConversationCalls)
    }

    @Test
    fun `网络类失败的文案是中文不露异常原文`() = runTest {
        val result = offlineRepo().listConversations(page = 1, pageSize = 20)

        val error = result.exceptionOrNull()
        assertTrue(error is java.io.IOException)
        assertEquals(com.poachedegg.agentmate.data.remote.FallbackText.networkUnreachable, error!!.message)
        assertFalse(error.message!!.contains("Failed to connect"))
    }

    @Test
    fun `getMainConversationData 在线成功并写穿`() = runTest {
        server.enqueue(
            MockResponse.Builder().code(200).body(
                """{"code":0,"message":"ok","data":$conversationJson}""",
            ).build(),
        )

        val data = repo.getMainConversationData()

        assertTrue(data is ConversationData.Online)
        assertEquals("conv-1", (data as ConversationData.Online).value.id)
        assertEquals(listOf(1), cache.putConversationCalls)
    }
}
