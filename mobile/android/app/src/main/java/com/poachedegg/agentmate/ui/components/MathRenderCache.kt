package com.poachedegg.agentmate.ui.components

import androidx.compose.ui.graphics.ImageBitmap
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

/**
 * 渲染结果按源文本缓存的去重器：同一 key 并发请求只算一次（后来的直接等结果），
 * 完成后走 LRU。流式输出时同一段回答每秒重渲染多次，靠它保证同一公式/图不重复渲染。
 *
 * 计算固定跑在独立作用域里（发起方的取消不影响计算）：一条消息滚出屏幕导致组合
 * 销毁时，已开始的渲染继续完成并入缓存，发起方只是自己不等了，同 key 的其他
 * 等待者照样拿到结果，取消也不会被传给等待者。
 *
 * 容量有两条上限：条数（maxSize，避免成千上万条小公式常驻）与总代价（maxCost，
 * 配 costOf 按像素量设上限）。单条代价超过总预算的条目直接不入缓存。淘汰只挑
 * 已完成的条目——仍在计算中的条目被淘汰，等它的调用方就再也拿不到结果了。
 */
internal class Memoized<K : Any, V>(
    private val compute: suspend (K) -> V,
    private val dispatcher: CoroutineDispatcher = Dispatchers.Default.limitedParallelism(2),
    private val maxSize: Int = 64,
    private val maxCost: Long = Long.MAX_VALUE,
    private val costOf: (V) -> Long = { 0L },
) {
    private sealed interface Entry<V>
    private class Done<V>(val value: V, val cost: Long) : Entry<V>
    private class Computing<V> : Entry<V> {
        val deferred = CompletableDeferred<V>()
    }

    private val mutex = Mutex()
    // accessOrder：读到的变最新，淘汰从队首拿最旧的
    private val cache = LinkedHashMap<K, Entry<V>>(16, 0.75f, true)
    private var cachedCost = 0L
    // 计算的独立作用域：SupervisorJob 保证一个计算失败不拖垮其他计算，
    // 作用域随 Memoized 存活（缓存都是进程级单例），发起方的取消传不到这里
    private val computeScope = CoroutineScope(SupervisorJob() + dispatcher)

    suspend fun get(key: K): V {
        while (true) {
            when (val found = mutex.withLock { cache[key] }) {
                is Done<V> -> return found.value
                is Computing<V> -> return found.deferred.await()
                null -> Unit
            }
            // 认领计算权：抢不到说明别人刚开算，回到循环里等结果
            val mine = Computing<V>()
            val claimed = mutex.withLock {
                if (cache[key] == null) {
                    cache[key] = mine
                    true
                } else {
                    false
                }
            }
            if (!claimed) continue
            computeScope.launch {
                try {
                    val value = compute(key)
                    val cost = costOf(value)
                    // 结果先入缓存再分发：即使发起方已取消，等待者与后来的请求都能命中
                    mutex.withLock {
                        if (cost > maxCost) {
                            // 单条代价超过总预算：直接不入缓存。若先入再淘汰，它会从
                            // 最旧的开始把其余条目挤光、最后才轮到淘汰自己，整表清空；
                            // 等待者仍拿到本次结果，后续请求重新计算
                            if (cache[key] === mine) cache.remove(key)
                        } else {
                            cache[key] = Done(value, cost)
                            cachedCost += cost
                            evictEldest()
                        }
                    }
                    mine.deferred.complete(value)
                } catch (t: Throwable) {
                    mutex.withLock { if (cache[key] === mine) cache.remove(key) }
                    mine.deferred.completeExceptionally(t)
                }
            }
            // 发起方在等待期间被取消：只影响它自己，计算与缓存不受影响
            return mine.deferred.await()
        }
    }

    private fun evictEldest() {
        // 从最旧的开始丢，只丢已完成的条目（Computing 跳过），条数与总代价任一超限都触发
        val iterator = cache.entries.iterator()
        while (iterator.hasNext() && (cache.size > maxSize || cachedCost > maxCost)) {
            val eldest = iterator.next()
            val done = eldest.value as? Done<V> ?: continue
            cachedCost -= done.cost
            iterator.remove()
        }
    }
}

/** 公式缓存键：源文本 + 展示形态（行内/块级）+ 前景色（随深浅色主题变化）+ 渲染字号 */
internal data class MathRenderKey(
    val formula: String,
    val display: Boolean,
    val colorArgb: Int,
    val sizePx: Int,
)

/**
 * 行内/块级公式统一按这个倍率渲染成位图，显示时缩回：字号翻倍超采样，
 * 小字号下笔画不发虚。
 */
internal const val MATH_RENDER_OVERSAMPLE = 2f

/**
 * 单张位图边长上限：取 4096 是为了盖住当前最宽的手机屏（4K 屏的宽度）——
 * 屏幕宽度以内的公式一律按原始尺寸出图，块级显示层横向滚动，不再越缩越小；
 * 只有病态超长公式（一行几万个字符之类）才在这里按比例压一档，防止单张
 * 位图把内存吃穿。若未来出现边长仍触顶的公式，应截断显示而不是继续压字号。
 */
internal const val MAX_MATH_BITMAP_DIM = 4096

/**
 * 公式缓存的总像素预算：16,000,000 像素 ≈ 64 MB（ARGB_8888 每像素 4 字节）。
 * 取值理由：约等于 4 张顶到边长上限的位图（4096×4096×4 ≈ 4.2M 像素/张），
 * 或上千张常规行内公式（约 2 万像素/张），同时远低于按条数计的
 * 128 条 × 单张 16 MB ≈ 2 GB 的理论上限——预算只在病态大图出现时才真正生效。
 */
internal const val MAX_MATH_CACHE_PIXELS = 16_000_000L

/**
 * 超过边长上限时把渲染字号压小一档；上限以内原字号直出（纯函数，便于单测）。
 * capPx 默认取缓存位图边长上限；挂窗截图视口更小，调用方可传更紧的上限。
 */
internal fun resolveMathRenderSizePx(
    requestedPx: Int,
    longestSidePx: Int,
    capPx: Int = MAX_MATH_BITMAP_DIM,
): Int =
    if (longestSidePx <= capPx) {
        requestedPx
    } else {
        (requestedPx.toLong() * capPx / longestSidePx).toInt().coerceAtLeast(8)
    }

/**
 * 公式位图缓存：KaTeX 经离屏 WebView 渲染后截图成 ARGB 位图（KaTeXMathRenderer）。
 * 解析失败（如流式中途的半截公式）缓存 null，由显示层用源文本兜底；
 * 公式补全后源文本变化，自然重新渲染。
 */
internal object MathRenderCache {

    private val delegate = Memoized<MathRenderKey, ImageBitmap?>(
        compute = { key -> KaTeXMathRenderer.render(key) },
        maxSize = 128,
        maxCost = MAX_MATH_CACHE_PIXELS,
        costOf = { bitmap -> bitmap?.let { it.width.toLong() * it.height } ?: 0L },
    )

    suspend fun get(key: MathRenderKey): ImageBitmap? = delegate.get(key)
}
