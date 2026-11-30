package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 启动补登记扫描：只扫最近缓存的若干会话（上限 20），把其中还没登记的媒体
 * 交给仓库登记（去重由仓库收口）。启动后等恢复开门才跑——收集循环本身在
 * JVM 测试里只验证扫描结果。
 */
class MediaStartupScannerTest {

    private class RecordingMediaRepository : MediaRepository {
        val registered = mutableListOf<String>()
        var reconcileCalls = 0

        override suspend fun register(references: List<MediaReference>, retryFailed: Boolean) {
            references.forEach { registered += it.fileId }
        }

        override suspend fun saveNow(fileId: String, kind: MediaKind, mime: String?): MediaSaveOutcome =
            MediaSaveOutcome.FAILED

        override fun observeAll(): Flow<List<com.poachedegg.agentmate.data.local.cache.MediaRenderRow>> =
            flowOf(emptyList())

        override fun observeUsage(): Flow<MediaUsage> = flowOf(MediaUsage(0, 0L))

        override suspend fun markAccessed(fileId: String) = Unit
        override suspend fun usage(): MediaUsage = MediaUsage(0, 0L)
        override suspend fun clearAll() = Unit
        override suspend fun enforceCap() = Unit
        override suspend fun restoreEvictedMedia() = Unit
        override suspend fun onVideoNetworkPreferenceChanged(videoUnmeteredOnly: Boolean) = Unit
        override suspend fun deleteForConversation(conversationId: String) = Unit
        override suspend fun reconcile() {
            reconcileCalls += 1
        }

        override suspend fun onSyncEvent(event: SyncEvent) = Unit
    }

    /** 相册保存桩：只记录启动时的待定条目清理调用 */
    private class RecordingGallerySaver : MediaGallerySaver {
        var cleanupPendingCalls = 0

        override suspend fun saveToGallery(
            fileId: String,
            kind: MediaKind,
            mime: String?,
            originalName: String?,
        ): GallerySaveResult = GallerySaveResult.Failed()

        override suspend fun cleanupPending() {
            cleanupPendingCalls += 1
        }
    }

    /** 只服务会话列表与消息读取的缓存桩 */
    private class FakeCache(
        private val conversations: List<Conversation>,
        private val messages: Map<String, List<ChatMessage>>,
    ) : ConversationCacheStore {
        override suspend fun putConversations(conversations: List<Conversation>) = Unit
        override suspend fun putMessages(conversationId: String, messages: List<ChatMessage>) = Unit
        override suspend fun onSyncEvent(event: SyncEvent) = Unit
        override suspend fun clearAll() = Unit
        override suspend fun hasCachedContent(): Boolean = false
        override suspend fun readConversations(
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
            search: String?,
        ): ConversationPage? = ConversationPage(conversations = conversations, total = conversations.size, hasMore = false)

        override suspend fun readConversation(conversationId: String): Conversation? = null
        override suspend fun readMainConversation(): Conversation? = null
        override suspend fun readEntryConversation(): Conversation? = null
        override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? =
            messages[conversationId]?.let { MessagePage(messages = it, hasMore = false) }
    }

    private fun conversation(id: String) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief(id = "a-1", name = "助手", avatarFileId = null),
        title = id,
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
    )

    private fun message(vararg attachments: MessageAttachment) = ChatMessage(
        id = "m-" + attachments.joinToString { it.fileId },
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

    private fun img(fileId: String) = MessageAttachment(
        fileId = fileId,
        fileName = "$fileId.png",
        mimeType = "image/png",
        sizeBytes = 1L,
    )

    @Test
    fun `扫描登记最近会话里的媒体且跳过无消息会话`() = runTest {
        val repo = RecordingMediaRepository()
        val saver = RecordingGallerySaver()
        val cache = FakeCache(
            conversations = listOf(conversation("c-1"), conversation("c-2")),
            messages = mapOf(
                "c-1" to listOf(message(img("img-1"), MessageAttachment("doc-1", "d.pdf", "application/pdf", null))),
                // c-2 无缓存消息：跳过
            ),
        )
        // 门已开 + Unconfined：init 里的启动协程在构造时同步跑完扫描
        MediaStartupScanner(
            cacheStore = cache,
            mediaRepository = repo,
            gallerySaver = saver,
            sessionGate = SessionGate().apply { open() },
            scope = TestScope(UnconfinedTestDispatcher()),
        )
        assertEquals(listOf("img-1"), repo.registered)
        // 扫描前先做了一次启动对账（清孤儿 / 修复失效行）
        assertEquals(1, repo.reconcileCalls)
        // 启动时顺带清理本应用遗留在相册里的待定条目
        assertEquals(1, saver.cleanupPendingCalls)
    }

    @Test
    fun `门未开时启动协程等待不空跑`() = runTest {
        val repo = RecordingMediaRepository()
        MediaStartupScanner(
            cacheStore = FakeCache(emptyList(), emptyMap()),
            mediaRepository = repo,
            sessionGate = SessionGate(),
            scope = TestScope(UnconfinedTestDispatcher()),
        )
        // 门没开：扫描未执行，未登记任何东西
        assertEquals(emptyList<String>(), repo.registered)
    }
}
