package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.SessionGeneration
import com.poachedegg.agentmate.data.network.TokenStore
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import javax.inject.Inject
import javax.inject.Singleton

/** 待办小组件是否仍添加在桌面上（实现依赖 AppWidgetManager，注入便于 JVM 单测） */
fun interface WidgetTodoPresence {
    fun hasWidgets(): Boolean
}

/**
 * 待办小组件的编排核心（无 Android 依赖，JVM 单测覆盖）：三处刷新触发
 * （Provider onUpdate / 应用内待办变化 / 周期 Worker）都汇到这里。
 *
 * 会话守卫（P1-1）：会话身份是「会话代数」（只在登录时递增，轮换不变），
 * 不是刷新令牌——续期轮换期间到达的结果照常写回；登出（令牌被清）或
 * 换账号（重新登录）期间到达的结果被丢弃。勾选完成走乐观状态机
 * （纯函数在 WidgetTodoLogic），整段互斥执行。
 */
@Singleton
class WidgetTodoCoordinator @Inject constructor(
    private val gateway: WidgetTodoGateway,
    private val snapshotStore: WidgetTodoSnapshotStore,
    private val tokenStore: TokenStore,
    private val sessionGeneration: SessionGeneration,
    private val presence: WidgetTodoPresence,
) {
    private val mutex = Mutex()

    /** 一次性刷新（Provider onUpdate 与 Worker 直接 await），返回结局供调用方判断 */
    suspend fun refreshNow(): WidgetTodoGateway.Fetch = mutex.withLock {
        // 没有待办小组件时不发任何请求、不写快照（周期任务在组件全删后白跑）
        if (!presence.hasWidgets()) return@withLock WidgetTodoGateway.Fetch.Failed
        // 单次读令牌：null 即未登录（不发请求，整块置为未登录态并清上一账号快照）
        val tokens = tokenStore.read()
        if (tokens == null) {
            snapshotStore.write(WidgetTodoSnapshot())
            snapshotStore.clearLoggedOutHint()
            return@withLock WidgetTodoGateway.Fetch.LoggedOut
        }
        if (snapshotStore.loggedOutHintMatches(tokens.refreshToken)) {
            // 刷新令牌已失效过且仍是同一会话：跳过必败的「列表 401 → 续期失败」
            // 两个请求；换会话（重新登录）后提示自然失配，会正常走网络
            return@withLock WidgetTodoGateway.Fetch.LoggedOut
        }
        val session = sessionGeneration.current()
        val fetch = gateway.fetchPendingTasks()
        applyFetch(fetch, session)
        fetch
    }

    /**
     * 小组件勾选框点击：先本地置灰，再请求完成；成功就地移除该条、失败回滚
     * 置灰。**不含重拉**——权威数据由调用方在广播窗口之外统一后台刷新落盘
     * （P2-2：广播窗口里不做可能带续期的完整网络链路）。已在乐观标记中的条目
     * 允许重试（超时续跑场景）：不重复置灰，但网络请求照常发起。
     */
    suspend fun complete(taskId: String): Unit = mutex.withLock {
        if (!presence.hasWidgets()) return@withLock
        // 未登录：不发请求也不置灰（中转 Activity 的 complete 入口按刷新器的
        // 未登录口径静默返回，不能弹登录页）
        if (tokenStore.read() == null) return@withLock
        // 锁内取最新快照为基底：并发两次勾选不会互相覆盖
        val before = snapshotStore.readSync()
        val entry = before.entries.firstOrNull { it.id == taskId } ?: return@withLock
        val marked = if (entry.done) before else markOptimisticDone(before, taskId) ?: before
        if (marked != before) snapshotStore.write(marked)
        val session = sessionGeneration.current()
        if (!gateway.completeTask(taskId)) {
            // 失败回滚：清除乐观标记（条目保留），会话易主期间到达的结果不写回
            writeIfSessionUnchanged(
                settleOptimisticDone(marked, taskId, success = false, fresh = null),
                session,
            )
            return@withLock
        }
        // 服务端已完成：就地移除该条（不该再留在「今天」里）；
        // 权威快照（其余条目的最新状态）由窗口外的后台刷新落盘
        writeIfSessionUnchanged(
            settleOptimisticDone(marked, taskId, success = true, fresh = null),
            session,
        )
    }

    /** 登出（令牌被清）：清掉上一账号的快照与失效提示 */
    fun onSignedOut() {
        snapshotStore.write(WidgetTodoSnapshot())
        snapshotStore.clearLoggedOutHint()
    }

    /** 令牌轮换 / 重新登录：旧会话的失效提示不再适用于当前令牌 */
    fun onSessionTokensChanged() {
        snapshotStore.clearLoggedOutHint()
    }

    /** 当前快照（渲染壳用） */
    fun snapshot(): WidgetTodoSnapshot = snapshotStore.readSync()

    /** 失效提示是否命中当前刷新令牌（渲染壳决定正文形态用） */
    fun loggedOutHintMatches(refreshToken: String?): Boolean =
        snapshotStore.loggedOutHintMatches(refreshToken)

    /** 网络结果落地：区分「拉到数据」「会话失效」「瞬时失败」，并守住会话易主 */
    private suspend fun applyFetch(fetch: WidgetTodoGateway.Fetch, session: Long) {
        when (fetch) {
            is WidgetTodoGateway.Fetch.Ok -> {
                snapshotStore.clearLoggedOutHint()
                writeIfSessionUnchanged(fetch.snapshot, session)
            }
            WidgetTodoGateway.Fetch.LoggedOut -> {
                snapshotStore.write(WidgetTodoSnapshot())
                markLoggedOutHintIfSessionUnchanged(session)
            }
            WidgetTodoGateway.Fetch.Failed -> Unit
        }
    }

    /**
     * 会话守卫：发起时捕获的会话代数仍是当前代数、且当前仍有令牌，才写快照。
     * 期间登出（令牌被清）或换账号（重新登录，代数 +1）都丢弃这份结果，
     * 避免旧账号的待办标题写回桌面；续期轮换两者都不变，照常写回。
     */
    private suspend fun writeIfSessionUnchanged(snapshot: WidgetTodoSnapshot, session: Long) {
        if (tokenStore.read() == null) return
        if (sessionGeneration.current() != session) return
        snapshotStore.write(snapshot)
    }

    /** 失效提示只打给发起时的同一会话（换会话期间到达的结果不误标新会话） */
    private suspend fun markLoggedOutHintIfSessionUnchanged(session: Long) {
        val current = tokenStore.read() ?: return
        if (sessionGeneration.current() != session) return
        snapshotStore.markLoggedOutHint(current.refreshToken)
    }
}
