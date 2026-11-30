package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent

/**
 * Room 实现的离线缓存门面。所有读写在调用方协程上挂起执行（Room 自己切到
 * 它的执行器）；归属用户解析不到（离线冷启动、登出间隙）时写入整批跳过——
 * 宁可少缓存，也不把数据挂到错误的用户名下。缓存读写失败一律吞掉：缓存
 * 只服务离线兜底，绝不能把在线路径拖垮。
 */
@javax.inject.Singleton
class RoomConversationCacheStore @javax.inject.Inject constructor(
    // 只依赖 DAO：缓存门面用不到 RoomDatabase 的迁移/失效跟踪等能力，
    // 也让 JVM 单测可以用内存版 DAO 直接构造（仓库无 Robolectric）
    private val dao: AgentmateCacheDao,
    private val userIdProvider: CacheUserIdProvider,
) : ConversationCacheStore {

    companion object {
        /** 单调访问时间戳基准 */
        val STAMP_FLOOR = System.currentTimeMillis()
    }

    /**
     * 单调递增的访问时间戳：同一毫秒内的多次写穿也要分出先后，否则「按最近
     * 访问保留 30 个」在稳定排序下会保住最早的而不是最近的（单测抓出的真缺陷）。
     */
    private val stamp = java.util.concurrent.atomic.AtomicLong(STAMP_FLOOR)

    private fun nextStamp(): Long =
        stamp.updateAndGet { old -> maxOf(old + 1, System.currentTimeMillis()) }

    override suspend fun putConversations(conversations: List<Conversation>) {
        if (conversations.isEmpty()) return
        val userId = userIdProvider.currentUserId() ?: return
        val now = nextStamp()
        val rows = conversations.map { CacheEntityMappers.run { it.toEntity(userId, now) } }
        runCatching { dao.saveConversationsAndEvict(rows, userId) }
    }

    override suspend fun putMessages(conversationId: String, messages: List<ChatMessage>) {
        if (messages.isEmpty()) return
        val userId = userIdProvider.currentUserId() ?: return
        val now = nextStamp()
        val rows = messages.map { CacheEntityMappers.run { it.toEntity(userId, now) } }
        // 进入会话的拉取本身算一次「访问」：回填访问时间（淘汰按最近访问保留
        // 30 个）与最后一条消息摘要；会话行不存在（先拉了消息）时此更新无效果
        val newest = messages.maxByOrNull { CacheEntityMappers.isoToEpochMs(it.createdAt) }
        runCatching {
            dao.saveMessagesAndEvict(conversationId, userId, rows)
            dao.touchConversation(
                userId = userId,
                id = conversationId,
                accessAtMs = now,
                lastMessageSummary = CacheEntityMappers.summarize(newest?.content),
            )
        }
    }

    override suspend fun onSyncEvent(event: SyncEvent) {
        when (event) {
            // 会话整条更新（自动命名 / 置顶 / 归档 / 移动文件夹等）：有载荷才入库
            is SyncEvent.ConversationUpdated -> {
                event.conversation?.let { putConversations(listOf(it)) }
            }
            // 其他设备发送 / 后台生成的消息与系统主动追加：整条入库（幂等覆盖）
            is SyncEvent.MessageCreated -> putMessages(event.message.conversationId, listOf(event.message))
            is SyncEvent.MessageAppended -> putMessages(event.conversationId, listOf(event.message))
            // 已有消息被整条替换（生图 / 生视频成片挂回、确认结果回写）：upsert 覆盖旧行
            is SyncEvent.MessageUpdated -> putMessages(event.conversationId, listOf(event.message))
            // 智能体形象变更：载荷只有 agent_id，缓存里会话行嵌的摘要无从就地更新
            // （也不值得为它发一次请求），显式忽略——下次拉取会话时自然补齐
            is SyncEvent.AgentUpdated -> Unit
            else -> Unit
        }
    }

    override suspend fun clearAll() {
        runCatching {
            dao.clearMessages()
            dao.clearConversations()
        }
        // 清库后必然换账号（或未登录）：上一次解析的用户 ID 不再有效
        userIdProvider.invalidate()
    }

    override suspend fun hasCachedContent(): Boolean {
        val page = readConversations(pinned = null, archived = false, folderId = null, search = null)
        return page != null && page.conversations.isNotEmpty()
    }

    override suspend fun readConversations(
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
        search: String?,
    ): ConversationPage? {
        val userId = userIdProvider.currentUserId() ?: return null
        val rows = runCatching { dao.conversationsByRecency(userId) }.getOrNull() ?: return null
        val query = search?.trim()?.takeIf { it.isNotEmpty() }
        val filtered = rows.asSequence()
            .filter { it.pinned == pinned || pinned == null }
            .filter { it.archived == archived }
            .filter { folderId == null || it.folderId == folderId }
            .filter { query == null || it.title.contains(query, ignoreCase = true) }
            .mapNotNull { CacheEntityMappers.run { it.toDomain() } }
            .toList()
        return ConversationPage(
            conversations = filtered,
            total = filtered.size,
            hasMore = false,
        )
    }

    override suspend fun readEntryConversation(): Conversation? {
        val userId = userIdProvider.currentUserId() ?: return null
        val rows = runCatching { dao.conversationsByRecency(userId) }.getOrNull() ?: return null
        if (rows.isEmpty()) return null
        val main = rows.firstOrNull { it.isMain }
        // 主对话有缓存消息：进主对话（正常使用的主对话就是最近对话）
        if (main != null && runCatching { dao.hasMessages(userId, main.id) }.getOrDefault(false)) {
            return CacheEntityMappers.run { main.toDomain() }
        }
        // 否则进最近访问的有缓存消息的会话（rows 已按最近访问倒序）
        rows.firstOrNull { row -> runCatching { dao.hasMessages(userId, row.id) }.getOrDefault(false) }
            ?.let { return CacheEntityMappers.run { it.toDomain() } }
        // 全部都没有消息（只有会话头，如刚登录就断网）：停主对话或最近会话头，
        // 界面显示离线空态（输入禁用）
        return CacheEntityMappers.run { (main ?: rows.first()).toDomain() }
    }

    override suspend fun readConversation(conversationId: String): Conversation? {
        val userId = userIdProvider.currentUserId() ?: return null
        return runCatching {
            dao.conversationById(userId, conversationId)?.let { CacheEntityMappers.run { it.toDomain() } }
        }.getOrNull()
    }

    override suspend fun readMainConversation(): Conversation? {
        val userId = userIdProvider.currentUserId() ?: return null
        return runCatching {
            dao.conversationsByRecency(userId)
                .firstOrNull { it.isMain }
                ?.let { CacheEntityMappers.run { it.toDomain() } }
        }.getOrNull()
    }

    override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? {
        val userId = userIdProvider.currentUserId() ?: return null
        val rows = runCatching {
            dao.messagesNewestFirst(userId, conversationId)
        }.getOrNull() ?: return null
        if (rows.isEmpty()) return null
        // 离线不再支持向上翻页：整页给全（上限即淘汰上限 100 条），hasMore 恒 false
        if (beforeId != null) return MessagePage(messages = emptyList(), hasMore = false)
        val messages = rows.mapNotNull { CacheEntityMappers.run { it.toDomain() }.message }
        return MessagePage(messages = messages, hasMore = false)
    }
}
