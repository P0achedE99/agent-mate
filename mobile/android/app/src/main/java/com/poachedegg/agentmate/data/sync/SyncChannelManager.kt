package com.poachedegg.agentmate.data.sync

import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.SseEventDecoder
import com.poachedegg.agentmate.data.remote.SseHttpException
import com.poachedegg.agentmate.data.remote.SseTransport
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import okhttp3.Request
import java.io.IOException
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 同步通道管理器：应用前台期间订阅 GET /api/v1/events。
 *
 * 连接策略：先等启动恢复完成（[SessionGate]），再等有令牌；断线后按指数退避
 * 重连（1s 起、上限 60s，带随机抖动），重连请求带 `Last-Event-ID` 补发游标。
 * 服务端正常关流（如空闲超时）与异常断开一视同仁地退避，避免立即重连打满。
 * 停止或登出时清空游标（重连语义由下次恢复重新开始）。
 */
@Singleton
class SyncChannelManager @Inject constructor(
    private val sseClient: SseTransport,
    private val tokenStore: TokenStore,
    private val json: Json,
    private val baseUrl: String,
    private val sessionGate: SessionGate,
    /** 建连所在调度器：生产为 IO；单测注入虚拟时间调度器以便稳定驱动 */
    @com.poachedegg.agentmate.di.IoDispatcher private val ioDispatcher: CoroutineDispatcher,
    @SyncScope private val scope: CoroutineScope,
) : SyncEventSource {

    private val _events = MutableSharedFlow<SyncEvent>(
        extraBufferCapacity = 64,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    override val events: SharedFlow<SyncEvent> = _events.asSharedFlow()

    private var job: Job? = null

    /** 最近收到的事件 ID：重连时作为 Last-Event-ID 回传，服务端据此补发 */
    @Volatile
    private var lastEventId: String? = null

    /** 退避抖动上限；测试注入 0 以获得确定性行为 */
    private var jitterMs: Long = JITTER_MS

    /** 幂等启动：已在跑则忽略 */
    @Synchronized
    fun start() {
        if (job?.isActive == true) return
        job = scope.launch { runLoop() }
    }

    /** 停止连接（前台退出、登出）；游标一并清空，下次恢复从头开始 */
    @Synchronized
    fun stop() {
        job?.cancel()
        job = null
        lastEventId = null
    }

    private suspend fun runLoop() {
        var backoffMs = INITIAL_BACKOFF_MS
        while (kotlinx.coroutines.currentCoroutineContext().isActive) {
            // 启动恢复完成前不建立连接；未登录时也不连，等登录后再连
            sessionGate.await()
            if (tokenStore.read() == null) {
                delay(NO_TOKEN_WAIT_MS)
                continue
            }
            try {
                connectOnce()
                // 正常关流（服务端空闲断开等）与异常断开一样退避，避免关流后立即重连打满
                delay(backoffMs + jitter())
                backoffMs = INITIAL_BACKOFF_MS
            } catch (e: ApiException) {
                delay(backoffMs + jitter())
                backoffMs = (backoffMs * 2).coerceAtMost(MAX_BACKOFF_MS)
            } catch (e: IOException) {
                // 服务器暂不可达：通知离线模式进入恢复态（页面统一转离线并启动探针）
                com.poachedegg.agentmate.data.network.ServerReachabilitySignal.onUnreachable?.invoke()
                delay(backoffMs + jitter())
                backoffMs = (backoffMs * 2).coerceAtMost(MAX_BACKOFF_MS)
            }
        }
    }

    private fun jitter(): Long = if (jitterMs <= 0) 0 else (0..jitterMs).random()

    /** 建立一次连接并消费到关流 */
    private suspend fun connectOnce(): Unit = withContext(ioDispatcher) {
        val request = Request.Builder()
            .url(baseUrl + "events")
            .header("Accept", "text/event-stream")
            .apply { lastEventId?.let { header("Last-Event-ID", it) } }
            .get()
            .build()
        try {
            sseClient.open(request) { frame ->
                if (frame.id != null) lastEventId = frame.id
                val event = SseEventDecoder.decodeSync(json, frame) ?: return@open
                _events.tryEmit(event)
            }
        } catch (e: SseHttpException) {
            throw SseEventDecoder.httpError(json, e.statusCode, e.bodyText)
        }
    }

    /** 测试用：把抖动设为 0，获得确定性的退避节奏 */
    fun disableJitterForTest() {
        jitterMs = 0
    }

    private companion object {
        const val INITIAL_BACKOFF_MS = 1_000L
        const val MAX_BACKOFF_MS = 60_000L
        const val NO_TOKEN_WAIT_MS = 5_000L
        const val JITTER_MS = 500L
    }
}
