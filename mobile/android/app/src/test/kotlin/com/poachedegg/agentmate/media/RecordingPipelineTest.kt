package com.poachedegg.agentmate.media

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 录音管线集成测试：注入脚本化假采样源（PcmSource），验证切段时机、
 * WAV 封装、音量回调与最大段数自动收尾。块长固定 40ms（640 采样 @16kHz）。
 */
class RecordingPipelineTest {

    private val chunkMs = 40L

    /** 脚本化源：按 (振幅, 块数) 依次产出采样；振幅 0 表示静音；0 块的项跳过 */
    private class ScriptedSource(script: List<Pair<Float, Int>>) : PcmSource {
        private val script = script.filter { it.second > 0 }
        private var scriptIndex = 0
        private var chunksLeft = 0

        override fun start() {}

        override fun read(target: ShortArray): Int {
            if (scriptIndex >= script.size) return -1
            if (chunksLeft == 0) chunksLeft = script[scriptIndex].second
            val amplitude = script[scriptIndex].first
            if (amplitude > 0f) {
                val sample = (amplitude * 32768).toInt().toShort()
                target.fill(sample)
            } else {
                target.fill(0)
            }
            chunksLeft--
            if (chunksLeft == 0) scriptIndex++
            return target.size
        }

        override fun stop() {}
        override fun release() {}
    }

    /** 驱动管线到源结束，返回收尾结果与管线本身（可选参数用尾随命名实参传） */
    private fun run(
        vararg script: Pair<Float, Int>,
        config: RecordingConfig = RecordingConfig(),
        levels: ((Float) -> Unit)? = null,
        cuts: ((Int, Long) -> Unit)? = null,
    ): Pair<List<RecordedSegment>, RecordingPipeline> {
        val pipeline = RecordingPipeline(
            source = ScriptedSource(script.toList()),
            config = config,
            listener = if (levels == null && cuts == null) {
                null
            } else {
                object : RecordingPipeline.Listener {
                    override fun onLevel(level: Float) {
                        levels?.invoke(level)
                    }

                    override fun onSegmentCut(index: Int, durationMs: Long) {
                        cuts?.invoke(index, durationMs)
                    }
                }
            },
        )
        pipeline.start()
        while (pipeline.readChunk()) {
            // 循环由源结束或录满段数终止
        }
        return pipeline.finish() to pipeline
    }

    private fun loud(seconds: Float) = 0.5f to ((seconds * 1000 / chunkMs).toInt())

    private fun silence(seconds: Float) = 0f to ((seconds * 1000 / chunkMs).toInt())

    @Test
    fun `不到上限不切段，收尾时最后一段完整落盘`() {
        val (segments, _) = run(loud(10f), silence(5f))

        assertEquals(1, segments.size)
        assertEquals(15_000L, segments[0].durationMs)
        // WAV 总长 = 44 头 + 15 秒 × 16kHz × 2 字节
        assertEquals(44 + 15_000L * 32, segments[0].wav.size.toLong())
        assertEquals("RIFF", String(segments[0].wav, 0, 4, Charsets.US_ASCII))
    }

    @Test
    fun `超过 120 秒且在说话就硬切在 120 秒`() {
        // 120.5 秒全响：硬切出 120 秒整段，剩余 0.48 秒在 finish 时并成第二段
        val (segments, _) = run(loud(120.5f))

        assertEquals(2, segments.size)
        assertEquals(120_000L, segments[0].durationMs)
        assertEquals(480L, segments[1].durationMs)
    }

    @Test
    fun `超过 120 秒遇到静音就切在静音起点`() {
        // 说 119 秒后停顿 1 秒：切段在静音起点，静音本身不进段
        val (segments, _) = run(loud(119f), silence(1f), loud(1f))

        assertEquals(2, segments.size)
        assertEquals(119_040L, segments[0].durationMs)
        assertEquals(1_000L, segments[1].durationMs)
    }

    @Test
    fun `录满最大段数自动收尾`() {
        val (segments, pipeline) = run(
            loud(130f), loud(130f), loud(10f),
            config = RecordingConfig(maxSegments = 2),
        )

        assertEquals(2, segments.size)
        assertEquals(120_000L, segments[0].durationMs)
        assertEquals(120_000L, segments[1].durationMs)
        assertTrue(pipeline.segmentCount == 2)
    }

    @Test
    fun `音量回调与切段回调按块到达`() {
        val levels = ArrayList<Float>()
        val cuts = ArrayList<Pair<Int, Long>>()
        val (_, pipeline) = run(
            loud(120.5f),
            levels = { levels += it },
            cuts = { index, duration -> cuts += index to duration },
        )

        // 全程响块音量恒为 0.5
        assertTrue(levels.first() == 0.5f)
        assertTrue(levels.last() == 0.5f)
        // 切段回调：硬切出 120 秒整段；finish 时剩余 0.48 秒也报一次收尾
        assertEquals(2, cuts.size)
        assertEquals(1 to 120_000L, cuts[0])
        assertEquals(2 to 480L, cuts[1])
        assertEquals(2, pipeline.segmentCount)
    }

    @Test
    fun `空录音收尾不产生段`() {
        val (segments, _) = run(loud(0f))

        assertTrue(segments.isEmpty())
    }

