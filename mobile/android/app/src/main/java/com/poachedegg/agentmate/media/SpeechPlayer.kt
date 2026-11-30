package com.poachedegg.agentmate.media

import android.content.Context
import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioManager
import android.media.AudioTrack
import dagger.hilt.android.qualifiers.ApplicationContext
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.io.IOException
import java.io.InputStream
import javax.inject.Inject
import javax.inject.Singleton

/** 16 位单声道 PCM：一帧 = 2 字节（播放头位置与写入量都以帧计） */
private const val PCM_FRAME_BYTES = 2

/**
 * 一段合成音频：24 kHz 16 位单声道 PCM 裸数据（朗读统一请求 pcm 格式）。
 * 输入流被播放器逐块读取；关闭它即释放底层连接并让服务端取消本次合成。
 */
class SpeechAudioStream(val input: InputStream, val contentType: String? = null)

/** 合成源抽象：一段文字换一个音频流；失败（限流 429/网络）直接抛异常 */
fun interface SpeechSynthesizer {
    suspend fun synthesize(text: String): SpeechAudioStream
}

/** 播放输出抽象：真实实现包 AudioTrack；单测注入假输出验证写入时序与暂停态 */
interface SpeechAudioSink {
    /** 首块音频到来时初始化并开始输出 */
    fun start(sampleRate: Int)

    /** 流式写入 PCM 裸数据（16 位小端） */
    fun write(pcm: ByteArray)

    /** 等已写入的缓冲播完（句间自然衔接、不截尾）；挂起轮询，停止/取消在一个轮询周期内生效 */
    suspend fun drain()

    fun pause()
    fun resume()

    /** 丢弃缓冲并释放（停止/结束朗读）；调用后本实例不可再用 */
    fun release()
}

/** AudioTrack 的精简轨道句柄：隔离 android.media，让 drain 的播完判定能在 JVM 单测里验证 */
interface AudioTrackHandle {
    /** AudioTrack.PLAYSTATE_* 常量之一 */
    val playState: Int

    /** 缓冲区容量（帧）：上限恒定，不随播放变化 */
    val bufferSizeInFrames: Int

    /** 已播出帧数：无符号 32 位语义，长时间播放会回绕 */
    val playbackHeadPosition: Int

    /** 阻塞写入，返回写入字节数（负值为错误码） */
    fun write(pcm: ByteArray, offsetInBytes: Int, sizeInBytes: Int): Int

    fun play()
    fun pause()
    fun flush()
    fun release()
}

/** 平台句柄：包装真实 AudioTrack；构造即创建并进入播放态（沿用 start 即 play 的旧行为） */
internal class PlatformAudioTrackHandle(sampleRate: Int, bufferSizeInBytes: Int) : AudioTrackHandle {

    private val track: AudioTrack = AudioTrack.Builder()
        .setAudioAttributes(
            AudioAttributes.Builder()
                .setUsage(AudioAttributes.USAGE_MEDIA)
                .setContentType(AudioAttributes.CONTENT_TYPE_SPEECH)
                .build(),
        )
        .setAudioFormat(
            AudioFormat.Builder()
                .setSampleRate(sampleRate)
                .setChannelMask(AudioFormat.CHANNEL_OUT_MONO)
                .setEncoding(AudioFormat.ENCODING_PCM_16BIT)
                .build(),
        )
        .setTransferMode(AudioTrack.MODE_STREAM)
        .setBufferSizeInBytes(bufferSizeInBytes)
        .build()

    init {
        track.play()
    }

    override val playState: Int get() = track.playState

    override val bufferSizeInFrames: Int get() = track.bufferSizeInFrames

    override val playbackHeadPosition: Int get() = track.playbackHeadPosition

    override fun write(pcm: ByteArray, offsetInBytes: Int, sizeInBytes: Int): Int =
        track.write(pcm, offsetInBytes, sizeInBytes)

    override fun play() {
        track.play()
    }

    override fun pause() {
        track.pause()
    }

    override fun flush() {
        track.flush()
    }

    override fun release() {
        track.release()
    }
}

