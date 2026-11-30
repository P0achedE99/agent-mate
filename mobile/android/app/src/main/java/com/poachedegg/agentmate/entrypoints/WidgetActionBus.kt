package com.poachedegg.agentmate.entrypoints

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 小组件「带动作」落点的一次性信号（模式与 AppEntryBus / ShareInboundBus 一致）：
 * - 待办「新建」：已在待办页时导航按「原地不动」处理（与普通落点同一口径），
 *   动作由已在前台的待办页自己消费；不在待办页时导航过去，页面组合后消费；
 * - 速记「自动录音」：同理，由录音页按当前麦克风权限消费。
 *
 * 用进程内信号而不是导航参数的原因：同一页面已在前台时 launchSingleTop 导航
 * 不重建页面，带参导航无法可靠地再次触发副作用；信号取走即清空，进程死亡
 * 恢复后也不会重放（录音页的待开始标记用 remember 而非 rememberSaveable）。
 */
@Singleton
class WidgetActionBus @Inject constructor() {

    private val _pendingCreateTodo = MutableStateFlow<Long?>(null)
    val pendingCreateTodo: StateFlow<Long?> = _pendingCreateTodo.asStateFlow()

    private val _pendingAutoRecord = MutableStateFlow<Long?>(null)
    val pendingAutoRecord: StateFlow<Long?> = _pendingAutoRecord.asStateFlow()

    private var seq = 0L

    fun requestCreateTodo() {
        _pendingCreateTodo.value = ++seq
    }

    fun requestAutoRecord() {
        _pendingAutoRecord.value = ++seq
    }

    /** 取走并清空（一次性：多个订阅者同时收到通知时只有一个拿到请求） */
    @Synchronized
    fun takeCreateTodo(): Long? {
        val current = _pendingCreateTodo.value
        _pendingCreateTodo.value = null
        return current
    }

    /** 取走并清空（一次性） */
    @Synchronized
    fun takeAutoRecord(): Long? {
        val current = _pendingAutoRecord.value
        _pendingAutoRecord.value = null
        return current
    }

    /** 整体丢弃（录音守卫丢弃入口 / 登出换账号时不残留待消费的动作） */
    @Synchronized
    fun clearAll() {
        _pendingCreateTodo.value = null
        _pendingAutoRecord.value = null
    }
}
