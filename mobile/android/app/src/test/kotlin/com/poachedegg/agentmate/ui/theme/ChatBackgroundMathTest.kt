package com.poachedegg.agentmate.ui.theme

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 聊天背景图参数 → 显示效果映射的验收（纯 JVM）：
 * 亮度（ColorMatrix 缩放）、模糊度（真模糊半径与降级缩放倍率）、
 * 暗化遮罩透明度、以及入库缩放尺寸的计算规则。
 */
class ChatBackgroundMathTest {

    @Test
    fun `亮度缩放系数的映射与截断`() {
        assertEquals(1.0f, ChatBackgroundMath.brightnessScale(0), 1e-6f)
        assertEquals(0.0f, ChatBackgroundMath.brightnessScale(-100), 1e-6f)
        assertEquals(2.0f, ChatBackgroundMath.brightnessScale(100), 1e-6f)
        assertEquals(1.5f, ChatBackgroundMath.brightnessScale(50), 1e-6f)
        assertEquals(0.5f, ChatBackgroundMath.brightnessScale(-50), 1e-6f)
        // 超范围参数截断而不是放大效果
        assertEquals(0.0f, ChatBackgroundMath.brightnessScale(-200), 1e-6f)
        assertEquals(2.0f, ChatBackgroundMath.brightnessScale(300), 1e-6f)
    }

    @Test
    fun `亮度矩阵是对角缩放且保持透明通道`() {
        val matrix = ChatBackgroundMath.brightnessColorMatrix(50)
        assertEquals(20, matrix.size)
        assertEquals(1.5f, matrix[0], 1e-6f)
        assertEquals(1.5f, matrix[6], 1e-6f)
        assertEquals(1.5f, matrix[12], 1e-6f)
        assertEquals(1.0f, matrix[18], 1e-6f)
        // 偏移列全 0：亮度只做缩放
        assertEquals(0f, matrix[4], 1e-6f)
        assertEquals(0f, matrix[9], 1e-6f)
        assertEquals(0f, matrix[14], 1e-6f)
    }

    @Test
    fun `模糊半径与降级缩放倍率的映射`() {
        assertEquals(0, ChatBackgroundMath.blurRadiusDp(0))
        assertEquals(25, ChatBackgroundMath.blurRadiusDp(25))
        assertEquals(25, ChatBackgroundMath.blurRadiusDp(99))
        assertEquals(0, ChatBackgroundMath.blurRadiusDp(-5))

        // 降级倍率：0 不缩、25 缩到 8%、单调递减且不出界
        assertEquals(1.0f, ChatBackgroundMath.downscaleFactor(0), 1e-6f)
        assertEquals(0.08f, ChatBackgroundMath.downscaleFactor(25), 1e-3f)
        val f10 = ChatBackgroundMath.downscaleFactor(10)
        val f20 = ChatBackgroundMath.downscaleFactor(20)
        assertTrue("$f10 应大于 $f20", f10 > f20)
        assertTrue(f10 in 0.08f..1f)
    }

    @Test
    fun `暗化遮罩透明度上限为零点九`() {
        assertEquals(0.0f, ChatBackgroundMath.dimAlpha(0), 1e-6f)
        assertEquals(0.45f, ChatBackgroundMath.dimAlpha(50), 1e-6f)
        assertEquals(0.9f, ChatBackgroundMath.dimAlpha(100), 1e-6f)
        assertEquals(0.9f, ChatBackgroundMath.dimAlpha(120), 1e-6f)
    }

    @Test
    fun `入库尺寸按二的幂采样再缩到长边上限`() {
        assertNull(ChatBackgroundMath.targetSize(0, 100))
        assertNull(ChatBackgroundMath.targetSize(-1, -1))

        // 小图不缩放
        assertEquals(listOf(800, 600), ChatBackgroundMath.targetSize(800, 600)?.toList())

        // 3200x1600：先采样一半，长边已在 1600 以内
        assertEquals(listOf(1600, 800), ChatBackgroundMath.targetSize(3200, 1600)?.toList())

        // 采样后仍超上限：再线性缩到长边 1600
        val wide = ChatBackgroundMath.targetSize(6000, 2000)!!
        assertEquals(1600, maxOf(wide[0], wide[1]))
        // 采样 2 的幂：6000/2=3000、2000/2=1000 → 3000 仍 > 1600 → 线性缩到 1600x533
        assertEquals(listOf(1600, 533), wide.toList())

        // 竖图同样以长边为准
        val tall = ChatBackgroundMath.targetSize(1080, 4000)!!
        assertEquals(1600, maxOf(tall[0], tall[1]))
    }
}
