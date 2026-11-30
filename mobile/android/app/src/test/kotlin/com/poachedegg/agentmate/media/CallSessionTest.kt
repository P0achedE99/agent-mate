package com.poachedegg.agentmate.media

import com.poachedegg.agentmate.data.remote.ApiException
import kotlinx.coroutines.CompletableDeferred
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
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 语音通话状态机（G5/N6 通话部分）的单测：轮替全循环、静音窗断句、
 * 太短/静音忽略、点击打断、三类失败回聆听与重试、连续失败自动结束、
 * 结束释放麦克风并还原音频路由、重试停麦、播报续读、开麦失败兜底。
 * 全程用假录音器/假管线/假路由，不真实调用识别与合成接口。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class CallSessionTest {

    /** 字幕增量节流的窗口：与 CallSession.ASSISTANT_FLUSH_MS 同值（私有常量取不到） */
    private companion object {
        const val ASSISTANT_FLUSH_MS_FOR_TEST = 80L
    }

    /** 与 ChatViewModelTest 同款装卸：Unconfined 让状态流转在喂样后同步可见 */
    private fun callTest(block: suspend TestScope.() -> Unit): TestResult =
        runTest(UnconfinedTestDispatcher()) { block() }

    // ---- 测试桩 ----

    /** 可脚本化录音器：feed 逐块推进音量与累计时长（对齐真实 40ms 块粒度） */
    private class FakeCallRecorder : VoiceRecorder {
        val recordingFlow = MutableStateFlow(false)
        val levelFlow = MutableStateFlow(0f)
        val durationFlow = MutableStateFlow(0L)
        val autoFinishedFlow = MutableSharedFlow<RecorderAutoFinish>(extraBufferCapacity = 1)
        var startCalls = 0
        var stopCalls = 0
        var releaseCalls = 0
        var resultSegments: List<RecordedSegment> = emptyList()

        override val recording: StateFlow<Boolean> = recordingFlow
        override val level: StateFlow<Float> = levelFlow
        override val totalDurationMs: StateFlow<Long> = durationFlow
        override val segmentCount: StateFlow<Int> = MutableStateFlow(0)
        override val autoFinished: SharedFlow<RecorderAutoFinish> = autoFinishedFlow

        override fun start() {
            // 对齐真实录音器：已在录时 start 是空操作（重开守卫不能靠重复 start）
            if (recordingFlow.value) return
            startCalls += 1
            recordingFlow.value = true
        }

        override fun requestStop() {
            stopCalls += 1
            recordingFlow.value = false
        }

        override suspend fun awaitResult(): List<RecordedSegment> = resultSegments

        override fun release() {
            releaseCalls += 1
            recordingFlow.value = false
        }

        /** 先改音量再改时长：状态流逐个发射，与真实「先算振幅再累计时长」一致 */
        fun feed(level: Float, stepMs: Long = 40L) {
            levelFlow.value = level
            durationFlow.value += stepMs
        }
    }

    /** 可脚本化识别：可挂起等放行，结果可脚本化 */
    private class FakeTranscriber(result: Result<String> = Result.success("识别文字")) {
        val calls = mutableListOf<ByteArray>()
        var gate: CompletableDeferred<Unit>? = null
        var result: Result<String> = result

        suspend fun transcribe(wav: ByteArray): Result<String> {
            calls += wav
            gate?.await()
            return result
        }
    }

    /** 可脚本化对话管线：记录发送与朗读，信号可手工注入 */
    private class FakeCallPort : CallPort {
        val sent = mutableListOf<String>()
        var sendOutcome: CallSendOutcome = CallSendOutcome.ACCEPTED
        val signals = MutableSharedFlow<CallStreamSignal>(extraBufferCapacity = 16)
        val speechActiveFlow = MutableStateFlow(false)
        val failures = MutableSharedFlow<Throwable>(replay = 1, extraBufferCapacity = 4)
        var stopGenerationCalls = 0
        var stopSpeechCalls = 0
        val spokenSentences = mutableListOf<List<String>>()
        var speechSentenceIndexValue = 0

        override fun sendUserText(text: String): CallSendOutcome {
            sent += text
            return sendOutcome
        }

        override fun stopGeneration() {
            stopGenerationCalls += 1
        }

        override fun stopSpeech() {
            stopSpeechCalls += 1
            // 对齐真实接线：停止即清空朗读状态（speechActive 派生流随之翻 false）
            speechActiveFlow.value = false
        }

        override val streamSignals: SharedFlow<CallStreamSignal> = signals

        override val speechActive: StateFlow<Boolean> = speechActiveFlow

        override fun isSpeechActive(): Boolean = speechActiveFlow.value

        override fun speechSentenceIndex(): Int = speechSentenceIndexValue

        override val speechFailures: SharedFlow<Throwable> = failures

        /** 与真实接线同构：登记朗读态后逐句入队（active 立即可见） */
        override fun speakSentences(sentences: List<String>) {
            if (sentences.isEmpty()) return
            spokenSentences += listOf(sentences)
            speechActiveFlow.value = true
        }
    }

    /** 记录激活/切换/还原调用的假路由 */
    private class FakeRouter : CallAudioRouter {
        var activations = 0
        var deactivations = 0
        val setSpeakerCalls = mutableListOf<Boolean>()
        override var speakerOn: Boolean = true

        override fun activate(startOnSpeaker: Boolean) {
            activations += 1
            speakerOn = startOnSpeaker
        }

        override fun setSpeaker(on: Boolean) {
            setSpeakerCalls += on
            speakerOn = on
        }

        override fun deactivate() {
            deactivations += 1
        }
    }

    /** 统一装配：把桩带出来供断言 */
    private fun TestScope.newSession(
        recorder: FakeCallRecorder = FakeCallRecorder(),
        port: FakeCallPort = FakeCallPort(),
        transcriber: FakeTranscriber = FakeTranscriber(),
        router: CallAudioRouter = FakeRouter(),
        clock: () -> Long = { 0L },
        sensitivity: MicSensitivity = MicSensitivity.MEDIUM,
    ): CallSession = CallSession(
        parentScope = backgroundScope,
        port = port,
        transcriber = { wav -> transcriber.transcribe(wav) },
        recorder = recorder,
        router = router,
        clock = clock,
        sensitivity = sensitivity,
    )

    // ---- 用例 ----

    @Test
    fun `完整轮替_聆听说完识别发送思考播报回聆听`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber(Result.success("今天天气怎么样"))
        val router = FakeRouter()
        val session = newSession(recorder, port, transcriber, router)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_200))
        session.start()

        // 进入通话：激活路由、开麦、聆听
        assertEquals(1, router.activations)
        assertEquals(1, recorder.startCalls)
        assertTrue(recorder.recordingFlow.value)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)

        // 出声（计数 400ms，暖机跳过前两块）后静音 800ms：说完 → 识别 → 发送 → 思考
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(1, recorder.stopCalls)
        assertEquals(1, transcriber.calls.size)
        assertEquals(listOf("今天天气怎么样"), port.sent)
        assertEquals(CallPhase.THINKING, session.state.value.phase)
        assertEquals("今天天气怎么样", session.state.value.userText)

        // 回复开始与增量：思考 → 播报，字幕跟随（增量经 80ms 节流落屏）
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("今天"))
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("晴。"))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
        testScheduler.advanceTimeBy(ASSISTANT_FLUSH_MS_FOR_TEST)
        testScheduler.runCurrent()
        assertEquals("今天晴。", session.state.value.assistantText)

        // 流先结束而朗读未完：仍在播报；朗读落定后才回聆听并重开录音
        port.speechActiveFlow.value = true
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
        port.speechActiveFlow.value = false
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertEquals(2, recorder.startCalls)
        assertEquals("全程未打断：不触碰停止生成", 0, port.stopGenerationCalls)
    }

    @Test
    fun `静音窗_零点八秒以下不算说完`() = callTest {
        val recorder = FakeCallRecorder()
        val session = newSession(recorder)
        session.start()

        // 200ms 出声 + 760ms 静音：静音窗未满，仍在录
        repeat(5) { recorder.feed(0.5f) }
        repeat(19) { recorder.feed(0f) }
        assertEquals("静音未满 0.8 秒不收句", 0, recorder.stopCalls)
        // 补满 800ms：收句
        recorder.feed(0f)
        assertEquals(1, recorder.stopCalls)
    }

    @Test
    fun `出声太短忽略不识别`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber()
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 120))
        session.start()

        // 120ms 出声 + 800ms 静音：收句但出声不足 0.4 秒，静默忽略并回聆听
        repeat(3) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertTrue(transcriber.calls.isEmpty())
        assertTrue(port.sent.isEmpty())
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertNull("太短忽略不弹提示", session.state.value.hint)
        assertEquals("忽略后重开录音继续聆听", 2, recorder.startCalls)
    }

    @Test
    fun `整段静音到兜底上限忽略重听`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber()
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = emptyList()
        session.start()

        // 一直不出声：到 30 秒兜底上限收掉重开，不产生识别与发送
        repeat(750) { recorder.feed(0f) }
        assertEquals(1, recorder.stopCalls)
        assertTrue(transcriber.calls.isEmpty())
        assertTrue(port.sent.isEmpty())
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `一句说到二十秒自动截断`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 20_000))
        session.start()

        // 一直出声（音量有起伏的说话声，恒定电平会被判成稳定环境声丢弃）：
        // 到 20 秒上限收句并走识别（暖机跳过开麦头两块，稍多喂几块）
        repeat(510) { recorder.feed(if (it % 3 == 2) 0.1f else 0.5f) }
        assertEquals(1, recorder.stopCalls)
        assertEquals(listOf("识别文字"), port.sent)
    }

    @Test
    fun `开麦爆点不触发出声判定`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber()
        val session = newSession(recorder, port, transcriber)
        session.start()

        // 开麦前两块满幅爆点，随后一直静音：暖机（前 100ms）不参与出声判定，
        // 爆点不会开启一句「说话」，也就不会送识别
        recorder.feed(1.0f)
        recorder.feed(0.9f)
        repeat(30) { recorder.feed(0f) }
        assertEquals(0, recorder.stopCalls)
        assertTrue(transcriber.calls.isEmpty())
    }

    @Test
    fun `灵敏度阈值随档位切换对后续块生效`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        session.start()

        // 0.02 低于中档阈值（0.03）：一路静音，不收句
        repeat(40) { recorder.feed(0.02f) }
        assertEquals(0, recorder.stopCalls)
        // 切到高档（0.012）：同样的电平变成出声，能一路推到 20 秒上限收句
        session.setSensitivity(MicSensitivity.HIGH)
        repeat(520) { recorder.feed(0.02f) }
        assertEquals(1, recorder.stopCalls)
    }

    @Test
    fun `上一轮流未结束时发送挂起等收尾再发`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        // 发送被拒（忙）：文字挂起，进入思考等待
        port.sendOutcome = CallSendOutcome.BUSY
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallPhase.THINKING, session.state.value.phase)

        // 旧流收尾：任何流结束信号都意味着空闲，补发本轮文字
        port.sendOutcome = CallSendOutcome.ACCEPTED
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals(listOf("识别文字", "识别文字"), port.sent)
        assertEquals(CallPhase.THINKING, session.state.value.phase)

        // 补发后新流的事件正常推进本轮（旧流增量没有 ReplyStarted 不误收）
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("你好。"))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
        testScheduler.advanceTimeBy(ASSISTANT_FLUSH_MS_FOR_TEST)
        testScheduler.runCurrent()
        assertEquals("你好。", session.state.value.assistantText)
    }

    @Test
    fun `播报中点击打断停止生成回聆听`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("长回答。"))
        port.speechActiveFlow.value = true
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)

        session.interrupt()

        // 停止生成 + 停朗读，回聆听并重开录音；打断不计失败
        assertEquals(1, port.stopGenerationCalls)
        assertEquals(1, port.stopSpeechCalls)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertEquals(2, recorder.startCalls)
        assertNull(session.state.value.error)
        // 迟到的流收尾信号不再扰动
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `流已收尾后打断与结束不再发停止生成`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("回答。"))
        port.speechActiveFlow.value = true
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)

        // 流已自然收尾（后端没有生成可停）：打断与结束都不该再打停止接口
        session.interrupt()
        assertEquals("流收尾后打断不发停止生成", 0, port.stopGenerationCalls)
        session.end()
        assertEquals("流收尾后结束也不发停止生成", 0, port.stopGenerationCalls)
    }

    @Test
    fun `识别中点击打断丢弃在途结果`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber()
        val gate = CompletableDeferred<Unit>()
        transcriber.gate = gate
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallPhase.RECOGNIZING, session.state.value.phase)

        session.interrupt()
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        gate.complete(Unit)
        // 放行后迟到的识别结果已过期：不发送
        assertTrue(port.sent.isEmpty())
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `识别失败回聆听可重试上一句`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber(Result.failure(IllegalStateException("识别失败")))
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertEquals(CallError.TRANSCRIBE, session.state.value.error)
        assertTrue(session.state.value.canRetry)
        assertTrue(port.sent.isEmpty())

        // 修复后重试：同一份录音再识别一次并发送
        transcriber.result = Result.success("重试文字")
        session.retryLastRound()
        assertEquals(2, transcriber.calls.size)
        assertEquals(listOf("重试文字"), port.sent)
        assertEquals(CallPhase.THINKING, session.state.value.phase)
        assertNull(session.state.value.error)
    }

    @Test
    fun `识别失败把后端说明带进错误状态`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber(
            Result.failure(ApiException(businessCode = 13200, message = "音频无法识别", httpStatus = 422)),
        )
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallError.TRANSCRIBE, session.state.value.error)
        assertEquals("后端中文说明直接可读，不落在笼统文案里", "音频无法识别", session.state.value.errorDetail)
    }

    @Test
    fun `发送失败回聆听可重试上一句`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        port.sendOutcome = CallSendOutcome.REJECTED
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertEquals(CallError.SEND, session.state.value.error)
        assertTrue(session.state.value.canRetry)
        assertEquals(1, port.sent.size)

        port.sendOutcome = CallSendOutcome.ACCEPTED
        session.retryLastRound()
        assertEquals(2, port.sent.size)
        assertEquals(CallPhase.THINKING, session.state.value.phase)
    }

    @Test
    fun `重试路径先停麦_思考与播报期间不录音`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        port.sendOutcome = CallSendOutcome.REJECTED
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallError.SEND, session.state.value.error)
        assertTrue("失败回聆听已重开录音", recorder.recordingFlow.value)

        // 重试发送：先停麦再进思考。真实录音器「已在录」时 start 是空操作，
        // 不先停麦的话轮次结束回聆听就开不出新录音
        port.sendOutcome = CallSendOutcome.ACCEPTED
        session.retryLastRound()
        assertFalse("思考期间不录音", recorder.recordingFlow.value)
        assertEquals(CallPhase.THINKING, session.state.value.phase)

        // 播报期间同样不录音
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("回答。"))
        port.speechActiveFlow.value = true
        assertFalse("播报期间不录音", recorder.recordingFlow.value)

        // 轮次结束回聆听：流先收尾提交本轮，朗读落定后以一段全新录音继续听
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        port.speechActiveFlow.value = false
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertTrue(recorder.recordingFlow.value)
        // 开麦(1) + 首次失败回聆听(2) + 本轮收尾回聆听(3)
        assertEquals(3, recorder.startCalls)
    }

    @Test
    fun `播报失败停止生成回聆听重试按句朗读`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("第一句。第二句！"))
        port.speechActiveFlow.value = true
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)

        // 朗读失败：像打断一样停生成停朗读，回聆听给错误与重试
        port.failures.tryEmit(IllegalStateException("tts down"))
        assertEquals(1, port.stopGenerationCalls)
        assertEquals(1, port.stopSpeechCalls)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        assertEquals(CallError.SPEAK, session.state.value.error)
        assertTrue(session.state.value.canRetry)

        // 重试上一句：播放器还没读到任何一句（句号 0），整段重读
        session.retryLastRound()
        assertEquals(listOf(listOf("第一句。", "第二句！")), port.spokenSentences)
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
        port.speechActiveFlow.value = false
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `播报失败重试从失败那句续读`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("第一句。第二句！第三句。"))
        port.speechActiveFlow.value = true

        // 播放器已经读到第 2 句时失败：重试只从第二句续读，不整段从头来
        port.speechSentenceIndexValue = 2
        port.failures.tryEmit(IllegalStateException("tts down"))
        assertEquals(CallError.SPEAK, session.state.value.error)
        session.retryLastRound()
        assertEquals(listOf(listOf("第二句！", "第三句。")), port.spokenSentences)
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
    }

    @Test
    fun `连续播报失败三次自动结束不被收尾抢跑`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("第一句。"))
        port.speechActiveFlow.value = true
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)

        // 每次失败都会经 stopSpeech 内联把 speechActive 翻 false：收尾收集器
        // 若抢跑 completeRound 会清掉连续失败计数，「三次自动结束」永远到不了 3
        port.failures.tryEmit(IllegalStateException("tts down"))
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        session.retryLastRound()
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)
        port.failures.tryEmit(IllegalStateException("tts down"))
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
        session.retryLastRound()
        port.failures.tryEmit(IllegalStateException("tts down"))
        assertEquals("连续三次播报失败自动结束", CallPhase.ENDED, session.state.value.phase)
        assertTrue(session.state.value.endedByFailures)
    }

    @Test
    fun `连续失败三次自动结束并释放`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber(Result.failure(IllegalStateException("识别失败")))
        val router = FakeRouter()
        val session = newSession(recorder, port, transcriber, router)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        // 三轮：首句识别失败 + 两次重试失败 → 自动结束
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        session.retryLastRound()
        session.retryLastRound()

        assertEquals(CallPhase.ENDED, session.state.value.phase)
        assertEquals(CallError.TRANSCRIBE, session.state.value.error)
        assertEquals(1, router.deactivations)
        assertEquals(1, recorder.releaseCalls)
        // 结束后重试为空操作
        session.retryLastRound()
        assertEquals(3, transcriber.calls.size)
    }

    @Test
    fun `结束通话释放麦克风还原路由并幂等`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val router = FakeRouter()
        val session = newSession(recorder, port, router = router)
        session.start()
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("回答。"))
        assertEquals(CallPhase.SPEAKING, session.state.value.phase)

        session.end()

        assertEquals(CallPhase.ENDED, session.state.value.phase)
        assertEquals("生成中的回合被叫停", 1, port.stopGenerationCalls)
        assertEquals(1, port.stopSpeechCalls)
        assertEquals(1, recorder.releaseCalls)
        assertEquals(1, router.deactivations)
        // 幂等：再 end 不重复释放
        session.end()
        assertEquals(1, recorder.releaseCalls)
        assertEquals(1, router.deactivations)
    }

    @Test
    fun `聆听中麦克风停摆自动重开`() = callTest {
        val recorder = FakeCallRecorder()
        val session = newSession(recorder)
        session.start()
        assertEquals(1, recorder.startCalls)

        // 模拟设备异常：录音中途 recording 翻 false，且不会有 autoFinished
        recorder.recordingFlow.value = false
        assertEquals("停摆后自动重开聆听", 2, recorder.startCalls)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `零采样停摆连续三次报麦克风错误不再紧循环`() = callTest {
        val recorder = FakeCallRecorder()
        val session = newSession(recorder)
        session.start()
        assertEquals(1, recorder.startCalls)

        // 每次停摆都发生在收到任何采样块之前（读持续失败的典型形态）：
        // 前两次照常重开，第三次报错并回聆听重新开麦，不再无限重开
        recorder.recordingFlow.value = false
        assertEquals(2, recorder.startCalls)
        recorder.recordingFlow.value = false
        assertEquals(3, recorder.startCalls)
        recorder.recordingFlow.value = false
        assertEquals(CallError.MIC, session.state.value.error)
        assertEquals("报错后回到聆听重新开麦（这就是重试）", CallPhase.LISTENING, session.state.value.phase)
        assertEquals(4, recorder.startCalls)
    }

    @Test
    fun `开麦后一点五秒无采样报麦克风错误`() = callTest {
        val recorder = FakeCallRecorder()
        val session = newSession(recorder)
        session.start()

        // 开麦后一直没有任何采样块：1.5 秒看门狗报错（不再静默「聆听中」）。
        // advanceTimeBy 不跑恰好落在边界上的任务，补 runCurrent 触发
        testScheduler.advanceTimeBy(1_499L)
        testScheduler.runCurrent()
        assertNull(session.state.value.error)
        testScheduler.advanceTimeBy(1L)
        testScheduler.runCurrent()
        assertEquals(CallError.MIC, session.state.value.error)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }

    @Test
    fun `静音暂停麦克风恢复后重开`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        session.start()

        session.setMuted(true)
        assertTrue(session.state.value.muted)
        assertEquals("静音即停麦并丢弃在录内容", 1, recorder.stopCalls)
        assertEquals("静音期间不开新录音", 1, recorder.startCalls)

        // 静音期喂样不推进（录音器已停）
        repeat(30) { recorder.feed(0.5f) }
        assertTrue(port.sent.isEmpty())

        session.setMuted(false)
        assertFalse(session.state.value.muted)
        assertEquals(2, recorder.startCalls)
    }

    @Test
    fun `听筒扬声器切换走路由`() = callTest {
        val router = FakeRouter()
        val session = newSession(router = router)
        session.start()
        assertTrue(session.state.value.speakerOn)

        session.setSpeaker(false)
        assertEquals(listOf(false), router.setSpeakerCalls)
        assertFalse(session.state.value.speakerOn)
    }

    @Test
    fun `通话计时随虚拟时钟推进`() = callTest {
        var now = 0L
        val session = newSession(clock = { now })
        session.start()
        assertEquals(0L, session.state.value.elapsedMs)

        now = 3_000L
        testScheduler.advanceTimeBy(3_500L)
        assertEquals(3_000L, session.state.value.elapsedMs)
    }

    @Test
    fun `字幕剥掉围栏代码块`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val session = newSession(recorder, port)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        port.signals.tryEmit(CallStreamSignal.ReplyStarted)
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("看这个："))
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("```kotlin\nval x = 1\n```"))
        port.signals.tryEmit(CallStreamSignal.ReplyDelta("完了。"))
        // 收尾信号会先把缓冲里的增量落屏
        port.signals.tryEmit(CallStreamSignal.ReplyFinished(failed = false))
        assertEquals("代码块源码不直接拼上屏", "看这个：完了。", session.state.value.assistantText)
    }

    @Test
    fun `识别结果只剩标点按空处理且连续两段空提示`() = callTest {
        val recorder = FakeCallRecorder()
        val port = FakeCallPort()
        val transcriber = FakeTranscriber(Result.success("。。。"))
        val session = newSession(recorder, port, transcriber)
        recorder.resultSegments = listOf(RecordedSegment(byteArrayOf(1), 1_000))
        session.start()

        // 第一段：只含标点 → 按空处理，静默回聆听
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertTrue(port.sent.isEmpty())
        assertNull("第一段为空还不提示", session.state.value.hint)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)

        // 第二段仍为空 → 提示一次调灵敏度
        repeat(12) { recorder.feed(0.5f) }
        repeat(20) { recorder.feed(0f) }
        assertEquals(CallHint.EMPTY_RECOGNITION, session.state.value.hint)
        assertEquals(CallPhase.LISTENING, session.state.value.phase)
    }
}
