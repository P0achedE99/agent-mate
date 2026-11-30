package com.poachedegg.agentmate.media

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

/**
 * 采样源抽象：16 kHz、单声道、16 位 PCM（语音识别接口的输入规格）。
 * 真实实现包 AudioRecord；单测注入假源，避免在 JVM 里碰 android.media。
 */
interface PcmSource {
    fun start()

    /** 读一块采样进 [target]，返回读取的采样数；<= 0 表示源结束 */
    fun read(target: ShortArray): Int

    fun stop()
    fun release()
}

/** 录音参数与切段阈值（单段 120 秒上限、静音 0.6 秒口径与契约一致） */
data class RecordingConfig(
    val sampleRate: Int = 16_000,
    /** 单段时长上限（毫秒）：语音识别接口只接受不超过 120 秒的一段音频 */
    val maxSegmentMs: Long = 120_000L,
    /** 振幅（0–1 归一化）低于它视为静音 */
    val silenceThreshold: Float = 0.04f,
    /** 持续低于阈值这么久才算一段静音 */
    val silenceDurationMs: Long = 600L,
    /** 每次读取的块长（采样数，40 ms @16 kHz），也决定切段判定的粒度 */
    val chunkSamples: Int = 640,
    /** 契约限制一次速记最多 20 段，录满自动收尾 */
    val maxSegments: Int = 20,
    /**
     * 「整段是否出声」的判定阈值，明显低于切段静音阈值：轻声说话不该因为
     * 达不到切段口径就被当成纯静音整段丢掉
     */
    val voicePresenceThreshold: Float = 0.008f,
)

/**
 * 切段决策（纯逻辑，单测钉住）：本段录到 120 秒上限后才需要切段——
 * 此刻正处于静音（或静音已累计够 0.6 秒）就在静音起点切；一直在说话
 * 找不到静音，就在 120 秒处硬切。未到上限时永不因静音切段。
 */
class SegmentPlanner(private val config: RecordingConfig) {

    /** 当前静音起点（本段内已累计时长，毫秒）；null 表示不在静音中 */
    internal var silenceStartMs: Long? = null

    /**
     * 输入本段已累计到 [elapsedMs]（含刚读入的块）与该块振幅 [level]，
     * 返回本段应切出的长度（毫秒）；null 表示继续录。
     */
    fun onChunk(elapsedMs: Long, level: Float): Long? {
        if (level < config.silenceThreshold) {
            val start = silenceStartMs ?: elapsedMs
            silenceStartMs = start
            if (elapsedMs >= config.maxSegmentMs && elapsedMs - start >= config.silenceDurationMs) {
                return start
            }
        } else {
            silenceStartMs = null
            if (elapsedMs >= config.maxSegmentMs) return config.maxSegmentMs
        }
        return null
    }

    /** 开新段时复位静音追踪 */
    fun reset() {
        silenceStartMs = null
    }
}

/** WAV 封装：给裸 PCM 加 44 字节标准头（RIFF/WAVE/fmt PCM/data），小端 */
object WavCodec {

    const val HEADER_BYTES = 44

    fun encodePcmToWav(
        pcm: ByteArray,
        sampleRate: Int,
        channels: Int = 1,
        bitsPerSample: Int = 16,
    ): ByteArray = wavHeader(sampleRate, channels, bitsPerSample, pcm.size) + pcm

    fun wavHeader(sampleRate: Int, channels: Int, bitsPerSample: Int, pcmLength: Int): ByteArray {
        val byteRate = sampleRate * channels * bitsPerSample / 8
        val blockAlign = channels * bitsPerSample / 8
        return ByteArray(HEADER_BYTES).apply {
            putAscii(0, "RIFF")
            putIntLe(4, 36 + pcmLength)
            putAscii(8, "WAVE")
            putAscii(12, "fmt ")
            putIntLe(16, 16) // fmt 块长：PCM 固定 16
            putShortLe(20, 1) // 音频格式 1 = PCM
            putShortLe(22, channels)
            putIntLe(24, sampleRate)
            putIntLe(28, byteRate)
            putShortLe(32, blockAlign)
            putShortLe(34, bitsPerSample)
            putAscii(36, "data")
            putIntLe(40, pcmLength)
        }
    }

    private fun ByteArray.putAscii(offset: Int, text: String) {
        text.forEachIndexed { i, c -> this[offset + i] = c.code.toByte() }
    }

