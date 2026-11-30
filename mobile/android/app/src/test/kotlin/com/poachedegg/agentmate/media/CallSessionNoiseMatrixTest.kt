package com.poachedegg.agentmate.media

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 噪声场景矩阵（P1-3 的回归防线）：噪声电平 × 开麦爆点 × 起说时机 × 说话音量
 * × 灵敏度档位的表驱动场景——纯噪声格必须 0 次识别且至多一次灵敏度提示
 * （计费红线：稳定环境声不送识别），说话格恰好 1 次识别。语音块按「两响一轻」
 * 交替起伏模拟真实说话；恒定电平代表风扇/车噪等稳定环境声。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class CallSessionNoiseMatrixTest {

    private fun matrixTest(block: suspend TestScope.() -> Unit): TestResult =
        runTest(UnconfinedTestDispatcher()) { block() }

    // ---- 与 CallSessionTest 同构的桩 ----

    private class FakeCallRecorder : VoiceRecorder {
        val recordingFlow = MutableStateFlow(false)
        val levelFlow = MutableStateFlow(0f)
        val durationFlow = MutableStateFlow(0L)
        val autoFinishedFlow = MutableSharedFlow<RecorderAutoFinish>(extraBufferCapacity = 1)

        override val recording: StateFlow<Boolean> = recordingFlow
        override val level: StateFlow<Float> = levelFlow
        override val totalDurationMs: StateFlow<Long> = durationFlow
        override val segmentCount: StateFlow<Int> = MutableStateFlow(0)
        override val autoFinished: SharedFlow<RecorderAutoFinish> = autoFinishedFlow

        var startCalls = 0
        var releaseCalls = 0
        var resultSegments: List<RecordedSegment> = emptyList()

        override fun start() {
            if (recordingFlow.value) return
            startCalls += 1
            recordingFlow.value = true
        }

        override fun requestStop() {
            recordingFlow.value = false
        }

        override suspend fun awaitResult(): List<RecordedSegment> = resultSegments

        override fun release() {
            releaseCalls += 1
            recordingFlow.value = false
        }

        fun feed(level: Float, stepMs: Long = 40L) {
            levelFlow.value = level
            durationFlow.value += stepMs
        }
    }

    private class CountingTranscriber {
        val calls = mutableListOf<ByteArray>()
        suspend fun transcribe(wav: ByteArray): Result<String> {
            calls += wav
            return Result.success("识别文字")
        }
    }

    private class FakeCallPort : CallPort {
        val signals = MutableSharedFlow<CallStreamSignal>(extraBufferCapacity = 16)
        val speechActiveFlow = MutableStateFlow(false)
        val failures = MutableSharedFlow<Throwable>(replay = 1, extraBufferCapacity = 4)

        override fun sendUserText(text: String): CallSendOutcome = CallSendOutcome.ACCEPTED
        override fun stopGeneration() = Unit
        override fun stopSpeech() {
            speechActiveFlow.value = false
        }
        override val streamSignals: SharedFlow<CallStreamSignal> = signals
        override val speechActive: StateFlow<Boolean> = speechActiveFlow
        override fun isSpeechActive(): Boolean = speechActiveFlow.value
        override fun speechSentenceIndex(): Int = 0
        override val speechFailures: SharedFlow<Throwable> = failures
        override fun speakSentences(sentences: List<String>) {
            if (sentences.isNotEmpty()) speechActiveFlow.value = true
        }
    }

    /** 矩阵的一行：场景描述 + 期望（识别次数、稳定噪声提示次数） */
    private data class NoiseRow(
        val name: String,
        /** 持续环境声电平（0 = 安静） */
        val noise: Float,
        /** 开麦首块满幅爆点 */
        val pop: Boolean,
        /** 起说时刻（毫秒；null = 全程不说话） */
        val speakAtMs: Long?,
        /** 说话块音量（按两响一轻起伏） */
        val speechVolume: Float,
        val sensitivity: MicSensitivity,
        val expectedTranscribes: Int,
        val expectedNoisyHints: Int,
    )

    private val rows = listOf(
        // 稳定噪声高于阈值、无人说话：0 识别，整通恰好一次「调低灵敏度」提示
        NoiseRow("恒定噪声0.05_不说话_中档", 0.05f, false, null, 0f, MicSensitivity.MEDIUM, 0, 1),
        NoiseRow("恒定噪声0.05_爆点_不说话_中档", 0.05f, true, null, 0f, MicSensitivity.MEDIUM, 0, 1),
        NoiseRow("恒定噪声0.10_不说话_中档", 0.10f, false, null, 0f, MicSensitivity.MEDIUM, 0, 1),
        // 说话格：恰好 1 次识别（起伏大 → 长句送出前 20 秒）
        NoiseRow("恒定噪声0.05_开麦即说_中档", 0.05f, false, 0L, 0.6f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("恒定噪声0.05_爆点_开麦即说_中档", 0.05f, true, 0L, 0.6f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("恒定噪声0.05_1秒后说话_中档", 0.05f, false, 1_000L, 0.6f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("恒定噪声0.05_3秒后说话_小声_中档", 0.05f, false, 3_000L, 0.2f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("恒定噪声0.10_1秒后说话_中档", 0.10f, false, 1_000L, 0.6f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("恒定噪声0.02_低于阈值_说话_中档", 0.02f, false, 1_000L, 0.6f, MicSensitivity.MEDIUM, 1, 0),
        NoiseRow("安静_1秒后说话_中档", 0f, false, 1_000L, 0.2f, MicSensitivity.MEDIUM, 1, 0),
        // 低于阈值的稳定噪声 + 不说话：连出声都不算，无提示（不吵到用户）
        NoiseRow("恒定噪声0.02_不说话_中档", 0.02f, false, null, 0f, MicSensitivity.MEDIUM, 0, 0),
        // 爆点在暖机窗里：即使满幅也不开启识别
        NoiseRow("安静_爆点_不说话_中档", 0f, true, null, 0f, MicSensitivity.MEDIUM, 0, 0),
        // 低灵敏度档（0.08）：0.05 噪声直接静音，说话（0.6）仍能被听到
        NoiseRow("恒定噪声0.05_说话_低档", 0.05f, false, 1_000L, 0.6f, MicSensitivity.LOW, 1, 0),
        NoiseRow("恒定噪声0.05_不说话_低档", 0.05f, false, null, 0f, MicSensitivity.LOW, 0, 0),
        // 高灵敏度档（0.012）：0.02 的轻噪声高于阈值且恒定 → 丢弃并提示一次
        NoiseRow("恒定噪声0.02_不说话_高档", 0.02f, false, null, 0f, MicSensitivity.HIGH, 0, 1),
        NoiseRow("安静_说话_高档", 0f, false, 1_000L, 0.2f, MicSensitivity.HIGH, 1, 0),
    )

    @Test
    fun `噪声场景矩阵_纯噪声零识别至多一次提示_说话恰好一次识别`() = matrixTest {
        for (row in rows) {
            val recorder = FakeCallRecorder()
            val port = FakeCallPort()
            val transcriber = CountingTranscriber()
            recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 20_000))
            val session = CallSession(
                parentScope = backgroundScope,
                port = port,
                transcriber = { wav -> transcriber.transcribe(wav) },
                recorder = recorder,
                sensitivity = row.sensitivity,
            )
            session.start()

            var noisyHintEvents = 0
            var prevHint: CallHint? = null
            // 45 秒足够纯噪声格走完两次 20 秒窗（提示只发一次），说话格走完 20 秒长句窗
            val totalBlocks = 1_125L
            var speechBlock = 0
            for (i in 1..totalBlocks) {
                val nowMs = i * 40L
                val level = when {
                    row.pop && i == 1L -> 0.9f
                    row.speakAtMs != null && nowMs > row.speakAtMs -> {
                        // 两响一轻：模拟真实说话的音节起伏（恒定电平会被当噪声丢弃）
                        val light = speechBlock % 3 == 2
                        speechBlock += 1
                        if (light) row.speechVolume * 0.2f else row.speechVolume
                    }
                    else -> row.noise
                }
                recorder.feed(level)
                val hint = session.state.value.hint
                if (hint == CallHint.NOISY_ENVIRONMENT && prevHint != CallHint.NOISY_ENVIRONMENT) {
                    noisyHintEvents += 1
                }
                prevHint = hint
            }
            session.end()

            assertEquals(
                "${row.name}: 识别次数",
                row.expectedTranscribes,
                transcriber.calls.size,
            )
            assertEquals(
                "${row.name}: 稳定噪声提示次数",
                row.expectedNoisyHints,
                noisyHintEvents,
            )
            // 计费红线的守门断言：任何格至多提示一次
            org.junit.Assert.assertTrue(
                "${row.name}: 提示至多一次",
                noisyHintEvents <= 1,
            )
        }
    }
}
