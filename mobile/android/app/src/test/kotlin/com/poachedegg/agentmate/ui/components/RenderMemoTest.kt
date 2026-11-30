package com.poachedegg.agentmate.ui.components

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.atomic.AtomicInteger

/**
 * 渲染结果缓存（Memoized）的语义：同一源文本并发请求只算一次、LRU 容量淘汰、
 * 计算失败不缓存可重试。位图渲染本身依赖 android.graphics，JVM 单测无法覆盖，
 * 真机渲染效果由设备验证。
 */
class RenderMemoTest {

    @Test
    fun `同一键并发请求只计算一次`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                delay(100)
                key.length
            },
            dispatcher = Dispatchers.IO,
        )
        val first = async { memo.get("abc") }
        val second = async { memo.get("abc") }
        assertEquals(3, first.await())
        assertEquals(3, second.await())
        assertEquals("并发请求应共享同一次计算", 1, calls.get())
    }

    @Test
    fun `缓存命中不再计算`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                key.length
            },
            dispatcher = Dispatchers.Unconfined,
        )
        assertEquals(2, memo.get("ab"))
        assertEquals(2, memo.get("ab"))
        assertEquals(1, calls.get())
    }

    @Test
    fun `超过容量后淘汰最旧`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                key.length
            },
            dispatcher = Dispatchers.Unconfined,
            maxSize = 2,
        )
        assertEquals(1, memo.get("a"))
        assertEquals(2, memo.get("bb"))
        assertEquals(1, memo.get("a")) // 访问让 a 变最新
        assertEquals(3, memo.get("ccc")) // 挤掉 bb
        assertEquals("a 与 bb 各算一次、ccc 一次", 3, calls.get())
        assertEquals(2, memo.get("bb"))
        assertEquals("bb 被淘汰后恰好重算一次", 4, calls.get())
    }

    @Test
    fun `计算失败不缓存可重试`() = runBlocking {
        var attempts = 0
        val memo = Memoized<String, Int>(
            compute = {
                attempts++
                if (attempts == 1) error("首次计算失败") else 42
            },
            dispatcher = Dispatchers.Unconfined,
        )
        var threw = false
        try {
            memo.get("k")
        } catch (expected: IllegalStateException) {
            threw = true
        }
        assertTrue("首次失败应抛出", threw)
        assertEquals(42, memo.get("k"))
        assertEquals("失败不应被缓存", 2, attempts)
    }

    @Test
    fun `发起方取消后计算继续完成并命中缓存`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                delay(200)
                key.length
            },
            dispatcher = Dispatchers.IO,
        )
        val initiator = async { memo.get("slowly") }
        delay(50) // 让计算跑进中段
        initiator.cancel()
        assertEquals("发起方取消后，同 key 请求应等到已开始的计算结果", 6, memo.get("slowly"))
        assertEquals("取消不应导致重算，也不应把取消传给等待者", 1, calls.get())
    }

    @Test
    fun `计算中的条目不被容量淘汰`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                if (key == "slow") delay(200)
                key.length
            },
            dispatcher = Dispatchers.IO,
            maxSize = 1,
        )
        val waiter = async { memo.get("slow") }
        delay(50) // slow 还在计算，条目处于 Computing 状态
        assertEquals(4, memo.get("fast")) // 触发容量淘汰：此时只允许淘汰已完成的条目
        assertEquals("计算中的条目被保留，等待者照常拿到结果", 4, waiter.await())
        assertEquals("slow 完成后已入缓存，再次请求不再重算", 4, memo.get("slow"))
        assertEquals("slow 一次 + fast 一次，没有因淘汰产生第三次", 2, calls.get())
    }

    @Test
    fun `单条代价超过总预算直接不入缓存也不清空整表`() = runBlocking {
        val calls = AtomicInteger()
        val memo = Memoized<String, Int>(
            compute = { key ->
                calls.incrementAndGet()
                key.length
            },
            dispatcher = Dispatchers.Unconfined,
            maxSize = 10,
            maxCost = 5,
            costOf = { it.toLong() },
        )
        assertEquals(1, memo.get("a")) // 代价 1，正常入缓存
        assertEquals("超预算条目照常把结果交回等待者", 100, memo.get("x".repeat(100)))
        assertEquals(1, memo.get("a")) // 原有条目没有被超预算条目挤掉
        assertEquals("超预算条目未入缓存，再次请求重新计算", 100, memo.get("x".repeat(100)))
        assertEquals("a 一次 + 超预算条目两次", 3, calls.get())
    }

    // ---- 公式位图的边长上限（纯函数部分；位图渲染依赖 android.graphics，JVM 无法覆盖） ----

    @Test
    fun `边长上限以内的公式按原字号渲染`() {
        assertEquals("上限以内不缩放", 56, resolveMathRenderSizePx(56, 2048))
        assertEquals("恰好等于上限也不缩放", 56, resolveMathRenderSizePx(56, 4096))
    }

    @Test
    fun `超过上限的病态公式按比例压小一档`() {
        assertEquals("超一倍压一半", 2048, resolveMathRenderSizePx(4096, 8192))
        assertEquals("字号再小也不低于 8", 8, resolveMathRenderSizePx(4, 100_000))
    }
}