    private fun ByteArray.putIntLe(offset: Int, value: Int) {
        this[offset] = (value and 0xFF).toByte()
        this[offset + 1] = ((value shr 8) and 0xFF).toByte()
        this[offset + 2] = ((value shr 16) and 0xFF).toByte()
        this[offset + 3] = ((value shr 24) and 0xFF).toByte()
    }

    private fun ByteArray.putShortLe(offset: Int, value: Int) {
        this[offset] = (value and 0xFF).toByte()
        this[offset + 1] = ((value shr 8) and 0xFF).toByte()
    }
}

/** 录出的一段音频：整段 WAV（含头）与实际时长 */
class RecordedSegment(val wav: ByteArray, val durationMs: Long) {
    override fun equals(other: Any?): Boolean = other is RecordedSegment && other.wav.contentEquals(wav) && other.durationMs == durationMs
    override fun hashCode(): Int = wav.contentHashCode() * 31 + durationMs.hashCode()
}

/**
 * 录音管线：从 [PcmSource] 读块、算实时振幅、按静音/上限切段、攒 WAV。
 * 刻意与线程无关——readChunk 由调用方驱动（生产环境在 IO 协程循环，单测
 * 直接顺序调用），这样假源可以即时返回，测试结果完全确定。
 */
class RecordingPipeline(
    private val source: PcmSource,
    private val config: RecordingConfig = RecordingConfig(),
    private val listener: Listener? = null,
) {

    /** 录音过程中的回调（音量条、切段提示都从这里来） */
    interface Listener {
        /** 刚读入一块的归一化振幅（0–1，块内峰值） */
        fun onLevel(level: Float)

        /** 一段录完：index 从 1 开始，附实际段长 */
        fun onSegmentCut(index: Int, durationMs: Long)
    }

    private val planner = SegmentPlanner(config)
    private val segments = ArrayList<RecordedSegment>()
    private val chunks = ArrayList<ShortArray>()
    private var samplesInSegment = 0
    private var totalSamples = 0L
    private var started = false
    private var finished = false

    /** 本段是否出现过出声块：整段纯静音不算段，避免产出静音脏段 */
    private var segmentHasVoice = false

    /** 一共录了多少毫秒（所有段合计，含当前未收尾的段） */
    val totalRecordedMs: Long
        get() = samplesToMs(totalSamples)

    /** 已收尾的段数 */
    val segmentCount: Int
        get() = segments.size

    /** 是否因录满 maxSegments 而终结：调用方据此把「录满自动收尾」与「读错误」区分开 */
    val reachedSegmentLimit: Boolean
        get() = finished && segments.size >= config.maxSegments

    fun start() {
        if (started) return
        source.start()
        started = true
    }

    /**
     * 从源读一块并处理；返回 false 表示源结束或已录满 [RecordingConfig.maxSegments]
     * 段，调用方应接着调用 [finish] 收尾。
     */
    fun readChunk(): Boolean {
        if (!started || finished) return false
        val buffer = ShortArray(config.chunkSamples)
        val read = source.read(buffer)
        if (read <= 0) return false
        val chunk = buffer.copyOf(read)
        val level = peakLevel(chunk)
        listener?.onLevel(level)
        if (level >= config.voicePresenceThreshold) segmentHasVoice = true
        chunks += chunk
        samplesInSegment += read
        totalSamples += read
        planner.onChunk(samplesToMs(samplesInSegment.toLong()), level)?.let { closeSegment(it) }
        return true
    }

    /** 停止录音并返回全部段（含最后一段未满的）；幂等且不抛源异常 */
    fun finish(): List<RecordedSegment> {
        if (finished) return segments.toList()
        finished = true
        if (samplesInSegment > 0) closeSegment(samplesToMs(samplesInSegment.toLong()))
        // 先取出段列表：source.stop() 抛异常不能吞掉已录好的段，也不能打断
        // 收尾契约（调用方拿段列表续传）；release 在 finally 必执行，不泄漏
        val result = segments.toList()
        try {
            source.stop()
        } catch (t: Throwable) {
            // stop 失败只说明设备清理出问题，已录内容照常交付
        } finally {
            source.release()
        }
        return result
    }

    private fun closeSegment(cutMs: Long) {
        val keepSamples = msToSamples(cutMs).toInt().coerceAtMost(samplesInSegment)
        // 整段没有任何出声块（比如一开口就停、开头即静音）：丢弃不计段，
        // 否则服务端会收到几十毫秒的静音 WAV，零段场景还会落进必然失败的上传
        if (keepSamples > 0 && segmentHasVoice) {
            val pcm = ShortArray(keepSamples)
            var copied = 0
            for (chunk in chunks) {
                if (copied >= keepSamples) break
                val take = minOf(chunk.size, keepSamples - copied)
                System.arraycopy(chunk, 0, pcm, copied, take)
                copied += take
            }
            val wav = WavCodec.encodePcmToWav(
                pcm = toLittleEndianBytes(pcm),
                sampleRate = config.sampleRate,
            )
            val durationMs = samplesToMs(keepSamples.toLong())
            segments += RecordedSegment(wav, durationMs)
            listener?.onSegmentCut(segments.size, durationMs)
        }
        chunks.clear()
        samplesInSegment = 0
        segmentHasVoice = false
        planner.reset()
        if (segments.size >= config.maxSegments) finished = true
    }

    private fun peakLevel(chunk: ShortArray): Float {
        var peak = 0
        for (sample in chunk) {
            val abs = if (sample == Short.MIN_VALUE) 32767 else kotlin.math.abs(sample.toInt())
            if (abs > peak) peak = abs
        }
        return peak / 32768f
    }

    private fun toLittleEndianBytes(pcm: ShortArray): ByteArray {
        val bytes = ByteArray(pcm.size * 2)
        pcm.forEachIndexed { i, sample ->
            bytes[i * 2] = (sample.toInt() and 0xFF).toByte()
            bytes[i * 2 + 1] = ((sample.toInt() shr 8) and 0xFF).toByte()
        }
        return bytes
    }

    private fun samplesToMs(samples: Long): Long = samples * 1000L / config.sampleRate

    private fun msToSamples(ms: Long): Long = ms * config.sampleRate / 1000L
}

