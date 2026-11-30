package com.poachedegg.agentmate.ui.theme

import kotlin.math.max

/**
 * 聊天背景图参数 → 实际显示效果的映射（纯 Kotlin，JVM 可测）。
 *
 * 三个可调参数的口径：
 * - 亮度：-100..+100。映射为 RGB 通道的线性缩放系数 (100+b)/100：
 *   0 不变、-100 全黑、+100 两倍亮度（超 255 由渲染管线截断，高光自然过曝）。
 * - 模糊度：0..25dp。Android 12+ 用 Modifier.blur（RenderEffect）；
 *   更低版本没有公开的模糊 API，降级为「位图按比例缩小再放大」的近似模糊
 *   （双线性过滤把像素糊开），缩得越小越糊，见 [downscaleFactor]。
 * - 暗化遮罩：0..100%。映射为面板色遮罩的透明度，上限 0.9：
 *   全不透明会完全盖住图片，失去背景的意义。
 */
object ChatBackgroundMath {

    const val BRIGHTNESS_MIN: Int = -100
    const val BRIGHTNESS_MAX: Int = 100
    const val BLUR_MAX_DP: Int = 25
    const val DIM_MAX_PERCENT: Int = 100

    /** 背景图入库时长边上限：控制内存与文件体积 */
    const val IMPORT_MAX_LONG_EDGE: Int = 1600

    /** 亮度参数 → RGB 缩放系数 */
    fun brightnessScale(brightness: Int): Float =
        (100 + brightness.coerceIn(BRIGHTNESS_MIN, BRIGHTNESS_MAX)) / 100f

    /**
     * 亮度参数 → ColorMatrix 的 4x5 数组（20 个浮点，行优先）：
     * R/G/B 三行做缩放，A 行保持不变，偏移列全 0。
     */
    fun brightnessColorMatrix(brightness: Int): FloatArray {
        val s = brightnessScale(brightness)
        return floatArrayOf(
            s, 0f, 0f, 0f, 0f,
            0f, s, 0f, 0f, 0f,
            0f, 0f, s, 0f, 0f,
            0f, 0f, 0f, 1f, 0f,
        )
    }

    /** 模糊参数 → 实际模糊半径（dp，截断到合法区间） */
    fun blurRadiusDp(blurDp: Int): Int = blurDp.coerceIn(0, BLUR_MAX_DP)

    /**
     * 模糊参数 → 低版本降级方案的缩小倍率（0.08..1）：
     * 0 不缩（无模糊），25 缩到 8%（放大回原尺寸后近似重度模糊）。
     */
    fun downscaleFactor(blurDp: Int): Float {
        val t = blurRadiusDp(blurDp) / BLUR_MAX_DP.toFloat()
        return (1f - t * 0.92f).coerceIn(0.08f, 1f)
    }

    /** 暗化参数 → 遮罩透明度（0..0.9） */
    fun dimAlpha(dimPercent: Int): Float =
        dimPercent.coerceIn(0, DIM_MAX_PERCENT) / DIM_MAX_PERCENT.toFloat() * 0.9f

    /**
     * 背景图入库的采样与缩放尺寸（纯函数，Bitmap 解码在 ChatBackgroundStore）：
     * 先按 2 的幂采样（与 BitmapFactory.inSampleSize 对齐），再把长边缩到
     * [maxLongEdge] 以内。返回 null 表示尺寸非法（无法解码）。
     */
    fun targetSize(width: Int, height: Int, maxLongEdge: Int = IMPORT_MAX_LONG_EDGE): IntArray? {
        if (width <= 0 || height <= 0) return null
        var sample = 1
        var longest = max(width, height)
        while (longest / 2 >= maxLongEdge) {
            sample *= 2
            longest /= 2
        }
        val w = width / sample
        val h = height / sample
        if (max(w, h) <= maxLongEdge) return intArrayOf(w, h)
        val ratio = maxLongEdge.toFloat() / max(w, h)
        val sw = max(1, (w * ratio).toInt())
        val sh = max(1, (h * ratio).toInt())
        return intArrayOf(sw, sh)
    }
}
