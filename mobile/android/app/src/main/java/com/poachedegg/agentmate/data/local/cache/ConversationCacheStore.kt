package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent

/**
 * 离线缓存的门面：仓库层的写穿入口与离线读取出口都从这里走。接口化的目的
 * 有二——单测注入内存实现（仓库无 Robolectric，不连真实 Room）；以及给
 * 无法解析归属用户 / 不需要缓存的场景一个 [NoopConversationCacheStore] 兜底。
 * 只读不写：离线写入队列明确不做（离线期间不能发消息，没有需要补发的）。
 */
interface ConversationCacheStore {

    // ---- 写穿（联网成功后调用；失败静默，绝不影响在线路径）----

    /** 会话列表 / 单个会话成功结果入库（含访问时间与 30 个的淘汰） */
    suspend fun putConversations(conversations: List<Conversation>)

    /** 消息分页 / 流结束对账成功结果入库（含该会话 100 条的淘汰与访问回填） */
    suspend fun putMessages(conversationId: String, messages: List<ChatMessage>)

    /** 同步事件写穿：conversation.updated / message.created / appended / updated 整条入库 */
    suspend fun onSyncEvent(event: SyncEvent)

    /** 登出 / 切账号 / 注销：清空整个缓存库并失效用户解析 */
    suspend fun clearAll()

    // ---- 离线读取（返回 null 表示没有可用缓存）----

    /** 缓存里是否已有当前用户的会话（冷启动离线模式的进入门槛） */
    suspend fun hasCachedContent(): Boolean

    /** 会话列表离线读取：按同一筛选参数在缓存行上过滤，最近访问倒序一页给全 */
    suspend fun readConversations(
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
        search: String?,
    ): ConversationPage?

    suspend fun readConversation(conversationId: String): Conversation?

    /** 主对话（T1）的缓存行 */
    suspend fun readMainConversation(): Conversation?

    /**
     * 离线引导的进入会话：主对话有缓存消息则进主对话；否则进最近访问的
     * 有缓存消息的会话；全部都没有消息（只有会话头）时退主对话（或最近
     * 会话头）——「断网时只读最近的对话」优先于「停在主对话」。
     */
    suspend fun readEntryConversation(): Conversation?

    /**
     * 消息离线读取：最新在前一页给全（上限即淘汰上限 100 条），hasMore 恒为
     * false——离线不再向上翻页；[beforeId] 仅用于接口形状对齐（离线翻页被
     * ViewModel 拦下，实际不会带上）。
     */
    suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage?
}

/** 兜底空实现：不缓存不读取。用于手工构造（既有单测默认参数）等无缓存场景 */
object NoopConversationCacheStore : ConversationCacheStore {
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
    ): ConversationPage? = null
    override suspend fun readConversation(conversationId: String): Conversation? = null
    override suspend fun readMainConversation(): Conversation? = null
    override suspend fun readEntryConversation(): Conversation? = null
    override suspend fun readMessages(conversationId: String, beforeId: String?): MessagePage? = null
}
