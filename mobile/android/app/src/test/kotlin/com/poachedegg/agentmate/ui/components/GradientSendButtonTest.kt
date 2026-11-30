package com.poachedegg.agentmate.ui.components

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** 发送按钮两态的视觉语义：禁用态必须去掉渐变、降透明度，与可用态一眼可辨 */
class GradientSendButtonTest {

    @Test
    fun `可用态用渐变白图标且不透明`() {
        val v = sendButtonVisual(enabled = true)
        assertTrue(v.usesGradient)
        assertTrue(v.iconOnColor)
        assertEquals(1f, v.alpha, 0f)
    }

    @Test
    fun `禁用态去渐变降透明度`() {
        val v = sendButtonVisual(enabled = false)
        assertFalse(v.usesGradient)
        assertFalse(v.iconOnColor)
        assertTrue(v.alpha < 1f)
    }
}