    @Test
    fun `整段纯静音不产出段`() {
        // 从头到尾没有出声块：不产 40ms 静音脏段，但墙钟仍按真实录音时长累计
        val (segments, pipeline) = run(silence(5f))

        assertTrue(segments.isEmpty())
        assertEquals(0, pipeline.segmentCount)
        assertEquals(5_000L, pipeline.totalRecordedMs)
    }

    @Test
    fun `出声段里的前导静音保留`() {
        // 只有整段都没有出声块才丢弃；段内前导静音随段保留
        val (segments, _) = run(silence(1f), loud(2f))

        assertEquals(1, segments.size)
        assertEquals(3_000L, segments[0].durationMs)
    }

    @Test
    fun `总时长按墙钟累计含静音`() {
        val (segments, pipeline) = run(loud(119f), silence(1f), loud(2f))

        // 墙钟总量含静音；切段只保留到静音起点，各段合计比墙钟少静音部分
        assertEquals(122_000L, pipeline.totalRecordedMs)
        assertEquals(121_040L, segments.sumOf { it.durationMs })
    }

    @Test
    fun `121 秒全响切出 120 秒整段加 1 秒尾段`() {
        val (segments, _) = run(loud(121f))
        assertEquals(2, segments.size)
        assertEquals(120_000L, segments[0].durationMs)
        assertEquals(1_000L, segments[1].durationMs)
    }

    @Test
    fun `轻声块不足切段阈值不算纯静音`() {
        // 0.02 达不到 0.04 的切段静音阈值，但高于「整段是否出声」的低阈值：
        // 轻声说话不能被当纯静音整段丢弃（修复前该段会被丢成 0 段）
        val (segments, _) = run(0.02f to 50)
        assertEquals(1, segments.size)
        assertEquals(2_000L, segments[0].durationMs)
    }

    @Test
    fun `源提前结束不算录满上限`() {
        // 只录了 1 秒源就结束：是读结束而非录满 20 段，调用方按读错误处置；
        // finish 手动收尾后也不应把「段数不足」误标成录满
        val (_, pipeline) = run(loud(1f))
        assertTrue(!pipeline.reachedSegmentLimit)
    }

    @Test
    fun `录满上限置位标记`() {
        val (_, pipeline) = run(
            loud(130f),
            config = RecordingConfig(maxSegments = 2),
        )
        assertTrue(pipeline.reachedSegmentLimit)
    }

    /** stop 抛异常的源：验证 finish 的 try/finally 释放与段保留 */
    private class ExplodingStopSource : PcmSource {
        var released = false

        override fun start() {}

        override fun read(target: ShortArray): Int {
            target.fill(1000)
            return target.size
        }

        override fun stop() {
            throw IllegalStateException("stop 失败")
        }

        override fun release() {
            released = true
        }
    }

    @Test
    fun `finish 时源停止抛异常不丢段且必释放`() {
        val source = ExplodingStopSource()
        val pipeline = RecordingPipeline(source = source)
        pipeline.start()
        repeat(10) { pipeline.readChunk() }

        // source.stop() 抛异常：已录的段照样交出，release 必须执行（不泄漏）
        val segments = pipeline.finish()
        assertEquals(1, segments.size)
        assertTrue(source.released)
    }

    /** 每块用「全局块序号」填充采样值：切段两侧拼起来应连续、无重叠无丢失 */
    private class ChunkIndexedSource(private val totalChunks: Int) : PcmSource {
        private var index = 0
        override fun start() {}
        override fun read(target: ShortArray): Int {
            if (index >= totalChunks) return -1
            target.fill(index.toShort())
            index++
            return target.size
        }
        override fun stop() {}
        override fun release() {}
    }

    @Test
    fun `切段边界两侧采样连续不重叠`() {
        val chunkSamples = 640
        val pipeline = RecordingPipeline(
            source = ChunkIndexedSource(totalChunks = 3010),
            config = RecordingConfig(),
        )
        pipeline.start()
        while (pipeline.readChunk()) {
            // 循环由源结束或录满段数终止
        }
        val segments = pipeline.finish()

        // 硬切在 120 秒（恰好 3000 块），剩 10 块在收尾时并成第二段
        assertEquals(2, segments.size)
        assertEquals(120_000L, segments[0].durationMs)
        assertEquals(400L, segments[1].durationMs)
        val first = decodePcm(segments[0].wav)
        val second = decodePcm(segments[1].wav)
        assertEquals(3000 * chunkSamples, first.size)
        assertEquals(10 * chunkSamples, second.size)
        // 每块的首个采样值都等于该块的全局序号：段间边界必须严丝合缝
        for (chunkIndex in 0 until 3000) {
            assertEquals(chunkIndex.toShort(), first[chunkIndex * chunkSamples])
        }
        assertEquals(2999.toShort(), first[first.size - 1])
        for (chunkIndex in 0 until 10) {
            assertEquals((3000 + chunkIndex).toShort(), second[chunkIndex * chunkSamples])
        }
    }

    /** 解出 WAV 里 data 块的 16 位小端 PCM 采样 */
    private fun decodePcm(wav: ByteArray): ShortArray {
        val pcm = wav.copyOfRange(WavCodec.HEADER_BYTES, wav.size)
        val samples = ShortArray(pcm.size / 2)
        for (i in samples.indices) {
            samples[i] = ((pcm[i * 2].toInt() and 0xFF) or (pcm[i * 2 + 1].toInt() shl 8)).toShort()
        }
        return samples
    }
}
