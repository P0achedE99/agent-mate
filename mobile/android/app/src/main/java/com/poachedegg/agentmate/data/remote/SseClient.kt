package com.poachedegg.agentmate.data.remote

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Job
import kotlinx.coroutines.suspendCancellableCoroutine
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import java.io.IOException
import kotlin.coroutines.coroutineContext
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

/**
 * SSE 连接失败且响应码非 2xx：携带状态码与错误响应体原文，
 * 由调用方按统一响应包解析成带中文说明的 [ApiException]。
 */
class SseHttpException(
    val statusCode: Int,
    val bodyText: String?,
) : IOException("SSE 连接失败: HTTP $statusCode")

/**
 * SSE 客户端：基于 okhttp-sse（公开 API，不再用内部协程 API）打开流式连接，
 * 逐帧回调。okhttp-sse 负责帧解析：多行 data 按规范拼接、`id` 原样回传。
 *
 * 请求的认证、401 刷新重放由 client 上的拦截器/Authenticator 完成。
 * 协程取消（退出页面、登出、切后台）会同时取消底层 EventSource；
 * [shouldStop] 返回 true 时按契约在终止事件处结束，不依赖服务端关连接。
 */
class SseClient(private val client: OkHttpClient) : SseTransport {

    /**
     * 打开 [request] 的 SSE 连接并消费到流结束。
     * 挂起至服务端关流、[shouldStop] 返回 true 或协程被取消；
     * 非 2xx 抛 [SseHttpException]，网络错误抛 [IOException]。
     */
    override suspend fun open(
        request: Request,
        shouldStop: () -> Boolean,
        onFrame: (SseParser.Frame) -> Unit,
    ) {
        val factory = EventSources.createFactory(client)
        val opened = CompletableDeferred<Unit>()
        val completed = CompletableDeferred<IOException?>()
        var stopRequested = false

        val source = factory.newEventSource(request, object : EventSourceListener() {
            override fun onOpen(eventSource: EventSource, response: Response) {
                opened.complete(Unit)
                if (!response.isSuccessful) {
                    val body = runCatching { response.body?.string() }.getOrNull()
                    completed.complete(SseHttpException(statusCode = response.code, bodyText = body))
                }
            }

            override fun onEvent(
                eventSource: EventSource,
                id: String?,
                type: String?,
                data: String,
            ) {
                onFrame(SseParser.Frame(id = id, event = type.orEmpty(), data = data))
                if (shouldStop()) {
                    stopRequested = true
                    eventSource.cancel()
                }
            }

            override fun onClosed(eventSource: EventSource) {
                completed.complete(null)
            }

            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                // 失败也要解锁 opened：调用方在 opened.await() 之后从 completed 拿结果
                val duringOpen = !opened.isCompleted
                if (duringOpen) opened.complete(Unit)
                if (completed.isCompleted) return
                when {
                    // 开流阶段失败：非 2xx 或内容类型不对，错误体按统一包交上层解析
                    duringOpen && response != null -> {
                        val body = runCatching { response.body?.string() }.getOrNull()
                        completed.complete(SseHttpException(statusCode = response.code, bodyText = body))
                    }
                    duringOpen -> completed.complete(IOException(t?.message ?: "SSE 连接失败", t))
                    // 已开流后主动终止：按正常结束处理
                    stopRequested -> completed.complete(null)
                    // 已开流后的异常断开：交调用方按续传处理
                    else -> completed.complete(IOException(t?.message ?: "SSE 连接中断", t))
                }
            }
        })

        // 协程结束时取消底层 EventSource：覆盖「调用方协程先于流结束退出」的场景
        coroutineContext[Job]?.invokeOnCompletion { source.cancel() }

        try {
            opened.await()
            completed.await()?.let { throw it }
        } finally {
            source.cancel()
        }
    }
}
