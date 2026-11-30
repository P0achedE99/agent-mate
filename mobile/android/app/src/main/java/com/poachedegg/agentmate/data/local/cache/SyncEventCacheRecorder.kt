package com.poachedegg.agentmate.data.local.cache

import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.data.sync.SyncScope
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 同步事件写穿：应用进程内常驻一个收集器，把同步通道带来的整条数据
 * （conversation.updated / message.created / appended / updated）落到缓存库。
 * 独立成类而不是挂在仓库里，是为了在 Application 装配时注入即启动——
 * 同步事件从登录起就开始流动，不能等对话页创建仓库才收。
 * 测试直接调 [handle] 驱动，收集循环本身不在 JVM 单测覆盖范围。
 */
@Singleton
class SyncEventCacheRecorder @Inject constructor(
    syncEventSource: SyncEventSource,
    private val cacheStore: ConversationCacheStore,
    // 媒体自动保存：同一收集循环里顺手登记新消息的媒体（服务端媒体只留 7 天，
    // 收到即存）；会话删除事件顺带清该会话引用的本地文件
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
    @SyncScope scope: CoroutineScope,
) {

    init {
        scope.launch {
            syncEventSource.events.collect { event -> handle(event) }
        }
    }

    /** 事件 → 缓存写入；缓存失败静默（与仓库层写穿同一口径） */
    suspend fun handle(event: SyncEvent) {
        runCatching { cacheStore.onSyncEvent(event) }
        runCatching { mediaRepository.onSyncEvent(event) }
    }
}
