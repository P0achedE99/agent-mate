package com.poachedegg.agentmate.ui.tasks

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskDetail
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason
import com.poachedegg.agentmate.data.remote.dto.AgentTaskResumeInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStep
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType
import com.poachedegg.agentmate.data.repository.AgentTaskRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.ui.main.MainConversationCache
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 自主任务详情页 ViewModel 单测（假仓库，不连真实服务）：详情三态、
 * agent_task.progress 事件按任务 ID 过滤并整页替换步骤与状态、运行中暂停的
 * 「请求中」标记、恢复（可附指示并放宽轮数 / 费用上限，表单校验）、取消、
 * 删除（成功导航标记 / 409 透出后端说明）、干预在途防连点。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentTaskDetailViewModelTest {

    private fun detailTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        kotlinx.coroutines.Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            kotlinx.coroutines.Dispatchers.resetMain()
        }
    }

    private class FakeAgentTaskRepository : AgentTaskRepository {
        val detailCalls = mutableListOf<String>()
        var detailResult: Result<AgentTaskDetail> = Result.failure(UnsupportedOperationException())
        val pausedIds = mutableListOf<String>()
        var pauseResult: Result<AgentTask> = Result.failure(UnsupportedOperationException())
        val resumedIds = mutableListOf<String>()
        val resumeInputs = mutableListOf<AgentTaskResumeInput>()
        var resumeResult: Result<AgentTask> = Result.failure(UnsupportedOperationException())
        val cancelledIds = mutableListOf<String>()
        var cancelResult: Result<AgentTask> = Result.failure(UnsupportedOperationException())
        val deletedIds = mutableListOf<String>()
        var deleteResult: Result<Unit> = Result.failure(UnsupportedOperationException())

        override suspend fun list(status: String?, page: Int, pageSize: Int) =
            Result.failure<com.poachedegg.agentmate.data.remote.dto.AgentTaskPage>(UnsupportedOperationException())

        override suspend fun create(form: com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateInput) =
            Result.failure<AgentTask>(UnsupportedOperationException())

        /** 非空时 detail 挂起直到放行（构造「在途响应」用） */
        var detailGate: CompletableDeferred<Result<AgentTaskDetail>>? = null

        override suspend fun detail(taskId: String): Result<AgentTaskDetail> {
            detailCalls += taskId
            detailGate?.let { return it.await() }
            return detailResult
        }

        override suspend fun steps(taskId: String) = Result.success(emptyList<AgentTaskStep>())

        override suspend fun pause(taskId: String, guidance: String?): Result<AgentTask> {
            pausedIds += taskId
            return pauseResult
        }

        override suspend fun resume(taskId: String, input: AgentTaskResumeInput): Result<AgentTask> {
            resumedIds += taskId
            resumeInputs += input
            return resumeResult
        }

        override suspend fun cancel(taskId: String): Result<AgentTask> {
            cancelledIds += taskId
            return cancelResult
        }

        override suspend fun delete(taskId: String): Result<Unit> {
            deletedIds += taskId
            return deleteResult
        }
    }

    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 8)
        override val events: SharedFlow<SyncEvent> = flow
        fun emit(event: SyncEvent) = flow.tryEmit(event)
    }

    private fun detail(
        status: AgentTaskStatus,
        pauseReason: AgentTaskPauseReason? = null,
        roundsUsed: Int = 2,
        maxRounds: Int? = null,
        steps: List<AgentTaskStep> = emptyList(),
        costLimitCents: Int? = null,
        errorMessage: String? = null,
    ) = AgentTaskDetail(
        task = AgentTask(
            id = "t-1",
            conversationId = "conv-1",
            agentId = "agent-1",
            goal = "整理周报",
            context = null,
            timeLimitMinutes = 90,
            maxRounds = maxRounds,
            costLimitCents = costLimitCents,
            status = status,
            pauseReason = pauseReason,
            guidance = null,
            roundsUsed = roundsUsed,
            durationMs = null,
            usage = null,
            costCents = null,
            result = null,
            errorMessage = errorMessage,
            startedAt = null,
            finishedAt = null,
            createdAt = "2026-01-01T00:00:00Z",
        ),
        steps = steps,
    )

    private fun step(index: Int, status: AgentTaskStepStatus) = AgentTaskStep(
        index = index,
        type = AgentTaskStepType.TOOL,
        title = "步骤 $index",
        inputSummary = null,
        outputSummary = null,
        status = status,
        durationMs = null,
        createdAt = "2026-01-01T00:00:00Z",
    )

    @Test
    fun `首屏成功回填详情`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        // init 只在 refresh 里拉一次详情
        assertEquals(listOf("t-1"), repo.detailCalls)
        assertEquals(AgentTaskStatus.RUNNING, vm.uiState.value.detail?.task?.status)
        assertFalse(vm.uiState.value.isLoading)
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `首屏失败进错误态并透出后端说明`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.failure(ApiException(businessCode = 0, message = "任务不存在", httpStatus = 404))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertEquals("任务不存在", vm.uiState.value.error)
        assertNull(vm.uiState.value.detail)
    }

    @Test
    fun `本任务的progress事件整页替换状态与步骤_别的任务不触发`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING, steps = listOf(step(1, AgentTaskStepStatus.DONE))))
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        sync.emit(SyncEvent.AgentTaskProgress(taskId = "other", status = "paused", steps = listOf(step(9, AgentTaskStepStatus.DONE))))
        advanceUntilIdle()
        // 别的任务的事件不影响本页
        assertEquals(AgentTaskStatus.RUNNING, vm.uiState.value.detail?.task?.status)
        assertEquals(1, vm.uiState.value.detail?.steps?.size)

        // 本任务的事件：状态与步骤就地整页替换（事件比重新拉详情先到）。
        // 紧随的补拉按真实后端口径返回不旧于事件的数据
        repo.detailResult = Result.success(
            detail(
                AgentTaskStatus.PAUSED,
                pauseReason = AgentTaskPauseReason.USER,
                steps = listOf(step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.RUNNING)),
            ),
        )
        sync.emit(
            SyncEvent.AgentTaskProgress(
                taskId = "t-1",
                status = "paused",
                steps = listOf(step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.RUNNING)),
            ),
        )
        advanceUntilIdle()
        assertEquals(AgentTaskStatus.PAUSED, vm.uiState.value.detail?.task?.status)
        assertEquals(2, vm.uiState.value.detail?.steps?.size)
        assertEquals(2, vm.uiState.value.detail?.steps?.get(1)?.index)
    }

    @Test
    fun `事件先于在途轮询落地_旧响应作废不覆盖事件结果`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING, steps = listOf(step(1, AgentTaskStepStatus.DONE))))
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        // 挂起一次静默刷新（模拟在途轮询），随后事件先到
        val staleGate = CompletableDeferred<Result<AgentTaskDetail>>()
        repo.detailGate = staleGate
        vm.silentRefresh()
        advanceUntilIdle()

        // 事件就地生效：此刻在途的旧响应还没返回，页面已经是事件的状态
        repo.detailGate = null
        val fresh = detail(
            AgentTaskStatus.PAUSED,
            pauseReason = AgentTaskPauseReason.USER,
            steps = listOf(step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.RUNNING)),
        )
        sync.emit(
            SyncEvent.AgentTaskProgress(
                taskId = "t-1",
                status = "paused",
                steps = listOf(step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.RUNNING)),
            ),
        )
        advanceUntilIdle()
        assertEquals(AgentTaskStatus.PAUSED, vm.uiState.value.detail?.task?.status)
        assertEquals(2, vm.uiState.value.detail?.steps?.size)
        assertFalse(vm.uiState.value.pauseRequested)

        // 放行在途的旧响应（比事件旧）：应被作废，最终仍以事件 + 补拉的新数据为准
        repo.detailResult = Result.success(fresh)
        staleGate.complete(Result.success(detail(AgentTaskStatus.RUNNING, steps = listOf(step(1, AgentTaskStepStatus.DONE)))))
        advanceUntilIdle()
        assertEquals(AgentTaskStatus.PAUSED, vm.uiState.value.detail?.task?.status)
        assertEquals(2, vm.uiState.value.detail?.steps?.size)
        assertFalse(vm.uiState.value.isRefreshing)
    }

    @Test
    fun `事件生效后刷新失败也不覆盖就地替换的结果`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING, steps = listOf(step(1, AgentTaskStepStatus.DONE))))
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        // 紧随事件的静默刷新失败：事件已生效的状态与步骤必须保留
        repo.detailResult = Result.failure(ApiException(businessCode = 0, message = "网络开小差了", httpStatus = 500))
        sync.emit(
            SyncEvent.AgentTaskProgress(
                taskId = "t-1",
                status = "completed",
                steps = listOf(step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.DONE)),
            ),
        )
        advanceUntilIdle()
        assertEquals(AgentTaskStatus.COMPLETED, vm.uiState.value.detail?.task?.status)
        assertEquals(2, vm.uiState.value.detail?.steps?.size)
        assertFalse(vm.uiState.value.isRefreshing)
        assertNull(vm.uiState.value.error)
    }

    @Test
    fun `事件步骤为空时保留原有步骤_刷新失败下验证`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.QUEUED, steps = listOf(step(1, AgentTaskStepStatus.DONE))))
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        // 紧随事件的刷新失败：事件的状态生效、空步骤不清掉原有步骤
        repo.detailResult = Result.failure(ApiException(businessCode = 0, message = "网络开小差了", httpStatus = 500))
        sync.emit(SyncEvent.AgentTaskProgress(taskId = "t-1", status = "running", steps = emptyList()))
        advanceUntilIdle()
        assertEquals(AgentTaskStatus.RUNNING, vm.uiState.value.detail?.task?.status)
        assertEquals(1, vm.uiState.value.detail?.steps?.size)
    }

    @Test
    fun `事件收口成paused后清掉暂停请求中标记`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
            pauseResult = Result.success(detail(AgentTaskStatus.RUNNING, pauseReason = AgentTaskPauseReason.USER).task)
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        vm.pause()
        advanceUntilIdle()
        assertTrue(vm.uiState.value.pauseRequested)

        // 执行侧收口成 paused：标记立即失效（不用等轮询）
        sync.emit(
            SyncEvent.AgentTaskProgress(
                taskId = "t-1",
                status = "paused",
                steps = listOf(step(1, AgentTaskStepStatus.DONE)),
            ),
        )
        advanceUntilIdle()
        assertFalse(vm.uiState.value.pauseRequested)
    }

    @Test
    fun `暂停失败回滚请求中标记并透出后端说明`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
            pauseResult = Result.failure(ApiException(businessCode = 14104, message = "任务当前状态不允许该操作", httpStatus = 409))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.pause()
        advanceUntilIdle()
        // 乐观置上的「暂停请求中」随失败回滚，按钮恢复可点
        assertFalse(vm.uiState.value.pauseRequested)
        assertFalse(vm.uiState.value.actionRunning)
        assertEquals("任务当前状态不允许该操作", vm.uiState.value.actionError)
    }

    @Test
    fun `运行中点暂停立即进入请求中`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
            pauseResult = Result.success(detail(AgentTaskStatus.RUNNING, pauseReason = AgentTaskPauseReason.USER).task)
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()
        assertFalse(vm.uiState.value.pauseRequested)

        vm.pause()
        advanceUntilIdle()
        assertEquals(listOf("t-1"), repo.pausedIds)
        // 服务端返回的仍是 running + user 标记：请求中态保持（等收口成 paused）
        assertTrue(vm.uiState.value.pauseRequested)
    }

    @Test
    fun `暂停请求中标记在任务收口成paused后清除`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
            pauseResult = Result.success(detail(AgentTaskStatus.RUNNING, pauseReason = AgentTaskPauseReason.USER).task)
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()

        vm.pause()
        advanceUntilIdle()
        assertTrue(vm.uiState.value.pauseRequested)

        // 静默刷新拿到 paused 任务后标记不再成立
        repo.detailResult = Result.success(detail(AgentTaskStatus.PAUSED, pauseReason = AgentTaskPauseReason.USER))
        vm.silentRefresh()
        advanceUntilIdle()
        assertFalse(vm.uiState.value.pauseRequested)
    }

    @Test
    fun `恢复附带的指示与放宽参数原样提交_空字段按null`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.PAUSED))
            resumeResult = Result.success(detail(AgentTaskStatus.QUEUED).task)
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.openResume()
        assertTrue(vm.uiState.value.resumeForm != null)
        vm.updateResumeForm { it.copy(guidance = "  优先整理上周的数据  ") }
        vm.resume()
        advanceUntilIdle()
        assertEquals(listOf("t-1"), repo.resumedIds)
        assertEquals(AgentTaskResumeInput(guidance = "优先整理上周的数据"), repo.resumeInputs[0])
        assertNull(vm.uiState.value.resumeForm)

        // 第二次不带任何字段
        vm.openResume()
        vm.resume()
        advanceUntilIdle()
        assertEquals(AgentTaskResumeInput(), repo.resumeInputs[1])
    }

    @Test
    fun `恢复表单校验不过不发请求_轮数必须大于已用`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            // paused(limit)：打开恢复对话框会显示放宽上限输入
            detailResult = Result.success(detail(AgentTaskStatus.PAUSED, pauseReason = AgentTaskPauseReason.LIMIT, roundsUsed = 8, maxRounds = 10))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.openResume()
        // 预填：max(10, 8) + 5 = 15（必大于已用轮数）
        assertEquals("15", vm.uiState.value.resumeForm?.maxRounds)

        vm.updateResumeForm { it.copy(maxRounds = "5") }
        vm.resume()
        advanceUntilIdle()
        assertEquals(AgentTaskResumeFormError.MAX_ROUNDS_BELOW_USED, vm.uiState.value.resumeFormError)
        assertTrue(repo.resumedIds.isEmpty())

        vm.updateResumeForm { it.copy(maxRounds = "abc") }
        vm.resume()
        advanceUntilIdle()
        assertEquals(AgentTaskResumeFormError.MAX_ROUNDS_INVALID, vm.uiState.value.resumeFormError)

        vm.updateResumeForm { it.copy(maxRounds = "20", costLimit = "1.234") }
        vm.resume()
        advanceUntilIdle()
        assertEquals(AgentTaskResumeFormError.COST_LIMIT_INVALID, vm.uiState.value.resumeFormError)
        assertTrue(repo.resumedIds.isEmpty())
    }

    @Test
    fun `恢复填0也发送_填金额折分`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.PAUSED, pauseReason = AgentTaskPauseReason.LIMIT, roundsUsed = 4))
            resumeResult = Result.success(detail(AgentTaskStatus.QUEUED).task)
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.openResume()
        vm.updateResumeForm { it.copy(maxRounds = "10", costLimit = "0") }
        vm.resume()
        advanceUntilIdle()
        // 0 也要发送（= 不限制），与「留空沿用原约束」区分
        assertEquals(AgentTaskResumeInput(maxRounds = 10, costLimitCents = 0), repo.resumeInputs[0])

        vm.openResume()
        vm.updateResumeForm { it.copy(costLimit = "5.5") }
        vm.resume()
        advanceUntilIdle()
        assertEquals(AgentTaskResumeInput(costLimitCents = 550), repo.resumeInputs[1])
    }

    @Test
    fun `恢复预填当前约束_轮数必大于已用_费用按现状`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(
                detail(
                    AgentTaskStatus.PAUSED,
                    pauseReason = AgentTaskPauseReason.LIMIT,
                    roundsUsed = 8,
                    maxRounds = 20,
                    costLimitCents = 500,
                ),
            )
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.openResume()
        val form = vm.uiState.value.resumeForm
        // 轮数预填 max(20, 8) + 5 = 25；费用预填当前上限（分 → 元），默认表单直接恢复会立刻再撞上限
        assertEquals("25", form?.maxRounds)
        assertEquals("5", form?.costLimit)
    }

    @Test
    fun `终态事件后补拉失败只限次重试不无限轮询`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.RUNNING))
        }
        val sync = FakeSyncEventSource()
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, sync, MainConversationCache())
        advanceUntilIdle()
        repo.detailCalls.clear()
        // 终态事件到达后界面轮询即停：后续拉取全部失败也只限次补拉
        repo.detailResult = Result.failure(ApiException(businessCode = 0, message = "网络开小差了", httpStatus = 500))
        sync.emit(
            SyncEvent.AgentTaskProgress(
                taskId = "t-1",
                status = "completed",
                steps = listOf(step(1, AgentTaskStepStatus.DONE)),
            ),
        )
        advanceUntilIdle()
        // 事件已生效；advanceUntilIdle 能正常返回（补拉限次终止，不无限重试）
        assertEquals(AgentTaskStatus.COMPLETED, vm.uiState.value.detail?.task?.status)
        assertFalse(vm.uiState.value.isRefreshing)
    }

    @Test
    fun `暂停与取消打到详情任务ID`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.QUEUED))
            pauseResult = Result.success(detail(AgentTaskStatus.QUEUED).task.copy(pauseReason = null))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.pause()
        advanceUntilIdle()
        assertEquals(listOf("t-1"), repo.pausedIds)
        assertFalse(vm.uiState.value.actionRunning)
        // 排队任务直接暂停成功：不进入「请求中」态
        assertFalse(vm.uiState.value.pauseRequested)

        vm.cancel()
        advanceUntilIdle()
        assertEquals(listOf("t-1"), repo.cancelledIds)
    }

    @Test
    fun `删除成功置一次性导航标记`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.COMPLETED))
            deleteResult = Result.success(Unit)
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.delete()
        advanceUntilIdle()
        assertEquals(listOf("t-1"), repo.deletedIds)
        assertTrue(vm.uiState.value.deleted)

        vm.consumeDeleted()
        assertFalse(vm.uiState.value.deleted)
    }

    @Test
    fun `删除非终态409透出后端中文说明`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.PAUSED))
            deleteResult = Result.failure(ApiException(businessCode = 14104, message = "任务尚未结束，请先取消再删除", httpStatus = 409))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.delete()
        advanceUntilIdle()
        assertEquals("任务尚未结束，请先取消再删除", vm.uiState.value.actionError)
        assertFalse(vm.uiState.value.deleted)
        assertFalse(vm.uiState.value.actionRunning)
    }

    @Test
    fun `干预失败透出后端说明_清除后可再试`() = detailTest {
        val repo = FakeAgentTaskRepository().apply {
            detailResult = Result.success(detail(AgentTaskStatus.PAUSED))
            resumeResult = Result.failure(ApiException(businessCode = 14104, message = "任务当前状态不允许该操作", httpStatus = 409))
        }
        val vm = AgentTaskDetailViewModel(SavedStateHandle(mapOf("taskId" to "t-1")), repo, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        vm.openResume()
        vm.resume()
        advanceUntilIdle()
        assertEquals("任务当前状态不允许该操作", vm.uiState.value.actionError)
        assertFalse(vm.uiState.value.actionRunning)

        vm.clearActionError()
        assertNull(vm.uiState.value.actionError)
    }
}
