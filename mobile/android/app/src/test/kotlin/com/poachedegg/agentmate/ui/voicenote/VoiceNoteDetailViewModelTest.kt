package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNotePage
import com.poachedegg.agentmate.model.VoiceNoteRefineStatus
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteStatus
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 速记详情 ViewModel 单测：非终态 3 秒轮询（假调度器推进虚拟时间，到终态
 * 自停）、整理/重试/编辑成功刷状态、删除发事件、操作失败透出中文说明。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class VoiceNoteDetailViewModelTest {

    private fun detailTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeRepository : VoiceNoteRepository {
        val getNoteCalls = mutableListOf<String>()
        val getNoteResults = ArrayDeque<Result<VoiceNote>>()
        val retryCalls = mutableListOf<String>()
        var retryResult: Result<VoiceNote> = Result.failure(UnsupportedOperationException())
        val refineCalls = mutableListOf<Pair<String, String?>>()
        var refineResult: Result<VoiceNote> = Result.failure(UnsupportedOperationException())
        val updateCalls = mutableListOf<Triple<String, String?, List<String>?>>()
        var updateResult: Result<VoiceNote> = Result.failure(UnsupportedOperationException())
        val deleteCalls = mutableListOf<String>()
        var deleteResult: Result<Unit> = Result.failure(UnsupportedOperationException())

        override suspend fun listNotes(
            q: String?,
            tag: String?,
            status: VoiceNoteStatus?,
            page: Int,
            pageSize: Int,
        ): Result<VoiceNotePage> = TODO()

        override suspend fun getNote(noteId: String): Result<VoiceNote> {
            getNoteCalls += noteId
            return getNoteResults.removeFirstOrNull() ?: Result.failure(IllegalStateException("脚本用尽"))
        }

        override suspend fun uploadAudioSegment(bytes: ByteArray, fileName: String): Result<String> = TODO()
        override suspend fun createNote(
            segments: List<VoiceNoteSegmentPayload>,
            title: String?,
            tags: List<String>?,
        ): Result<VoiceNote> = TODO()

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
        ): Result<VoiceNote> {
            updateCalls += Triple(noteId, title, tags)
            return updateResult
        }

        override suspend fun deleteNote(noteId: String): Result<Unit> {
            deleteCalls += noteId
            return deleteResult
        }

        override suspend fun retryNote(noteId: String): Result<VoiceNote> {
            retryCalls += noteId
            return retryResult
        }

        override suspend fun refineNote(noteId: String, instruction: String?): Result<VoiceNote> {
            refineCalls += noteId to instruction
            return refineResult
        }

        // ---- 会议纪要（S17） ----

        val generateMinutesCalls = mutableListOf<String>()
        var generateMinutesResult: Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> =
            Result.failure(UnsupportedOperationException())

        /** 非空时挂起生成请求（测防重复点击）；complete 后放行 */
        var generateGate: kotlinx.coroutines.CompletableDeferred<Unit>? = null
        val getMinutesCalls = mutableListOf<String>()
        var getMinutesResult: Result<com.poachedegg.agentmate.model.VoiceNoteMinutes?> = Result.success(null)

        /** 非空时挂起 getMinutes（制造「纪要加载中」）；一次性 */
        var getMinutesGate: kotlinx.coroutines.CompletableDeferred<Unit>? = null
        val updateMinutesCalls = mutableListOf<Pair<String, com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest>>()
        var updateMinutesResult: Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> =
            Result.failure(UnsupportedOperationException())
        val deleteMinutesCalls = mutableListOf<String>()
        var deleteMinutesResult: Result<Unit> = Result.failure(UnsupportedOperationException())
        val createTodosCalls = mutableListOf<Pair<String, List<String>?>>()
        var createTodosResult: Result<com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData> =
            Result.failure(UnsupportedOperationException())

        override suspend fun generateMinutes(noteId: String): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> {
            generateMinutesCalls += noteId
            generateGate?.await()
            return generateMinutesResult
        }

        override suspend fun getMinutes(noteId: String): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes?> {
            getMinutesCalls += noteId
            val result = getMinutesResult
            val hold = getMinutesGate
            getMinutesGate = null
            hold?.await()
            return result
        }

        override suspend fun updateMinutes(
            noteId: String,
            body: com.poachedegg.agentmate.data.remote.dto.VoiceNoteMinutesUpdateRequest,
        ): Result<com.poachedegg.agentmate.model.VoiceNoteMinutes> {
            updateMinutesCalls += noteId to body
            return updateMinutesResult
        }

        override suspend fun deleteMinutes(noteId: String): Result<Unit> {
            deleteMinutesCalls += noteId
            return deleteMinutesResult
        }

        override suspend fun createMinutesTodos(
            noteId: String,
            itemIds: List<String>?,
        ): Result<com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData> {
            createTodosCalls += noteId to itemIds
            return createTodosResult
        }
    }

    private lateinit var repo: FakeRepository

    @Before
    fun setUp() {
        repo = FakeRepository()
    }

    private fun note(
        id: String = "n-1",
        status: VoiceNoteStatus = VoiceNoteStatus.PENDING,
        refine: VoiceNoteRefineStatus = VoiceNoteRefineStatus.NONE,
        title: String = "速记",
    ) = VoiceNote(
        id = id,
        title = title,
        status = status,
        source = com.poachedegg.agentmate.model.VoiceNoteSource.AUDIO,
        errorMessage = if (status == VoiceNoteStatus.FAILED) "上游渠道超时" else null,
        segmentCount = 1,
        durationMs = 60_000,
        text = if (status == VoiceNoteStatus.READY) "全文" else "",
        refinedText = if (refine == VoiceNoteRefineStatus.READY) "整理好了" else null,
        refineStatus = refine,
        refineInstruction = null,
        tags = listOf("工作"),
        audioUrls = listOf("http://audio"),
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        transcribedAt = null,
    )

    @Test
    fun `首屏加载失败进入失败态`() = detailTest {
        repo.getNoteResults += Result.failure(RuntimeException("不存在或不可访问"))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        assertEquals("不存在或不可访问", vm.uiState.value.error)
        assertTrue(vm.uiState.value.note == null)
    }

    @Test
    fun `非终态每 3 秒轮询到终态自停`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.PENDING))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")
        assertEquals(VoiceNoteStatus.PENDING, vm.uiState.value.note!!.status)

        val job = launch { vm.polling("n-1").collect { /* 状态经 uiState 上屏 */ } }

        // 第一轮：3 秒后拉到 transcribing
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.TRANSCRIBING))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(VoiceNoteStatus.TRANSCRIBING, vm.uiState.value.note!!.status)

        // 第二轮：拉到 ready（终态）
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(VoiceNoteStatus.READY, vm.uiState.value.note!!.status)

        // 终态后不再轮询：把时间推到很远，getNote 也不会再多调
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.FAILED))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS * 10)
        advanceUntilIdle()
        assertEquals(3, repo.getNoteCalls.size)

        job.cancel()
    }

    @Test
    fun `轮询先于首屏返回启动`() = detailTest {
        // 页面与 refresh 在同一帧启动轮询：此刻 note 还是 null，轮询流必须等首个
        // 非空详情而不是立即结束（旧实现直接 return@flow，之后永远不再轮询）
        val vm = VoiceNoteDetailViewModel(repo)
        val job = launch { vm.polling("n-1").collect { } }
        runCurrent()

        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.PENDING))
        vm.refresh("n-1")
        runCurrent()
        assertEquals(1, repo.getNoteCalls.size)

        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.TRANSCRIBING))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(2, repo.getNoteCalls.size)

        job.cancel()
    }

    @Test
    fun `重试后恢复轮询直到终态`() = detailTest {
        // 失败是终态：轮询流不能就此结束，重试把详情推回非终态后要继续拉到终态
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.FAILED))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")
        val job = launch { vm.polling("n-1").collect { } }

        // 终态期间不轮询
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS * 3)
        assertEquals(1, repo.getNoteCalls.size)

        repo.retryResult = Result.success(note(status = VoiceNoteStatus.PENDING))
        vm.retry("n-1")
        runCurrent()

        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.TRANSCRIBING))
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS * 2)
        runCurrent()

        assertEquals(3, repo.getNoteCalls.size)
        // 到 ready 后再次自停
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS * 5)
        assertEquals(3, repo.getNoteCalls.size)
        job.cancel()
    }

    @Test
    fun `转写就绪但整理在进行中时继续轮询`() = detailTest {
        // 初始：转写已就绪、整理处理中（非终态，要轮询）
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY, refine = VoiceNoteRefineStatus.PROCESSING))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        val job = launch { vm.polling("n-1").collect { } }

        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY, refine = VoiceNoteRefineStatus.READY))
        advanceTimeBy(DETAIL_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(VoiceNoteRefineStatus.READY, vm.uiState.value.note!!.refineStatus)
        assertEquals(2, repo.getNoteCalls.size)

        advanceTimeBy(DETAIL_POLL_INTERVAL_MS * 5)
        advanceUntilIdle()
        assertEquals(2, repo.getNoteCalls.size)

        job.cancel()
    }

    @Test
    fun `整理成功刷状态并保留要求`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.refineResult = Result.success(note(status = VoiceNoteStatus.READY, refine = VoiceNoteRefineStatus.PENDING))
        vm.refine("n-1", "  总结成三句话  ")

        assertEquals("n-1" to "总结成三句话", repo.refineCalls.single())
        assertEquals(VoiceNoteRefineStatus.PENDING, vm.uiState.value.note!!.refineStatus)
        assertTrue(vm.uiState.value.audioFetchedAtMs > 0)
    }

    @Test
    fun `重试转写成功回到待转写`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.FAILED))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.retryResult = Result.success(note(status = VoiceNoteStatus.PENDING))
        vm.retry("n-1")

        assertEquals(listOf("n-1"), repo.retryCalls)
        assertEquals(VoiceNoteStatus.PENDING, vm.uiState.value.note!!.status)
    }

    @Test
    fun `编辑标题与标签整组替换`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.updateResult = Result.success(note(status = VoiceNoteStatus.READY, title = "周会纪要"))
        vm.updateMeta("n-1", " 周会纪要 ", listOf(" 工作 ", "工作", "  "))

        assertEquals(Triple("n-1", "周会纪要", listOf("工作")), repo.updateCalls.single())
        assertEquals("周会纪要", vm.uiState.value.note!!.title)
    }

    @Test
    fun `删除成功发事件`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        val events = mutableListOf<VoiceNoteDetailUiEvent>()
        val collector = launch { vm.events.collect { events += it } }

        repo.deleteResult = Result.success(Unit)
        vm.delete("n-1")

        assertEquals(listOf("n-1"), repo.deleteCalls)
        assertEquals(VoiceNoteDetailUiEvent.Deleted, events.single())
        collector.cancel()
    }

    @Test
    fun `操作失败透出后端中文说明且状态不变`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.refineResult = Result.failure(RuntimeException("速记当前状态不允许该操作"))
        vm.refine("n-1", null)

        assertEquals("速记当前状态不允许该操作", vm.uiState.value.actionError)
        assertNotNull(vm.uiState.value.note)
    }

    // ---- 会议纪要（S17） ----

    private fun minutes(id: String = "m-1", title: String = "周会") =
        com.poachedegg.agentmate.model.VoiceNoteMinutes(
            noteId = "n-1",
            title = title,
            summary = "摘要",
            topics = listOf("要点"),
            decisions = emptyList(),
            actionItems = listOf(
                com.poachedegg.agentmate.model.VoiceNoteMinutesActionItem(
                    id = "i-1", title = "写周报", owner = null, dueDate = null, todoId = null,
                ),
            ),
            source = com.poachedegg.agentmate.model.VoiceNoteMinutesSource.AUTO,
            createdAt = "2026-01-01T00:00:00Z",
            updatedAt = "2026-01-01T00:00:00Z",
        )

    @Test
    fun `有纪要的详情自动拉一次纪要`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        assertEquals(listOf("n-1"), repo.getMinutesCalls)
        assertEquals("周会", vm.uiState.value.minutes?.title)
        assertTrue(vm.uiState.value.minutesReady)
    }

    @Test
    fun `没有纪要的详情不拉纪要生成后落状态`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")
        assertTrue(repo.getMinutesCalls.isEmpty())

        repo.generateMinutesResult = Result.success(minutes())
        vm.generateMinutes("n-1")

        assertEquals(listOf("n-1"), repo.generateMinutesCalls)
        assertEquals("周会", vm.uiState.value.minutes?.title)
        assertTrue(vm.uiState.value.note!!.hasMinutes)
        assertFalse(vm.uiState.value.generatingMinutes)
        assertEquals(R.string.voicenote_minutes_generated_toast, vm.uiState.value.infoRes)
    }

    @Test
    fun `生成中防重复点击`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        // 生成请求挂起在门闩上（同步接口可能几十秒），期间的再次点击必须被忽略
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.generateGate = gate
        vm.generateMinutes("n-1")
        vm.generateMinutes("n-1")
        vm.generateMinutes("n-1")
        assertEquals(1, repo.generateMinutesCalls.size)
        assertTrue(vm.uiState.value.generatingMinutes)

        gate.complete(Unit)
        advanceUntilIdle()
        assertFalse(vm.uiState.value.generatingMinutes)
        assertEquals(1, repo.generateMinutesCalls.size)
    }

    @Test
    fun `生成失败透出后端说明可重试`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.generateMinutesResult = Result.failure(RuntimeException("会议纪要生成暂时不可用，请稍后再试"))
        vm.generateMinutes("n-1")
        assertEquals("会议纪要生成暂时不可用，请稍后再试", vm.uiState.value.actionError)
        assertFalse(vm.uiState.value.generatingMinutes)

        repo.generateMinutesResult = Result.success(minutes())
        vm.generateMinutes("n-1")
        assertEquals("周会", vm.uiState.value.minutes?.title)
    }

    @Test
    fun `编辑草稿保存整份提交`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        vm.startMinutesEdit()
        val draft = vm.uiState.value.minutesDraft!!
        vm.updateMinutesDraft(draft.copy(title = "改过的标题", topicsText = "新要点\n第二条"))
        repo.updateMinutesResult = Result.success(minutes(title = "改过的标题"))
        vm.saveMinutes("n-1")

        assertEquals(1, repo.updateMinutesCalls.size)
        val body = repo.updateMinutesCalls.single().second
        assertEquals("改过的标题", body.title)
        assertEquals(listOf("新要点", "第二条"), body.topics)
        // 整份提交：事项也随保存体回传
        assertEquals(listOf("i-1"), body.actionItems?.map { it.id })
        assertEquals("改过的标题", vm.uiState.value.minutes?.title)
        assertNull(vm.uiState.value.minutesDraft)
    }

    @Test
    fun `草稿本地校验不过不发请求`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        vm.startMinutesEdit()
        vm.updateMinutesDraft(vm.uiState.value.minutesDraft!!.copy(title = " "))
        vm.saveMinutes("n-1")

        assertTrue(repo.updateMinutesCalls.isEmpty())
        assertEquals(MinutesDraftError.TITLE_INVALID, vm.uiState.value.minutesDraftError)
    }

    @Test
    fun `取消编辑丢弃草稿`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        vm.startMinutesEdit()
        vm.cancelMinutesEdit()
        assertNull(vm.uiState.value.minutesDraft)
        assertTrue(repo.updateMinutesCalls.isEmpty())
    }

    @Test
    fun `勾选建待办_没勾选等于全部未建`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        vm.toggleItemChecked("i-1")
        assertEquals(setOf("i-1"), vm.uiState.value.checkedItemIds)
        repo.createTodosResult = Result.success(
            com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData(
                results = listOf(
                    com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult(
                        itemId = "i-1", ok = true, todoId = "t-9", reason = null,
                    ),
                ),
                minutes = minutes().let { m ->
                    m.copy(actionItems = m.actionItems.map { it.copy(todoId = "t-9") })
                },
            ),
        )
        vm.createMinutesTodos("n-1")

        assertEquals(listOf("n-1" to listOf("i-1")), repo.createTodosCalls)
        assertEquals("t-9", vm.uiState.value.minutes?.actionItems?.single()?.todoId)
        assertTrue(vm.uiState.value.checkedItemIds.isEmpty())
        assertEquals(R.string.voicenote_minutes_todos_ok_toast, vm.uiState.value.infoRes)
        assertEquals(1, vm.uiState.value.infoArg)
    }

    @Test
    fun `没勾选时建待办请求体省略`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.createTodosResult = Result.success(
            com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData(
                results = emptyList(),
                minutes = minutes(),
            ),
        )
        vm.createMinutesTodos("n-1")

        assertEquals(listOf("n-1" to null as List<String>?), repo.createTodosCalls)
        assertEquals(R.string.voicenote_minutes_todos_ok_toast, vm.uiState.value.infoRes)
    }

    @Test
    fun `部分失败给部分成功提示`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.createTodosResult = Result.success(
            com.poachedegg.agentmate.model.VoiceNoteMinutesTodosData(
                results = listOf(
                    com.poachedegg.agentmate.model.VoiceNoteMinutesTodoItemResult(
                        itemId = "i-1", ok = false, todoId = null, reason = "该事项已经建过待办",
                    ),
                ),
                minutes = minutes(),
            ),
        )
        vm.createMinutesTodos("n-1")

        assertEquals(R.string.voicenote_minutes_todos_partial_toast, vm.uiState.value.infoRes)
        assertEquals(0, vm.uiState.value.infoArg)
        // 失败明细留在状态里供卡片逐条展示
        assertEquals(1, vm.uiState.value.todosResults.size)
    }

    @Test
    fun `只勾已建条目不发请求`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        // 唯一事项已建成待办：勾它没有要建的东西
        repo.getMinutesResult = Result.success(
            minutes().let { m -> m.copy(actionItems = m.actionItems.map { it.copy(todoId = "t-9") }) },
        )
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        vm.toggleItemChecked("i-1")
        vm.createMinutesTodos("n-1")
        advanceUntilIdle()

        // 空过滤结果不能升格成省略请求体（省略=全部未建），必须直接不发请求
        assertTrue(repo.createTodosCalls.isEmpty())
        assertTrue(vm.uiState.value.checkedItemIds.contains("i-1"))
    }

    @Test
    fun `纪要加载失败自动重试不弹提示_手动重试失败才弹`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.failure(RuntimeException("网络开小差"))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        assertTrue(vm.uiState.value.minutesLoadError)
        // 自动路径（轮询触发的重拉）不弹提示
        assertNull(vm.uiState.value.actionError)
        vm.loadMinutes("n-1")
        advanceUntilIdle()
        assertTrue(vm.uiState.value.minutesLoadError)
        assertNull(vm.uiState.value.actionError)

        // 用户点「重试」失败：给后端中文说明
        vm.retryMinutesLoad("n-1")
        advanceUntilIdle()
        assertTrue(vm.uiState.value.minutesLoadError)
        assertEquals("网络开小差", vm.uiState.value.actionError)
    }

    @Test
    fun `删除纪要回到生成入口且待办不受影响`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.success(minutes())
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        repo.deleteMinutesResult = Result.success(Unit)
        vm.deleteMinutes("n-1")

        assertEquals(listOf("n-1"), repo.deleteMinutesCalls)
        assertNull(vm.uiState.value.minutes)
        assertTrue(vm.uiState.value.minutesReady)
        assertFalse(vm.uiState.value.note!!.hasMinutes)
        assertEquals(R.string.voicenote_minutes_deleted_toast, vm.uiState.value.infoRes)
        // 删除后不再自动拉（ready 已置位）
        vm.loadMinutes("n-1")
        assertEquals(1, repo.getMinutesCalls.size)
    }

    @Test
    fun `纪要加载中不出生成入口也不发生成`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        // 假仓库在挂起前就取走结果快照：成功结果要先入队，门闩只负责制造「加载中」窗口
        repo.getMinutesResult = Result.success(minutes())
        val gate = kotlinx.coroutines.CompletableDeferred<Unit>()
        repo.getMinutesGate = gate
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        // 纪要还在加载中：存在与否未确认，绝不出「生成」也不发 generate
        assertTrue(vm.uiState.value.minutesLoading)
        assertFalse(vm.uiState.value.minutesReady)
        vm.generateMinutes("n-1")
        assertTrue(repo.generateMinutesCalls.isEmpty())

        gate.complete(Unit)
        advanceUntilIdle()
        assertEquals("周会", vm.uiState.value.minutes?.title)
        assertFalse(vm.uiState.value.minutesLoading)

        // 确认已有纪要后：generateMinutes 是卡片上的「重新生成」（界面已确认），可用
        repo.generateMinutesResult = Result.success(minutes(title = "重新生成的标题"))
        vm.generateMinutes("n-1")
        assertEquals(1, repo.generateMinutesCalls.size)
    }

    @Test
    fun `纪要加载失败给重试重试成功前不出生成入口`() = detailTest {
        repo.getNoteResults += Result.success(note(status = VoiceNoteStatus.READY).copy(hasMinutes = true))
        repo.getMinutesResult = Result.failure(RuntimeException("网络开小差"))
        val vm = VoiceNoteDetailViewModel(repo)
        vm.refresh("n-1")

        assertTrue(vm.uiState.value.minutesLoadError)
        assertFalse(vm.uiState.value.minutesReady)
        vm.generateMinutes("n-1")
        assertTrue(repo.generateMinutesCalls.isEmpty())

        repo.getMinutesResult = Result.success(minutes())
        vm.retryMinutesLoad("n-1")
        advanceUntilIdle()
        assertEquals("周会", vm.uiState.value.minutes?.title)
        assertFalse(vm.uiState.value.minutesLoadError)
        assertTrue(vm.uiState.value.minutesReady)
    }
}
