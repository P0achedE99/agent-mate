package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.repository.AgentFamiliarityRepository
import com.poachedegg.agentmate.model.AgentFamiliarity
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityMetrics
import com.poachedegg.agentmate.model.FamiliarityTip
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 熟悉度加载单测（详情页卡片与列表徽标共用同一份逻辑）：加载中、成功、
 * 失败重试、空态（分数 0、初识）、绑定去重，以及徽标的「成功显示、
 * 失败静默」（徽标只在 data 非空时渲染）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentFamiliarityViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 熟悉度仓库桩：按脚本依次返回结果 */
    private class FakeFamiliarityRepository(
        private val outcomes: MutableList<Result<AgentFamiliarity>>,
    ) : AgentFamiliarityRepository {
        val requestedIds = mutableListOf<String>()

        override suspend fun getFamiliarity(agentId: String): Result<AgentFamiliarity> {
            requestedIds += agentId
            return if (outcomes.size == 1) outcomes[0] else outcomes.removeAt(0)
        }
    }

    private fun familiarity(
        score: Int = 82,
        level: FamiliarityLevel = FamiliarityLevel.CLOSE,
    ) = AgentFamiliarity(
        score = score,
        level = level,
        metrics = FamiliarityMetrics(conversations = 20, messages = 56, memoriesOwn = 3, profileReady = true),
        tips = listOf(FamiliarityTip.BUILD_PROFILE),
    )

    private fun newViewModel(repo: AgentFamiliarityRepository): AgentFamiliarityViewModel =
        AgentFamiliarityViewModel(
            savedStateHandle = SavedStateHandle(emptyMap()),
            familiarityRepository = repo,
        )

    @Test
    fun `加载成功后 data 就绪 徽标可见`() = runTest {
        val repo = FakeFamiliarityRepository(mutableListOf(Result.success(familiarity())))
        val vm = newViewModel(repo)

        vm.bind("a-1")

        assertEquals(listOf("a-1"), repo.requestedIds)
        val state = vm.uiState.value
        assertEquals(false, state.isLoading)
        assertNull(state.error)
        assertNotNull("徽标渲染条件：data 非空即显示", state.data)
        assertEquals(82, state.data?.score)
        assertEquals(FamiliarityLevel.CLOSE, state.data?.level)
    }

    @Test
    fun `失败后 data 清空 徽标静默不显示`() = runTest {
        val repo = FakeFamiliarityRepository(
            mutableListOf(Result.failure(RuntimeException("熟悉度加载失败"))),
        )
        val vm = newViewModel(repo)

        vm.bind("a-1")

        val state = vm.uiState.value
        assertEquals(false, state.isLoading)
        assertNull("徽标渲染条件不满足：data 为空即不渲染", state.data)
        assertEquals("熟悉度加载失败", state.error)
    }

    @Test
    fun `失败后重试成功回到内容态`() = runTest {
        val repo = FakeFamiliarityRepository(
            mutableListOf(
                Result.failure(RuntimeException("网络断了")),
                Result.success(familiarity(score = 12, level = FamiliarityLevel.STRANGER)),
            ),
        )
        val vm = newViewModel(repo)
        vm.bind("a-1")
        assertEquals("网络断了", vm.uiState.value.error)

        vm.load()

        assertNull(vm.uiState.value.error)
        assertEquals(12, vm.uiState.value.data?.score)
        assertEquals(2, repo.requestedIds.size)
    }

    @Test
    fun `空态是数据本身 分数 0 等级初识`() = runTest {
        val repo = FakeFamiliarityRepository(
            mutableListOf(Result.success(familiarity(score = 0, level = FamiliarityLevel.STRANGER))),
        )
        val vm = newViewModel(repo)

        vm.bind("a-1")

        val data = vm.uiState.value.data
        assertNotNull(data)
        assertTrue("没有失败也没有加载中，只按零分内容渲染", vm.uiState.value.error == null)
        assertEquals(0, data?.score)
        assertEquals(FamiliarityLevel.STRANGER, data?.level)
    }

    @Test
    fun `重复绑定同一 id 不重复请求`() = runTest {
        val repo = FakeFamiliarityRepository(mutableListOf(Result.success(familiarity())))
        val vm = newViewModel(repo)

        vm.bind("a-1")
        vm.bind("a-1")

        assertEquals(listOf("a-1"), repo.requestedIds)
    }

    @Test
    fun `绑定另一 id 换数据加载`() = runTest {
        val repo = FakeFamiliarityRepository(
            mutableListOf(
                Result.success(familiarity(score = 10)),
                Result.success(familiarity(score = 90, level = FamiliarityLevel.KINDRED)),
            ),
        )
        val vm = newViewModel(repo)
        vm.bind("a-1")

        vm.bind("a-2")

        assertEquals(listOf("a-1", "a-2"), repo.requestedIds)
        assertEquals(90, vm.uiState.value.data?.score)
        assertEquals(FamiliarityLevel.KINDRED, vm.uiState.value.data?.level)
    }
}