/** 真实句柄工厂：缓冲取系统下限与约 0.5 秒的较大者，避免构造参数非法直接抛异常 */
private fun platformAudioTrackHandle(sampleRate: Int): AudioTrackHandle {
    val minBuffer = AudioTrack.getMinBufferSize(
        sampleRate,
        AudioFormat.CHANNEL_OUT_MONO,
        AudioFormat.ENCODING_PCM_16BIT,
    )
    val fallbackBytes = sampleRate * PCM_FRAME_BYTES
    val bufferSizeBytes = if (minBuffer > 0) maxOf(minBuffer, fallbackBytes) else fallbackBytes
    return PlatformAudioTrackHandle(sampleRate, bufferSizeBytes)
}

/**
 * AudioTrack 输出：契约固定 pcm_s16le_24000_mono。句间衔接不 stop/play，
 * 用「已写入帧数 vs 播放头位置」的挂起轮询判定播完——getBufferSizeInFrames
 * 是缓冲容量上限、MODE_STREAM 播空后 playState 仍是 PLAYING，两者都不随
 * 播放变化，旧实现拿它们当循环条件导致 drain 永不返回（卡死在第 1 句）。
 * 轨道句柄可注入，使播完判定能在 JVM 单测里运行。
 */
class AudioTrackSink(
    private val handleFactory: (sampleRate: Int) -> AudioTrackHandle = ::platformAudioTrackHandle,
) : SpeechAudioSink {

    private var track: AudioTrackHandle? = null
    private var sampleRate = 24_000

    /** 已写入轨道的帧数：与播放头比较判定播完 */
    private var writtenFrames = 0L

    override fun start(sampleRate: Int) {
        this.sampleRate = sampleRate
        writtenFrames = 0
        track = handleFactory(sampleRate)
    }

    override fun write(pcm: ByteArray) {
        val t = track ?: return
        val n = t.write(pcm, 0, pcm.size)
        // 写失败（如 stop 已同步释放轨道）不计帧数，避免头位置永远追不上
        if (n > 0) writtenFrames += n / PCM_FRAME_BYTES
    }

    override suspend fun drain() {
        // 墙钟兜底：个别设备播放头可能停滞不前；时限 = 已写入时长 × 1.5 + 2 秒
        val writtenMs = writtenFrames * 1000L / sampleRate
        val deadlineNs = System.nanoTime() + writtenMs * 1_500_000L + 2_000_000_000L
        while (true) {
            // 每轮重取句柄：stop() 同步释放后（track 置空）下一轮即退出
            val t = track ?: return
            // 暂停/停止的轨道不再推进
            if (t.playState != AudioTrack.PLAYSTATE_PLAYING) return
            // 头位置按无符号 32 位处理回绕；追平已写入帧数即播完
            val head = t.playbackHeadPosition.toLong() and 0xFFFF_FFFFL
            if (head >= writtenFrames) return
            if (System.nanoTime() >= deadlineNs) return
            delay(DRAIN_POLL_MS)
        }
    }

    override fun pause() {
        track?.let { if (it.playState == AudioTrack.PLAYSTATE_PLAYING) it.pause() }
    }

    override fun resume() {
        track?.let { if (it.playState == AudioTrack.PLAYSTATE_PAUSED) it.play() }
    }

    override fun release() {
        // 幂等：stop() 与 worker 的 finally 都会调用，只放行先到者
        val t = track ?: return
        track = null
        t.pause()
        t.flush()
        t.release()
    }

    private companion object {
        const val DRAIN_POLL_MS = 20L
    }
}

/** 音频焦点控制器抽象：真实实现走 AudioManager；单测注入假控制器模拟来电打断 */
interface SpeechFocusController {
    /** 播放前请求焦点；[onLoss] 在失去焦点（来电等）时回调 */
    fun acquire(onLoss: () -> Unit): Boolean

    fun release()
}

/** AudioManager 实现：朗读期间持有 AUDIOFOCUS_GAIN，任何丢失都回调暂停 */
@Singleton
class AudioFocusController @Inject constructor(
    @ApplicationContext context: Context,
) : SpeechFocusController {

    private val audioManager = context.getSystemService(Context.AUDIO_SERVICE) as AudioManager
    private var listener: AudioManager.OnAudioFocusChangeListener? = null

    override fun acquire(onLoss: () -> Unit): Boolean {
        val l = AudioManager.OnAudioFocusChangeListener { change ->
            when (change) {
                AudioManager.AUDIOFOCUS_LOSS,
                AudioManager.AUDIOFOCUS_LOSS_TRANSIENT,
                AudioManager.AUDIOFOCUS_LOSS_TRANSIENT_CAN_DUCK,
                -> onLoss()
            }
        }
        listener = l
        return audioManager.requestAudioFocus(
            l,
            AudioManager.STREAM_MUSIC,
            AudioManager.AUDIOFOCUS_GAIN,
        ) == AudioManager.AUDIOFOCUS_REQUEST_GRANTED
    }

    override fun release() {
        listener?.let { audioManager.abandonAudioFocus(it) }
        listener = null
    }
}

