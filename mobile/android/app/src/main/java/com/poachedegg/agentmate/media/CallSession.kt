package com.poachedegg.agentmate.media

import android.content.Context
import android.media.AudioDeviceInfo
import android.media.AudioManager
import android.os.Build
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.android.qualifiers.ApplicationContext
import dagger.hilt.components.SingletonComponent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Singleton

/** 通话轮替阶段：聆听 → 识别 → 思考 → 播报 →（回到聆听）；ENDED 为终态 */
enum class CallPhase { LISTENING, RECOGNIZING, THINKING, SPEAKING, ENDED }

/** 可恢复失败的归类（识别/发送/播报/开麦），界面映射成中文提示 */
enum class CallError { TRANSCRIBE, SEND, SPEAK, MIC }

/** 聆听中的一次性提示：整通电话至多弹一次，界面映射成中文文案 */
enum class CallHint {
    /** 稳定环境声被丢弃（不送识别），提醒调低灵敏度 */
    NOISY_ENVIRONMENT,

    /** 连续两段识别为空，提醒按环境调灵敏度 */
    EMPTY_RECOGNITION,
}

/** 界面看到的通话状态（全屏覆盖层据此渲染，逻辑与界面分离便于单测） */
data class CallUiState(
    val phase: CallPhase = CallPhase.LISTENING,
    /** 聆听中的实时归一化振幅（0–1），驱动音量条 */
    val level: Float = 0f,
    /** 通话累计时长（毫秒） */
    val elapsedMs: Long = 0L,
    val muted: Boolean = false,
    /** 当前路由是否扬声器（false = 听筒） */
    val speakerOn: Boolean = true,
    /** 本轮用户句字幕（失败后保留到下一句开始，方便核对与重试） */
    val userText: String = "",
    /** 本轮助手句字幕 */
    val assistantText: String = "",
    val error: CallError? = null,
    /** 识别失败时后端给出的中文说明；为空则回退到 error 的笼统文案 */
    val errorDetail: String? = null,
    /** 上一句可重试 */
    val canRetry: Boolean = false,
    /** 聆听中的一次性提示（调灵敏度），下一句开始时清掉 */
    val hint: CallHint? = null,
    /** 是否因连续失败自动结束：覆盖层关闭时宿主给一次提示 */
    val endedByFailures: Boolean = false,
)

/**
 * 对话流式信号：由 ChatViewModel 从既有流式事件处理器转发。通话的发送走
 * 与打字完全相同的 send() 管线，状态机不另起一套流式处理，只消费这些信号。
 */
sealed interface CallStreamSignal {
    /** 流式回答开始（对应 MessageStart），之后的增量归属本轮 */
    data object ReplyStarted : CallStreamSignal

    data class ReplyDelta(val delta: String) : CallStreamSignal

    /** 流结束；failed=true 表示发送/生成失败（乐观用户消息已被回滚） */
    data class ReplyFinished(val failed: Boolean) : CallStreamSignal
}

/** 发送结果：接受 / 上一轮流未结束（等流收尾再发）/ 本地拦截拒绝（当失败） */
enum class CallSendOutcome { ACCEPTED, BUSY, REJECTED }

/**
 * 通话状态机与对话管线的接缝：由 ChatViewModel 适配——发送走与打字完全
 * 相同的 send() 管线；增量事件从既有处理器转发；朗读状态与失败取自与
 * 「边生成边朗读」共用的 SpeechPlayer。
 */
interface CallPort {
    fun sendUserText(text: String): CallSendOutcome

    /** 停止生成（N6 口径：同时停止跟随朗读） */
    fun stopGeneration()

    /** 停止朗读（打断/结束的兜底，覆盖非跟随来源的播报，如重试播报） */
    fun stopSpeech()

    val streamSignals: SharedFlow<CallStreamSignal>

    /** 朗读进行中（含合成/播放/句间）；变化通知用（派生流可能晚一拍） */
    val speechActive: StateFlow<Boolean>

    /** 朗读是否此刻进行中：直读当前事实，播报收尾的判定用它 */
    fun isSpeechActive(): Boolean

    /** 朗读此刻进行到第几句（1 起，0 = 还没出声）：播报失败续读的断点 */
    fun speechSentenceIndex(): Int

    /** 朗读失败（限流/网络等） */
    val speechFailures: SharedFlow<Throwable>

    /** 按句朗读（重试上一句的播报）：登记朗读状态并逐句入队 */
    fun speakSentences(sentences: List<String>)
}

