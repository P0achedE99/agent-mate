package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.model.VoiceNoteSource
import com.poachedegg.agentmate.model.VoiceNoteStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** 速记展示折算测试：状态徽标、轮询判定、时长格式与回听地址过期判断 */
class VoiceNoteUiLogicTest {

    @Test
    fun `转写优先于整理的徽标折算`() {
        assertEquals(VoiceNoteBadge.TRANSCRIBING, badgeOf(VoiceNoteStatus.PENDING, VoiceNoteRefineStatus.READY))
        assertEquals(VoiceNoteBadge.TRANSCRIBING, badgeOf(VoiceNoteStatus.TRANSCRIBING, VoiceNoteRefineStatus.FAILED))
        assertEquals(VoiceNoteBadge.FAILED, badgeOf(VoiceNoteStatus.FAILED, VoiceNoteRefineStatus.NONE))
        assertEquals(VoiceNoteBadge.READY, badgeOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.NONE))
        assertEquals(VoiceNoteBadge.READY, badgeOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.READY))
    }

    @Test
    fun `就绪后的整理进展有自己的徽标`() {
        assertEquals(VoiceNoteBadge.REFINE_ONGOING, badgeOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.PENDING))
        assertEquals(VoiceNoteBadge.REFINE_ONGOING, badgeOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.PROCESSING))
        assertEquals(VoiceNoteBadge.REFINE_FAILED, badgeOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.FAILED))
    }

    @Test
    fun `未知状态兜底不崩溃`() {
        assertEquals(VoiceNoteStatus.PENDING, VoiceNoteStatus.fromWire("whatever"))
        assertEquals(VoiceNoteRefineStatus.NONE, VoiceNoteRefineStatus.fromWire("whatever"))
        // 来源未知兜底为录音，不让脏数据破坏既有界面路径
        assertEquals(VoiceNoteSource.AUDIO, VoiceNoteSource.fromWire("whatever"))
        assertEquals(VoiceNoteSource.TEXT, VoiceNoteSource.fromWire("text"))
    }

    @Test
    fun `非终态需要轮询`() {
        assertTrue(shouldPoll(VoiceNoteStatus.PENDING, VoiceNoteRefineStatus.NONE))
        assertTrue(shouldPoll(VoiceNoteStatus.TRANSCRIBING, VoiceNoteRefineStatus.NONE))
        // 转写就绪但整理在进行中：仍要轮询
        assertTrue(shouldPoll(VoiceNoteStatus.READY, VoiceNoteRefineStatus.PENDING))
        assertTrue(shouldPoll(VoiceNoteStatus.READY, VoiceNoteRefineStatus.PROCESSING))
        // 双终态不再轮询
        assertFalse(shouldPoll(VoiceNoteStatus.READY, VoiceNoteRefineStatus.READY))
        assertFalse(shouldPoll(VoiceNoteStatus.READY, VoiceNoteRefineStatus.NONE))
        assertFalse(shouldPoll(VoiceNoteStatus.FAILED, VoiceNoteRefineStatus.FAILED))
    }

    @Test
    fun `时长格式为分秒`() {
        assertEquals("0:00", formatDuration(0))
        assertEquals("0:59", formatDuration(59_999))
        assertEquals("2:00", formatDuration(120_000))
        assertEquals("40:00", formatDuration(2_400_000))
        assertEquals("1:01:01", formatDuration(3_661_000))
    }

    @Test
    fun `回听地址新鲜度判断`() {
        val now = 1_000_000_000L
        // 从未拿到过地址：视为过期
        assertTrue(needsAudioUrlRefresh(fetchedAtMs = 0, nowMs = now))
        // 刚拿到：新鲜
        assertFalse(needsAudioUrlRefresh(fetchedAtMs = now, nowMs = now))
        // 9 分钟内：新鲜（TTL 取 9.5 分钟，早于服务端 10 分钟过期）
        assertFalse(needsAudioUrlRefresh(fetchedAtMs = now - 9 * 60_000, nowMs = now))
        // 超过 TTL：过期
        assertTrue(needsAudioUrlRefresh(fetchedAtMs = now - AUDIO_URL_TTL_MS, nowMs = now))
    }

    @Test
    fun `段文件名带序号便于辨认`() {
        assertEquals("voice-note-abc-seg2.wav", segmentFileName("abc", 2))
    }

    @Test
    fun `语音保留期判断按创建时刻满7天`() {
        // 2026-01-01T00:00:00Z 创建；第 7 天整点及之后算超期（播放失败按过期占位）
        val createdAt = "2026-01-01T00:00:00Z"
        val at6days = java.time.Instant.parse("2026-01-07T00:00:00Z").toEpochMilli()
        val at7days = java.time.Instant.parse("2026-01-08T00:00:00Z").toEpochMilli()
        assertFalse(isVoiceNoteBeyondRetention(createdAt, at6days))
        assertTrue(isVoiceNoteBeyondRetention(createdAt, at7days))
        // 解析不出创建时间：按未超期处理（宁可提示重试也不误标过期）
        assertFalse(isVoiceNoteBeyondRetention(null, at7days))
        assertFalse(isVoiceNoteBeyondRetention("not-a-time", at7days))
    }

    private fun noteOf(
        status: VoiceNoteStatus,
        refine: VoiceNoteRefineStatus,
        source: VoiceNoteSource = VoiceNoteSource.AUDIO,
    ) = VoiceNote(
        id = "n-1",
        title = "速记",
        status = status,
        source = source,
        errorMessage = null,
        segmentCount = 1,
        durationMs = 1_000,
        text = "",
        refinedText = null,
        refineStatus = refine,
        refineInstruction = null,
        tags = emptyList(),
        audioUrls = listOf("http://x"),
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        transcribedAt = null,
    )

    @Test
    fun `按整条速记折算徽标`() {
        assertEquals(VoiceNoteBadge.REFINE_ONGOING, badgeOf(noteOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.PROCESSING)))
    }

    // ---- 文字速记（source=text）----

    @Test
    fun `文字速记不显示时长与逐段回听`() {
        val textNote = noteOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.NONE, source = VoiceNoteSource.TEXT)
        assertTrue(isTextNote(textNote))
        assertFalse(showsDuration(textNote))
        assertFalse(showsAudioSection(textNote))
        // 录音速记维持既有形态
        val audioNote = noteOf(VoiceNoteStatus.READY, VoiceNoteRefineStatus.NONE)
        assertFalse(isTextNote(audioNote))
        assertTrue(showsDuration(audioNote))
        assertTrue(showsAudioSection(audioNote))
    }

    @Test
    fun `写文字速记表单的前置校验`() {
        assertEquals(VoiceNoteTextFormError.TEXT_REQUIRED, validateVoiceNoteTextForm("   "))
        assertEquals(VoiceNoteTextFormError.TEXT_REQUIRED, validateVoiceNoteTextForm(""))
        assertEquals(
            VoiceNoteTextFormError.TEXT_TOO_LONG,
            validateVoiceNoteTextForm("字".repeat(VOICE_NOTE_TEXT_MAX + 1)),
        )
        assertNull(validateVoiceNoteTextForm("粘贴的会议记录"))
        assertNull(validateVoiceNoteTextForm("字".repeat(VOICE_NOTE_TEXT_MAX)))
    }

    @Test
    fun `标签输入按中英文逗号拆分并去空项`() {
        assertEquals(listOf("工作", "会议"), splitTagInput(" 工作，会议 "))
        assertEquals(listOf("a", "b"), splitTagInput("a,b"))
        assertTrue(splitTagInput(" ， , ").isEmpty())
    }
}
