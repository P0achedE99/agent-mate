package com.poachedegg.agentmate.ui.voicenote

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.media.AudioRecorder
import com.poachedegg.agentmate.media.RecordedSegment
import com.poachedegg.agentmate.media.RecorderAutoFinish
import com.poachedegg.agentmate.media.VoiceRecorder
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import dagger.Module
import dagger.Provides
import dagger.hilt.InstallIn
import dagger.hilt.components.SingletonComponent
import dagger.hilt.android.lifecycle.HiltViewModel
import java.io.IOException
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 录音页的阶段 */
sealed interface RecordPhase {
    /** 还没开始录 */
    data object Idle : RecordPhase

    /** 录音中 */
    data object Recording : RecordPhase

    /** 停止后逐段上传并创建 */
    data object Uploading : RecordPhase

    /** 上传/创建失败：录音还在（可整段重试），不清空。[quotaExceeded] 为真
     * 表示超出单用户存储总额（413/11310）——确定性失败，重试必失败到清理
     * 为止，界面给「去清理」引导（清理后回到本页仍可重试） */
    data class UploadFailed(
        val reason: UploadFailureReason,
        val quotaExceeded: Boolean = false,
    ) : RecordPhase
}

/** 上传失败原因归类：界面据此映射 strings.xml 文案（原始 message 可能是英文技术细节） */
sealed interface UploadFailureReason {
    /** 网络不可用/超时等 IO 故障 */
    data object Network : UploadFailureReason

    /** 服务端明确拒绝：message 是后端可直接展示的中文说明 */
    data class Server(val message: String) : UploadFailureReason

    /** 其它未知故障 */
    data object Unknown : UploadFailureReason
}

internal fun failureReasonOf(e: Throwable): UploadFailureReason = when (e) {
    is ApiException -> UploadFailureReason.Server(e.message)
    is IOException -> UploadFailureReason.Network
    else -> UploadFailureReason.Unknown
}

/** 上传失败是否「存储空间不足」（413/11310，契约 /api/v1/files）：确定性失败 */
private fun isStorageQuotaExceeded(e: Throwable): Boolean =
    e is ApiException && e.isStorageQuotaExceeded()

/** 录音页状态 */
data class VoiceNoteRecordUiState(
    val phase: RecordPhase = RecordPhase.Idle,
    /** 实时音量（0–1，音量条驱动） */
    val level: Float = 0f,
    /** 本轮累计时长 */
    val durationMs: Long = 0L,
    /** 已自动切出的段数 */
    val segmentCount: Int = 0,
    /** 上传进度 */
    val uploadedSegments: Int = 0,
    val totalSegments: Int = 0,
)

/** 一次性界面事件 */
sealed interface RecordUiEvent {
    /** 创建成功，带出速记 ID 供跳详情 */
    data class Created(val noteId: String) : RecordUiEvent

    /** 录满最大段数自动结束 */
    data object AutoFinished : RecordUiEvent

    /** 这次没录到有效声音（零段）：已回到空闲，界面提示后可重录 */
    data object EmptyRecording : RecordUiEvent

    /** 到 120 秒自动切段 */
    data class SegmentCut(val index: Int) : RecordUiEvent
}

/**
 * 录音页 ViewModel（V1）：驱动录音器（音量/时长/切段回调上屏）、
 * 停止后逐段上传 → 创建速记 → 事件跳详情；失败可重试且不清空录音。
 */