/** 通话音频路由抽象：真实实现走 AudioManager，单测注入假实现 */
interface CallAudioRouter {
    val speakerOn: Boolean

    /** 进入通话：记住原模式，切到通话音量流并按 [startOnSpeaker] 初始路由 */
    fun activate(startOnSpeaker: Boolean)

    fun setSpeaker(on: Boolean)

    /** 结束通话：还原进通话前的模式与路由 */
    fun deactivate()
}

/**
 * AudioManager 路由实现：通话期间切 MODE_IN_COMMUNICATION（通话音量流），
 * 听筒/扬声器按系统版本走通信设备 API 或扬声器开关；结束时还原进通话前的
 * 模式与路由。播放的音频焦点仍由 SpeechPlayer 负责，这里只管模式与路由。
 */
class CommunicationAudioRouter(
    private val audioManager: AudioManager,
) : CallAudioRouter {

    private var active = false
    private var savedMode = AudioManager.MODE_NORMAL
    private var savedSpeaker = false
    private var currentSpeaker = true

    override val speakerOn: Boolean
        get() = currentSpeaker

    override fun activate(startOnSpeaker: Boolean) {
        if (active) return
        active = true
        savedMode = audioManager.mode
        savedSpeaker = audioManager.isSpeakerphoneOn
        audioManager.mode = AudioManager.MODE_IN_COMMUNICATION
        applyRoute(startOnSpeaker)
    }

    override fun setSpeaker(on: Boolean) {
        if (active) applyRoute(on)
    }

    override fun deactivate() {
        if (!active) return
        active = false
        if (Build.VERSION.SDK_INT >= 31) audioManager.clearCommunicationDevice()
        audioManager.isSpeakerphoneOn = savedSpeaker
        audioManager.mode = savedMode
        currentSpeaker = savedSpeaker
    }

    private fun applyRoute(on: Boolean) {
        if (Build.VERSION.SDK_INT >= 31) {
            // 通信设备清单里听筒以 BUILTIN_MIC 形态出现；找不到目标时保持现状，
            // 不为个别机型的清单缺失回退到已废弃的全局扬声器开关。
            // currentSpeaker 只在实际路由切换成功时更新：界面要显示的是实际
            // 路由而不是切换意图，否则「听筒」按钮亮着声音却从扬声器出
            val target = audioManager.availableCommunicationDevices.firstOrNull {
                it.type == if (on) AudioDeviceInfo.TYPE_BUILTIN_SPEAKER else AudioDeviceInfo.TYPE_BUILTIN_MIC
            }
            if (target != null) {
                audioManager.setCommunicationDevice(target)
                currentSpeaker = on
            }
        } else {
            audioManager.isSpeakerphoneOn = on
            currentSpeaker = on
        }
    }
}

/** 生产装配：路由依赖系统服务，经 Hilt 注入；单测直接构造假实现 */
@Module
@InstallIn(SingletonComponent::class)
object CallAudioModule {

    @Provides
    @Singleton
    fun provideCallAudioRouter(@ApplicationContext context: Context): CallAudioRouter {
        val audioManager = context.getSystemService(Context.AUDIO_SERVICE) as AudioManager
        return CommunicationAudioRouter(audioManager)
    }
}

/** 断句判定结果：NONE 继续听；其余都要收句，带原因给调用方分流处置 */
internal enum class UtteranceClose {
    /** 静音窗满，正常收句送识别 */
    SPEECH,

    /** 20 秒上限且音量起伏大：真长句，送出前 20 秒 */
    LONG_SPEECH,

    /** 20 秒上限但音量恒定：稳定环境声，丢弃不送识别（计费红线） */
    STABLE_NOISE,

    /** 一直纯静音到兜底上限：丢弃重开 */
    SILENCE_CAP,
}

/**
 * 聆听期的断句判定（纯逻辑，单测钉住）：按录音器的逐块音量推进——出声后
 * 连续静音满窗（约 0.8 秒）视为说完；从首个出声点算 20 秒自动截断，截断时
 * 按这段各块音量的变异系数区分「真长句」与「恒定的环境声」（后者丢弃、
 * 不送识别，防噪声环境每 20 秒白烧一次计费识别）；出声总时长不足 0.4 秒
 * （咳嗽等）由调用方忽略。时间轴用录音器的累计时长推进，不依赖墙钟，单测
 * 喂样本即可得到确定结果；录音器重开后时间轴回退，据此自动复位，避免把
 * 上一句的时长算进新的一句。阈值可运行中切换（灵敏度档位立即对后续块生效）。
 */
