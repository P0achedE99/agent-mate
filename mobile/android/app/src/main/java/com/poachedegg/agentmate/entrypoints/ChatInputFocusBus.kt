package com.poachedegg.agentmate.entrypoints

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 主对话输入框聚焦请求的进程内暂存（模式与 ShareInboundBus 一致）：
 * MainActivity 收到小组件「提问」入口时入队，主对话页在界面可见时取走并
 * 让输入框获得焦点、弹出键盘。非 null 表示有待消费的聚焦请求，取走即清空。
 * 只在内存（进程被杀即丢）；普通启动与快捷方式不产生请求，不影响任何行为。
 */
@Singleton
class ChatInputFocusBus @Inject constructor() {
    private val _pending = MutableStateFlow<Long?>(null)
    val pending: StateFlow<Long?> = _pending.asStateFlow()

    private var seq = 0L

    fun request() {
        _pending.value = ++seq
    }

    /** 取走并清空（一次性：多个订阅者同时收到通知时只有一个拿到请求） */
    @Synchronized
    fun take(): Long? {
        val current = _pending.value ?: return null
        _pending.value = null
        return current
    }
}
