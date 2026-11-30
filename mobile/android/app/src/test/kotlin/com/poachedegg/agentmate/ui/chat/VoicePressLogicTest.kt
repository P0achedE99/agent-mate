package com.poachedegg.agentmate.ui.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 语音输入按钮的按压决策（G3）：按住说话（松开结束）、点一下开始再点一下
 * 结束（短按转点按模式）、120 秒自动结束的相位复位。
 */
class VoicePressLogicTest {

    @Test
    fun `空闲按下开始录音进入按住相位`() {
        val (phase, action) = onVoicePressDown(VoicePressPhase.IDLE)
        assertEquals(VoicePressPhase.RECORDING_HOLD, phase)
        assertTrue(action is VoicePressAction.Start)
    }

    @Test
    fun `按住超过阈值松开结束录音`() {
        val (phase, action) = onVoicePressUp(VoicePressPhase.RECORDING_HOLD, heldMs = 1_200)
        assertEquals(VoicePressPhase.IDLE, phase)
        assertTrue(action is VoicePressAction.Stop)
    }

    @Test
    fun `短按松开转点按模式继续录音`() {
        val (phase, action) = onVoicePressUp(VoicePressPhase.RECORDING_HOLD, heldMs = 120)
        assertEquals(VoicePressPhase.RECORDING_TOGGLE, phase)
        assertTrue(action is VoicePressAction.None)
    }

    @Test
    fun `点按模式再次按下结束录音`() {
        val (phase, action) = onVoicePressDown(VoicePressPhase.RECORDING_TOGGLE)
        assertEquals(VoicePressPhase.IDLE, phase)
        assertTrue(action is VoicePressAction.Stop)
    }

    @Test
    fun `阈值边界的短按进入点按模式`() {
        val (phase, _) = onVoicePressUp(VoicePressPhase.RECORDING_HOLD, heldMs = VOICE_TAP_MODE_MS - 1)
        assertEquals(VoicePressPhase.RECORDING_TOGGLE, phase)
        val (longPhase, longAction) = onVoicePressUp(VoicePressPhase.RECORDING_HOLD, heldMs = VOICE_TAP_MODE_MS)
        assertEquals(VoicePressPhase.IDLE, longPhase)
        assertTrue(longAction is VoicePressAction.Stop)
    }

    @Test
    fun `自动结束把所有录音相位复位并请求停止`() {
        for (phase in listOf(VoicePressPhase.RECORDING_HOLD, VoicePressPhase.RECORDING_TOGGLE)) {
            val (next, action) = onVoiceAutoStop(phase)
            assertEquals(VoicePressPhase.IDLE, next)
            assertTrue(action is VoicePressAction.Stop)
        }
        val (idlePhase, idleAction) = onVoiceAutoStop(VoicePressPhase.IDLE)
        assertEquals(VoicePressPhase.IDLE, idlePhase)
        assertTrue(idleAction is VoicePressAction.None)
    }

    @Test
    fun `按住相位下的重复按下不重复触发`() {
        val (phase, action) = onVoicePressDown(VoicePressPhase.RECORDING_HOLD)
        assertEquals(VoicePressPhase.RECORDING_HOLD, phase)
        assertTrue(action is VoicePressAction.None)
    }

    @Test
    fun `时长格式化为分秒`() {
        assertEquals("0:00", formatVoiceDuration(0))
        assertEquals("0:05", formatVoiceDuration(5_400))
        assertEquals("1:01", formatVoiceDuration(61_000))
        assertEquals("2:00", formatVoiceDuration(120_000))
    }
}