internal class UtteranceTracker(
    initialThreshold: Float = MicSensitivity.MEDIUM.peakThreshold,
    private val silenceWindowMs: Long = 800L,
    private val maxUtteranceMs: Long = 20_000L,
    private val minUtteranceMs: Long = 400L,
    private val silenceOnlyCapMs: Long = 30_000L,
    /** 开麦暖机：前约 100 毫秒的块不参与出声判定（防开麦爆点误触发出声） */
    private val warmupSkipMs: Long = 100L,
    /** 变异系数低于它视为稳定环境声 */
    private val stableNoiseCv: Double = 0.25,
) {

    /** 静音阈值：随灵敏度档位切换，对后续块立即生效 */
    @Volatile
    var silenceThreshold: Float = initialThreshold
        private set

    fun setThreshold(value: Float) {
        silenceThreshold = value
    }

    private var lastSampleMs = 0L
    private var firstVoiceMs = -1L
    private var lastVoiceMs = -1L
    private var voicedMs = 0L

    /** 出声窗内的各块音量（含窗内短促回落）：20 秒截断时算变异系数用 */
    private val windowLevels = ArrayList<Float>()

    /** 出声总时长（毫秒）：调用方在收句时用它做「太短忽略」判定 */
    val voicedDurationMs: Long
        get() = voicedMs

    fun reset() {
        lastSampleMs = 0
        firstVoiceMs = -1
        lastVoiceMs = -1
        voicedMs = 0
        windowLevels.clear()
    }

    /** 推进一个采样；返回本句应如何收束（NONE = 继续听） */
    fun onSample(totalMs: Long, level: Float): UtteranceClose? {
        if (totalMs < lastSampleMs) reset()
        val delta = totalMs - lastSampleMs
        lastSampleMs = totalMs
        if (totalMs <= warmupSkipMs) return null
        if (level >= silenceThreshold) {
            if (firstVoiceMs < 0) firstVoiceMs = totalMs
            voicedMs += delta
            lastVoiceMs = totalMs
        }
        if (firstVoiceMs < 0) {
            // 整段一直静音：到兜底上限就收掉重开，避免录音器一路挂到自身的
            // 120 秒切段上限（maxSegments=1 的切段收尾会绕过源的 stop/release）
            return if (totalMs >= silenceOnlyCapMs) UtteranceClose.SILENCE_CAP else null
        }
        windowLevels += level
        if (totalMs - firstVoiceMs < maxUtteranceMs) {
            return if (totalMs - lastVoiceMs >= silenceWindowMs) UtteranceClose.SPEECH else null
        }
        // 20 秒没有 0.8 秒停顿：恒定音量 = 环境声（风扇/车噪），丢弃不识别；
        // 起伏明显 = 真的说了很长的句子，送出前 20 秒
        return if (coefficientOfVariation() < stableNoiseCv) UtteranceClose.STABLE_NOISE else UtteranceClose.LONG_SPEECH
    }

    private fun coefficientOfVariation(): Double {
        if (windowLevels.isEmpty()) return 0.0
        val mean = windowLevels.sum() / windowLevels.size
        if (mean <= 0f) return 0.0
        var squares = 0.0
        for (v in windowLevels) {
            val d = v - mean
            squares += d * d
        }
        return kotlin.math.sqrt(squares / windowLevels.size) / mean
    }
}

/**
 * 通话字幕的围栏过滤（纯逻辑）：剥掉围栏代码块（未闭合时扣住块内内容不放行，
 * 与朗读口径一致），其余文本原样放行。围栏标记可能被增量切块劈开，
 * 用反引号连击计数跨块识别。
 */
internal class SubtitleCleaner {

    private var fenceOpen = false

    /** 连续反引号计数与暂存：凑不满 3 个就不是围栏，原样放行 */
    private var tickRun = 0
    private val heldTicks = StringBuilder()

    /** 喂入增量，返回可上屏的部分 */
    fun feed(delta: String): String {
        val out = StringBuilder()
        for (c in delta) {
            if (c == '`') {
                tickRun += 1
                heldTicks.append(c)
                continue
            }
            if (tickRun > 0) {
                if (tickRun >= 3) {
                    fenceOpen = !fenceOpen
                } else if (!fenceOpen) {
                    out.append(heldTicks)
                }
                tickRun = 0
                heldTicks.setLength(0)
            }
            if (!fenceOpen) out.append(c)
        }
        return out.toString()
    }

