package com.poachedegg.agentmate.ui.tasks

import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPage
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AgentTaskRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.ui.main.MainConversationCache
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.ExperimentalCoroutinesApi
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
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 自主任务列表页 ViewModel 单测（假仓库，不连真实服务）：三态、页签切换
 * （进行中页签合并 queued + running 两个状态）、下拉刷新、静默刷新（轮询与
 * agent_task.progress 事件入口共用）、新建表单的校验 / 提交 / 创建成功导航、
 * 可派发智能体筛选与名称回显。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentTasksViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        kotlinx.coroutines.Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            kotlinx.coroutines.Dispatchers.resetMain()
        }
    }

    private class FakeAgentTaskRepository : AgentTaskRepository {
        val listCalls = mutableListOf<Pair<String?, Int>>() // status to page
        val listResults = ArrayDeque<Result<AgentTaskPage>>()
        val createdInputs = mutableListOf<AgentTaskCreateInput>()
        val createResults = ArrayDeque<Result<AgentTask>>()
        val stepsCalls = mutableListOf<String>()
        val stepsResults = ArrayDeque<Result<List<com.poachedegg.agentmate.data.remote.dto.AgentTaskStep>>>()

        override suspend fun list(status: String?, page: Int, pageSize: Int): Result<AgentTaskPage> {
            listCalls += (status to page)
            return listResults.removeFirstOrNull() ?: Result.success(emptyPage())
        }

        override suspend fun create(form: AgentTaskCreateInput): Result<AgentTask> {
            createdInputs += form
            return createResults.removeFirstOrNull() ?: Result.failure(UnsupportedOperationException())
        }

        override suspend fun detail(taskId: String): Result<com.poachedegg.agentmate.data.remote.dto.AgentTaskDetail> =
            Result.failure(UnsupportedOperationException())

        override suspend fun steps(taskId: String): Result<List<com.poachedegg.agentmate.data.remote.dto.AgentTaskStep>> {
            stepsCalls += taskId
            return stepsResults.removeFirstOrNull() ?: Result.success(emptyList())
        }

        override suspend fun pause(taskId: String, guidance: String?) =
            Result.failure<AgentTask>(UnsupportedOperationException())

        override suspend fun resume(taskId: String, input: com.poachedegg.agentmate.data.remote.dto.AgentTaskResumeInput) =
            Result.failure<AgentTask>(UnsupportedOperationException())

        override suspend fun cancel(taskId: String) =
            Result.failure<AgentTask>(UnsupportedOperationException())

        override suspend fun delete(taskId: String) = Result.failure<Unit>(UnsupportedOperationException())

        private fun emptyPage() = AgentTaskPage(emptyList(), 0, 1, 20)
    }

    private class FakeAgentRepository : AgentRepository {
        var agents: List<Agent> = emptyList()

        override suspend fun listAgents() = Result.success(agents)
        override suspend fun getAgent(agentId: String) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun createAgent(form: AgentForm) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun updateAgent(agentId: String, form: AgentForm) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun deleteAgent(agentId: String, force: Boolean) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun cloneAgent(agentId: String, name: String?) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
         override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
             Result.failure(UnsupportedOperationException())

    }

    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 8)
        override val events: SharedFlow<SyncEvent> = flow
        fun emit(event: SyncEvent) = flow.tryEmit(event)
    }

    private fun task(id: String, status: AgentTaskStatus, createdAt: String = "2026-01-01T00:00:00Z") = AgentTask(
        id = id,
        conversationId = null,
        agentId = "agent-1",
        goal = "目标 $id",
        context = null,
        timeLimitMinutes = 90,
        status = status,
        pauseReason = null,
        guidance = null,
        roundsUsed = 0,
        durationMs = null,
        usage = null,
        costCents = null,
        result = null,
        errorMessage = null,
        startedAt = null,
        finishedAt = null,
        createdAt = createdAt,
    )

    private fun pageOf(vararg tasks: AgentTask, total: Int = tasks.size) =
        AgentTaskPage(tasks.toList(), total = total, page = 1, pageSize = 20)

    private fun agent(id: String, builtin: Boolean, allowSubagent: Boolean = false) = Agent(
        id = id,
        name = "智能体$id",
        description = "",
        systemPrompt = "",
        modelConfig = AgentModelConfig(providerId = "p", modelId = "m", temperature = 0.7, topP = 1.0, maxOutputTokens = 1024),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        allowSubagent = allowSubagent,
        isBuiltin = builtin,
    )

    @Test
    fun `首屏成功回填列表与分页`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            listResults += Result.success(pageOf(task("1", AgentTaskStatus.QUEUED)))
            listResults += Result.success(pageOf())
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertFalse(vm.uiState.value.isLoading)
        assertEquals(listOf("1"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `首屏失败进错误态并透出后端说明`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            listResults += Result.failure(ApiException(businessCode = 0, message = "网络开小差了", httpStatus = 500))
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertEquals("网络开小差了", vm.uiState.value.error)
        assertTrue(vm.uiState.value.items.isEmpty())
    }

    @Test
    fun `进行中页签合并排队与运行两个状态并按创建时间倒序`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            // fetchPage 先拉 queued 再拉 running（statusesOfTab 顺序）
            listResults += Result.success(
                pageOf(task("q-1", AgentTaskStatus.QUEUED, createdAt = "2026-01-01T00:00:00Z")),
            )
            listResults += Result.success(
                pageOf(task("r-1", AgentTaskStatus.RUNNING, createdAt = "2026-01-02T00:00:00Z")),
            )
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertEquals(listOf("queued", "running"), repo.listCalls.map { it.first })
        assertEquals(listOf("r-1", "q-1"), vm.uiState.value.items.map { it.id })
        // 总数是两个状态之和
        assertEquals(2, vm.uiState.value.total)
    }

    @Test
    fun `切到已完成页签只查一个状态`() = listTest {
        val repo = FakeAgentTaskRepository()
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()
        repo.listCalls.clear()
        repo.listResults += Result.success(pageOf(task("c-1", AgentTaskStatus.COMPLETED)))

        vm.selectTab(AgentTaskTab.COMPLETED)
        advanceUntilIdle()

        assertEquals(listOf("completed" to 1), repo.listCalls)
        assertEquals(listOf("c-1"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `agent_task_progress 事件到达即静默刷新且不点亮加载态`() = listTest {
        val repo = FakeAgentTaskRepository()
        val sync = FakeSyncEventSource()
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), sync, MainConversationCache())
        advanceUntilIdle()
        repo.listCalls.clear()

        sync.emit(SyncEvent.AgentTaskProgress(taskId = "t-1", status = "running"))
        advanceUntilIdle()

        // 事件入口驱动静默刷新（后端尚未发事件时由 5 秒轮询驱动同一入口）
        assertTrue(repo.listCalls.isNotEmpty())
        assertFalse(vm.uiState.value.isLoading)
        assertFalse(vm.uiState.value.isRefreshing)
    }

    @Test
    fun `创建成功关表单写一次性导航ID并切回进行中页签`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            createResults += Result.success(task("new-1", AgentTaskStatus.QUEUED, createdAt = "2026-01-03T00:00:00Z"))
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()
        vm.selectTab(AgentTaskTab.COMPLETED)
        advanceUntilIdle()

        vm.openCreate()
        vm.updateForm { it.copy(goal = "整理周报", agentId = "a-1", agentName = "周报助手") }
        vm.saveForm()
        advanceUntilIdle()

        assertEquals(listOf("整理周报"), repo.createdInputs.map { it.goal })
        // 时限输入留默认 90 → 显式提交 90
        assertEquals(90, repo.createdInputs[0].timeLimitMinutes)
        assertNull(vm.uiState.value.form)
        assertEquals("new-1", vm.uiState.value.createdTaskId)
        assertEquals(AgentTaskTab.ACTIVE, vm.uiState.value.tab)

        vm.consumeCreatedTaskId()
        assertNull(vm.uiState.value.createdTaskId)
    }

    @Test
    fun `创建失败保留表单并透出后端说明`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            createResults += Result.failure(ApiException(businessCode = 14102, message = "进行中的任务已达上限", httpStatus = 429))
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()
        vm.openCreate()
        vm.updateForm { it.copy(goal = "整理周报", agentId = "a-1") }
        vm.saveForm()
        advanceUntilIdle()

        assertEquals("进行中的任务已达上限", vm.uiState.value.formError)
        assertNotNull(vm.uiState.value.form)
    }

    @Test
    fun `本地校验不过不发请求`() = listTest {
        val repo = FakeAgentTaskRepository()
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()
        vm.openCreate()
        vm.updateForm { it.copy(goal = "") }
        vm.saveForm()
        advanceUntilIdle()

        assertEquals(AgentTaskFormError.GOAL_REQUIRED, vm.uiState.value.formValidationError)
        assertTrue(repo.createdInputs.isEmpty())
    }

    @Test
    fun `智能体下拉只列自建且允许派发的_名称映射回显全部`() = listTest {
        val agents = FakeAgentRepository().apply {
            this.agents = listOf(
                agent("b-1", builtin = true, allowSubagent = true),
                agent("o-1", builtin = false, allowSubagent = false),
                agent("o-2", builtin = false, allowSubagent = true),
            )
        }
        val vm = AgentTasksViewModel(FakeAgentTaskRepository(), agents, FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertEquals(listOf("o-2"), vm.uiState.value.agents.map { it.id })
        // 名称映射含全部智能体（卡片回显用），不按可派发开关过滤
        assertEquals("智能体b-1", vm.uiState.value.agentNames["b-1"])
    }

    @Test
    fun `卡片步骤进度补查回填缓存`() = listTest {
        val repo = FakeAgentTaskRepository().apply {
            listResults += Result.success(pageOf(task("1", AgentTaskStatus.RUNNING)))
            stepsResults += Result.success(
                listOf(
                    com.poachedegg.agentmate.data.remote.dto.AgentTaskStep(
                        index = 1,
                        type = com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType.TOOL,
                        title = "搜索",
                        inputSummary = null,
                        outputSummary = null,
                        status = com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus.DONE,
                        durationMs = 100,
                        createdAt = "2026-01-01T00:00:00Z",
                    ),
                    com.poachedegg.agentmate.data.remote.dto.AgentTaskStep(
                        index = 2,
                        type = com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType.TOOL,
                        title = "读取",
                        inputSummary = null,
                        outputSummary = null,
                        status = com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus.RUNNING,
                        durationMs = null,
                        createdAt = "2026-01-01T00:01:00Z",
                    ),
                ),
            )
        }
        val vm = AgentTasksViewModel(repo, FakeAgentRepository(), FakeSyncEventSource(), MainConversationCache())
        advanceUntilIdle()

        assertEquals(listOf("1"), repo.stepsCalls)
        assertEquals(TaskStepProgress(done = 1, total = 2), vm.uiState.value.stepProgress["1"])
    }
}