/**
 * 朗读播放器（G4/N6 前半）：句子串行送合成接口，PCM 分块流式写入
 * AudioTrack 边收边播；可暂停/继续/停止；失焦自动暂停。
 *
 * 失败策略：某一句合成失败（429/网络）则终止本次朗读并丢掉剩余句子、
 * 发一条 [failures]——不打断调用方（如正在进行的生成）。
 * 与线程无关：worker 由 [scope] 驱动，单测传测试调度器即可完全确定时序。
 */
class SpeechPlayer(
    private val synthesizer: SpeechSynthesizer,
    private val scope: CoroutineScope,
    private val sinkFactory: () -> SpeechAudioSink = { AudioTrackSink() },
    private val dispatcher: CoroutineDispatcher = Dispatchers.IO,
    private val focus: SpeechFocusController? = null,
) {

    /** 界面看到的播放状态：正在读第几句（1 起）、是否暂停 */
    sealed interface State {
        data object Idle : State
        data class Speaking(val sentenceIndex: Int) : State
        data class Paused(val sentenceIndex: Int) : State
    }

    private val _state = MutableStateFlow<State>(State.Idle)
    val state: StateFlow<State> = _state.asStateFlow()

    /** 合成/焦点失败：界面据此给一条提示，生成等其他流程不受影响。
     *  replay=1：失败与提示订阅之间可能错开一拍（界面初始化/测试断言），
     *  迟到的订阅者要能拿到最近一次失败。 */
    private val _failures = MutableSharedFlow<Throwable>(replay = 1, extraBufferCapacity = 4)
    val failures: SharedFlow<Throwable> = _failures.asSharedFlow()

    private val sentences = Channel<String>(Channel.UNLIMITED)
    private val paused = MutableStateFlow(false)

    @Volatile
    private var sinkRef: SpeechAudioSink? = null

    /** 当前正在读取的合成流输入：stop() 关掉它打断阻塞中的 read（读是阻塞调用，取消不了） */
    @Volatile
    private var activeInput: InputStream? = null
    private var worker: Job? = null
    private var focusHeld = false

    /** 最近一次开始朗读的句号：暂停/恢复与句间间隙都停在这个序号上 */
    private var lastIndex = 0

    /** 是否有正在进行的朗读（含合成中与暂停中） */
    val isActive: Boolean
        get() = worker?.isActive == true

    /** 一句话入队；空闲时首个句子会请求音频焦点并启动播放协程 */
    fun enqueue(sentence: String) {
        val text = sentence.trim()
        if (text.isEmpty()) return
        if (!isActive) {
            // 暂停态只在 stop()/resume() 复位：入队不能打断「暂停中待恢复」的意图
            if (focus != null && !focusHeld) {
                if (focus.acquire { pause() }) {
                    focusHeld = true
                } else {
                    // 拿不到焦点（被其它播放长期占用）：放弃本次朗读并给提示
                    _failures.tryEmit(IllegalStateException("audio focus denied"))
                    return
                }
            }
            ensureWorker()
        }
        sentences.trySend(text)
    }

    /** 暂停：写块与句间推进都停住；来电失焦也走这里 */
    fun pause() {
        paused.value = true
        sinkRef?.pause()
        _state.value = State.Paused(lastIndex)
    }

    fun resume() {
        paused.value = false
        sinkRef?.resume()
        _state.value = State.Speaking(lastIndex)
    }

    /** 停止：取消当前合成/播放、丢掉未读句子、关闭在途输入流、同步暂停并释放输出、释放焦点；幂等 */
    fun stop() {
        worker?.cancel()
        worker = null
        paused.value = false
        drainQueue()
        // 关闭在途输入：阻塞在 input.read() 上的 worker 立刻醒来退出，
        // 不必等本次 read 返回或读超时；关闭失败不影响停止，取消仍会兜底
        try {
            activeInput?.close()
        } catch (_: IOException) {
        }
        activeInput = null
        // 同步暂停并释放输出：不能只依赖 worker 的 finally——协程取消要等下一个
        // 轮询周期才生效，期间句柄若只被 cancel 是不会释放的（旧实现在此泄漏）
        sinkRef?.let { sink ->
            sink.pause()
            releaseSink(sink)
        }
        releaseFocus()
        _state.value = State.Idle
    }

    /** 恰好一次地释放输出：stop 与 worker 的 finally 同时到达时只放行先到者 */
    private fun releaseSink(sink: SpeechAudioSink) {
        synchronized(this) {
            if (sinkRef != sink) return
            sinkRef = null
        }
        sink.release()
    }

    private fun ensureWorker() {
        if (worker?.isActive == true) return
        worker = scope.launch(dispatcher) {
            val sink = sinkFactory()
            sinkRef = sink
            var sinkStarted = false
            var index = 0
            try {
                while (isActive) {
                    // 先非阻塞取一次：取不到且已播过句子且未暂停，说明本轮朗读自然结束；
                    // 退出循环，finally 统一释放输出与焦点——空闲时不占 AudioTrack 轨道
                    // 与音频焦点，否则播完后系统里残留 state:started 的轨道、别的应用
                    // 的声音被一直压住。暂停中的尾部例外：走 receive 等恢复，让残余
                    // 缓冲有机会播完（与暂停语义一致）
                    val polled = sentences.tryReceive()
                    val sentence = if (polled.isSuccess) {
                        polled.getOrThrow()
                    } else if (index > 0 && !paused.value) {
                        break
                    } else {
                        if (index > 0) _state.value = State.Idle
                        sentences.receive()
                    }
                    index += 1
                    lastIndex = index
                    // 暂停时不再推进句号（来电失焦与用户暂停同一通路）
                    paused.first { !it }
                    _state.value = State.Speaking(index)
                    val stream = synthesizer.synthesize(sentence)
                    if (!sinkStarted) {
                        sink.start(SAMPLE_RATE)
                        sinkStarted = true
                    }
                    stream.input.use { input ->
                        // 登记在途输入供 stop() 关闭：read 是阻塞调用，协程取消
                        // 打不断它，只有关流才能让 worker 立即退出
                        activeInput = input
                        val buffer = ByteArray(CHUNK_BYTES)
                        while (true) {
                            // 暂停在此挂起；恢复或取消（协程取消抛 CancellationException）后继续
                            paused.first { !it }
                            val read = input.read(buffer)
                            if (read <= 0) break
                            sink.write(buffer.copyOf(read))
                        }
                        activeInput = null
                    }
                    sink.drain()
                }
            } catch (e: CancellationException) {
                throw e
            } catch (t: Throwable) {
                // stop() 关闭在途输入引发的读异常不算合成失败：协程已被取消，
                // 直接转取消走 finally 清理，不给用户弹无意义的失败提示
                if (!isActive) throw CancellationException("stopped", t)
                // 限流/网络/流中途中断等失败：提示一次、终止本次朗读、丢掉剩余句子
                paused.value = false
                _failures.tryEmit(t)
                drainQueue()
            } finally {
                // 在途输入要么已读完（use 已关）要么随取消走 use 关闭，这里只清登记
                activeInput = null
                releaseSink(sink)
                releaseFocus()
                _state.value = State.Idle
            }
        }
    }

    private fun drainQueue() {
        while (sentences.tryReceive().isSuccess) {
            // 丢弃未读句子
        }
    }

    private fun releaseFocus() {
        if (focusHeld) {
            focus?.release()
            focusHeld = false
        }
    }

    private companion object {

        /** 契约：pcm 格式的采样规格固定 24 kHz 16 位单声道 */
        const val SAMPLE_RATE = 24_000

        /** 每次写入 AudioTrack 的块大小（约 85ms @24kHz 单声道 16 位） */
        const val CHUNK_BYTES = 4_096
    }
}

