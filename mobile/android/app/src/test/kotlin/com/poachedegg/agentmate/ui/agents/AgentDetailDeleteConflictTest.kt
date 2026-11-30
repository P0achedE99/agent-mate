package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.buildJsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test

/** 智能体详情 ViewModel 单测：删除 409 冲突弹三选确认框（第三批，服务端上线前桩测） */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentDetailDeleteConflictTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 智能体仓库桩：按脚本返回删除结果 */
    private class FakeAgentRepository(
        private val agent: Agent,
        private val deleteOutcome: () -> Result<Unit>,
    ) : AgentRepository {
        val forceCalls = mutableListOf<Boolean>()

        override suspend fun listAgents(): Result<List<Agent>> = Result.success(emptyList())
        override suspend fun getAgent(agentId: String): Result<Agent> = Result.success(agent)
        override suspend fun createAgent(form: AgentForm) = Result.failure<Agent>(UnsupportedOperationException())
        override suspend fun updateAgent(agentId: String, form: AgentForm) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> {
            forceCalls += force
            return deleteOutcome()
        }

        override suspend fun cloneAgent(agentId: String, name: String?) =
            Result.failure<Agent>(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
         override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
             Result.failure(UnsupportedOperationException())

    }

    private val agent = Agent(
        id = "a-1",
        name = "我的助手",
        description = "",
        systemPrompt = "",
        modelConfig = com.poachedegg.agentmate.model.AgentModelConfig("p", "m", 0.5, 1.0, 512),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        isBuiltin = false,
    )

    private fun newViewModel(repo: AgentRepository): AgentDetailViewModel =
        AgentDetailViewModel(
            savedStateHandle = SavedStateHandle(mapOf("agentId" to "a-1")),
            agentRepository = repo,
        )

    @Test
    fun `删除遇 409 解析会话数并弹确认`() = runTest {
        val conflict = ApiException(
            businessCode = 12100,
            message = "还有会话在使用这个智能体",
            httpStatus = 409,
            data = buildJsonObject { put("conversation_count", kotlinx.serialization.json.JsonPrimitive(3)) },
        )
        val repo = FakeAgentRepository(agent) { Result.failure(conflict) }
        val vm = newViewModel(repo)

        vm.delete()

        assertEquals(3, vm.uiState.value.deleteConflictCount)
        assertEquals("未强制删除", listOf(false), repo.forceCalls)
    }

    @Test
    fun `确认后带 force 重删`() = runTest {
        var calls = 0
        val repo = FakeAgentRepository(agent) {
            calls++
            if (calls == 1) {
                Result.failure(
                    ApiException(12100, "还有会话在使用", httpStatus = 409, data = buildJsonObject { put("conversation_count", kotlinx.serialization.json.JsonPrimitive(2)) }),
                )
            } else {
                Result.success(Unit)
            }
        }
        val vm = newViewModel(repo)

        vm.delete()
        assertEquals(2, vm.uiState.value.deleteConflictCount)

        vm.confirmForceDelete()

        assertNull("确认后冲突态清空", vm.uiState.value.deleteConflictCount)
        assertEquals(listOf(false, true), repo.forceCalls)
    }

    @Test
    fun `取消冲突框不删除`() = runTest {
        val conflict = ApiException(12100, "还有会话在使用", httpStatus = 409, data = buildJsonObject { put("conversation_count", kotlinx.serialization.json.JsonPrimitive(1)) })
        val repo = FakeAgentRepository(agent) { Result.failure(conflict) }
        val vm = newViewModel(repo)

        vm.delete()
        vm.dismissDeleteConflict()

        assertNull(vm.uiState.value.deleteConflictCount)
        assertEquals("只有第一次普通删除", listOf(false), repo.forceCalls)
    }

    @Test
    fun `无冲突的失败原样展示中文说明`() = runTest {
        val repo = FakeAgentRepository(agent) {
            Result.failure(ApiException(403, "内置智能体不允许删除", httpStatus = 403))
        }
        val vm = newViewModel(repo)

        vm.delete()

        assertNull(vm.uiState.value.deleteConflictCount)
        assertEquals("内置智能体不允许删除", vm.uiState.value.actionError)
        assertFalse(vm.uiState.value.isWorking)
    }
}
