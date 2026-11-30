package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.RefreshTokenCall
import com.poachedegg.agentmate.data.network.TokenRefresher
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.TodoApi
import com.poachedegg.agentmate.data.remote.dto.ApiEnvelope
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import com.poachedegg.agentmate.data.remote.dto.toDomain
import java.time.LocalDate
import java.time.ZoneId
import javax.inject.Inject
import javax.inject.Named
import javax.inject.Singleton

/**
 * 待办小组件的后台数据网关：走小组件专用接口（裸客户端 + 手工令牌）。
 * 401 / 403-15201 时先续期再重试一次（新令牌落盘，与主链路共用一份会话态）；
 * 刷新令牌已失效只报未登录，**绝不清令牌 / 触发登出**——小组件的刷新在后台
 * 静默进行，登出仍由应用自身路径处理。网络类瞬时故障按失败返回，小组件保持现状。
 *
 * 会话守卫：发起时记下当前刷新令牌；期间登出 / 换账号（令牌被清或轮换）时，
 * 不落盘新令牌、不写回结果，避免旧账号数据写回或把别人的新会话令牌覆盖掉。
 */
@Singleton
class WidgetTodoGateway @Inject constructor(
    @Named("widgetTodo") private val todoApi: TodoApi,
    private val refreshTokenCall: RefreshTokenCall,
    private val tokenRefresher: TokenRefresher,
    private val tokenStore: TokenStore,
) {

    /** 一次拉取的结局（小组件刷新器据此决定写快照 / 置未登录态 / 保持现状） */
    sealed interface Fetch {
        data class Ok(val snapshot: WidgetTodoSnapshot) : Fetch
        data object LoggedOut : Fetch
        data object Failed : Fetch
    }

    /** 单次调用的结局 */
    private sealed interface CallResult<out T> {
        data class Done<T>(val value: T) : CallResult<T>
        data object LoggedOut : CallResult<Nothing>
        data object Failed : CallResult<Nothing>
    }

    /**
     * 拉全部未完成待办（分页，每页 50、上限 6 页 = 300 条），本地按
     * 「提醒时间或截止时间任一不晚于今天结束（设备时区）」精筛（M2）：
     * 服务端的 to 只过滤 due_at，带 to 会漏掉只有提醒时间的待办，所以这里
     * 不带时间过滤。
     *
     * 已知边界：服务端排序是 remind_at ASC NULLS LAST——没有提醒时间、只有
     * 截止时间的任务排在所有带提醒时间的任务之后，过期积压超过
     * [WIDGET_TODO_MAX_PAGES] 页（300 条）时这类任务会漏在页外；小组件展示
     * 上限 50 条，此边界对展示影响极小，如需彻底解决需服务端支持按 due_at
     * 过滤/排序（本轮不改服务端）。
     */
    suspend fun fetchPendingTasks(zone: ZoneId = ZoneId.systemDefault()): Fetch {
        val tasks = mutableListOf<Task>()
        var page = 1
        while (page <= WIDGET_TODO_MAX_PAGES) {
            val result = callWithTokenRetry {
                unwrapData(
                    todoApi.listTasks(
                        status = "pending",
                        page = page,
                        pageSize = WIDGET_TODO_PAGE_SIZE,
                    ),
                ).toDomain().items
            }
            val items = when (result) {
                is CallResult.Done -> result.value
                CallResult.LoggedOut -> return Fetch.LoggedOut
                CallResult.Failed -> return Fetch.Failed
            }
            tasks += items
            if (items.size < WIDGET_TODO_PAGE_SIZE) break
            page += 1
        }
        val today = LocalDate.now(zone)
        return Fetch.Ok(
            snapshotFromTasks(
                selectWidgetTodos(
                    tasks = tasks.distinctBy { it.id },
                    zone = zone,
                    today = today,
                    maxCount = WIDGET_TODO_MAX_ENTRIES,
                ),
                zone,
            ),
        )
    }

    /** 勾选完成（小组件勾选框直接调待办完成接口），true = 服务端已完成 */
    suspend fun completeTask(taskId: String): Boolean = when (
        val result = callWithTokenRetry {
            unwrapData(todoApi.completeTask(taskId)).toDomain()
        }
    ) {
        is CallResult.Done -> result.value.status == TaskStatus.DONE
        CallResult.LoggedOut, CallResult.Failed -> false
    }

    /**
     * 裸客户端路径的统一壳解包（unwrap 是 IO 上的挂起泛型通道，这里的调用已经
     * 在自己的协程上，简单同步解）：业务码非 0 抛 [ApiException]（分类交给
     * [widgetTokenStepOf]），data 缺失按瞬时故障处理。
     */
    private fun <T> unwrapData(envelope: ApiEnvelope<T>): T {
        if (envelope.code != 0) throw ApiException(businessCode = envelope.code, message = envelope.message)
        return envelope.data ?: throw IllegalStateException("响应缺少 data")
    }

    /**
     * 带令牌重试的统一调用壳：未登录直接报未登录（不发请求）；失败按
     * [widgetTokenStepOf] 决策——刷新令牌失效（401 / 403-15201）先走单飞
     * 续期再重试一次，其余 / 续期仍不成分三种结局返回。期间会话易主
     * （令牌被清或轮换）则放弃，不落盘、不重试。
     */
    private suspend fun <T> callWithTokenRetry(block: suspend () -> T): CallResult<T> {
        val startTokens = tokenStore.read() ?: return CallResult.LoggedOut
        val first = runCatching { block() }.recoverCancellation()
        first.getOrNull()?.let { return CallResult.Done(it) }
        when (widgetTokenStepOf(first.exceptionOrNull() ?: return CallResult.Failed)) {
            WidgetTokenStep.GiveUp -> return CallResult.Failed
            WidgetTokenStep.RetryWithRefresh -> Unit
        }
        when (
            val refreshed = widgetRefreshResultOf(
                tokenRefresher.refresh(startTokens.refreshToken) { refreshTokenCall.refresh(it) },
            )
        ) {
            is WidgetRefreshResult.GotTokens -> {
                // 会话守卫：发起时读到的刷新令牌仍是存储里的那一枚才落盘新令牌
                val current = tokenStore.read()
                when {
                    current == null -> return CallResult.LoggedOut
                    current.refreshToken != startTokens.refreshToken ->
                        // 别的路径刚完成续期并轮换：用存储里的新令牌重试，不重复落盘
                        Unit
                    else -> tokenStore.save(refreshed.tokens)
                }
            }
            WidgetRefreshResult.ShowLoggedOut -> {
                // 刷新令牌已失效：只报未登录，绝不清令牌（登出由应用自身路径处理）
                return CallResult.LoggedOut
            }
            WidgetRefreshResult.GiveUp -> return CallResult.Failed
        }
        val retry = runCatching { block() }.recoverCancellation()
        val value = retry.getOrNull() ?: return CallResult.Failed
        return CallResult.Done(value)
    }

    /** 取消异常不是业务失败：从 runCatching 里恢复出来后原样重抛，让协程正常取消 */
    private fun <T> Result<T>.recoverCancellation(): Result<T> {
        val e = exceptionOrNull() ?: return this
        if (e is kotlinx.coroutines.CancellationException) throw e
        return this
    }
}
