package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 离线缓存门面的单测（内存 DAO，不连真实 Room；SQL 与 @Transaction 的
 * 数据库行为未被自动化覆盖，见任务报告）。覆盖：写穿入库、离线读取、
 * message.updated 覆盖、淘汰触发、登出清库、归属用户缺失时整批跳过。
 */
class ConversationCacheStoreTest {

    /** 内存版 DAO：只实现抽象方法，@Transaction 的淘汰事务方法原样复用 */
    private class InMemoryCacheDao : AgentmateCacheDao() {
        val conversations = linkedMapOf<String, CachedConversationEntity>()
        val messages = linkedMapOf<String, CachedMessageEntity>()
        val profiles = linkedMapOf<String, CachedProfileEntity>()
        val touched = mutableListOf<Pair<String, Long>>() // id to accessAt

        override suspend fun upsertConversations(rows: List<CachedConversationEntity>) {
            rows.forEach { conversations[it.id] = it }
        }

        override suspend fun upsertMessages(rows: List<CachedMessageEntity>) {
            rows.forEach { messages[it.id] = it }
        }

        override suspend fun conversationsByRecency(userId: String): List<CachedConversationEntity> =
            conversations.values.filter { it.userId == userId }.sortedByDescending { it.lastAccessAtMs }

        override suspend fun conversationById(userId: String, id: String): CachedConversationEntity? =
            conversations[id]?.takeIf { it.userId == userId }

        override suspend fun hasMessages(userId: String, conversationId: String): Boolean =
            messages.values.any { it.userId == userId && it.conversationId == conversationId }

        override suspend fun messagesNewestFirst(userId: String, conversationId: String): List<CachedMessageEntity> =
            messages.values
                .filter { it.userId == userId && it.conversationId == conversationId }
                .sortedWith(compareByDescending<CachedMessageEntity> { it.createdAtMs }.thenByDescending { it.cachedAtMs })

        override suspend fun deleteConversationIdsNotIn(userId: String, keepIds: List<String>) {
            conversations.values.removeAll { it.userId == userId && it.id !in keepIds.toSet() }
        }

        override suspend fun deleteMessageIdsNotIn(userId: String, conversationId: String, keepIds: List<String>) {
            messages.values.removeAll {
                it.userId == userId && it.conversationId == conversationId && it.id !in keepIds.toSet()
            }
        }

        override suspend fun deleteMessagesWithoutConversation(userId: String) {
            val ids = conversations.values.filter { it.userId == userId }.map { it.id }.toSet()
            messages.values.removeAll { it.userId == userId && it.conversationId !in ids }
        }

        override suspend fun touchConversation(userId: String, id: String, accessAtMs: Long, lastMessageSummary: String?) {
            val row = conversations[id]?.takeIf { it.userId == userId } ?: return
            conversations[id] = row.copy(lastAccessAtMs = accessAtMs, lastMessageSummary = lastMessageSummary)
            touched += id to accessAtMs
        }

        override suspend fun clearConversations() = conversations.clear()
        override suspend fun clearMessages() = messages.clear()

        override suspend fun upsertProfile(row: CachedProfileEntity) {
            profiles[row.userId] = row
        }

        override suspend fun profileByUserId(userId: String): CachedProfileEntity? = profiles[userId]

        override suspend fun clearProfiles() = profiles.clear()
    }

    /** 内存版用户解析器：可脚本化 */
    private class FakeUserIdProvider : CacheUserIdProvider {
        var userId: String? = "u-1"
        var invalidated = false
        val announced = mutableListOf<String>()
        override suspend fun currentUserId(): String? = userId
        override suspend fun announce(userId: String) {
            announced += userId
            this.userId = userId
        }
        override suspend fun noteFromWriteThrough(userId: String) = Unit
        override suspend fun invalidate() {
            invalidated = true
        }
    }

    private val dao = InMemoryCacheDao()
    private val provider = FakeUserIdProvider()
    private val store = RoomConversationCacheStore(dao = dao, userIdProvider = provider)

