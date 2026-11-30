package com.poachedegg.agentmate.data.remote

import okhttp3.Request

/** SSE 传输抽象：同步通道等依赖面向接口注入，测试可替换 */
interface SseTransport {
    suspend fun open(
        request: Request,
        shouldStop: () -> Boolean = { false },
        onFrame: (SseParser.Frame) -> Unit,
    )
}
