package com.poachedegg.agentmate.ui.voicenote

import com.poachedegg.agentmate.data.repository.VoiceNoteRepository
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.model.VoiceNotePage
import com.poachedegg.agentmate.model.VoiceNoteSegmentPayload
import com.poachedegg.agentmate.model.VoiceNoteStatus
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 速记列表 ViewModel 单测：三态、分页按 id 去重、搜索防抖带参、
 * hasMore 守卫与合并去重纯函数。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class VoiceNoteListViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeRepository : VoiceNoteRepository {
        val listQueries = mutableListOf<Pair<Int, String?>>() // page to q
        val listResults = ArrayDeque<Result<VoiceNotePage>>()

        /**
         * 非 null 时 listNotes 在取完结果后挂起，直到放行：用来制造在途请求。
         * 一次性：只拦住设置之后到达的第一个请求，后续调用（如防抖后的刷新）直接放行。
         */
        var gate: CompletableDeferred<Unit>? = null

        override suspend fun listNotes(
            q: String?,
            tag: String?,
            status: VoiceNoteStatus?,
            page: Int,
            pageSize: Int,
        ): Result<VoiceNotePage> {
            listQueries += page to q
            val result = listResults.removeFirstOrNull() ?: Result.success(
                VoiceNotePage(emptyList(), total = 0, page = page, pageSize = pageSize),
            )
            val hold = gate
            gate = null
            hold?.await()
            return result
        }

        override suspend fun getNote(noteId: String): Result<VoiceNote> = TODO()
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
        ): Result<VoiceNote> = TODO()
        override suspend fun deleteNote(noteId: String): Result<Unit> = TODO()
        override suspend fun retryNote(noteId: String): Result<VoiceNote> = TODO()
        override suspend fun refineNote(noteId: String, instruction: String?): Result<VoiceNote> = TODO()

        // 会议纪要（S17）：列表页用不到，接口扩展后补空实现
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

    private lateinit var repo: FakeRepository

    @Before
    fun setUp() {
        repo = FakeRepository()
    }

    private fun pageOf(ids: List<String>, total: Int) = VoiceNotePage(
        notes = ids.map { note(it) },
        total = total,
        page = 1,
        pageSize = 20,
    )

    private fun note(id: String) = VoiceNote(
        id = id,
        title = "速记 $id",
        status = VoiceNoteStatus.READY,
        source = com.poachedegg.agentmate.model.VoiceNoteSource.AUDIO,
        errorMessage = null,
        segmentCount = 1,
        durationMs = 60_000,
        text = "内容",
        refinedText = null,
        refineStatus = com.poachedegg.agentmate.model.VoiceNoteRefineStatus.NONE,
        refineInstruction = null,
        tags = listOf("工作"),
        audioUrls = listOf("http://x"),
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        transcribedAt = null,
    )

    @Test
    fun `首屏失败进入失败态可重试`() = listTest {
        repo.listResults += Result.failure(RuntimeException("网络开小差了"))
        val vm = VoiceNoteListViewModel(repo)

        val failed = vm.uiState.value
        assertFalse(failed.isLoading)
        assertEquals("网络开小差了", failed.error)
        assertTrue(failed.items.isEmpty())

        repo.listResults += Result.success(pageOf(listOf("a"), total = 1))
        vm.refresh()
        assertEquals(null, vm.uiState.value.error)
        assertEquals(listOf("a"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `空列表进入空态`() = listTest {
        repo.listResults += Result.success(pageOf(emptyList(), total = 0))
        val vm = VoiceNoteListViewModel(repo)

        assertFalse(vm.uiState.value.isLoading)
        assertTrue(vm.uiState.value.items.isEmpty())
        assertFalse(vm.uiState.value.hasMore)
        assertEquals(null, vm.uiState.value.error)
    }

    @Test
    fun `翻页按 id 去重且 hasMore 随新增条数收敛`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 3))
        repo.listResults += Result.success(pageOf(listOf("b", "c"), total = 3))
        val vm = VoiceNoteListViewModel(repo)

        assertEquals(listOf("a", "b"), vm.uiState.value.items.map { it.id })

        vm.loadMore()

        // 重叠的 b 只保留一份；第二页新增 1 条后 3 条齐了，hasMore 收敛为 false
        assertEquals(listOf("a", "b", "c"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
        assertFalse(vm.uiState.value.isLoadingMore)
    }

    @Test
    fun `没有更多时不发翻页请求`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a"), total = 1))
        val vm = VoiceNoteListViewModel(repo)

        vm.loadMore()

        assertEquals(1, repo.listQueries.size)
    }

    @Test
    fun `翻页请求页号按已加载页数递增`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 6))
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 6))
        val vm = VoiceNoteListViewModel(repo)

        vm.loadMore()

        assertEquals(listOf(1, 2), repo.listQueries.map { it.first })
        assertEquals(listOf("a", "b", "c", "d"), vm.uiState.value.items.map { it.id })
        assertTrue(vm.uiState.value.hasMore)
    }

    @Test
    fun `翻页在途换搜索词旧结果不并入新列表`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 5))
        val vm = VoiceNoteListViewModel(repo)

        // 制造在途翻页请求（gate 被取用后会自清空，先用局部变量握住引用）
        val gate = CompletableDeferred<Unit>()
        repo.gate = gate
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 5))
        vm.loadMore()
        runCurrent()
        assertTrue(vm.uiState.value.isLoadingMore)

        // 防抖窗口过后 refresh 发出并完成（旧翻页还挂在 gate 上）
        repo.listResults += Result.success(pageOf(listOf("x"), total = 1))
        vm.onSearchInputChanged("新词")
        advanceTimeBy(400)
        runCurrent()
        assertEquals(listOf("x"), vm.uiState.value.items.map { it.id })

        // 放行旧翻页结果：不得并进新列表，翻页指示也要复位
        gate.complete(Unit)
        runCurrent()
        assertEquals(listOf("x"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.isLoadingMore)
    }

    @Test
    fun `从详情返回静默刷新保留页码不闪 loading`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 4))
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 4))
        val vm = VoiceNoteListViewModel(repo)
        vm.loadMore()
        assertEquals(listOf("a", "b", "c", "d"), vm.uiState.value.items.map { it.id })

        // 回详情后数据有更新：静默刷新按已加载页数逐页补齐
        repo.listResults += Result.success(pageOf(listOf("a2", "b2"), total = 5))
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 5))
        vm.onResumed()

        assertFalse(vm.uiState.value.isLoading)
        assertEquals(listOf("a2", "b2", "c", "d"), vm.uiState.value.items.map { it.id })
        // 请求页号：首次 1、2 → 静默刷新 1、2（没有重置回第一页重拉）
        assertEquals(listOf(1, 2, 1, 2), repo.listQueries.map { it.first })

        // 页码保留：下一次翻页是第 3 页
        repo.listResults += Result.success(pageOf(listOf("e"), total = 5))
        vm.loadMore()
        assertEquals(3, repo.listQueries.last().first)
        assertEquals(listOf("a2", "b2", "c", "d", "e"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `静默刷新在途时翻页请求直接放弃`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a", "b"), total = 4))
        val vm = VoiceNoteListViewModel(repo)
        assertEquals(listOf("a", "b"), vm.uiState.value.items.map { it.id })

        // 静默刷新挂在 gate 上制造在途状态（gate 一次性，先握住引用）
        val gate = CompletableDeferred<Unit>()
        repo.gate = gate
        repo.listResults += Result.success(pageOf(listOf("a2", "b2"), total = 4))
        vm.onResumed()
        runCurrent()

        // 静默刷新在途：loadMore 直接放弃，不发翻页请求（修复前两边并发各自
        // 拉页合并，互相覆盖会丢一页）
        vm.loadMore()
        assertEquals("在途期间不发翻页请求", listOf(1, 1), repo.listQueries.map { it.first })

        gate.complete(Unit)
        runCurrent()
        assertEquals(listOf("a2", "b2"), vm.uiState.value.items.map { it.id })

        // 刷新落定后翻页恢复正常
        repo.listResults += Result.success(pageOf(listOf("c", "d"), total = 4))
        vm.loadMore()
        assertEquals(2, repo.listQueries.last().first)
        assertEquals(listOf("a2", "b2", "c", "d"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `搜索防抖后回到第一页并带上关键词`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("a"), total = 1))
        repo.listResults += Result.success(pageOf(listOf("b"), total = 1))
        val vm = VoiceNoteListViewModel(repo)
        assertEquals(1, repo.listQueries.size)

        vm.onSearchInputChanged("  会议  ")
        // 防抖窗口内不发请求
        advanceTimeBy(100)
        assertEquals(1, repo.listQueries.size)

        advanceTimeBy(400)
        assertEquals(2, repo.listQueries.size)
        assertEquals(1 to "会议", repo.listQueries.last())
        assertEquals("  会议  ", vm.uiState.value.searchInput)
        assertEquals("会议", vm.uiState.value.searchQuery)
    }

    @Test
    fun `合并去重保留先出现的条目`() = listTest {
        val existing = listOf(note("a"), note("b"))
        val incoming = listOf(note("b"), note("c"), note("a"))
        val (merged, fresh) = VoiceNoteListViewModel(repo).mergeById(existing, incoming)

        assertEquals(listOf("a", "b", "c"), merged.map { it.id })
        assertEquals(1, fresh)
    }
}