    private fun conversation(id: String, isMain: Boolean = false, pinned: Boolean = false) = Conversation(
        id = id,
        agentId = "a-1",
        agent = com.poachedegg.agentmate.model.AgentBrief(id = "a-1", name = "通用助手", avatarFileId = null),
        title = "会话 $id",
        pinned = pinned,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    private fun message(id: String, conversationId: String, content: String, createdAtMs: Long) = ChatMessage(
        id = id,
        conversationId = conversationId,
        role = MessageRole.ASSISTANT,
        content = content,
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = emptyList(),
        status = MessageStatus.COMPLETED,
        usage = null,
        model = "test-model",
        errorMessage = null,
        parentMessageId = null,
        createdAt = java.time.Instant.ofEpochSecond(createdAtMs).toString(),
    )

    @Test
    fun `在线成功写缓存后离线可读`() = runTest {
        store.putConversations(listOf(conversation("c-1")))
        store.putMessages("c-1", listOf(message("m-1", "c-1", "第一轮回答", 1)))

        val page = store.readConversations(pinned = null, archived = false, folderId = null, search = null)
        assertNotNull(page)
        assertEquals(listOf("c-1"), page!!.conversations.map { it.id })
        assertEquals("会话 c-1", page.conversations[0].title)

        val messages = store.readMessages("c-1", null)
        assertNotNull(messages)
        assertEquals(listOf("m-1"), messages!!.messages.map { it.id })
        assertEquals("第一轮回答", messages.messages[0].content)
        assertEquals(false, messages.hasMore)
    }

    @Test
    fun `写消息会回填会话的最近访问时间与摘要`() = runTest {
        store.putConversations(listOf(conversation("c-1")))
        store.putMessages("c-1", listOf(message("m-1", "c-1", "第一条", 1)))

        val after = dao.conversations["c-1"]!!
        assertTrue(after.lastAccessAtMs > 0)
        assertEquals("第一条", after.lastMessageSummary)
    }

    @Test
    fun `message_updated 整条覆盖缓存`() = runTest {
        store.putConversations(listOf(conversation("c-1")))
        // 生成中快照先入缓存
        store.putMessages("c-1", listOf(message("m-1", "c-1", "生成中", 1)))
        // 成片挂回：同一 ID 整条替换
        store.onSyncEvent(
            SyncEvent.MessageUpdated(conversationId = "c-1", message = message("m-1", "c-1", "替换后的正文", 1)),
        )

        val messages = store.readMessages("c-1", null)!!
        assertEquals(1, messages.messages.size)
        assertEquals("替换后的正文", messages.messages[0].content)
    }

    @Test
    fun `会话与消息同步事件都写穿`() = runTest {
        store.onSyncEvent(SyncEvent.ConversationUpdated("c-2", "updated", conversation("c-2")))
        assertEquals(listOf("c-2"), dao.conversations.keys.toList())

        store.onSyncEvent(SyncEvent.MessageAppended("c-2", message("m-a", "c-2", "追加", 5)))
        assertEquals(listOf("m-a"), dao.messages.keys.toList())
    }

    @Test
    fun `31 个会话写穿后只留最近访问的 30 个`() = runTest {
        // 逐次写入让后写的会话访问时间更大
        for (i in 1..31) {
            store.putConversations(listOf(conversation("c-$i")))
        }
        assertEquals(30, dao.conversations.size)
        assertEquals(false, dao.conversations.containsKey("c-1"))
        assertEquals(true, dao.conversations.containsKey("c-31"))
    }

    @Test
    fun `被淘汰会话的孤儿消息随下次会话写穿一并清理`() = runTest {
        for (i in 1..31) {
            store.putConversations(listOf(conversation("c-$i")))
        }
        // c-1 已被淘汰：它的消息成了孤儿；下一次会话写穿的孤儿清理查询会删掉它们
        store.putMessages("c-1", listOf(message("m-x", "c-1", "孤儿", 1)))
        assertEquals(listOf("m-x"), dao.messages.keys.toList())
        store.putConversations(listOf(conversation("c-32")))
        assertEquals(false, dao.messages.containsKey("m-x"))
    }

    @Test
    fun `101 条消息写穿后只留最新 100 条`() = runTest {
        store.putConversations(listOf(conversation("c-1")))
        val rows = (1..101).map { i -> message("m-$i", "c-1", "内容 $i", i.toLong()) }
        store.putMessages("c-1", rows)

        assertEquals(100, dao.messages.size)
        assertEquals(false, dao.messages.containsKey("m-1"))
        assertEquals(true, dao.messages.containsKey("m-101"))
    }

    @Test
    fun `登出清空整个缓存库并失效用户解析`() = runTest {
        store.putConversations(listOf(conversation("c-1")))
        store.putMessages("c-1", listOf(message("m-1", "c-1", "第一轮", 1)))

        store.clearAll()

        assertEquals(0, dao.conversations.size)
        assertEquals(0, dao.messages.size)
        assertEquals(true, provider.invalidated)
    }

    @Test
    fun `解析不到归属用户时写入整批跳过`() = runTest {
        provider.userId = null
        store.putConversations(listOf(conversation("c-1")))
        store.putMessages("c-1", listOf(message("m-1", "c-1", "第一轮", 1)))

        assertEquals(0, dao.conversations.size)
        assertEquals(0, dao.messages.size)
        assertNull(store.readMessages("c-1", null))
    }

    @Test
    fun `离线列表按筛选参数过滤缓存`() = runTest {
        store.putConversations(
            listOf(
                conversation("c-pin", pinned = true),
                conversation("c-main", isMain = true),
                conversation("c-plain"),
            ),
        )
        val pinned = store.readConversations(pinned = true, archived = false, folderId = null, search = null)!!
        assertEquals(listOf("c-pin"), pinned.conversations.map { it.id })

        val searched = store.readConversations(pinned = null, archived = false, folderId = null, search = "c-main")!!
        assertEquals(listOf("c-main"), searched.conversations.map { it.id })
    }

    @Test
    fun `离线引导选会话优先有缓存消息的`() = runTest {
        // 主对话只有头部（没消息），「用户注册流程图」有缓存消息：进后者（P2-a）
        store.putConversations(
            listOf(
                conversation("c-main", isMain = true),
                conversation("c-recent"),
            ),
        )
        store.putMessages("c-recent", listOf(message("m-1", "c-recent", "内容", 1)))

        assertEquals("c-recent", store.readEntryConversation()!!.id)
    }

    @Test
    fun `离线引导主对话有消息时优先主对话`() = runTest {
        store.putConversations(listOf(conversation("c-main", isMain = true), conversation("c-2")))
        store.putMessages("c-2", listOf(message("m-a", "c-2", "旧消息", 1)))
        store.putMessages("c-main", listOf(message("m-b", "c-main", "主对话消息", 2)))

        assertEquals("c-main", store.readEntryConversation()!!.id)
    }

    @Test
    fun `全部会话都没有消息时停在主对话头部`() = runTest {
        // 只有会话头（刚登录就断网）：停在主对话，界面显示离线空态
        store.putConversations(listOf(conversation("c-main", isMain = true), conversation("c-2")))

        assertEquals("c-main", store.readEntryConversation()!!.id)
    }

    @Test
    fun `主对话离线可读`() = runTest {
        store.putConversations(listOf(conversation("c-main", isMain = true), conversation("c-2")))
        assertEquals("c-main", store.readMainConversation()!!.id)
        assertEquals("c-main", store.readConversation("c-main")!!.id)
    }

    @Test
    fun `会话摘要的主题色随缓存写读往返`() = runTest {
        // 摘要带主题色（服务端提取完成后拉到的会话）：写进 payload 原文，离线读回
        val themed = conversation("c-1").copy(
            agent = conversation("c-1").agent.copy(avatarFileId = "file-1", themeColor = "#fdd450"),
        )
        store.putConversations(listOf(themed))

        val read = store.readConversation("c-1")!!
        assertEquals("#fdd450", read.agent.themeColor)
        assertEquals("file-1", read.agent.avatarFileId)
    }

    @Test
    fun `旧缓存载荷没有主题色时解码为null且会话照常读出`() = runTest {
        // 老版本写入的行：payload 里没有 theme_color 键，解码按 null 兜底，不崩不丢会话
        val legacyPayload = """
            {"id":"c-old","agent_id":"a-1","agent":{"id":"a-1","name":"通用助手"},
             "title":"旧会话","pinned":false,"archived":false,
             "created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}
        """.trimIndent()
        dao.conversations["c-old"] = CachedConversationEntity(
            id = "c-old",
            userId = "u-1",
            title = "旧会话",
            agentId = "a-1",
            agentName = "通用助手",
            isMain = false,
            pinned = false,
            archived = false,
            folderId = null,
            lastMessageAt = null,
            lastMessageSummary = null,
            updatedAt = "2026-01-01T00:00:00Z",
            lastAccessAtMs = 1L,
            payloadJson = legacyPayload,
        )

        val read = store.readConversation("c-old")!!
        assertEquals("旧会话", read.title)
        assertEquals("通用助手", read.agent.name)
        assertNull(read.agent.themeColor)
    }

    @Test
    fun `载荷损坏时列降级重建的摘要没有主题色但仍可读`() = runTest {
        // payloadJson 为空（写入失败等）→ 走列降级：主题色为 null，列表形状完整
        dao.conversations["c-bad"] = CachedConversationEntity(
            id = "c-bad",
            userId = "u-1",
            title = "降级会话",
            agentId = "a-1",
            agentName = "通用助手",
            isMain = false,
            pinned = false,
            archived = false,
            folderId = null,
            lastMessageAt = null,
            lastMessageSummary = null,
            updatedAt = "2026-01-01T00:00:00Z",
            lastAccessAtMs = 2L,
            payloadJson = "",
        )

        val read = store.readConversation("c-bad")!!
        assertEquals("降级会话", read.title)
        assertEquals("通用助手", read.agent.name)
        assertNull(read.agent.themeColor)
    }
}
