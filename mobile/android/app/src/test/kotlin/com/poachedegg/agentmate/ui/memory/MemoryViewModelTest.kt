package com.poachedegg.agentmate.ui.memory

import com.poachedegg.agentmate.data.repository.MemoryRepository
import com.poachedegg.agentmate.model.Memory
import com.poachedegg.agentmate.model.MemoryClearResult
import com.poachedegg.agentmate.model.MemoryCounts
import com.poachedegg.agentmate.model.MemoryPage
import com.poachedegg.agentmate.model.MemorySettings
import com.poachedegg.agentmate.model.MemorySource
import com.poachedegg.agentmate.model.MemoryStatus
import com.poachedegg.agentmate.model.MemoryType
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.File

/**
 * 记忆页 ViewModel 单测：首屏加载、筛选与搜索（防抖）带参、翻页、
 * 「全部状态」合并、置顶/禁用/编辑（成功与失败回滚）/删除、清空、
 * 总开关读写（乐观切换与失败回滚）与来源加载。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class MemoryViewModelTest {

    /** 与 ChatViewModelTest 同一套装卸约定：Main 与 runTest 同源 */
    private fun memoryTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private class FakeMemoryRepository : MemoryRepository {
        data class ListQuery(
            val type: MemoryType?,
            val status: MemoryStatus?,
            val q: String?,
            val page: Int,
            val agentId: String? = null,
        )

        val listQueries = mutableListOf<ListQuery>()
        val listResults = ArrayDeque<Result<MemoryPage>>()
        var defaultListResult: Result<MemoryPage> =
            Result.success(MemoryPage(emptyList(), total = 0, page = 1, pageSize = 20))
        /**
         * 「全部状态」合并会连拉三种状态：脚本没覆盖的状态默认回空页
         * （与服务端「缺省只回生效中」的口径一致），避免同一页被并成多份。
         */
        var mergeDefaultEmpty = true

        val updateCalls = mutableListOf<Pair<String, MemoryUpdateArgs>>()
        var updateResult: Result<Memory> = Result.failure(UnsupportedOperationException())
        var deleteResult: Result<Unit> = Result.success(Unit)
        val deletedIds = mutableListOf<String>()
        var clearResult: Result<MemoryClearResult> = Result.success(MemoryClearResult(deleted = 0))
        val sourceIds = mutableListOf<String>()
        var sourceResult: Result<MemorySource> = Result.failure(UnsupportedOperationException())
        var settingsResult: Result<MemorySettings> =
            Result.success(MemorySettings(enabled = true, counts = emptyCounts()))
        val settingsUpdates = mutableListOf<Boolean>()
        var settingsUpdateResult: Result<MemorySettings>? = null
        var exportedTo: File? = null
        var exportResult: Result<File> = Result.failure(UnsupportedOperationException())

        data class MemoryUpdateArgs(val content: String?, val type: MemoryType?, val pinned: Boolean?, val status: MemoryStatus?)

        companion object {
            fun emptyCounts() = MemoryCounts(0, 0, 0, 0, 0)
        }

        override suspend fun listMemories(
            type: MemoryType?,
            status: MemoryStatus?,
            q: String?,
            pinned: Boolean?,
            agentId: String?,
            page: Int,
            pageSize: Int,
        ): Result<MemoryPage> {
            listQueries += ListQuery(type, status, q, page, agentId)
            listResults.removeFirstOrNull()?.let { return it }
            if (mergeDefaultEmpty && status != null && status != MemoryStatus.ACTIVE) {
                return Result.success(MemoryPage(emptyList(), total = 0, page = page, pageSize = pageSize))
            }
            return defaultListResult
        }

        override suspend fun createMemory(type: MemoryType, content: String, agentId: String?): Result<Memory> =
            Result.failure(UnsupportedOperationException())

        override suspend fun updateMemory(
            memoryId: String,
            content: String?,
            type: MemoryType?,
            pinned: Boolean?,
            status: MemoryStatus?,
        ): Result<Memory> {
            updateCalls += memoryId to MemoryUpdateArgs(content, type, pinned, status)
            return updateResult
        }

        override suspend fun deleteMemory(memoryId: String): Result<Unit> {
            deletedIds += memoryId
            return deleteResult
        }

        override suspend fun clearMemories(): Result<MemoryClearResult> = clearResult

        override suspend fun exportMemories(exportDir: File): Result<File> {
            exportedTo = exportDir
            return exportResult
        }

        override suspend fun getMemorySource(memoryId: String): Result<MemorySource> {
            sourceIds += memoryId
            return sourceResult
        }

        override suspend fun getSettings(): Result<MemorySettings> = settingsResult

        override suspend fun updateSettings(enabled: Boolean): Result<MemorySettings> {
            settingsUpdates += enabled
            return settingsUpdateResult ?: Result.success(MemorySettings(enabled, emptyCounts()))
        }

        // ---- 用户画像（T1）：可脚本化的读取 / 修正 / 重新生成 ----

        var profileResult: Result<com.poachedegg.agentmate.model.UserProfile> =
            Result.success(com.poachedegg.agentmate.model.UserProfile("", "auto", null, null))
        var updateProfileResult: Result<com.poachedegg.agentmate.model.UserProfile> =
            Result.success(com.poachedegg.agentmate.model.UserProfile("画像", "manual", null, null))
        var regenerateResult: Result<com.poachedegg.agentmate.model.UserProfile> =
            Result.success(com.poachedegg.agentmate.model.UserProfile("新画像", "auto", null, null))
        val updateProfileCalls = mutableListOf<String>()
        val regenerateCalls = mutableListOf<Boolean>()

        override suspend fun getProfile(): Result<com.poachedegg.agentmate.model.UserProfile> = profileResult

        override suspend fun updateProfile(content: String): Result<com.poachedegg.agentmate.model.UserProfile> {
            updateProfileCalls += content
            return updateProfileResult
        }

        override suspend fun regenerateProfile(force: Boolean): Result<com.poachedegg.agentmate.model.UserProfile> {
            regenerateCalls += force
            return regenerateResult
        }
    }

    /** 智能体仓库桩：记忆池用例用（listAgents 返回可配置的智能体清单） */
    private open class FakeAgentRepository : com.poachedegg.agentmate.data.repository.AgentRepository {
        var agents: List<com.poachedegg.agentmate.model.Agent> = emptyList()

        override suspend fun listAgents(): Result<List<com.poachedegg.agentmate.model.Agent>> =
            Result.success(agents)

        override suspend fun getAgent(agentId: String): Result<com.poachedegg.agentmate.model.Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createAgent(form: com.poachedegg.agentmate.model.AgentForm): Result<com.poachedegg.agentmate.model.Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun updateAgent(agentId: String, form: com.poachedegg.agentmate.model.AgentForm): Result<com.poachedegg.agentmate.model.Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun cloneAgent(agentId: String, name: String?): Result<com.poachedegg.agentmate.model.Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            Result.failure(UnsupportedOperationException())

        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())
    }

    private fun memory(
        id: String,
        type: MemoryType = MemoryType.PREFERENCE,
        pinned: Boolean = false,
        status: MemoryStatus = MemoryStatus.ACTIVE,
        updatedAt: String = "2026-01-01T00:00:00Z",
        sourceConversationId: String? = "c-1",
    ) = Memory(
        id = id,
        type = type,
        content = "内容 $id",
        sensitive = false,
        explicit = false,
        pinned = pinned,
        status = status,
        sourceConversationId = sourceConversationId,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = updatedAt,
        lastUsedAt = null,
    )

    private fun page(items: List<Memory>, total: Int = items.size) =
        Result.success(MemoryPage(items, total = total, page = 1, pageSize = 20))

    @Before
    fun setUp() {
        // 由 memoryTest 统一装卸 Main
    }

    @Test
    fun `首屏加载列表与总开关`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = page(listOf(memory("m-1"), memory("m-2")))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        assertFalse(vm.uiState.value.isLoading)
        assertNull(vm.uiState.value.error)
        assertEquals(2, vm.uiState.value.items.size)
        assertEquals(2, vm.uiState.value.total)
        assertTrue(vm.uiState.value.masterEnabled)
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `加载失败整屏错误可重试`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = Result.failure(IllegalStateException("服务开小差"))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        assertEquals("服务开小差", vm.uiState.value.error)
        assertTrue(vm.uiState.value.items.isEmpty())

        repo.defaultListResult = page(listOf(memory("m-1")))
        vm.refresh()
        advanceUntilIdle()
        assertNull(vm.uiState.value.error)
        assertEquals(1, vm.uiState.value.items.size)
    }

    @Test
    fun `类型与状态筛选按契约参数下发`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()
        val queriesAfterLoad = repo.listQueries.size

        vm.setTypeFilter(MemoryType.EVENT)
        advanceUntilIdle()
        // 「全部状态」合并：EVENT + 三种状态 = 3 次查询，type 逐次带参
        assertEquals(3, repo.listQueries.size - queriesAfterLoad)
        assertTrue(repo.listQueries.drop(queriesAfterLoad).all { it.type == MemoryType.EVENT && it.q == null })

        vm.setStatusFilter(MemoryStatus.DISABLED)
        advanceUntilIdle()
        val last = repo.listQueries.last()
        assertEquals(MemoryType.EVENT, last.type)
        assertEquals(MemoryStatus.DISABLED, last.status)
        assertEquals(1, last.page)
    }

    @Test
    fun `搜索 300ms 防抖后带 q 回到第一页`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()
        val queriesAfterLoad = repo.listQueries.size

        vm.onSearchInputChanged("  日语  ")
        advanceTimeBy(299)
        runCurrent()
        assertEquals(queriesAfterLoad, repo.listQueries.size)

        advanceTimeBy(1)
        runCurrent()
        assertEquals("日语", vm.uiState.value.searchQuery)
        assertEquals(3, repo.listQueries.size - queriesAfterLoad)
        assertTrue(repo.listQueries.drop(queriesAfterLoad).all { it.q == "日语" })
    }

    @Test
    fun `全部状态合并三种状态并按置顶优先更新时间倒序`() = memoryTest {
        val repo = FakeMemoryRepository()
        val active = listOf(memory("a-1", updatedAt = "2026-01-02T00:00:00Z"))
        val disabled = listOf(memory("d-1", status = MemoryStatus.DISABLED, pinned = true))
        val archived = listOf(memory("r-1", status = MemoryStatus.ARCHIVED))
        repo.listResults.addLast(page(active))
        repo.listResults.addLast(page(disabled))
        repo.listResults.addLast(page(archived))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        // 置顶的记忆排最前；total 为三种状态合计
        assertEquals(listOf("d-1", "a-1", "r-1"), vm.uiState.value.items.map { it.id })
        assertEquals(3, vm.uiState.value.total)
        // 合并模式查询按 active / disabled / archived 顺序各拉一页
        assertEquals(
            listOf(MemoryStatus.ACTIVE, MemoryStatus.DISABLED, MemoryStatus.ARCHIVED),
            repo.listQueries.map { it.status },
        )
    }

    @Test
    fun `合并拉取翻页漂移出重复id时去重`() = memoryTest {
        val repo = FakeMemoryRepository()
        // 生效中 21 条触发翻页；翻页期间 m-20 漂移进第二页（原始累加 22 条）
        repo.listResults.addLast(page((1..20).map { memory("m-$it") }, total = 21))
        repo.listResults.addLast(page(listOf(memory("m-20"), memory("m-21")), total = 21))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        // 去重后合并源为 21 条；首页切片只露出前 20 条
        assertEquals(21, vm.uiState.value.total)
        assertEquals((1..20).map { "m-$it" }, vm.uiState.value.items.map { it.id })

        vm.loadNextPage()
        runCurrent()

        // 露出全部时同一记忆只出现一次
        assertEquals(21, vm.uiState.value.items.size)
        assertEquals(21, vm.uiState.value.items.map { it.id }.distinct().size)
        assertEquals("m-21", vm.uiState.value.items.last().id)
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `单一状态模式下翻页追加下一页`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()
        vm.setStatusFilter(MemoryStatus.ACTIVE)
        advanceUntilIdle()
        repo.listQueries.clear()
        repo.listResults.addLast(page((1..20).map { memory("p1-$it") }, total = 45))
        repo.listResults.addLast(page((21..40).map { memory("p2-$it") }, total = 45))
        repo.listResults.addLast(page((41..45).map { memory("p3-$it") }, total = 45))
        vm.refresh()
        advanceUntilIdle()

        assertTrue(vm.uiState.value.hasMore)
        vm.loadNextPage()
        advanceUntilIdle()
        assertEquals(2, repo.listQueries[1].page)
        assertEquals(40, vm.uiState.value.items.size)
        assertTrue(vm.uiState.value.hasMore)
        vm.loadNextPage()
        advanceUntilIdle()
        assertEquals(3, repo.listQueries[2].page)
        assertEquals(45, vm.uiState.value.items.size)
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `合并模式下翻页走客户端切片不发请求`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = page((1..25).map { memory("m-$it") })
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        val queriesAfterLoad = repo.listQueries.size
        assertEquals(20, vm.uiState.value.items.size)
        assertEquals(25, vm.uiState.value.total)
        assertTrue(vm.uiState.value.hasMore)

        vm.loadNextPage()
        runCurrent()

        assertEquals(25, vm.uiState.value.items.size)
        assertFalse(vm.uiState.value.hasMore)
        assertEquals(queriesAfterLoad, repo.listQueries.size)
    }

    @Test
    fun `置顶成功后重载并发更新事件`() = memoryTest {
        val repo = FakeMemoryRepository()
        val item = memory("m-1", pinned = false)
        repo.defaultListResult = page(listOf(item))
        repo.updateResult = Result.success(memory("m-1", pinned = true))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        val events = mutableListOf<MemoryUiEvent>()
        backgroundScope.launch { vm.events.collect { events += it } }
        val queriesAfterLoad = repo.listQueries.size

        vm.togglePin(item)
        advanceUntilIdle()

        assertEquals("m-1" to FakeMemoryRepository.MemoryUpdateArgs(null, null, true, null), repo.updateCalls.single())
        assertTrue(events.contains(MemoryUiEvent.MemoryUpdated))
        assertTrue(repo.listQueries.size > queriesAfterLoad)
        assertNull(vm.uiState.value.actionError)
    }

    @Test
    fun `禁用与启用按目标状态提交`() = memoryTest {
        val repo = FakeMemoryRepository()
        val item = memory("m-1", status = MemoryStatus.ACTIVE)
        repo.updateResult = Result.success(memory("m-1", status = MemoryStatus.DISABLED))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        vm.toggleDisabled(item)
        advanceUntilIdle()
        assertEquals(MemoryStatus.DISABLED, repo.updateCalls.single().second.status)

        vm.toggleDisabled(memory("m-2", status = MemoryStatus.DISABLED))
        advanceUntilIdle()
        assertEquals(MemoryStatus.ACTIVE, repo.updateCalls.last().second.status)
    }

    @Test
    fun `行内操作失败透传后端说明`() = memoryTest {
        val repo = FakeMemoryRepository()
        val item = memory("m-1")
        repo.defaultListResult = page(listOf(item))
        repo.updateResult = Result.failure(IllegalStateException("记忆不存在"))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        vm.togglePin(item)
        advanceUntilIdle()

        assertEquals("记忆不存在", vm.uiState.value.actionError)
    }

    @Test
    fun `编辑成功更新列表`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.updateResult = Result.success(memory("m-1", type = MemoryType.ONGOING))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        vm.submitEdit("m-1", "改好的正文", MemoryType.ONGOING)
        advanceUntilIdle()

        assertEquals("m-1" to FakeMemoryRepository.MemoryUpdateArgs("改好的正文", MemoryType.ONGOING, null, null), repo.updateCalls.single())
        assertNull(vm.uiState.value.editError)
        assertNull(vm.uiState.value.editingMemoryId)
    }

    @Test
    fun `编辑失败列表不动并在对话框里给出后端说明`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = page(listOf(memory("m-1")))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        val before = vm.uiState.value.items

        repo.updateResult = Result.failure(IllegalStateException("内容像是对助手的指令"))
        vm.submitEdit("m-1", "帮我写周报", MemoryType.PREFERENCE)
        advanceUntilIdle()

        assertEquals("内容像是对助手的指令", vm.uiState.value.editError)
        assertEquals(before, vm.uiState.value.items)
    }

    @Test
    fun `删除成功后重载`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = page(listOf(memory("m-1"), memory("m-2")))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()

        // 删除成功后的重载立刻发生（Unconfined 调度器），先备好新的默认返回
        repo.defaultListResult = page(listOf(memory("m-2")))
        vm.deleteMemory("m-1")
        advanceUntilIdle()

        assertEquals(listOf("m-1"), repo.deletedIds)
        assertEquals(listOf("m-2"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `清空全部返回删除条数并清空列表`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.defaultListResult = page(listOf(memory("m-1")))
        repo.clearResult = Result.success(MemoryClearResult(deleted = 7))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        val events = mutableListOf<MemoryUiEvent>()
        backgroundScope.launch { vm.events.collect { events += it } }

        vm.clearAll()
        advanceUntilIdle()

        assertTrue(events.contains(MemoryUiEvent.Cleared(7)))
        repo.defaultListResult = page(emptyList())
        vm.refresh()
        advanceUntilIdle()
        assertTrue(vm.uiState.value.items.isEmpty())
    }

    @Test
    fun `总开关成功切换为服务端返回值`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.settingsUpdateResult = Result.success(MemorySettings(false, FakeMemoryRepository.emptyCounts()))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        assertTrue(vm.uiState.value.masterEnabled)

        vm.toggleMasterSwitch()
        advanceUntilIdle()

        assertEquals(listOf(false), repo.settingsUpdates)
        assertFalse(vm.uiState.value.masterEnabled)
        assertNull(vm.uiState.value.actionError)
    }

    @Test
    fun `总开关失败回滚并提示`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.settingsUpdateResult = Result.failure(IllegalStateException("修改失败"))
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        runCurrent()
        assertTrue(vm.uiState.value.masterEnabled)

        vm.toggleMasterSwitch()
        advanceUntilIdle()

        // 乐观置 false 后失败回滚到 true
        assertTrue(vm.uiState.value.masterEnabled)
        assertEquals("修改失败", vm.uiState.value.actionError)
    }

    @Test
    fun `手动新增的记忆展开时不请求来源`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        vm.expandMemory(memory("m-1", sourceConversationId = null))
        runCurrent()

        assertTrue(repo.sourceIds.isEmpty())
        assertEquals(MemorySourceUi.Manual, vm.uiState.value.sourceStates["m-1"])
    }

    @Test
    fun `展开记忆时拉取来源`() = memoryTest {
        val repo = FakeMemoryRepository()
        repo.sourceResult = Result.success(
            MemorySource(
                conversationId = "c-1",
                conversationTitle = "学日语",
                conversationDeleted = false,
                messageId = "msg-1",
                snippet = "请记住：我在学日语",
            ),
        )
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        vm.expandMemory(memory("m-1"))
        runCurrent()

        assertEquals(listOf("m-1"), repo.sourceIds)
        val state = vm.uiState.value.sourceStates["m-1"] as MemorySourceUi.Loaded
        assertEquals("学日语", state.source.conversationTitle)
        // 再点一次收起
        vm.expandMemory(memory("m-1"))
        assertNull(vm.uiState.value.expandedMemoryId)
    }

    @Test
    fun `导出把目录交给仓库并发事件带出文件`() = memoryTest {
        val repo = FakeMemoryRepository()
        val exported = File("tmp", "memories.json")
        repo.exportResult = Result.success(exported)
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()
        val events = mutableListOf<MemoryUiEvent>()
        backgroundScope.launch { vm.events.collect { events += it } }
        val dir = File("tmp", "exports")

        vm.export(dir)
        advanceUntilIdle()

        assertEquals(dir, repo.exportedTo)
        assertTrue(events.contains(MemoryUiEvent.Exported(exported)))
    }

    // ---- 用户画像与记忆池（T1） ----

    private fun isolatedAgent(id: String, name: String) = com.poachedegg.agentmate.model.Agent(
        id = id,
        name = name,
        description = "",
        variables = emptyList(),
        systemPrompt = "",
        modelConfig = com.poachedegg.agentmate.model.AgentModelConfig("p", "m", 0.7, 1.0, 4096),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        memoryEnabled = true,
        memoryScope = com.poachedegg.agentmate.model.MemoryScope.ISOLATED,
        allowSubagent = false,
        isBuiltin = false,
    )

    @Test
    fun `记忆池列表由智能体清单算出_全局池固定第一`() = memoryTest {
        val agents = FakeAgentRepository().apply {
            this.agents = listOf(isolatedAgent("a-iso", "写作助手"))
        }
        val vm = MemoryViewModel(FakeMemoryRepository(), agents)
        advanceUntilIdle()

        val pools = vm.uiState.value.pools
        assertEquals(2, pools.size)
        assertNull(pools[0].agentId)
        assertEquals("a-iso", pools[1].agentId)
    }

    @Test
    fun `切换记忆池后列表请求带 agent_id`() = memoryTest {
        val repo = FakeMemoryRepository()
        val agents = FakeAgentRepository().apply {
            this.agents = listOf(isolatedAgent("a-iso", "写作助手"))
        }
        val vm = MemoryViewModel(repo, agents)
        advanceUntilIdle()

        vm.setPool(vm.uiState.value.pools[1])
        advanceUntilIdle()

        assertTrue(
            "切换后的列表请求应带 agent_id=a-iso",
            repo.listQueries.any { it.agentId == "a-iso" },
        )
        assertEquals("a-iso", vm.uiState.value.activePoolAgentId)
    }

    @Test
    fun `画像加载成功写入状态`() = memoryTest {
        val repo = FakeMemoryRepository().apply {
            profileResult = Result.success(
                com.poachedegg.agentmate.model.UserProfile("画像内容", "auto", "2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"),
            )
        }
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        assertEquals("画像内容", vm.uiState.value.profile?.content)
    }

    @Test
    fun `手动修正画像保存成功发事件`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()
        val events = mutableListOf<MemoryUiEvent>()
        backgroundScope.launch { vm.events.collect { events += it } }

        vm.saveProfile("新的画像")
        advanceUntilIdle()

        assertEquals(listOf("新的画像"), repo.updateProfileCalls)
        assertTrue(events.contains(MemoryUiEvent.ProfileUpdated))
        assertEquals("画像", vm.uiState.value.profile?.content)
        assertFalse(vm.uiState.value.profileForceConfirm)
    }

    @Test
    fun `重新生成成功更新画像`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        vm.regenerateProfile()
        advanceUntilIdle()

        assertEquals(listOf(false), repo.regenerateCalls)
        assertEquals("新画像", vm.uiState.value.profile?.content)
    }

    @Test
    fun `重新生成被 409 拒时置确认标记_确认后带 force 重试`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        repo.regenerateResult = Result.failure(
            com.poachedegg.agentmate.data.remote.ApiException(
                businessCode = 11606,
                message = "画像已被手动修改，如需重新生成覆盖请确认强制覆盖",
                httpStatus = 409,
            ),
        )
        vm.regenerateProfile()
        advanceUntilIdle()

        assertTrue(vm.uiState.value.profileForceConfirm)
        assertFalse(vm.uiState.value.regenerating)

        // 确认强制覆盖：带 force=true 重试并成功
        repo.regenerateResult = Result.success(
            com.poachedegg.agentmate.model.UserProfile("强制后的画像", "auto", null, null),
        )
        vm.regenerateProfile(force = true)
        advanceUntilIdle()

        assertEquals(listOf(false, true), repo.regenerateCalls)
        assertFalse(vm.uiState.value.profileForceConfirm)
        assertEquals("强制后的画像", vm.uiState.value.profile?.content)
    }

    @Test
    fun `重新生成失败且非 409 时透出错误不发确认`() = memoryTest {
        val repo = FakeMemoryRepository()
        val vm = MemoryViewModel(repo, FakeAgentRepository())
        advanceUntilIdle()

        repo.regenerateResult = Result.failure(RuntimeException("没有可用的对话模型"))
        vm.regenerateProfile()
        advanceUntilIdle()

        assertFalse(vm.uiState.value.profileForceConfirm)
        assertEquals("没有可用的对话模型", vm.uiState.value.actionError)
    }
}