/**
 * 朗读文本处理（G3/G4 的纯逻辑）：从 Markdown 正文抽出适合朗读的句子——
 * 围栏代码块整块跳过、表格行/图片/链接修饰剥离；按中英终止标点与换行切句，
 * 超长句硬切保证逐句合成低延迟。流式场景用 [Feeder] 增量喂入。
 */
object SpeechText {

    /** 单句最大长度（字符）：后端单段上限 5000，这里更早切好让首句尽快出声 */
    const val MAX_SENTENCE_CHARS = 200

    /** 整段文本切句（生成完成后对整条消息朗读用） */
    fun splitIntoSentences(text: String): List<String> {
        val feeder = Feeder()
        val out = feeder.feed(text).toMutableList()
        out += feeder.flush()
        return out
    }

    /**
     * 流式喂句器：feed 逐段喂入增量、吐出完整句子；flush 在生成结束后吐出
     * 剩余文字（未闭合的围栏代码块直接丢弃，不读半截代码）。围栏状态跨
     * feed 调用保持，代码块内容无论怎么被增量切分都不会泄漏进朗读。
     */
    class Feeder {
        private val buffer = StringBuilder()
        private var fenceOpen = false

        fun feed(delta: String): List<String> {
            buffer.append(delta)
            return takeComplete()
        }

