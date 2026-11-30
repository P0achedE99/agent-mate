package com.poachedegg.agentmate.ui.voicenote

import androidx.lifecycle.ViewModel
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.media.RecordedSegment
import com.poachedegg.agentmate.media.RecorderAutoFinish
import com.poachedegg.agentmate.media.VoiceRecorder
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNotePage
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteStatus
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 录音页 ViewModel 单测（假录音器 + 假仓库）：阶段流转、逐段上传顺序、
 * 失败后从断点续传且不清空录音、创建成功发跳转事件、自动结束收尾。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class VoiceNoteRecordViewModelTest {

    private fun recordTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 手动驱动的假录音器：finishWith 模拟停止后的收尾结果 */
    private class FakeRecorder : VoiceRecorder {
        override val recording = MutableStateFlow(false)
        override val level = MutableStateFlow(0f)
        override val totalDurationMs = MutableStateFlow(0L)
        override val segmentCount = MutableStateFlow(0)
        override val autoFinished = MutableSharedFlow<RecorderAutoFinish>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)

        var startCalls = 0
            private set
        var releaseCalls = 0
            private set
        private val result = CompletableDeferred<List<RecordedSegment>>()

        override fun start() {
            startCalls++
            recording.value = true
        }

        override fun requestStop() {}

        override suspend fun awaitResult(): List<RecordedSegment> = result.await()

        fun finishWith(segments: List<RecordedSegment>) {
            recording.value = false
            result.complete(segments)
        }

        fun autoFinishWith(
            segments: List<RecordedSegment>,
            finish: RecorderAutoFinish = RecorderAutoFinish.SEGMENTS_FULL,
        ) {
            finishWith(segments)
            autoFinished.tryEmit(finish)
        }

        override fun release() {
            releaseCalls++
            recording.value = false
        }
    }

    private class FakeRepository : VoiceNoteRepository {
        val uploadCalls = mutableListOf<Int>()
        val uploadResults = ArrayDeque<Result<String>>()
        /** 非空时挂住上传（观察 Uploading 阶段），complete 后按脚本返回 */
        var uploadGate: CompletableDeferred<Unit>? = null
        var createCalls = 0
            private set
        /** 非空时挂住创建速记（观察「createNote 在途」的丢弃路径） */
        var createGate: CompletableDeferred<Unit>? = null
        val createdPayloads = mutableListOf<List<VoiceNoteSegmentPayload>>()
        val createResults = ArrayDeque<Result<VoiceNote>>()

        override suspend fun listNotes(
            q: String?,
            tag: String?,
            status: VoiceNoteStatus?,
            page: Int,
            pageSize: Int,
        ): Result<VoiceNotePage> = TODO()

        override suspend fun getNote(noteId: String): Result<VoiceNote> = TODO()

        override suspend fun uploadAudioSegment(bytes: ByteArray, fileName: String): Result<String> {
            uploadCalls += bytes.size
            uploadGate?.await()
            return uploadResults.removeFirstOrNull() ?: Result.failure(IllegalStateException("上传脚本用尽"))
        }

        override suspend fun createNote(
            segments: List<VoiceNoteSegmentPayload>,
            title: String?,
            tags: List<String>?,
        ): Result<VoiceNote> {
            createCalls++
            createdPayloads += segments
            createGate?.await()
            return createResults.removeFirstOrNull() ?: Result.failure(IllegalStateException("创建脚本用尽"))
        }

        override suspend fun createTextNote(
            text: String,
            title: String?,
            tags: List<String>?,
        ): Result<VoiceNote> = TODO()

        override suspend fun updateNote(
            noteId: String,
            title: String?,
            text: String?,
            tags: List<String>?,
        ): Result<VoiceNote> = TODO()
        override suspend fun deleteNote(noteId: String): Result<Unit> = TODO()
        override suspend fun retryNote(noteId: String): Result<VoiceNote> = TODO()
        override suspend fun refineNote(noteId: String, instruction: String?): Result<VoiceNote> = TODO()

        // 会议纪要（S17）：录音页用不到，接口扩展后补空实现
        override suspend fun generateMinutes(noteId: String): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> = TODO()
        override suspend fun getMinutes(noteId: String): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes?> = TODO()
        override suspend fun updateMinutes(
            noteId: String,
            body: com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest,
        ): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> = TODO()
        override suspend fun deleteMinutes(noteId: String): Result<Unit> = TODO()
        override suspend fun createMinutesTodos(
            noteId: String,
            itemIds: List<String>?,
        ): Result<com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData> = TODO()
    }

    private fun segment(size: Int, durationMs: Long) = RecordedSegment(ByteArray(size), durationMs)

    private lateinit var recorder: FakeRecorder
    private lateinit var repo: FakeRepository
    private lateinit var leaveGuard: VoiceNoteRecordLeaveGuard

    @Before
    fun setUp() {
        recorder = FakeRecorder()
        repo = FakeRepository()
        leaveGuard = VoiceNoteRecordLeaveGuard()
    }

    @Test
    fun `停止后逐段上传并按顺序创建`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.uploadResults += Result.success("file-2")
        repo.createResults += Result.success(noteOf("note-1"))

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        assertEquals(1, recorder.startCalls)
        assertEquals(RecordPhase.Recording, vm.uiState.value.phase)

        recorder.finishWith(listOf(segment(100, 60_000), segment(200, 30_000)))
        vm.stopRecording()

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(listOf(100, 200), repo.uploadCalls)
        assertEquals(
            listOf(
                listOf(
                    VoiceNoteSegmentPayload("file-1", 60_000),
                    VoiceNoteSegmentPayload("file-2", 30_000),
                ),
            ),
            repo.createdPayloads,
        )
        assertEquals(RecordUiEvent.Created("note-1"), events.single())
        collector.cancel()
    }

    @Test
    fun `录音与上传期间登记离开守卫结束即解除`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-guard"))

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        assertFalse(leaveGuard.guarded)

        vm.startRecording()
        // 录音中：入口导航不得把录音页弹走
        assertTrue(leaveGuard.guarded)

        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()
        // 收尾完成（回到 Idle）：守卫解除
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertFalse(leaveGuard.guarded)
    }

    @Test
    fun `上传中守卫保持置位完成后解除`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-uploading"))
        val gate = CompletableDeferred<Unit>()
        repo.uploadGate = gate

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()

        // 挂在上传闸门上：仍处 Uploading，守卫保持置位（入口导航不得弹走）
        assertEquals(RecordPhase.Uploading, vm.uiState.value.phase)
        assertTrue(leaveGuard.guarded)

        gate.complete(Unit)
        // 上传并创建完成：回 Idle，守卫解除
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertFalse(leaveGuard.guarded)
    }

    @Test
    fun `上传失败守卫保持置位重试成功后解除`() = recordTest {
        repo.uploadResults += Result.failure(ApiException(businessCode = 13300, message = "网络开小差了"))

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()

        // 失败停在 UploadFailed（录音保留）：守卫必须保持置位，不能被入口弹走丢录音
        assertTrue(vm.uiState.value.phase is RecordPhase.UploadFailed)
        assertTrue(leaveGuard.guarded)

        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-retry"))
        vm.retryUpload()
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertFalse(leaveGuard.guarded)
    }

    @Test
    fun `onCleared复位守卫`() = recordTest {
        repo.uploadResults += Result.failure(ApiException(businessCode = 13300, message = "网络开小差了"))
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()
        assertTrue(leaveGuard.guarded)

        // 页面销毁（onCleared 为 protected，反射调用）：守卫必须复位，否则入口导航误判
        val onCleared = ViewModel::class.java.getDeclaredMethod("onCleared").apply { isAccessible = true }
        onCleared.invoke(vm)
        assertFalse(leaveGuard.guarded)
    }

    @Test
    fun `上传失败保留录音可从断点重试`() = recordTest {
        // 第一段成功、第二段失败（业务异常 → Server，message 透传后端中文说明）
        repo.uploadResults += Result.success("file-1")
        repo.uploadResults += Result.failure(ApiException(businessCode = 13300, message = "网络开小差了"))
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000), segment(200, 30_000)))
        vm.stopRecording()

        val failed = vm.uiState.value.phase
        assertTrue(failed is RecordPhase.UploadFailed)
        assertEquals(
            UploadFailureReason.Server("网络开小差了"),
            (failed as RecordPhase.UploadFailed).reason,
        )
        assertEquals(1, vm.uiState.value.uploadedSegments)
        assertEquals(2, vm.uiState.value.totalSegments)
        assertTrue(events.isEmpty())

        // 重试：只剩第二段要传；创建也失败一次（未知异常 → Unknown）后再重试成功
        repo.uploadResults += Result.success("file-2")
        repo.createResults += Result.failure(RuntimeException("创建失败"))
        vm.retryUpload()
        assertEquals(3, repo.uploadCalls.size)
        val createFailed = vm.uiState.value.phase
        assertTrue(createFailed is RecordPhase.UploadFailed)
        assertEquals(UploadFailureReason.Unknown, (createFailed as RecordPhase.UploadFailed).reason)

        repo.createResults += Result.success(noteOf("note-2"))
        vm.retryUpload()
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(RecordUiEvent.Created("note-2"), events.last())

        // 重试不重传第一段：创建载荷仍按原顺序两段齐全
        assertEquals(
            listOf(
                VoiceNoteSegmentPayload("file-1", 60_000),
                VoiceNoteSegmentPayload("file-2", 30_000),
            ),
            repo.createdPayloads.last(),
        )
        collector.cancel()
    }

    @Test
    fun `录满最大段数自动结束并进入上传`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-1"))

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        recorder.autoFinishWith(listOf(segment(100, 120_000)))

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(RecordUiEvent.AutoFinished, events.first())
        assertEquals(RecordUiEvent.Created("note-1"), events.last())
        collector.cancel()
    }

    @Test
    fun `零段录音回到空闲并提示不再进入上传`() = recordTest {
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        // 纯静音收尾：管线整段丢弃，录音器只交出空段列表
        recorder.finishWith(emptyList())
        vm.stopRecording()

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(listOf(RecordUiEvent.EmptyRecording), events)
        assertEquals(0, repo.uploadCalls.size)
        assertEquals(0, repo.createCalls)
        collector.cancel()
    }

    @Test
    fun `源异常自动收尾零段不提示已达最大段数`() = recordTest {
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        // 设备异常中断（SOURCE_ERROR）零段：不发 AutoFinished，只发零段提示
        recorder.autoFinishWith(emptyList(), RecorderAutoFinish.SOURCE_ERROR)

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(listOf(RecordUiEvent.EmptyRecording), events)
        collector.cancel()
    }

    @Test
    fun `源异常中断已有段静默续传不误报上限`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-1"))
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        // 设备异常中断但已切出一段：已录内容不丢，静默续传，不提示「已达最大段数」
        recorder.autoFinishWith(listOf(segment(100, 60_000)), RecorderAutoFinish.SOURCE_ERROR)

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(listOf(RecordUiEvent.Created("note-1")), events)
        assertEquals(1, repo.uploadCalls.size)
        collector.cancel()
    }

    @Test
    fun `离开页面释放录音器`() = recordTest {
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        assertTrue(recorder.recording.value)
        // onCleared 是 protected，经反射触发以模拟页面销毁：
        // 必须真的断言 releaseCalls，而不能只看新 VM 处于 Idle（恒真断言）
        VoiceNoteRecordViewModel::class.java.getDeclaredMethod("onCleared")
            .apply { isAccessible = true }
            .invoke(vm)
        assertEquals(1, recorder.releaseCalls)
        assertFalse(recorder.recording.value)
    }

    @Test
    fun `确认离开丢弃录音不上传不创建不发Created且录音器释放`() = recordTest {
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        assertTrue(leaveGuard.guarded)
        recorder.finishWith(listOf(segment(100, 60_000)))

        // 「仍要离开」确认：先丢弃再离开——不进上传、不创建、不发任何事件
        vm.discardRecording()

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(0, repo.uploadCalls.size)
        assertEquals(0, repo.createCalls)
        assertTrue(events.isEmpty())
        // 录音器已释放（麦克风不再占用），离开守卫随状态复位
        assertTrue(recorder.releaseCalls >= 1)
        assertFalse(recorder.recording.value)
        assertFalse(leaveGuard.guarded)
        collector.cancel()
    }

    @Test
    fun `丢弃后再收到停止请求是空操作`() = recordTest {
        // 若误走到上传/创建，下面的计数断言会暴露（脚本本身是够用的）
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-should-not-exist"))

        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        vm.discardRecording()
        // 弹栈后页面进入停止态，ON_STOP 的停止请求照常发出：必须是空操作
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(0, repo.uploadCalls.size)
        assertEquals(0, repo.createCalls)
    }

    @Test
    fun `丢弃后自动收尾与重试都不进上传`() = recordTest {
        repo.uploadResults += Result.failure(ApiException(businessCode = 13300, message = "网络开小差了"))
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()
        assertTrue(vm.uiState.value.phase is RecordPhase.UploadFailed)

        // 上传失败态确认离开：丢弃复位后，重试与录满自动收尾都是空操作
        vm.discardRecording()
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-after-discard"))
        vm.retryUpload()
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        recorder.autoFinishWith(listOf(segment(200, 60_000)))
        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        // 只有失败前的那一次上传，创建从未发生
        assertEquals(1, repo.uploadCalls.size)
        assertEquals(0, repo.createCalls)
    }

    @Test
    fun `上传中丢弃取消在途请求且不落失败态`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        val gate = CompletableDeferred<Unit>()
        repo.uploadGate = gate
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()
        assertEquals(RecordPhase.Uploading, vm.uiState.value.phase)
        assertTrue(leaveGuard.guarded)

        // 上传挂起时确认离开：尽力取消（已发出的创建请求撤不回），状态不复回失败态
        vm.discardRecording()
        gate.complete(Unit)

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertEquals(0, repo.createCalls)
        assertFalse(leaveGuard.guarded)
    }

    @Test
    fun `createNote在途时丢弃不发Created`() = recordTest {
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.success(noteOf("note-in-flight"))
        val gate = CompletableDeferred<Unit>()
        repo.createGate = gate
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        val events = mutableListOf<RecordUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()
        // 上传已成功、创建请求已发出但在途：页面停在 Uploading
        assertEquals(RecordPhase.Uploading, vm.uiState.value.phase)
        assertEquals(1, repo.createCalls)

        // 确认离开：尽力取消，但已发出的创建请求撤不回——结果无论成败都不再
        // 回写状态、不发 Created（服务端可能受理，客户端不再把它当「本页成果」）
        vm.discardRecording()
        gate.complete(Unit)

        assertEquals(RecordPhase.Idle, vm.uiState.value.phase)
        assertTrue(events.isEmpty())
        assertFalse(leaveGuard.guarded)
        collector.cancel()
    }

    @Test
    fun `存储超限失败置超限标记`() = recordTest {
        repo.uploadResults += Result.failure(
            ApiException(businessCode = 11310, message = "存储空间不足（已用 499.9 / 500 MB），请清理后再试"),
        )
        val vm = VoiceNoteRecordViewModel(repo, recorder, leaveGuard, com.poachedegg.agentmate.entrypoints.WidgetActionBus())
        vm.startRecording()
        recorder.finishWith(listOf(segment(100, 60_000)))
        vm.stopRecording()

        val failed = vm.uiState.value.phase as RecordPhase.UploadFailed
        assertEquals("存储空间不足（已用 499.9 / 500 MB），请清理后再试", (failed.reason as UploadFailureReason.Server).message)
        assertTrue(failed.quotaExceeded)

        // 普通失败不带超限标记（重试把剩余段传完，创建失败停在 Server 原因）
        repo.uploadResults += Result.success("file-1")
        repo.createResults += Result.failure(ApiException(businessCode = 13300, message = "网络开小差了"))
        vm.retryUpload()
        val retried = vm.uiState.value.phase as RecordPhase.UploadFailed
        assertFalse(retried.quotaExceeded)
        assertEquals(
            UploadFailureReason.Server("网络开小差了"),
            retried.reason,
        )
    }

    @Test
    fun `失败原因按异常类型归类`() {
        assertEquals(
            UploadFailureReason.Server("这条速记不存在"),
            failureReasonOf(ApiException(businessCode = 13302, message = "这条速记不存在")),
        )
        assertEquals(UploadFailureReason.Network, failureReasonOf(java.io.IOException("timeout")))
        assertEquals(UploadFailureReason.Unknown, failureReasonOf(IllegalStateException("boom")))
    }

    private fun noteOf(id: String) = VoiceNote(
        id = id,
        title = "速记",
        status = VoiceNoteStatus.PENDING,
        source = com.poachedegg.agentmate.model.VoiceNoteSource.AUDIO,
        errorMessage = null,
        segmentCount = 1,
        durationMs = 60_000,
        text = "",
        refinedText = null,
        refineStatus = com.poachedegg.agentmate.model.VoiceNoteRefineStatus.NONE,
        refineInstruction = null,
        tags = emptyList(),
        audioUrls = listOf("http://x"),
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        transcribedAt = null,
    )
}