/** 录音器非手动收尾的原因：调用方据此区分「录满上限」与「设备异常」选文案 */
enum class RecorderAutoFinish {
    /** 录满最大段数上限，正常自动收尾 */
    SEGMENTS_FULL,

    /** 采样源读持续失败/设备异常中断，能交出的段随 deferred 带回 */
    SOURCE_ERROR,
}

/** 界面层看到的录音器抽象：把线程与 AudioRecord 藏在实现里，单测注入假实现 */
interface VoiceRecorder {
    val recording: StateFlow<Boolean>
    val level: StateFlow<Float>
    val totalDurationMs: StateFlow<Long>
    /** 已切段数 */
    val segmentCount: StateFlow<Int>

    /** 非手动结束事件：录满上限与设备异常中断都从这里发，带原因供选文案 */
    val autoFinished: SharedFlow<RecorderAutoFinish>

    fun start()

    /** 请求收尾；结果经 [awaitResult] 拿到 */
    fun requestStop()

    suspend fun awaitResult(): List<RecordedSegment>

    /** 彻底释放（离开页面时调用），之后不可再用 */
    fun release()
}

/**
 * 真实录音器：后台协程循环驱动 [RecordingPipeline]。
 * 权限检查在界面层做（申请通过后才调 start），这里只负责录音本身。
 */
