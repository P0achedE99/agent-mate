package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * JS 桥转发的回归测试：每个 @JavascriptInterface 回调必须把参数原样转发给对应
 * 构造回调，且恰好一次。此前构造回调与成员方法同名（如 onSvgResult），Kotlin 的
 * 调用解析里同名成员函数优先于函数类型属性的 invoke 约定，lambda 调到了成员方法
 * 自己，主线程上形成 post→执行→再 post 的无限循环（活锁），宿主回调一次都收不到。
 * 用同步 post：转发若仍指回成员方法自身，递归立即栈溢出，测试必然失败；
 * 「恰一次 + 不串扰」的计数断言则把同一 bug 的非递归变体也拦住。
 */
/** 同步执行器：post 的任务立即在当前线程执行，任何自递归都会当场栈溢出 */
private val syncPost: (() -> Unit) -> Unit = { action -> action() }

class MermaidBridgeForwardingTest {

    /** 四路宿主回调的调用记录：次数与参数一起断言 */
    private class Recorder {
        var ready = 0
        val svg = mutableListOf<Pair<Int, String>>()
        val height = mutableListOf<Int>()
        val failure = mutableListOf<Pair<Int, String>>()

        fun bridge() = MermaidBridge(
            onSvg = { token, value -> svg += token to value },
            onHeight = { value -> height += value },
            onFailure = { token, message -> failure += token to message },
            onReady = { ready += 1 },
            post = syncPost,
        )

        /** [svg, height, failure, ready] 四路各自的调用次数 */
        fun counts() = listOf(svg.size, height.size, failure.size, ready)
    }

    @Test
    fun `onPageReady 恰好转发一次到 onReady`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onPageReady()
        assertEquals(1, recorder.ready)
        assertEquals(listOf(0, 0, 0, 1), recorder.counts())
    }

    @Test
    fun `onSvgResult 原样转发 token 与 svg 且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onSvgResult(7, "<svg width=\"10\"/>")
        assertEquals(listOf(7 to "<svg width=\"10\"/>"), recorder.svg)
        assertEquals(listOf(1, 0, 0, 0), recorder.counts())
    }

    @Test
    fun `onSvgResult 的 null svg 归一为空串`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onSvgResult(3, null)
        assertEquals(listOf(3 to ""), recorder.svg)
        assertEquals(listOf(1, 0, 0, 0), recorder.counts())
    }

    @Test
    fun `onMeasured 原样转发 cssHeight 且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onMeasured(42)
        assertEquals(listOf(42), recorder.height)
        assertEquals(listOf(0, 1, 0, 0), recorder.counts())
    }

    @Test
    fun `onError 原样转发 token 与 message 且恰好一次`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onError(9, "boom")
        assertEquals(listOf(9 to "boom"), recorder.failure)
        assertEquals(listOf(0, 0, 1, 0), recorder.counts())
    }

    @Test
    fun `onError 的 null message 归一为空串`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onError(9, null)
        assertEquals(listOf(9 to ""), recorder.failure)
        assertEquals(listOf(0, 0, 1, 0), recorder.counts())
    }

    @Test
    fun `多个回调各转发一次且互不串扰`() {
        val recorder = Recorder()
        val bridge = recorder.bridge()
        bridge.onPageReady()
        bridge.onSvgResult(1, "<svg/>")
        bridge.onMeasured(2)
        bridge.onError(3, "x")
        assertEquals(1, recorder.ready)
        assertEquals(listOf(1 to "<svg/>"), recorder.svg)
        assertEquals(listOf(2), recorder.height)
        assertEquals(listOf(3 to "x"), recorder.failure)
        assertEquals(listOf(1, 1, 1, 1), recorder.counts())
    }
}
