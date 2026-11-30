package com.poachedegg.agentmate.data.repository

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.isTransientServerError
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.MessagePage
import kotlinx.coroutines.CancellationException

/**
 * 会话数据读取的统一结果：仓库层把网络类失败（IOException / 无网络）与瞬时
 * 服务端故障（限流 429 / 5xx）转成 [Offline] 并附上最近缓存；确定性业务错误
 * （401 / 403 / 404 等服务端明确拒绝）不回落缓存，原样进 [Failure]。界面层只
 * 认这一种类型，不再自行判断异常种类——离线判断先于业务解析。
 */
sealed interface ConversationData<out T> {

    /** 联网拉取成功（写穿已同步发生在仓库层） */
    data class Online<T>(val value: T) : ConversationData<T>

    /**
     * 网络不可用或服务端瞬时故障：[cached] 为最近缓存的数据（可能为 null——
     * 从未缓存过时界面保持失败重试态，不显示空内容也不进离线只读态）。
     * [serverBusy] 为 true 表示服务器可达但拒绝了本次请求（限流 / 5xx），
     * 界面据此显示「服务器繁忙」口径的提示并自动退避重试，而不是「连不上服务器」。
     */
    data class Offline<T>(val cached: T?, val serverBusy: Boolean = false) : ConversationData<T>

    /** 业务错误 / 服务端错误：message 是可直接展示的中文说明 */
    data class Failure(val error: Throwable) : ConversationData<Nothing>
}

/**
 * 离线感知的会话读取：与 [ConversationRepository] 的对应方法一一对应，
 * 但失败时不再以 Result 抛出，而是按 [ConversationData] 的口径给出
 * 「在线 / 离线（带缓存）/ 业务失败」。写穿发生在仓库层实现里，本接口
 * 只负责读。
 */
interface OfflineConversationRepository {

    suspend fun getConversationData(conversationId: String): ConversationData<Conversation>

    /** 取或建主对话（T1）的离线感知版本 */
    suspend fun getMainConversationData(): ConversationData<Conversation>

    suspend fun listConversationsData(
        page: Int,
        pageSize: Int,
        search: String? = null,
        pinned: Boolean? = null,
        archived: Boolean = false,
        folderId: String? = null,
    ): ConversationData<ConversationPage>

    suspend fun listMessagesData(
        conversationId: String,
        beforeId: String?,
        limit: Int,
    ): ConversationData<MessagePage>

    // ---- 纯缓存读取（不发任何请求）：OfflineMode 生效时各页面的数据来源 ----

    suspend fun readCachedConversation(conversationId: String): Conversation?

    /** 缓存里的主对话；没有时用最近访问的会话兜底（冷启动离线引导用） */
    suspend fun readCachedEntryConversation(): Conversation?

    suspend fun readCachedConversations(
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
        search: String?,
    ): ConversationPage?

    suspend fun readCachedMessages(conversationId: String): MessagePage?
}

/**
 * 直通适配器：包一层 [ConversationRepository] 而不读缓存——成功包 Online、
 * IOException 包 Offline(null)、其余包 Failure。供手工构造的 ViewModel 默认
 * 参数使用（既有单测不感知缓存），生产路径由 Hilt 注入仓库自身（它同时实现
 * 两个接口）。
 */
class PassthroughOfflineConversationRepository(
    private val base: ConversationRepository,
) : OfflineConversationRepository {

    override suspend fun getConversationData(conversationId: String): ConversationData<Conversation> =
        wrap { base.getConversation(conversationId) }

    override suspend fun getMainConversationData(): ConversationData<Conversation> =
        wrap { base.getMainConversation() }

    override suspend fun listConversationsData(
        page: Int,
        pageSize: Int,
        search: String?,
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
    ): ConversationData<ConversationPage> = wrap {
        base.listConversations(
            page = page,
            pageSize = pageSize,
            search = search,
            pinned = pinned,
            archived = archived,
            folderId = folderId,
        )
    }

    override suspend fun listMessagesData(
        conversationId: String,
        beforeId: String?,
        limit: Int,
    ): ConversationData<MessagePage> = wrap {
        base.listMessages(conversationId, beforeId, limit)
    }

    // 直通适配器没有缓存可读：纯缓存读取一律 null（调用方按无缓存处理）
    override suspend fun readCachedConversation(conversationId: String): Conversation? = null

    override suspend fun readCachedEntryConversation(): Conversation? = null

    override suspend fun readCachedConversations(
        pinned: Boolean?,
        archived: Boolean,
        folderId: String?,
        search: String?,
    ): ConversationPage? = null

    override suspend fun readCachedMessages(conversationId: String): MessagePage? = null

    private suspend fun <T> wrap(call: suspend () -> Result<T>): ConversationData<T> =
        try {
            val value = call().getOrThrow()
            ConversationData.Online(value)
        } catch (e: CancellationException) {
            throw e
        } catch (e: java.io.IOException) {
            ConversationData.Offline(cached = null)
        } catch (e: ApiException) {
            // 限流 / 5xx：瞬时故障按网络不可达同口径退缓存（界面自动退避重试）
            if (e.isTransientServerError()) {
                ConversationData.Offline(cached = null, serverBusy = true)
            } else {
                ConversationData.Failure(e)
            }
        } catch (e: Exception) {
            ConversationData.Failure(e)
        }
}