class AudioRecorder(
    private val sourceFactory: () -> PcmSource = { AudioRecordSource(RecordingConfig().sampleRate) },
    private val config: RecordingConfig = RecordingConfig(),
) : VoiceRecorder {

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val _recording = MutableStateFlow(false)
    private val _level = MutableStateFlow(0f)
    private val _totalDurationMs = MutableStateFlow(0L)
    private val _segmentCount = MutableStateFlow(0)
    private val _autoFinished = MutableSharedFlow<RecorderAutoFinish>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)

    /** 界面线程写、IO 线程读，标 volatile 保证停止请求立即被读循环看到 */
    @Volatile
    private var stopRequested = false

    /**
     * 同步置位的录音会话标志：start 的重入守卫不能依赖异步置位的 _recording——
     * 状态置位在 IO 协程里，紧挨着的两次 start 会都通过 `_recording.value` 检查
     */
    @Volatile
    private var sessionActive = false
    private var result: CompletableDeferred<List<RecordedSegment>>? = null

    override val recording: StateFlow<Boolean> = _recording.asStateFlow()
    override val level: StateFlow<Float> = _level.asStateFlow()
    override val totalDurationMs: StateFlow<Long> = _totalDurationMs.asStateFlow()
    override val segmentCount: StateFlow<Int> = _segmentCount.asStateFlow()
    override val autoFinished: SharedFlow<RecorderAutoFinish> = _autoFinished.asSharedFlow()

    override fun start() {
        if (sessionActive) return
        sessionActive = true
        stopRequested = false
        _level.value = 0f
        _segmentCount.value = 0
        _totalDurationMs.value = 0L
        val deferred = CompletableDeferred<List<RecordedSegment>>()
        result = deferred
        scope.launch {
            var autoFinish: RecorderAutoFinish? = null
            // 切段回调发生在管线构造之后，经这个可变引用回看管线里的总量是安全的
            var pipelineRef: RecordingPipeline? = null
            var segments: List<RecordedSegment> = emptyList()
            try {
                val pipeline = RecordingPipeline(
                    source = sourceFactory(),
                    config = config,
                    listener = object : RecordingPipeline.Listener {
                        override fun onLevel(value: Float) {
                            _level.value = value
                        }

                        override fun onSegmentCut(index: Int, durationMs: Long) {
                            _segmentCount.value = index
                            pipelineRef?.let { _totalDurationMs.value = it.totalRecordedMs }
                        }
                    },
                )
                pipelineRef = pipeline
                pipeline.start()
                _recording.value = true
                while (isActive && !stopRequested) {
                    if (!pipeline.readChunk()) {
                        // 源提前结束：录满段数上限是正常自动收尾；否则是读持续
                        // 失败，同样收尾（已录的段不丢）但让调用方按设备异常选文案
                        autoFinish = if (pipeline.reachedSegmentLimit) {
                            RecorderAutoFinish.SEGMENTS_FULL
                        } else {
                            RecorderAutoFinish.SOURCE_ERROR
                        }
                        break
                    }
                    _totalDurationMs.value = pipeline.totalRecordedMs
                }
            } catch (t: Throwable) {
                // 录音设备被占用/初始化失败等中途异常：吞掉并走统一的收尾兜底，
                // 不能让异常冲垮协程把 AudioRecord 留在系统里，也不能杀进程；
                // 带原因发出，调用方不再把异常收尾误当成「录满自动结束」
                autoFinish = RecorderAutoFinish.SOURCE_ERROR
            } finally {
                // finish 幂等且必被调用：源在这里 stop+release，deferred 必被完成，
                // 界面侧 awaitResult 才不会永远挂着
                pipelineRef?.let { pipeline ->
                    runCatching {
                        segments = pipeline.finish()
                        _totalDurationMs.value = pipeline.totalRecordedMs
                    }
                }
                _recording.value = false
                _level.value = 0f
                sessionActive = false
                deferred.complete(segments)
                autoFinish?.let { _autoFinished.tryEmit(it) }
            }
        }
    }

    override fun requestStop() {
        stopRequested = true
    }

    override suspend fun awaitResult(): List<RecordedSegment> = result?.await() ?: emptyList()

    override fun release() {
        requestStop()
        scope.cancel()
        _recording.value = false
        sessionActive = false
    }
}

/** AudioRecord 实现的采样源（需要已授予 RECORD_AUDIO 权限） */
@SuppressLint("MissingPermission")
class AudioRecordSource(private val sampleRate: Int) : PcmSource {

    private var record: AudioRecord? = null

    override fun start() {
        val minBuffer = AudioRecord.getMinBufferSize(
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
        )
        // minBuffer 返回不合法值时兜底成 1 秒的缓冲，避免构造参数非法直接抛异常
        val bufferSize = if (minBuffer > 0) minBuffer * 2 else sampleRate * 2
        val recorder = AudioRecord(
            MediaRecorder.AudioSource.MIC,
            sampleRate,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT,
            bufferSize,
        )
        // 先挂到字段再校验：初始化失败时 finish/release 仍能释放掉这个实例，不泄漏
        record = recorder
        // startRecording 前检查初始化状态：权限被回收/设备被占用时构造出的是未就绪实例
        check(recorder.state == AudioRecord.STATE_INITIALIZED) { "录音设备初始化失败" }
        recorder.startRecording()
    }

    override fun read(target: ShortArray): Int =
        record?.read(target, 0, target.size) ?: 0

    override fun stop() {
        record?.let {
            if (it.state == AudioRecord.STATE_INITIALIZED && it.recordingState == AudioRecord.RECORDSTATE_RECORDING) {
                it.stop()
            }
        }
    }

    override fun release() {
        record?.release()
        record = null
    }
}