        fun flush(): List<String> {
            // 围栏没闭合：残余按代码处理，整段丢弃
            val rest = if (fenceOpen) "" else buffer.toString()
            buffer.setLength(0)
            fenceOpen = false
            return listOfNotNull(cleanForSpeech(rest))
        }

        /** 从缓冲里摘走所有完整句子，保留未完部分等下一次增量 */
        private fun takeComplete(): List<String> {
            val out = ArrayList<String>()
            var start = 0
            var i = 0
            while (i < buffer.length) {
                if (buffer.startsWith(FENCE, i)) {
                    if (fenceOpen) {
                        // 围栏收口：整块代码不朗读，围栏前的残句已提前吐过
                        fenceOpen = false
                        i = skipRestOfLine(i + FENCE.length)
                        start = i
                    } else {
                        // 围栏开口：先把它前面的残句吐掉（如「看这个例子：」）
                        out += listOfNotNull(cleanForSpeech(buffer.substring(start, i)))
                        fenceOpen = true
                        i = skipRestOfLine(i + FENCE.length)
                        start = i
                    }
                    continue
                }
                if (fenceOpen) {
                    i += 1
                    continue
                }
                val c = buffer[i]
                // 中文终止标点与换行必然断句；英式标点要跟词边界（避开 3.14、e.g.）
                val ends = c in "。！？；…\n" || ((c in ".!?") && isWordBoundaryAfter(i))
                if (ends || i - start + 1 >= MAX_SENTENCE_CHARS) {
                    out += listOfNotNull(cleanForSpeech(buffer.substring(start, i + 1)))
                    start = i + 1
                }
                i += 1
            }
            if (start > 0) buffer.delete(0, start)
            return out
        }

        /** 英式标点的断句判定：后面是空白/收尾引号，且前置 token 不是单字符（缩写场景） */
        private fun isWordBoundaryAfter(i: Int): Boolean {
            if (i + 1 >= buffer.length) return false
            val next = buffer[i + 1]
            if (!next.isWhitespace() && next !in "\"'”』」）)]】") return false
            // 前置 token 只有单个字母/数字时不切（e.g.、i.e.、序号等缩写场景）
            var j = i - 1
            while (j >= 0 && buffer[j].isLetterOrDigit()) j -= 1
            return i - 1 - j > 1
        }

        private fun skipRestOfLine(from: Int): Int {
            val nl = buffer.indexOf('\n', from)
            return if (nl >= 0) nl + 1 else buffer.length
        }
    }

    internal const val FENCE = "```"

    /**
     * 单句清理：剥行内代码/图片/链接修饰、句中 [数字] 引用标记、行首
     * Markdown 记号，丢表格行与只剩符号的残句（朗读口径）；返回 null 表示这句不读。
     */
    internal fun cleanForSpeech(raw: String): String? {
        var s = raw.trim()
        if (s.isEmpty()) return null
        s = s.replace(Regex("`+([^`]*)`+"), "$1")
        s = s.replace(Regex("!\\[[^\\]]*\\]\\([^)]*\\)"), "")
        s = s.replace(Regex("\\[([^\\]]*)\\]\\([^)]*\\)"), "$1")
        // 句末/句中的 [数字] 是知识库、附件与联网检索的引用标记，不朗读
        s = s.replace(Regex("\\[\\d+\\]"), "").trim()
        s = s.replace(Regex("^[#>\\s]+"), "")
        s = s.replace(Regex("^[-*+]\\s+"), "")
        s = s.replace(Regex("^\\d+[.、)）]\\s*"), "")
        // 表格行读出来是碎符号，整行跳过
        if (s.startsWith("|")) return null
        // 只剩标点/符号的残句没有朗读价值
        if (s.none { it.isLetterOrDigit() }) return null
        return s
    }
}