@HiltViewModel
class VoiceNoteRecordViewModel @Inject constructor(
    private val repository: VoiceNoteRepository,
    private val recorder: VoiceRecorder,
    private val leaveGuard: VoiceNoteRecordLeaveGuard,
    // 桌面「速记」小组件的一次性自动录音请求：进页后由页面按权限消费
    private val widgetActionBus: com.poachedegg.agentmate.entrypoints.WidgetActionBus,
) : ViewModel() {

    private val _uiState = MutableStateFlow(VoiceNoteRecordUiState())
    val uiState: StateFlow<VoiceNoteRecordUiState> = _uiState.asStateFlow()

    private val _events = MutableSharedFlow<RecordUiEvent>(extraBufferCapacity = 8)
    val events: SharedFlow<RecordUiEvent> = _events.asSharedFlow()

    /** 停止后待上传的段与已上传结果（失败重试时从这里续传） */
    private var segments: MutableList<RecordedSegment> = mutableListOf()
    private val uploaded = ArrayList<VoiceNoteSegmentPayload>()
    private var awaitingStop = false
    private var sessionKey: String = ""

    /**
     * 「仍要离开」确认后置位：本轮录音按丢弃处理，stop / 自动收尾 / 重试 /
     * ON_STOP 的停止请求一律空操作，上传中也不再回写任何状态。新一轮
     * startRecording 复位。
     */
    private var discarded = false

    /** 上传 + 创建的子 Job：单独可取消，丢弃时尽力撤掉还没发出的请求 */
    private var uploadJob: Job? = null

    init {
        // 非空闲即登记「离开需确认」：录音 / 上传中之外，上传失败同样保留着录音
        // （可重试），入口导航都不得把该页弹走，否则丢录音
        viewModelScope.launch {
            uiState.collect { state ->
                leaveGuard.guarded = state.phase != RecordPhase.Idle
            }
        }
        // 录音器的三个实时回调直接映到界面状态
        viewModelScope.launch {
            recorder.level.collect { value -> _uiState.update { it.copy(level = value) } }
        }
        viewModelScope.launch {
            recorder.totalDurationMs.collect { value -> _uiState.update { it.copy(durationMs = value) } }
        }
        viewModelScope.launch {
            recorder.segmentCount.collect { count ->
                _uiState.update { if (count != it.segmentCount) it.copy(segmentCount = count) else it }
                if (count > 0) _events.tryEmit(RecordUiEvent.SegmentCut(count))
            }
        }
        // 录满最大段数由录音器自动收尾，这里补上传流程；先提示再上传。
        // 只有「录满上限」才提示「已达最大段数」；设备异常中断（SOURCE_ERROR）
        // 有段就静默续传、没段走零段提示，不误报上限文案
        viewModelScope.launch {
            recorder.autoFinished.collect { finish ->
                if (discarded) return@collect
                if (_uiState.value.phase == RecordPhase.Recording && !awaitingStop) {
                    awaitingStop = true
                    val finished = recorder.awaitResult()
                    // 收尾等待期间可能已确认离开：丢弃的录音不进上传
                    if (discarded) return@collect
                    if (finish == RecorderAutoFinish.SEGMENTS_FULL && finished.isNotEmpty()) {
                        _events.tryEmit(RecordUiEvent.AutoFinished)
                    }
                    uploadJob = viewModelScope.launch { beginUpload(finished) }
                }
            }
        }
    }

    /** 开始录音（界面层已确认麦克风权限） */
    fun startRecording() {
        if (_uiState.value.phase == RecordPhase.Recording) return
        discarded = false
        segments = mutableListOf()
        uploaded.clear()
        awaitingStop = false
        sessionKey = System.currentTimeMillis().toString()
        _uiState.update { VoiceNoteRecordUiState(phase = RecordPhase.Recording) }
        recorder.start()
    }

    /** 待消费的小组件自动录音请求：页面可见时收集并触发 [consumeAutoRecordRequest] */
    val pendingAutoRecord: StateFlow<Long?> get() = widgetActionBus.pendingAutoRecord

    /**
     * 已取到待开始的自动录音请求：放 ViewModel（旋转重建不丢——旋转后仍有
     * 权限就继续自动开录；进程死亡时随请求总线一起清零，恢复后不会无故开录）。
     */
    private var pendingAutoStart = false

    /**
     * 取走桌面「速记」小组件的自动录音请求（取走即清空，进程死亡恢复后不会
     * 重放）；true 表示有待开始的自动录音。
     */
    fun consumeAutoRecordRequest(): Boolean {
        val has = widgetActionBus.takeAutoRecord() != null
        if (has) pendingAutoStart = true
        return has
    }

    /** 界面在权限就绪后已开始录音：清除待开始标记 */
    fun autoStartConsumed() {
        pendingAutoStart = false
    }

    /** 待开始的自动录音（界面按权限消费） */
    val shouldAutoStart: Boolean get() = pendingAutoStart

    /** 离开页面时丢弃未消费的自动录音请求（不在后台悬挂，避免之后误开录） */
    fun discardAutoRecordRequest() {
        widgetActionBus.takeAutoRecord()
        pendingAutoStart = false
    }

    /** 手动停止：收尾录音后进入上传（丢弃后的 ON_STOP 停止请求走到这里即空操作） */
    fun stopRecording() {
        if (discarded) return
        if (_uiState.value.phase != RecordPhase.Recording || awaitingStop) return
        awaitingStop = true
        recorder.requestStop()
        uploadJob = viewModelScope.launch {
            beginUpload(recorder.awaitResult())
        }
    }

    /** 上传失败后的重试：从失败的段继续，不清空录音 */
    fun retryUpload() {
        if (discarded) return
        if (_uiState.value.phase !is RecordPhase.UploadFailed) return
        uploadJob = viewModelScope.launch {
            beginUpload(segments)
        }
    }

    /**
     * 丢弃本轮录音（「仍要离开」确认后调用）：与停止不同，录音不进上传、
     * 不创建速记、不发 Created 事件。停掉并释放录音器（release 内部先
     * requestStop 再取消读循环，麦克风随即释放），清空段与已传结果、复位
     * 状态；离开守卫由 uiState 收集器随状态复位。丢弃后逐段上传的取消只是
     * 尽力而为——已经发出的「创建速记」请求撤不回，服务端可能照常受理。
     */
    fun discardRecording() {
        if (discarded) return
        discarded = true
        uploadJob?.cancel()
        uploadJob = null
        recorder.release()
        segments = mutableListOf()
        uploaded.clear()
        awaitingStop = false
        _uiState.update { VoiceNoteRecordUiState() }
    }

    private suspend fun beginUpload(pending: List<RecordedSegment>) {
        if (discarded) return
        if (pending.isEmpty()) {
            // 零段录音（纯静音/源异常）：不进上传，回空闲并提示，避免落进重试永远失败的上传
            resetSession()
            _events.tryEmit(RecordUiEvent.EmptyRecording)
            return
        }
        segments = pending.toMutableList()
        _uiState.update {
            it.copy(
                phase = RecordPhase.Uploading,
                totalSegments = pending.size,
                uploadedSegments = uploaded.size,
            )
        }
        for (index in uploaded.size until segments.size) {
            val segment = segments[index]
            val fileName = segmentFileName(sessionKey, index + 1)
            repository.uploadAudioSegment(segment.wav, fileName).fold(
                onSuccess = { fileId ->
                    if (discarded) return
                    uploaded += VoiceNoteSegmentPayload(fileId = fileId, durationMs = segment.durationMs)
                    // 该段字节已交付上传：立即置成空段释放引用，多段录音不再全部驻留内存
                    segments[index] = RecordedSegment(ByteArray(0), segment.durationMs)
                    _uiState.update { it.copy(uploadedSegments = uploaded.size) }
                },
                onFailure = { e ->
                    // 丢弃路径取消的请求不落失败态：状态已复位成 Idle，取消异常只用于退出
                    if (discarded) return
                    _uiState.update {
                        it.copy(
                            phase = RecordPhase.UploadFailed(
                                reason = failureReasonOf(e),
                                quotaExceeded = isStorageQuotaExceeded(e),
                            ),
                        )
                    }
                    return
                },
            )
        }
        repository.createNote(uploaded.toList()).fold(
            onSuccess = { note ->
                if (discarded) return
                _events.tryEmit(RecordUiEvent.Created(note.id))
                resetSession()
            },
            onFailure = { e ->
                if (discarded) return
                _uiState.update {
                    it.copy(
                        phase = RecordPhase.UploadFailed(
                            reason = failureReasonOf(e),
                            quotaExceeded = isStorageQuotaExceeded(e),
                        ),
                    )
                }
            },
        )
    }

    private fun resetSession() {
        segments = mutableListOf()
        uploaded.clear()
        awaitingStop = false
        _uiState.update { VoiceNoteRecordUiState() }
    }

    override fun onCleared() {
        // 页面销毁即不存在「正在录」的状态，标记必须随之清除，否则入口导航误判
        leaveGuard.guarded = false
        recorder.release()
    }
}

/**
 * 录音器的 Hilt 装配。不设 Singleton 作用域：每次进录音页拿全新实例，
 * 离开页面释放，避免共享实例被 release 后录不了第二轮。
 */
@Module
@InstallIn(SingletonComponent::class)
object VoiceRecorderModule {

    @Provides
    fun provideVoiceRecorder(): VoiceRecorder = AudioRecorder()
}
