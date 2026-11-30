package com.poachedegg.agentmate.data.sync

import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.flow.SharedFlow

/** 同步事件源抽象：界面层只依赖它，测试可注入桩 */
interface SyncEventSource {
    val events: SharedFlow<SyncEvent>
}

/**
 * 无事件的空实现：给不关心同步通道的调用做默认值（生产由 Hilt 注入
 * SyncChannelManager），手工构造 ViewModel 的既有单测不必感知同步通道。
 */
object NoopSyncEventSource : SyncEventSource {
    override val events: SharedFlow<SyncEvent> = kotlinx.coroutines.flow.MutableSharedFlow()
}

/**
 * 会话恢复门闩：同步通道必须等启动恢复完成后再连接，避免恢复路径的续期
 * 与同步通道 401 触发的续期并发使用同一枚刷新令牌（重放检测会整台设备下线）。
 */
@javax.inject.Singleton
class SessionGate @javax.inject.Inject constructor() {
    private val open = kotlinx.coroutines.flow.MutableStateFlow(false)

    suspend fun await() {
        while (!open.value) kotlinx.coroutines.delay(100)
    }

    /** 启动恢复完成（无论结果）后开门 */
    fun open() {
        open.value = true
    }
}
