package com.poachedegg.agentmate.media

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** WAV 头封装测试：标准 44 字节头、小端字段与 PCM 长度 */
class WavCodecTest {

    @Test
    fun `标准头的字段与大小端序`() {
        val header = WavCodec.wavHeader(
            sampleRate = 16_000,
            channels = 1,
            bitsPerSample = 16,
            pcmLength = 1000,
        )

        assertEquals(WavCodec.HEADER_BYTES, header.size)
        // RIFF / WAVE 魔数
        assertEquals("RIFF", String(header, 0, 4, Charsets.US_ASCII))
        assertEquals("WAVE", String(header, 8, 4, Charsets.US_ASCII))
        assertEquals("fmt ", String(header, 12, 4, Charsets.US_ASCII))
        assertEquals("data", String(header, 36, 4, Charsets.US_ASCII))

        // RIFF 块长 = 36 + data 长度（小端）
        assertEquals(36 + 1000, header.readIntLe(4))
        // fmt 块长 16、音频格式 PCM=1、单声道
        assertEquals(16, header.readIntLe(16))
        assertEquals(1, header.readShortLe(20))
        assertEquals(1, header.readShortLe(22))
        // 采样率、字节率（16000×1×16/8=32000）、块对齐（2）、位深
        assertEquals(16_000, header.readIntLe(24))
        assertEquals(32_000, header.readIntLe(28))
        assertEquals(2, header.readShortLe(32))
        assertEquals(16, header.readShortLe(34))
        // data 块长
        assertEquals(1000, header.readIntLe(40))
    }

    @Test
    fun `PCM 加头后总长与首尾内容不变`() {
        val pcm = ByteArray(96) { it.toByte() }
        val wav = WavCodec.encodePcmToWav(pcm, sampleRate = 16_000)

        assertEquals(WavCodec.HEADER_BYTES + pcm.size, wav.size)
        assertEquals("RIFF", String(wav, 0, 4, Charsets.US_ASCII))
        // 头之后的数据与输入一致
        for (i in pcm.indices) {
            assertEquals(pcm[i], wav[WavCodec.HEADER_BYTES + i])
        }
    }

    @Test
    fun `立体声按声道数算字节率`() {
        val header = WavCodec.wavHeader(
            sampleRate = 44_100,
            channels = 2,
            bitsPerSample = 16,
            pcmLength = 0,
        )
        assertEquals(44_100, header.readIntLe(24))
        // 44100×2×16/8 = 176400
        assertEquals(176_400, header.readIntLe(28))
        assertEquals(4, header.readShortLe(32))
    }

    private fun ByteArray.readIntLe(offset: Int): Int =
        (this[offset].toInt() and 0xFF) or
            ((this[offset + 1].toInt() and 0xFF) shl 8) or
            ((this[offset + 2].toInt() and 0xFF) shl 16) or
            ((this[offset + 3].toInt() and 0xFF) shl 24)

    private fun ByteArray.readShortLe(offset: Int): Int =
        (this[offset].toInt() and 0xFF) or ((this[offset + 1].toInt() and 0xFF) shl 8)
}

/** 切段决策测试：120 秒上限前不切；到上限后有静音按静音起点切，找不到就硬切 */
class SegmentPlannerTest {

    private val config = RecordingConfig()

    @Test
    fun `未到上限时静音不切段`() {
        val planner = SegmentPlanner(config)
        // 静音 1 秒、已录 100 秒：不到 120 秒都不切
        var elapsed = 0L
        repeat(25) {
            elapsed += 40L
            assertEquals(null, planner.onChunk(elapsed, 0f))
        }
        // 恢复出声继续录，静音被打断
        assertEquals(null, planner.onChunk(elapsed + 40L, 0.5f))
    }

    @Test
    fun `到上限时一直在说话就硬切在 120 秒`() {
        val planner = SegmentPlanner(config)
        var elapsed = 0L
        // 120 秒前的响块都不切
        repeat(2999) {
            elapsed += 40L
            assertEquals(null, planner.onChunk(elapsed, 0.5f))
        }
        // 第 3000 块累计恰好 120 秒且正出声：硬切在上限
        elapsed += 40L
        assertEquals(120_000L, planner.onChunk(elapsed, 0.5f))
    }

    @Test
    fun `到上限时静音已满 0_6 秒就切在静音起点`() {
        val planner = SegmentPlanner(config)
        var elapsed = 0L
        // 说出 119 秒（2975 块）
        repeat(2975) {
            elapsed += 40L
            planner.onChunk(elapsed, 0.5f)
        }
        // 静音开始：起点记在第一块静音块累计处；静音满 0.6 秒前不切
        var cutAt: Long? = null
        repeat(25) {
            elapsed += 40L
            val cut = planner.onChunk(elapsed, 0f)
            if (cut != null) cutAt = cut
        }
        // 第 25 块静音时累计到 120 秒、静音已持续 960ms：切在静音起点
        assertEquals(120_000L, elapsed)
        assertEquals(119_040L, cutAt)
    }

    @Test
    fun `到上限时静音不足 0_6 秒要等静音满再切`() {
        val planner = SegmentPlanner(config)
        var elapsed = 0L
        // 说出 119.52 秒（2988 块）
        repeat(2988) {
            elapsed += 40L
            planner.onChunk(elapsed, 0.5f)
        }
        // 静音 16 块后才满 0.6 秒（起点记在首块静音块末尾）；期间累计已到 120 秒也不硬切
        var cutAt: Long? = null
        repeat(16) {
            elapsed += 40L
            val cut = planner.onChunk(elapsed, 0f)
            if (cut != null) cutAt = cut
        }
        assertEquals(120_160L, elapsed)
        assertEquals(119_560L, cutAt)
    }

    @Test
    fun `切过一段后状态复位`() {
        val planner = SegmentPlanner(config)
        planner.onChunk(120_000L, 0f)
        assertTrue(planner.silenceStartMs != null)
        planner.reset()
        assertEquals(null, planner.silenceStartMs)
    }
}