    /** 流收尾：放行悬挂的不完整反引号（未闭合围栏的块内内容不补上屏） */
    fun flush(): String {
        val out = StringBuilder()
        if (tickRun > 0) {
            if (tickRun >= 3) {
                fenceOpen = !fenceOpen
            } else if (!fenceOpen) {
                out.append(heldTicks)
            }
            tickRun = 0
            heldTicks.setLength(0)
        }
        return out.toString()
    }
}

/**
 * 语音通话状态机（规划书 G5/N6 的通话部分，客户端驱动轮替方案）：
 * 聆听 → 说完（0.8 秒静音或 20 秒上限）→ 停录音上传识别 → 文字经
 * [CallPort.sendUserText] 走与打字完全相同的发送管线 → 思考（等首个正文
 * 增量）→ 播报（增量字幕 + 复用「边生成边朗读」接线的按句朗读）→ 播报
 * 收尾回到聆听。
 *
 * 轮替约束：录音与播放不同时开。点击打断 = 停止生成并停止朗读回到聆听；
 * 识别/发送/播报失败给错误并回到聆听（可重试上一句），连续失败三次自动
 * 结束。所有可变状态都在单一调度器（父作用域的线程）上读写，不加锁。
 */
class CallSession(
    parentScope: CoroutineScope,
    private val port: CallPort,
    private val transcriber: suspend (ByteArray) -> Result<String>,
    private val recorder: VoiceRecorder,
    private val router: CallAudioRouter? = null,
    private val clock: () -> Long = { System.nanoTime() / 1_000_000L },
    private val startOnSpeaker: Boolean = true,
    sensitivity: MicSensitivity = MicSensitivity.MEDIUM,
) {
    private val job = SupervisorJob(parentScope.coroutineContext[Job])
    private val scope = CoroutineScope(parentScope.coroutineContext + job)

    private val tracker = UtteranceTracker(initialThreshold = sensitivity.peakThreshold)
    private val _state = MutableStateFlow(CallUiState())
    val state: StateFlow<CallUiState> = _state.asStateFlow()

    private var started = false
    private var ended = false
    private var phase: CallPhase = CallPhase.LISTENING
    private var muted = false

    /**
     * 本侧视角的「应然」麦克风状态：start/stop 的决策全用它做同步判断，
     * 不读 recorder.recording——录音器把状态置位放在异步协程里，刚 start
     * 完的瞬间读到的还是旧值，靠它判断会漏停或双开。
     */
    private var micActive = false

    /** 回合计数：打断/结束时递增，让在途的识别结果过期作废 */
    private var round = 0L
    private var replyOwned = false
    private var streamDone = false
    private var pendingSend: String? = null
    private var lastWav: ByteArray? = null
    private var lastUserText: String? = null
    private var lastAssistantText: String? = null
    private var pendingRetry: RetryKind? = null
    private var consecutiveFailures = 0

    /** 整通电话只提示一次的标记：稳定环境声丢弃 */
    private var noisyHintShown = false

    /** 连续识别为空的段数：攒满两段提示一次调灵敏度，提示后重新计数 */
    private var emptyRecognitions = 0

    /** 播报重试已跳过的句数（对全文句表的位置）：续读按它折算断点 */
    private var speakBaseIndex = 0

    /**
     * 播报失败那一刻播放器的句号：必须在失败时捕获——失败处理随后就会
     * stopSpeech 清空朗读状态，到重试时再问句号只能得到 0
     */
    private var speechFailedAtIndex = 0

    /** 开麦看门狗：1.5 秒内没有任何采样块 = 开麦失败，报错并回聆听可重试 */
    private var micWatchdog: Job? = null

    /** 本次开麦以来收到的采样块数：静默重开计数与看门狗都用它 */
    private var samplesSinceMicStart = 0

    /** 连续「零采样开麦」次数：录音器读持续失败的重开紧循环退避 */
    private var silentMicRestarts = 0

    /** 字幕增量节流：正文 delta 逐条上屏会让长回答高频重组 */
    private var pendingDelta = StringBuilder()
    private var deltaFlushScheduled = false

    /** 音量条节流：逐块 40ms 更新 = 聆听态每秒约 25 次重组 */
    private var lastLevelEmitMs = 0L

    /** 字幕围栏过滤：代码块不直接拼上屏 */
    private var subtitle = SubtitleCleaner()

    private enum class RetryKind { TRANSCRIBE, SEND, SPEAK }

    /** 通话是否处于需要跟随朗读的轮次（思考/播报）。
     *  所有权按相位判定而不是 replyOwned：Main.immediate 的嵌套无限制恢复会把
     *  ReplyStarted 的处理排进事件循环，MessageStart 处在其前一拍，此刻
     *  replyOwned 还没置位；而通话中能走到思考/播报的流只有本轮自己
     *  （打断后相位已回聆听，晚到的 MessageStart 不会触发朗读）。 */
    val followSpeechExpected: Boolean
        get() = !ended && (phase == CallPhase.THINKING || phase == CallPhase.SPEAKING)

    /** 进入通话：激活路由并开始聆听（幂等） */
    fun start() {
        if (started || ended) return
        started = true
        router?.activate(startOnSpeaker)
        _state.update { it.copy(speakerOn = router?.speakerOn ?: startOnSpeaker) }
        observeRecorder()
        observeSignals()
        observeSpeech()
        startClock()
        enterListening()
    }

    /** 灵敏度切换（界面即时切）：只影响阈值，对后续块立即生效 */
    fun setSensitivity(value: MicSensitivity) {
        tracker.setThreshold(value.peakThreshold)
    }

    /** 点击屏幕打断：停止生成并停止朗读，回到聆听（聆听态下点击无副作用） */
    fun interrupt() {
        if (ended) return
        when (phase) {
            CallPhase.THINKING, CallPhase.SPEAKING -> {
                pendingSend = null
                replyOwned = false
                pendingDelta.setLength(0)
                if (!streamDone) port.stopGeneration()
                // 先移出思考/播报相位再停朗读：stopSpeech 清空朗读态的派生流
                // 会被收尾收集器内联看见，先切相位才不会抢跑 completeRound
                // （重置连续失败计数 + 二次开麦）
                phase = CallPhase.LISTENING
                port.stopSpeech()
                enterListening()
            }
            CallPhase.RECOGNIZING -> {
                // 丢弃在途识别结果，直接回到聆听
                round += 1
                enterListening()
            }
            else -> Unit
        }
    }

    /** 静音（暂停麦克风）与继续；静音丢弃在录内容，恢复后重开录音 */
    fun setMuted(value: Boolean) {
        if (ended || muted == value) return
        muted = value
        _state.update { it.copy(muted = value) }
        if (value) {
            if (phase == CallPhase.LISTENING && micActive) {
                // 只看本侧的 micActive，不读 recorder.recording（异步置位有竞态）
                micWatchdog?.cancel()
                tracker.reset()
                micActive = false
                recorder.requestStop()
            }
        } else {
            if (phase == CallPhase.LISTENING && !micActive) {
                micActive = true
                recorder.start()
                scheduleMicWatchdog()
            }
        }
    }

    /** 听筒/扬声器切换 */
    fun setSpeaker(on: Boolean) {
        if (ended) return
        router?.setSpeaker(on)
        _state.update { it.copy(speakerOn = router?.speakerOn ?: on) }
    }

    /** 重试上一句：按最近一次失败的环节（识别/发送/播报）从断点继续 */
    fun retryLastRound() {
        if (ended) return
        val kind = pendingRetry ?: return
        pendingRetry = null
        _state.update { it.copy(error = null, errorDetail = null, canRetry = false) }
        // 从聆听态重试先停麦：真实录音器「已在录」时 start 是空操作，不停麦
        // 的话轮次结束回聆听就开不出新录音；计时轴一并归零
        stopMicIfActive()
        when (kind) {
            RetryKind.TRANSCRIBE -> lastWav?.let { transcribe(it) }
            RetryKind.SEND -> lastUserText?.let { dispatchSend(it) }
            RetryKind.SPEAK -> retrySpeak()
        }
    }

    /** 结束通话：停止一切、释放麦克风、还原音频路由（幂等） */
    fun end() {
        if (ended) return
        ended = true
        pendingSend = null
        pendingDelta.setLength(0)
        micActive = false
        micWatchdog?.cancel()
        // 流已自然收尾（streamDone）就没有生成可停：不再打停止接口
        if (phase == CallPhase.THINKING || (phase == CallPhase.SPEAKING && !streamDone)) {
            port.stopGeneration()
        }
        // 先切走播报相位再停朗读，理由同 interrupt：防收尾收集器内联抢跑
        phase = CallPhase.ENDED
        port.stopSpeech()
        recorder.requestStop()
        recorder.release()
        router?.deactivate()
        _state.update { it.copy(phase = CallPhase.ENDED) }
        // 状态已定格，常驻收集与计时协程全部退场
        job.cancel()
    }

    // ---- 内部状态流转 ----

    private fun enterListening() {
        phase = CallPhase.LISTENING
        tracker.reset()
        // 字幕不清：失败回聆听后仍能看到上一句，方便核对再重试
        _state.update { it.copy(phase = CallPhase.LISTENING, level = 0f) }
        if (!muted && !ended) {
            micActive = true
            recorder.start()
            scheduleMicWatchdog()
        } else {
            micWatchdog?.cancel()
        }
    }

    /** 从聆听/失败态重试前统一停麦：对齐「录音与播放不同时开」的轮替约束 */
    private fun stopMicIfActive() {
        if (!micActive) return
        micWatchdog?.cancel()
        tracker.reset()
        micActive = false
        recorder.requestStop()
    }

    /** 开麦后 1.5 秒没有任何采样块 = 录音器启动即失败：报错，回聆听自动重开 */
    private fun scheduleMicWatchdog() {
        micWatchdog?.cancel()
        samplesSinceMicStart = 0
        micWatchdog = scope.launch {
            delay(MIC_START_TIMEOUT_MS)
            if (!ended && phase == CallPhase.LISTENING && micActive && samplesSinceMicStart == 0) {
                fail(CallError.MIC)
            }
        }
    }

    private fun closeUtterance(close: UtteranceClose) {
        micWatchdog?.cancel()
        phase = CallPhase.RECOGNIZING
        val currentRound = round
        _state.update {
            it.copy(phase = CallPhase.RECOGNIZING, level = 0f, error = null, errorDetail = null, canRetry = false, hint = null)
        }
        micActive = false
        recorder.requestStop()
        scope.launch {
            // 录音器在 requestStop 后经收尾流程完成 deferred；设备异常时兜底空段
            val segments = runCatching { recorder.awaitResult() }.getOrDefault(emptyList())
            if (ended || round != currentRound) return@launch
            val wav = segments.firstOrNull()?.wav
            if (close == UtteranceClose.STABLE_NOISE) {
                // 恒定环境声整段丢弃（计费红线：不送识别）；整通只提示一次调灵敏度
                if (!noisyHintShown) {
                    noisyHintShown = true
                    _state.update { it.copy(hint = CallHint.NOISY_ENVIRONMENT) }
                }
                enterListening()
                return@launch
            }
            if (wav == null || tracker.voicedDurationMs < MIN_UTTERANCE_MS) {
                // 太短或整段静音：静默忽略，继续聆听（咳嗽等杂音不打扰用户）
                enterListening()
                return@launch
            }
            transcribe(wav)
        }
    }

    private fun transcribe(wav: ByteArray) {
        lastWav = wav
        round += 1
        val currentRound = round
        phase = CallPhase.RECOGNIZING
        _state.update { it.copy(phase = CallPhase.RECOGNIZING, error = null, errorDetail = null, canRetry = false) }
        scope.launch {
            val result = transcriber(wav)
            if (ended || round != currentRound) return@launch
            result.fold(
                onSuccess = { text ->
                    lastWav = null
                    val trimmed = text.trim()
                    if (trimmed.none { it.isLetterOrDigit() }) {
                        // 只含标点/符号与空结果同样处理；连续两段听不清提示一次调灵敏度
                        emptyRecognitions += 1
                        if (emptyRecognitions >= 2) {
                            emptyRecognitions = 0
                            _state.update { it.copy(hint = CallHint.EMPTY_RECOGNITION) }
                        }
                        enterListening()
                    } else {
                        emptyRecognitions = 0
                        lastUserText = trimmed
                        _state.update { it.copy(userText = trimmed) }
                        dispatchSend(trimmed)
                    }
                },
                onFailure = { e ->
                    fail(CallError.TRANSCRIBE, detail = e.message?.takeIf { it.isNotBlank() })
                },
            )
        }
    }

    private fun dispatchSend(text: String) {
        // 先乐观进入思考态再发送：流可能在 send() 内同步跑完（测试调度器/
        // 快速回包），ReplyFinished 得落在 THINKING 之后才能被正确归属本轮
        beginThinking()
        when (port.sendUserText(text)) {
            CallSendOutcome.ACCEPTED -> Unit
            CallSendOutcome.BUSY -> pendingSend = text
            CallSendOutcome.REJECTED -> fail(CallError.SEND)
        }
    }

    private fun beginThinking() {
        phase = CallPhase.THINKING
        streamDone = false
        replyOwned = false
        speakBaseIndex = 0
        speechFailedAtIndex = 0
        pendingDelta.setLength(0)
        subtitle = SubtitleCleaner()
        _state.update { it.copy(phase = CallPhase.THINKING, assistantText = "") }
    }

    private fun observeRecorder() {
        scope.launch {
            combine(recorder.level, recorder.totalDurationMs) { level, totalMs ->
                level to totalMs
            }.collect { (level, totalMs) ->
                if (ended || phase != CallPhase.LISTENING) return@collect
                if (!recorder.recording.value) return@collect
                samplesSinceMicStart += 1
                // 音量条按约 100ms 节流，其余阶段归零由 enterListening 完成
                if (totalMs - lastLevelEmitMs >= LEVEL_THROTTLE_MS) {
                    lastLevelEmitMs = totalMs
                    _state.update { it.copy(level = level) }
                }
                val close = tracker.onSample(totalMs, level)
                if (close != null) closeUtterance(close)
            }
        }
        scope.launch {
            // 麦克风中途停摆（设备被抢占等）兜底：仍处于聆听且本侧认为在录，
            // recording 却翻 false 时重开。正常的收句/静音路径相位或 micActive
            // 已先行变化，不会落到这里；autoFinished 事件晚于状态翻转且异常
            // 收尾时序不定，所以直接盯 recording 翻转。
            // 零采样的停摆连续 3 次 = 读持续失败的重开紧循环：报错停止（退避）
            recorder.recording.collect { recording ->
                if (ended) return@collect
                if (recording) {
                    // 新一轮开麦从零计样本：看门狗与静默重开统计都按本轮算
                    samplesSinceMicStart = 0
                    return@collect
                }
                if (muted || !micActive || phase != CallPhase.LISTENING) return@collect
                if (samplesSinceMicStart == 0) {
                    silentMicRestarts += 1
                    if (silentMicRestarts >= MAX_SILENT_MIC_RESTARTS) {
                        fail(CallError.MIC)
                        return@collect
                    }
                } else {
                    silentMicRestarts = 0
                }
                recorder.start()
            }
        }
    }

    private fun observeSignals() {
        scope.launch {
            port.streamSignals.collect { signal ->
                if (ended) return@collect
                when (signal) {
                    is CallStreamSignal.ReplyStarted ->
                        if (phase == CallPhase.THINKING || phase == CallPhase.SPEAKING) replyOwned = true
                    is CallStreamSignal.ReplyDelta -> {
                        // 没等到本轮 ReplyStarted 的增量属于旧流（进入通话前
                        // 未结束的回答），不能拿来推进本轮状态
                        if (!replyOwned) return@collect
                        if (phase == CallPhase.THINKING) {
                            phase = CallPhase.SPEAKING
                            _state.update { it.copy(phase = CallPhase.SPEAKING) }
                        }
                        if (phase == CallPhase.SPEAKING) {
                            // 字幕增量攒进缓冲按 80ms 节流上屏（对齐对话页折算节流）
                            pendingDelta.append(signal.delta)
                            scheduleDeltaFlush()
                        }
                    }
                    is CallStreamSignal.ReplyFinished -> {
                        pendingSend?.let { text ->
                            pendingSend = null
                            dispatchSend(text)
                            return@collect
                        }
                        if (phase == CallPhase.THINKING || phase == CallPhase.SPEAKING) {
                            flushAssistantDelta()
                            replyOwned = false
                            if (signal.failed) {
                                fail(CallError.SEND)
                            } else {
                                streamDone = true
                                // 流自然收尾即提交本轮回答：播报若失败，重试上一句才有内容可读
                                lastAssistantText = _state.value.assistantText
                                settleSpeaking()
                            }
                        }
                    }
                }
            }
        }
    }

    private fun observeSpeech() {
        scope.launch {
            // 播报收尾 = 流已结束且朗读状态落定；流先结束时等这个信号补一刀
            port.speechActive.collect { active ->
                if (ended) return@collect
                if (phase == CallPhase.SPEAKING && streamDone && !active) completeRound()
            }
        }
        scope.launch {
            port.speechFailures.collect {
                if (ended) return@collect
                if (phase == CallPhase.SPEAKING) fail(CallError.SPEAK)
            }
        }
    }

    private fun settleSpeaking() {
        if (!streamDone) return
        // 直读当前事实：派生的 speechActive 流更新晚一拍，用它会在朗读
        // 刚起步时误判「已收尾」
        if (_state.value.assistantText.isEmpty() || !port.isSpeechActive()) completeRound()
    }

    private fun completeRound() {
        consecutiveFailures = 0
        speakBaseIndex = 0
        speechFailedAtIndex = 0
        lastAssistantText = _state.value.assistantText
        enterListening()
    }

    private fun fail(kind: CallError, detail: String? = null) {
        flushAssistantDelta()
        consecutiveFailures += 1
        pendingRetry = when (kind) {
            CallError.TRANSCRIBE -> if (lastWav != null) RetryKind.TRANSCRIBE else null
            CallError.SEND -> if (lastUserText != null) RetryKind.SEND else null
            CallError.MIC -> null
            CallError.SPEAK -> {
                // 失败此刻的句号（stopSpeech 会清掉朗读状态，重试时问不到了）
                speechFailedAtIndex = port.speechSentenceIndex()
                // 流中失败也以已收到的字幕为准提交重试内容
                val spoken = _state.value.assistantText
                if (spoken.isNotEmpty()) lastAssistantText = spoken
                if (lastAssistantText != null) RetryKind.SPEAK else null
            }
        }
        _state.update {
            it.copy(error = kind, errorDetail = detail, canRetry = pendingRetry != null)
        }
        if (consecutiveFailures >= MAX_CONSECUTIVE_FAILURES) {
            _state.update { it.copy(endedByFailures = true) }
            end()
            return
        }
        if (kind == CallError.SPEAK) {
            // 播报失败时生成往往还在继续：像打断一样停掉，保证回到聆听后
            // 不会一边出声一边录音；流已收尾就没有生成可停
            if (!streamDone) port.stopGeneration()
            // 先切相位再停朗读，理由同 interrupt：防收尾收集器内联抢跑
            // completeRound 把连续失败计数清零，「三次自动结束」就到不了 3
            phase = CallPhase.LISTENING
            port.stopSpeech()
        }
        enterListening()
    }

    /** 播报重试：按播放器句号从失败那句续读，不再整段从头重读 */
    private fun retrySpeak() {
        val text = lastAssistantText ?: return
        // 先切到播报相位再入队：入队可能同步失败（拿不到音频焦点），相位不在
        // 播报时失败信号会被忽略，通话永远卡住；入队后校验播放器确实启动
        phase = CallPhase.SPEAKING
        streamDone = true
        _state.update {
            it.copy(phase = CallPhase.SPEAKING, userText = lastUserText.orEmpty(), assistantText = text)
        }
        port.speakSentences(remainingSentences(text))
        if (!port.isSpeechActive()) {
            // 拆句后没有可读内容（如整段只剩符号）：入队没启动播放器，直接当播报完成
            completeRound()
        }
    }

    /** 从失败那句起剩余的句子；失败句号按全文句表位置折算（含已跳过的前缀） */
    private fun remainingSentences(text: String): List<String> {
        val sentences = SpeechText.splitIntoSentences(text)
        val failedAt = (speakBaseIndex + speechFailedAtIndex - 1).coerceAtLeast(0)
            .coerceAtMost(sentences.size)
        speakBaseIndex = failedAt
        return sentences.drop(failedAt)
    }

    /** 字幕增量按 80ms 节流落屏（对齐对话页的折算节流口径） */
    private fun scheduleDeltaFlush() {
        if (deltaFlushScheduled) return
        deltaFlushScheduled = true
        scope.launch {
            delay(ASSISTANT_FLUSH_MS)
            deltaFlushScheduled = false
            flushAssistantDelta()
        }
    }

    private fun flushAssistantDelta() {
        if (pendingDelta.isEmpty()) return
        val cleaned = subtitle.feed(pendingDelta.toString())
        pendingDelta.setLength(0)
        if (cleaned.isNotEmpty()) {
            _state.update { it.copy(assistantText = it.assistantText + cleaned) }
        }
    }

    private fun startClock() {
        val startedAt = clock()
        _state.update { it.copy(elapsedMs = 0L) }
        scope.launch {
            while (true) {
                delay(CLOCK_TICK_MS)
                _state.update { it.copy(elapsedMs = clock() - startedAt) }
            }
        }
    }

    private companion object {
        const val CLOCK_TICK_MS = 1_000L
        const val MAX_CONSECUTIVE_FAILURES = 3

        /** 出声总时长下限：低于它视为咳嗽等杂音，忽略不识别 */
        const val MIN_UTTERANCE_MS = 400L

        /** 音量条重组节流：40ms 一块会让聆听态每秒重组约 25 次 */
        const val LEVEL_THROTTLE_MS = 100L

        /** 字幕增量落屏节流：与对话页折算节流同口径 */
        const val ASSISTANT_FLUSH_MS = 80L

        /** 开麦失败判定窗：1.5 秒没有任何采样块 */
        const val MIC_START_TIMEOUT_MS = 1_500L

        /** 连续零采样重开次数上限：超过即报错停止，防紧循环 */
        const val MAX_SILENT_MIC_RESTARTS = 3
    }
}
