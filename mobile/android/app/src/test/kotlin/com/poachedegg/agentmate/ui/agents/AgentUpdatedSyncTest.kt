package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import com.poachedegg.agentmate.model.SyncEvent
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test

/**
 * agent.updated（智能体形象变更，载荷只有 agent_id）的就地刷新：
 * 列表页只替换同 id 的那一条（别的条目不动，重复事件幂等）；详情页整条换新。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentUpdatedSyncTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 同步事件源桩 */
    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 8)
        override val events: SharedFlow<SyncEvent> = flow

        fun emit(event: SyncEvent) {
            flow.tryEmit(event)
        }
    }

    /** 智能体仓库桩：listAgents 用固定结果；getAgent 只对脚本里的 id 返回新值 */
    private class FakeAgentRepository(
        private val listResult: Result<List<Agent>>,
    ) : AgentRepository {
        val getAgentCalls = mutableListOf<String>()

        /** 事件到达后可拉到的最新智能体；id 不符按失败处理 */
        var latest: Agent? = null

        override suspend fun listAgents(): Result<List<Agent>> = listResult

        override suspend fun getAgent(agentId: String): Result<Agent> {
            getAgentCalls += agentId
            return latest?.takeIf { it.id == agentId }?.let { Result.success(it) }
                ?: Result.failure(IllegalStateException("没有为 $agentId 脚本最新的智能体"))
        }

        override suspend fun createAgent(form: AgentForm): Result<Agent> =
            throw UnsupportedOperationException()

        override suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent> =
            throw UnsupportedOperationException()

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> =
            throw UnsupportedOperationException()

        override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> =
            throw UnsupportedOperationException()

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            throw UnsupportedOperationException()

        override suspend fun generateAvatar(
            agentId: String,
            prompt: String,
        ): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            throw UnsupportedOperationException()
    }

    private class FakeProviderRepository : ProviderRepository {
        override suspend fun listProviders(): Result<List<Provider>> = Result.success(emptyList())

        override suspend fun createProvider(form: ProviderForm): Result<Provider> =
            throw UnsupportedOperationException()

        override suspend fun updateProvider(providerId: String, form: ProviderForm): Result<Provider> =
            throw UnsupportedOperationException()

        override suspend fun deleteProvider(providerId: String): Result<Unit> =
            throw UnsupportedOperationException()

        override suspend fun testProvider(
            providerId: String,
            capability: ProviderCapability,
            modelId: String?,
        ): Result<ProviderTestResult> = throw UnsupportedOperationException()
    }

    private fun agent(
        id: String,
        builtin: Boolean,
        avatarUrl: String?,
        theme: String? = null,
    ) = Agent(
        id = id,
        name = "智能体 $id",
        description = "",
        avatarFileId = avatarUrl?.let { "file-$id" },
        avatarUrl = avatarUrl,
        themeColor = theme,
        systemPrompt = "",
        modelConfig = AgentModelConfig("p", "m", 0.7, 1.0, 512),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        isBuiltin = builtin,
    )

    @Test
    fun `列表页收到事件后只替换同一id的条目_重复事件幂等`() = runTest {
        val sync = FakeSyncEventSource()
        val builtin0 = agent("b-1", builtin = true, avatarUrl = null)
        val mine0 = agent("m-1", builtin = false, avatarUrl = null)
        val repo = FakeAgentRepository(listResult = Result.success(listOf(builtin0, mine0)))
        val vm = AgentsViewModel(repo, FakeProviderRepository(), sync)
        runCurrent()
        assertEquals(2, vm.uiState.value.builtinAgents.size + vm.uiState.value.myAgents.size)

        // 事件到达：m-1 换上了头像与主题色（载荷只有 id → 仓库给出最新值）
        repo.latest = agent("m-1", builtin = false, avatarUrl = "https://cdn/m-1.png", theme = "#fdd450")
        sync.emit(SyncEvent.AgentUpdated("m-1"))
        runCurrent()

        val state = vm.uiState.value
        assertEquals("https://cdn/m-1.png", state.myAgents.single { it.id == "m-1" }.avatarUrl)
        assertEquals("#fdd450", state.myAgents.single { it.id == "m-1" }.themeColor)
        // 别的不动
        assertNull(state.builtinAgents.single { it.id == "b-1" }.avatarUrl)

        // 重复事件幂等：再刷一遍结果一致，不产生别的副作用
        sync.emit(SyncEvent.AgentUpdated("m-1"))
        runCurrent()
        assertEquals(
            "https://cdn/m-1.png",
            vm.uiState.value.myAgents.single { it.id == "m-1" }.avatarUrl,
        )
        // 不在列表里的智能体变更：按事件里的 id 拉一次（拿不到就静默失败），状态不动
        sync.emit(SyncEvent.AgentUpdated("b-other"))
        runCurrent()
        assertEquals(listOf("m-1", "m-1", "b-other"), repo.getAgentCalls)
        assertNull(vm.uiState.value.builtinAgents.single { it.id == "b-1" }.avatarUrl)
        assertEquals(1, vm.uiState.value.myAgents.size)
    }

    @Test
    fun `详情页收到事件后就地替换`() = runTest {
        val sync = FakeSyncEventSource()
        val repo = FakeAgentRepository(listResult = Result.failure(IllegalStateException("详情走 getAgent")))
        // 首次加载：还没有头像
        repo.latest = agent("a-1", builtin = false, avatarUrl = null)
        val vm = AgentDetailViewModel(
            savedStateHandle = SavedStateHandle(mapOf("agentId" to "a-1")),
            agentRepository = repo,
            syncEventSource = sync,
        )
        runCurrent()
        assertNull(vm.uiState.value.agent?.avatarUrl)

        repo.latest = agent("a-1", builtin = false, avatarUrl = "https://cdn/a-1.png", theme = "#88aaff")
        sync.emit(SyncEvent.AgentUpdated("a-1"))
        runCurrent()

        assertEquals("https://cdn/a-1.png", vm.uiState.value.agent?.avatarUrl)
        assertEquals("#88aaff", vm.uiState.value.agent?.themeColor)
    }
}
