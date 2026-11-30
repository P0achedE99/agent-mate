package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * KaTeX JS 桥转发的回归测试：每个 @JavascriptInterface 回调必须把参数原样转发给
 * 对应构造回调，且恰好一次。此前 Mermaid 桥构造回调与成员方法同名时，Kotlin 的
 * 调用解析里同名成员函数优先于函数类型属性的 invoke 约定，lambda 调到了成员方法
 * 自己，主线程上形成 post→执行→再 post 的无限循环（活锁）。用同步 post：转发若
 * 仍指回成员方法自身，递归立即栈溢出，测试必然失败；「恰一次 + 不串扰」的计数
 * 断言把同一 bug 的非递归变体也拦住。
 */
/** 同步执行器：post 的任务立即在当前线程执行，任何自递归都会当场栈溢出 */
private val syncPost: (() -> Unit) -> Unit = { action -> action() }

class KaTeXBridgeForwardingTest {

    /** 三路宿主回调的调用记录：次数与参数一起断言 */
    private class Recorder {
        val ready = mutableListOf<Int>()
        val result = mutableListOf<Triple<Int, Int, Int>>()
        val failure = mutableListOf<Pair<Int, String>>()

        fun bridge() = KaTeXMathBridge(
            readyCallback = { dprScaled -> ready += dprScaled },
            resultCallback = { token, width, height -> result += Triple(token, width, height) },
            errorCallback = { token, message -> failure += token to message },
            post = syncPost,
        )

        /** [result, failure, ready] 三路各自的调用次数 */
        fun counts() = listOf(result.size, failure.size, ready.size)
    }

    @Test
    fun `onPageReady 原样转发页面缩放且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onPageReady(275)
        assertEquals(listOf(275), recorder.ready)
        assertEquals(listOf(0, 0, 1), recorder.counts())
    }

    @Test
    fun `onResult 原样转发 token 与宽高且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onResult(7, 120, 40)
        assertEquals(listOf(Triple(7, 120, 40)), recorder.result)
        assertEquals(listOf(1, 0, 0), recorder.counts())
    }

    @Test
    fun `onError 原样转发 token 与 message 且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onError(9, "boom")
        assertEquals(listOf(9 to "boom"), recorder.failure)
        assertEquals(listOf(0, 1, 0), recorder.counts())
    }

    @Test
    fun `onError 的 null message 归一为空串`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onError(9, null)
        assertEquals(listOf(9 to ""), recorder.failure)
        assertEquals(listOf(0, 1, 0), recorder.counts())
    }

    @Test
    fun `多个回调各转发一次且互不串扰`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onPageReady(260)
        bridge.onResult(1, 10, 20)
        bridge.onError(3, "x")
        assertEquals(listOf(260), recorder.ready)
        assertEquals(listOf(Triple(1, 10, 20)), recorder.result)
        assertEquals(listOf(3 to "x"), recorder.failure)
        assertEquals(listOf(1, 1, 1), recorder.counts())
    }
}
