package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/** 回复语气枚举的契约解析：wire 值一一对应，缺失 / 未知按调用方默认兜底 */
class ReplyToneTest {

    @Test
    fun `契约wire值与枚举一一对应`() {
        assertEquals("auto", ReplyTone.AUTO.wire)
        assertEquals("warm", ReplyTone.WARM.wire)
        assertEquals("professional", ReplyTone.PROFESSIONAL.wire)
        assertEquals("concise", ReplyTone.CONCISE.wire)
        assertEquals("playful", ReplyTone.PLAYFUL.wire)
        assertEquals("gentle", ReplyTone.GENTLE.wire)
        assertEquals("custom", ReplyTone.CUSTOM.wire)
        // 契约七个取值一个不多一个不少
        assertEquals(7, ReplyTone.entries.size)
    }

    @Test
    fun `fromWire已知值返回对应枚举`() {
        ReplyTone.entries.forEach { tone ->
            assertEquals(tone, ReplyTone.fromWire(tone.wire))
        }
    }

    @Test
    fun `fromWire缺失或空串返回null由调用方给默认`() {
        // null = 智能体「跟随我的设置」；用户偏好侧调用方以 ?: AUTO 兜底
        assertNull(ReplyTone.fromWire(null))
        assertNull(ReplyTone.fromWire(""))
    }

    @Test
    fun `fromWire未知值返回null不猜语义`() {
        // 服务端后续新增的取值，老版本 App 不认识：按默认处理并记警告日志
        assertNull(ReplyTone.fromWire("brand_new_tone"))
        assertNull(ReplyTone.fromWire("WARM"))
        assertNull(ReplyTone.fromWire("follow"))
    }

    @Test
    fun `用户偏好侧缺失与未知兜底为自适应`() {
        // 与 UserPreferenceRepositoryImpl.toDomain 同一表达式，固化口径
        assertEquals(ReplyTone.AUTO, ReplyTone.fromWire(null) ?: ReplyTone.AUTO)
        assertEquals(ReplyTone.AUTO, ReplyTone.fromWire("brand_new_tone") ?: ReplyTone.AUTO)
        assertEquals(ReplyTone.WARM, ReplyTone.fromWire("warm") ?: ReplyTone.AUTO)
    }
}
