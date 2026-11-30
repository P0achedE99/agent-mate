package com.poachedegg.agentmate.data.media

import com.poachedegg.agentmate.data.local.cache.ConversationCacheStore
import com.poachedegg.agentmate.data.sync.SessionGate
import com.poachedegg.agentmate.data.sync.SyncScope
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 应用启动的媒体补登记：服务端媒体只保留 7 天，同步事件没赶上（应用没在
 * 前台、通知被清掉等）的消息要在启动后尽快补登记，否则文件过期就再也拿不
 * 到了。扫最近缓存的 20 个会话里还没登记的媒体；登记去重由仓库收口。
 * 与 SyncEventCacheRecorder 同一装配方式——Application 注入即启动，等启动
 * 恢复开门后跑（此时登录态已确定，缓存可读）。
 */
@Singleton
class MediaStartupScanner @Inject constructor(
    private val cacheStore: ConversationCacheStore,
    private val mediaRepository: MediaRepository,
    private val gallerySaver: MediaGallerySaver = NoopMediaGallerySaver,
    private val sessionGate: SessionGate,
    @SyncScope scope: CoroutineScope,
) {

    init {
        scope.launch {
            sessionGate.await()
            runCatching { scan() }
        }
    }

    /** 启动对账 + 扫描最近缓存的会话（最多 [MAX_CONVERSATIONS] 个），登记其中的媒体 */
    suspend fun scan() {
        // 先对账：清孤儿文件 / 残片、修复失效行、给丢失任务的下载行补挂任务，
        // 顺带清掉上次进程被杀遗留在相册里的待定（IS_PENDING）条目与导出临时目录
        runCatching { mediaRepository.reconcile() }
        runCatching { gallerySaver.cleanupPending() }
        val page = cacheStore.readConversations(
            pinned = null,
            archived = false,
            folderId = null,
            search = null,
        ) ?: return
        for (conversation in page.conversations.take(MAX_CONVERSATIONS)) {
            val messages = cacheStore.readMessages(conversation.id, beforeId = null)?.messages ?: continue
            // 缓存门面失败静默，这里同样不因单个会话失败中断整个扫描；
            // 启动扫描不重试 failed 行（重试只留给用户进入会话的刷新）
            runCatching {
                mediaRepository.register(MediaReferenceExtractor.mediaReferencesOf(messages), retryFailed = false)
            }
        }
    }

    private companion object {
        const val MAX_CONVERSATIONS = 20
    }
}
