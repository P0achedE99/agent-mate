package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.repository.AgentCapabilityRepository
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AvatarGeneration
import com.poachedegg.agentmate.data.repository.CustomTool
import com.poachedegg.agentmate.data.repository.KnowledgeBase
import com.poachedegg.agentmate.data.repository.McpServer
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.DEFAULT_ENABLED_TOOL_WIRES
import com.poachedegg.agentmate.model.MemoryScope
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ReplyTone
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 智能体编辑器 ViewModel 单测：变量实时解析与提交拦截、头像上传/清除、
 * 内置工具默认勾选、自定义 / MCP / 知识库勾选与失效引用、
 * 「只改名字不冲掉其它字段」（C1–C5 保存路径）、列表加载失败与重试、后端校验错误透出。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentEditorViewModelTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 智能体仓库桩：记录调用，按脚本返回 */
    private class FakeAgentRepository : AgentRepository {
        var uploadedAvatarBytes: Int = -1
        var uploadedAvatarPurpose = ""
        var uploadResult: Result<String> = Result.success("file-1")
        var updatedForms = mutableListOf<AgentForm>()
        var createdForms = mutableListOf<AgentForm>()
        var updateResult: Result<Agent> = Result.failure(UnsupportedOperationException())
        var deletedWithForce = mutableListOf<Boolean>()

        /** 生成头像的脚本结果与最近一次请求的描述 */
        var generateOutcome: Result<AvatarGeneration> = Result.failure(UnsupportedOperationException())
        var generatedPrompts = mutableListOf<String>()

        /** 编辑模式下详情接口返回的智能体，用例按需改写 */
        var existing = Agent(
            id = "a-1",
            name = "原智能体",
            description = "",
            systemPrompt = "",
            modelConfig = AgentModelConfig("p", "m", 0.5, 1.0, 512),
            greeting = "",
            suggestedQuestions = emptyList(),
            enabledTools = emptyList(),
            isBuiltin = false,
        )

        override suspend fun listAgents(): Result<List<Agent>> = Result.success(emptyList())
        override suspend fun getAgent(agentId: String): Result<Agent> = Result.success(existing)
        override suspend fun createAgent(form: AgentForm): Result<Agent> {
            createdForms += form
            return Result.failure(UnsupportedOperationException())
        }

        override suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent> {
            updatedForms += form
            return updateResult
        }

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> {
            deletedWithForce += force
            return Result.success(Unit)
        }

        override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun uploadAvatar(
            bytes: ByteArray,
            fileName: String,
            mimeType: String,
        ): Result<String> {
            uploadedAvatarBytes = bytes.size
            uploadedAvatarPurpose = fileName
            return uploadResult
        }

        override suspend fun generateAvatar(agentId: String, prompt: String): Result<AvatarGeneration> {
            generatedPrompts += prompt
            return generateOutcome
        }
    }

    /** 同步事件源桩：测试注入 agent.updated 等事件 */
    private class FakeSyncEventSource : com.poachedegg.agentmate.data.sync.SyncEventSource {
        private val flow = MutableSharedFlow<com.poachedegg.agentmate.model.SyncEvent>(extraBufferCapacity = 4)
        override val events: kotlinx.coroutines.flow.SharedFlow<com.poachedegg.agentmate.model.SyncEvent> = flow

        /** 测试注入同步事件 */
        fun emit(event: com.poachedegg.agentmate.model.SyncEvent) {
            flow.tryEmit(event)
        }
    }

    /** 能力清单仓库桩：三个列表各自可配置成功/失败/空 */
    private class FakeCapabilityRepository : AgentCapabilityRepository {
        var customToolsResult: Result<List<CustomTool>> = Result.success(emptyList())
        var mcpServersResult: Result<List<McpServer>> = Result.success(emptyList())
        var knowledgeBasesResult: Result<List<KnowledgeBase>> = Result.success(emptyList())

        override suspend fun listCustomTools(): Result<List<CustomTool>> = customToolsResult
        override suspend fun listMcpServers(): Result<List<McpServer>> = mcpServersResult
        override suspend fun listKnowledgeBases(): Result<List<KnowledgeBase>> = knowledgeBasesResult
    }

    /** 渠道仓库桩：只提供 listProviders */
    private class FakeProviderRepository : ProviderRepository {
        override suspend fun listProviders(): Result<List<Provider>> = Result.success(emptyList())
        override suspend fun createProvider(form: ProviderForm): Result<Provider> =
            Result.failure(UnsupportedOperationException())

        override suspend fun updateProvider(providerId: String, form: ProviderForm): Result<Provider> =
            Result.failure(UnsupportedOperationException())

        override suspend fun deleteProvider(providerId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun testProvider(
            providerId: String,
            capability: ProviderCapability,
            modelId: String?,
        ): Result<ProviderTestResult> = Result.failure(UnsupportedOperationException())
    }

    private fun kotlinx.coroutines.test.TestScope.newViewModel(
        agentRepository: AgentRepository,
        capabilityRepository: AgentCapabilityRepository = FakeCapabilityRepository(),
        skillRepository: com.poachedegg.agentmate.data.repository.SkillRepository =
            FakeSkillRepository(),
        agentId: String? = "a-1",
        syncEventSource: FakeSyncEventSource = FakeSyncEventSource(),
    ): AgentEditorViewModel = AgentEditorViewModel(
        savedStateHandle = if (agentId == null) SavedStateHandle(emptyMap()) else SavedStateHandle(mapOf("agentId" to agentId)),
        agentRepository = agentRepository,
        providerRepository = FakeProviderRepository(),
        capabilityRepository = capabilityRepository,
        skillRepository = skillRepository,
        ioDispatcher = kotlinx.coroutines.test.UnconfinedTestDispatcher(testScheduler),
        syncEventSource = syncEventSource,
    )

    /** 技能包仓库桩：清单与挂载结果按用例改写（详测见 AgentEditorSkillsTest） */
    private class FakeSkillRepository : com.poachedegg.agentmate.data.repository.SkillRepository {
        override suspend fun listSkills(query: String?): Result<List<com.poachedegg.agentmate.model.Skill>> =
            Result.success(emptyList())

        override suspend fun getSkill(skillId: String): Result<com.poachedegg.agentmate.model.Skill> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createSkill(
            name: String,
            content: String,
            description: String?,
            triggers: List<String>?,
        ): Result<com.poachedegg.agentmate.model.Skill> = Result.failure(UnsupportedOperationException())

        override suspend fun updateSkill(
            skillId: String,
            name: String,
            content: String,
            description: String?,
            triggers: List<String>?,
            enabled: Boolean?,
        ): Result<com.poachedegg.agentmate.model.Skill> = Result.failure(UnsupportedOperationException())

        override suspend fun deleteSkill(skillId: String): Result<Unit> =
            Result.failure(UnsupportedOperationException())

        override suspend fun listAgentSkills(agentId: String): Result<List<String>> =
            Result.success(emptyList())

        override suspend fun replaceAgentSkills(agentId: String, skillIds: List<String>): Result<List<String>> =
            Result.success(skillIds)
    }

    @Test
    fun `系统提示词变量实时解析`() = runTest {
        val vm = newViewModel(FakeAgentRepository())
        vm.onSystemPromptChange("你是{{名字}}，服务{{城市}}。重复{{名字}}。")
        val variables = vm.uiState.value.variables
        assertEquals(listOf("名字", "城市"), variables.valid)
        assertFalse(variables.hasInvalid)
    }

    @Test
    fun `非法占位符拦截提交并给出说明`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake)
        vm.onNameChange("测试")
        vm.onSystemPromptChange("{{好 好}}")
        vm.submit()

        val state = vm.uiState.value
        assertTrue("应记录非法占位符", state.invalidPlaceholders.contains("{{好 好}}"))
        assertEquals("不应发起网络请求", 0, fake.updatedForms.size)
    }

    @Test
    fun `合法占位符可正常提交`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake)
        vm.onNameChange("测试")
        vm.onSystemPromptChange("你是{{名字}}")
        vm.submit()
        assertEquals(1, fake.updatedForms.size)
    }

    @Test
    fun `头像上传成功记录文件 ID`() = runTest {
        val fake = FakeAgentRepository().apply { uploadResult = Result.success("file-7") }
        val vm = newViewModel(fake)
        vm.onAvatarPicked(byteArrayOf(1, 2, 3))
        val state = vm.uiState.value
        assertEquals("file-7", state.avatarFileId)
        assertFalse(state.avatarCleared)
        assertEquals(3, fake.uploadedAvatarBytes)
    }

    @Test
    fun `清除头像在保存时显式生效`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake)
        vm.onNameChange("测试")
        vm.onAvatarClear()
        vm.submit()
        val form = fake.updatedForms.single()
        assertTrue(form.clearAvatar)
        assertEquals(null, form.avatarFileId)
    }

    @Test
    fun `天气工具可勾选`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake)
        vm.onNameChange("测试")
        vm.onToolToggle("get_weather", true)
        vm.submit()
        val form = fake.updatedForms.single()
        assertTrue(form.enabledTools.contains("get_weather"))
    }

    @Test
    fun `新建智能体默认勾选六个内置工具`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake, agentId = null)
        vm.onNameChange("测试")
        vm.submit()

        val form = fake.createdForms.single()
        assertEquals(DEFAULT_ENABLED_TOOL_WIRES, form.enabledTools.toSet())
        // 不默认勾选：按张计费与写操作类（待办/记账），与网页端一致
        assertFalse(form.enabledTools.contains("image_generation"))
        assertFalse(form.enabledTools.contains("todo_manage"))
        assertFalse(form.enabledTools.contains("expense_manage"))
        // 新建默认：记忆开、子 agent 关、不挂知识库
        assertTrue(form.memoryEnabled)
        assertFalse(form.allowSubagent)
        assertTrue(form.knowledgeBaseIds.isEmpty())
    }

    /** 已挂知识库、关记忆、勾了自定义与 MCP 工具的存量智能体 */
    private fun richExistingAgent() = Agent(
        id = "a-1",
        name = "资料助手",
        description = "查资料用",
        systemPrompt = "你是{{名字}}",
        modelConfig = AgentModelConfig("p-1", "m-1", 0.5, 0.9, 1024),
        greeting = "你好",
        suggestedQuestions = listOf("帮我查资料"),
        enabledTools = listOf("web_search", "knowledge_search", "custom:tool-1", "mcp:srv-1:search"),
        knowledgeBaseIds = listOf("kb-1", "kb-2"),
        memoryEnabled = false,
        allowSubagent = true,
        isBuiltin = false,
    )

    private fun richCapabilityRepository() = FakeCapabilityRepository().apply {
        customToolsResult = Result.success(listOf(CustomTool("tool-1", "汇率查询", "查实时汇率")))
        mcpServersResult = Result.success(
            listOf(
                McpServer(
                    id = "srv-1",
                    name = "搜索服务器",
                    tools = listOf(
                        com.poachedegg.agentmate.data.repository.McpServerTool("search", "搜索"),
                        com.poachedegg.agentmate.data.repository.McpServerTool("fetch", "抓取"),
                    ),
                ),
            ),
        )
        knowledgeBasesResult = Result.success(
            listOf(KnowledgeBase("kb-1", "产品文档"), KnowledgeBase("kb-2", "团队知识库")),
        )
    }

    @Test
    fun `只改名字保存不会冲掉其它字段`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        assertTrue(vm.uiState.value.isLoading.not())

        // 用户只改了名字，其余字段不动
        vm.onNameChange("新名字")
        vm.submit()

        val form = fake.updatedForms.single()
        assertEquals("新名字", form.name)
        // 其余字段全部保持原值
        assertEquals("查资料用", form.description)
        assertEquals("你是{{名字}}", form.systemPrompt)
        assertEquals("你好", form.greeting)
        assertEquals(listOf("帮我查资料"), form.suggestedQuestions)
        assertEquals(AgentModelConfig("p-1", "m-1", 0.5, 0.9, 1024), form.modelConfig)
        assertEquals(
            listOf("web_search", "knowledge_search", "custom:tool-1", "mcp:srv-1:search"),
            form.enabledTools,
        )
        assertEquals(listOf("kb-1", "kb-2"), form.knowledgeBaseIds)
        assertEquals(false, form.memoryEnabled)
        assertEquals(true, form.allowSubagent)
    }

    @Test
    fun `编辑已有智能体时全部字段正确回显`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        val fields = vm.uiState.value.fields
        assertEquals("资料助手", fields.name)
        assertEquals(setOf("web_search", "knowledge_search", "custom:tool-1", "mcp:srv-1:search"), fields.enabledTools)
        assertEquals(setOf("kb-1", "kb-2"), fields.knowledgeBaseIds)
        assertFalse(fields.memoryEnabled)
        assertTrue(fields.allowSubagent)
        // 勾选项与清单匹配：知识库两个都在列表里可勾选
        assertTrue(vm.uiState.value.staleToolRefs.isEmpty())
    }

    @Test
    fun `失效引用可见且可移除`() = runTest {
        val fake = FakeAgentRepository().apply {
            existing = richExistingAgent().copy(
                enabledTools = listOf(
                    "web_search",
                    "custom:tool-1",
                    "custom:tool-gone",
                    "mcp:srv-1:search",
                    "mcp:srv-1:renamed-away",
                ),
            )
        }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        val state = vm.uiState.value

        // custom:tool-gone 与 mcp:srv-1:renamed-away 已失效；存在的引用不误判
        assertEquals(setOf("custom:tool-gone", "mcp:srv-1:renamed-away"), state.staleToolRefs.toSet())

        // 用户移除失效引用后保存：其余引用不变
        vm.onStaleToolRemove("custom:tool-gone")
        vm.onStaleToolRemove("mcp:srv-1:renamed-away")
        vm.submit()
        val form = fake.updatedForms.single()
        assertEquals(
            listOf("web_search", "custom:tool-1", "mcp:srv-1:search"),
            form.enabledTools,
        )
    }

    @Test
    fun `未知裸名按失效处理`() = runTest {
        val fake = FakeAgentRepository().apply {
            // 后端新版本先行下发的新内置工具名，客户端清单里还没有
            existing = richExistingAgent().copy(enabledTools = listOf("web_search", "brand_new_tool"))
        }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        assertEquals(listOf("brand_new_tool"), vm.uiState.value.staleToolRefs)
    }

    @Test
    fun `列表加载失败时可见可重试且不阻塞保存`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val capability = richCapabilityRepository().apply {
            // 只有自定义工具列表失败；MCP 与知识库正常就绪
            customToolsResult = Result.failure(ApiException(15040, "自定义工具加载失败"))
        }
        val vm = newViewModel(fake, capabilityRepository = capability)
        val state = vm.uiState.value
        // 失败的列表进入 FAILED，其余列表正常就绪
        assertEquals(CapabilityListState.FAILED, state.customToolsState)
        assertEquals(CapabilityListState.READY, state.mcpServersState)
        assertEquals(CapabilityListState.READY, state.knowledgeBasesState)
        // 加载失败时不下「已失效」结论：agent 里的 custom:tool-1 不被误判
        assertTrue(state.staleToolRefs.isEmpty())

        // 失败不阻塞保存：只改名字仍能成功提交
        vm.onNameChange("改名也能存")
        vm.submit()
        assertEquals(1, fake.updatedForms.size)

        // 重试成功后列表就绪
        capability.customToolsResult = Result.success(listOf(CustomTool("tool-1", "汇率查询", "")))
        vm.retryCustomTools()
        assertEquals(CapabilityListState.READY, vm.uiState.value.customToolsState)
        assertEquals(1, vm.uiState.value.customTools.size)
    }

    @Test
    fun `三个列表为空时进入就绪空态`() = runTest {
        val vm = newViewModel(FakeAgentRepository(), capabilityRepository = FakeCapabilityRepository())
        val state = vm.uiState.value
        assertEquals(CapabilityListState.READY, state.customToolsState)
        assertEquals(CapabilityListState.READY, state.mcpServersState)
        assertEquals(CapabilityListState.READY, state.knowledgeBasesState)
        assertTrue(state.customTools.isEmpty())
        assertTrue(state.mcpServers.isEmpty())
        assertTrue(state.knowledgeBases.isEmpty())
    }

    @Test
    fun `知识库勾选与记忆子agent开关保存`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())

        vm.onKnowledgeBaseToggle("kb-3", true)
        vm.onKnowledgeBaseToggle("kb-1", false)
        vm.onMemoryEnabledChange(true)
        vm.onAllowSubagentChange(false)
        vm.submit()

        val form = fake.updatedForms.single()
        assertEquals(listOf("kb-2", "kb-3"), form.knowledgeBaseIds)
        assertTrue(form.memoryEnabled)
        assertFalse(form.allowSubagent)
    }

    @Test
    fun `自定义与MCP工具勾选按引用格式保存`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())

        vm.onToolToggle("custom:tool-1", false)
        vm.onToolToggle("mcp:srv-1:fetch", true)
        vm.submit()

        val form = fake.updatedForms.single()
        assertEquals(
            setOf("web_search", "knowledge_search", "mcp:srv-1:search", "mcp:srv-1:fetch"),
            form.enabledTools.toSet(),
        )
    }

    @Test
    fun `后端工具校验错误说明原样透出`() = runTest {
        val fake = FakeAgentRepository().apply {
            existing = richExistingAgent()
            updateResult = Result.failure(ApiException(11405, "存在未知的工具引用，请移除后重试"))
        }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        vm.onNameChange("测试")
        vm.submit()

        val state = vm.uiState.value
        assertFalse(state.isSubmitting)
        assertEquals("存在未知的工具引用，请移除后重试", state.submitError)
        assertNotNull(state.submitError)
    }

    // ---- 记忆范围（T1） ----

    @Test
    fun `记忆范围默认全局_随保存提交`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        // 详情回显的智能体没带 memory_scope → 默认全局
        assertEquals(MemoryScope.GLOBAL, vm.uiState.value.fields.memoryScope)

        vm.submit()
        assertEquals(MemoryScope.GLOBAL, fake.updatedForms.single().memoryScope)
    }

    @Test
    fun `切换独立记忆后随保存提交`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onMemoryScopeChange(MemoryScope.ISOLATED)
        vm.submit()
        assertEquals(MemoryScope.ISOLATED, fake.updatedForms.single().memoryScope)
    }

    @Test
    fun `详情带独立范围时正确回显`() = runTest {
        val fake = FakeAgentRepository().apply {
            existing = richExistingAgent().copy(memoryScope = MemoryScope.ISOLATED)
        }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        assertEquals(MemoryScope.ISOLATED, vm.uiState.value.fields.memoryScope)
    }

    // ---- 语气（跟随我的设置 / 固定语气 / 自定义） ----

    @Test
    fun `语气默认跟随我的设置_提交为null`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        // 详情没带 tone → 跟随我的设置（null）
        assertEquals(null, vm.uiState.value.fields.tone)

        vm.submit()
        val form = fake.updatedForms.single()
        assertEquals(null, form.tone)
        // 非 custom 语气描述恒为空串
        assertEquals("", form.toneCustom)
    }

    @Test
    fun `切换固定语气后随保存提交`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.PLAYFUL)
        vm.submit()
        assertEquals(ReplyTone.PLAYFUL, fake.updatedForms.single().tone)
    }

    @Test
    fun `切换到自定义语气后提交携带去空白描述`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("  像一位耐心的登山向导  ")
        vm.submit()
        val form = fake.updatedForms.single()
        assertEquals(ReplyTone.CUSTOM, form.tone)
        assertEquals("像一位耐心的登山向导", form.toneCustom)
    }

    @Test
    fun `自定义语气描述为空时拦截提交并提示`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.submit()
        assertTrue(vm.uiState.value.toneCustomError)
        assertEquals(0, fake.updatedForms.size)

        // 补上描述后可以提交；错误提示随之消失
        vm.onToneCustomChange("像朋友一样")
        assertFalse(vm.uiState.value.toneCustomError)
        vm.submit()
        assertEquals(1, fake.updatedForms.size)
    }

    @Test
    fun `切走自定义语气后不再拦截空描述`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.submit()
        assertTrue(vm.uiState.value.toneCustomError)
        // 改回固定语气：描述可有可无，直接可保存
        vm.onToneChange(ReplyTone.GENTLE)
        assertFalse(vm.uiState.value.toneCustomError)
        vm.submit()
        assertEquals(ReplyTone.GENTLE, fake.updatedForms.single().tone)
    }

    @Test
    fun `自定义描述超长截断到100字`() = runTest {
        val fake = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("长".repeat(120))
        assertEquals(100, vm.uiState.value.fields.toneCustom.length)
    }

    @Test
    fun `编辑回填语气_null_枚举与自定义`() = runTest {
        // null（含服务端未设置）→ 跟随我的设置
        val plain = FakeAgentRepository().apply { existing = richExistingAgent() }
        val vmPlain = newViewModel(plain, capabilityRepository = richCapabilityRepository())
        runCurrent()
        assertEquals(null, vmPlain.uiState.value.fields.tone)
        assertEquals("", vmPlain.uiState.value.fields.toneCustom)

        // 固定语气原样回显
        val warm = FakeAgentRepository().apply {
            existing = richExistingAgent().copy(tone = ReplyTone.WARM)
        }
        val vmWarm = newViewModel(warm, capabilityRepository = richCapabilityRepository())
        runCurrent()
        assertEquals(ReplyTone.WARM, vmWarm.uiState.value.fields.tone)

        // 自定义语气连描述一起回显
        val custom = FakeAgentRepository().apply {
            existing = richExistingAgent().copy(tone = ReplyTone.CUSTOM, toneCustom = "像朋友")
        }
        val vmCustom = newViewModel(custom, capabilityRepository = richCapabilityRepository())
        runCurrent()
        assertEquals(ReplyTone.CUSTOM, vmCustom.uiState.value.fields.tone)
        assertEquals("像朋友", vmCustom.uiState.value.fields.toneCustom)
    }

    @Test
    fun `语气改动不冲掉其它字段且其它字段改动保留语气`() = runTest {
        val fake = FakeAgentRepository().apply {
            existing = richExistingAgent().copy(tone = ReplyTone.CONCISE)
        }
        val vm = newViewModel(fake, capabilityRepository = richCapabilityRepository())
        runCurrent()

        // 只改语气：其余字段保持原值
        vm.onToneChange(ReplyTone.CUSTOM)
        vm.onToneCustomChange("像朋友")
        vm.submit()
        val form = fake.updatedForms.single()
        assertEquals("资料助手", form.name)
        assertEquals(MemoryScope.GLOBAL, form.memoryScope)
        assertEquals(ReplyTone.CUSTOM, form.tone)
    }

    // ---- 用 AI 生成头像（智能体形象） ----

    /** 生成结果脚本：更新后的智能体（含新头像地址与主题色） */
    private fun generatedAgent() = Agent(
        id = "a-1",
        name = "原智能体",
        description = "",
        avatarFileId = "gen-file-1",
        avatarUrl = "https://cdn.example.com/generated.png",
        themeColor = "#fdd450",
        systemPrompt = "",
        modelConfig = AgentModelConfig("p", "m", 0.5, 1.0, 512),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        isBuiltin = false,
    )

    @Test
    fun `内置与新建态不显示生成入口`() = runTest {
        // 编辑内置智能体：不出现入口
        val builtin = FakeAgentRepository().apply { existing = existing.copy(isBuiltin = true) }
        assertTrue(!newViewModel(builtin).uiState.value.canGenerateAvatar)
        // 新建态（尚未保存）：没有可生成的目标
        val created = newViewModel(FakeAgentRepository(), agentId = null)
        assertTrue(!created.uiState.value.canGenerateAvatar)
        // 编辑自己的自建智能体：出现入口
        assertTrue(newViewModel(FakeAgentRepository()).uiState.value.canGenerateAvatar)
    }

    @Test
    fun `生成200就地换头像并同步表单_再保存不覆盖`() = runTest {
        val fake = FakeAgentRepository().apply {
            generateOutcome = Result.success(AvatarGeneration.Completed(generatedAgent()))
        }
        val vm = newViewModel(fake)
        runCurrent()

        vm.openAvatarGenerateDialog()
        assertTrue(vm.uiState.value.avatarGenerateDialogOpen)
        vm.onAvatarGeneratePromptChange("戴圆框眼镜的橘猫")
        vm.submitAvatarGenerate()

        val state = vm.uiState.value
        assertTrue("生成成功对话框应关闭", !state.avatarGenerateDialogOpen)
        assertEquals("gen-file-1", state.avatarFileId)
        assertEquals("https://cdn.example.com/generated.png", state.avatarPreviewUrl)
        assertEquals("#fdd450", state.themeColor)
        assertFalse(state.avatarCleared)
        assertFalse(state.avatarGenerating)
        assertEquals("戴圆框眼镜的橘猫", fake.generatedPrompts.single())

        // 关键口径：生成后再保存，表单携带的是生成出来的文件 ID，不冲掉头像
        vm.submit()
        assertEquals("gen-file-1", fake.updatedForms.single().avatarFileId)
        assertFalse(fake.updatedForms.single().clearAvatar)
    }

    @Test
    fun `生成202进入生成中_事件到达后换上并清除`() = runTest {
        val fake = FakeAgentRepository().apply {
            generateOutcome = Result.success(AvatarGeneration.Pending)
        }
        val sync = FakeSyncEventSource()
        val vm = newViewModel(fake, syncEventSource = sync)
        runCurrent()

        vm.openAvatarGenerateDialog()
        vm.onAvatarGeneratePromptChange("山水小景")
        vm.submitAvatarGenerate()

        val pending = vm.uiState.value
        assertTrue("202 后应进入生成中", pending.avatarGenerating)
        assertTrue("202 后对话框应关闭", !pending.avatarGenerateDialogOpen)
        assertEquals(null, pending.avatarPreviewUrl)

        // 后台任务完成：agent.updated（载荷只有 agent_id）→ 重新拉取 → 就地换上
        fake.existing = generatedAgent()
        sync.emit(com.poachedegg.agentmate.model.SyncEvent.AgentUpdated("a-1"))
        runCurrent()
        val done = vm.uiState.value
        assertEquals("https://cdn.example.com/generated.png", done.avatarPreviewUrl)
        assertEquals("#fdd450", done.themeColor)
        assertEquals("gen-file-1", done.avatarFileId)
        assertFalse("事件到达后应清除生成中", done.avatarGenerating)
    }

    @Test
    fun `别人的智能体形象变更不影响本表单`() = runTest {
        val fake = FakeAgentRepository()
        val sync = FakeSyncEventSource()
        val vm = newViewModel(fake, syncEventSource = sync)
        runCurrent()
        val before = vm.uiState.value.avatarPreviewUrl

        sync.emit(com.poachedegg.agentmate.model.SyncEvent.AgentUpdated("a-other"))
        runCurrent()

        assertEquals(before, vm.uiState.value.avatarPreviewUrl)
        assertEquals(0, fake.updatedForms.size)
    }

    @Test
    fun `生成头像错误码映射类型_422透出服务端说明`() = runTest {
        fun vmWith(error: ApiException): Pair<AgentEditorViewModel, FakeAgentRepository> {
            val fake = FakeAgentRepository().apply {
                generateOutcome = Result.failure(error)
            }
            return newViewModel(fake) to fake
        }

        val (notAllowed, _) = vmWith(ApiException(40401, "资源不存在", httpStatus = 404))
        notAllowed.openAvatarGenerateDialog()
        notAllowed.onAvatarGeneratePromptChange("描述")
        notAllowed.submitAvatarGenerate()
        assertEquals(
            AvatarGenerateFailure.NotAllowed,
            notAllowed.uiState.value.avatarGenerateError,
        )

        val (rateLimited, _) = vmWith(ApiException(10006, "超限", httpStatus = 429))
        rateLimited.openAvatarGenerateDialog()
        rateLimited.onAvatarGeneratePromptChange("描述")
        rateLimited.submitAvatarGenerate()
        assertEquals(
            AvatarGenerateFailure.RateLimited,
            rateLimited.uiState.value.avatarGenerateError,
        )

        val (unavailable, _) = vmWith(ApiException(50201, "生图任务失败", httpStatus = 502))
        unavailable.openAvatarGenerateDialog()
        unavailable.onAvatarGeneratePromptChange("描述")
        unavailable.submitAvatarGenerate()
        assertEquals(
            AvatarGenerateFailure.ServiceUnavailable,
            unavailable.uiState.value.avatarGenerateError,
        )

        val (invalid, _) = vmWith(ApiException(11205, "该能力还没有可用的服务渠道", httpStatus = 422))
        invalid.openAvatarGenerateDialog()
        invalid.onAvatarGeneratePromptChange("描述")
        invalid.submitAvatarGenerate()
        assertEquals(
            AvatarGenerateFailure.InvalidPrompt("该能力还没有可用的服务渠道"),
            invalid.uiState.value.avatarGenerateError,
        )

        val (other, _) = vmWith(ApiException(1, "服务器开小差", httpStatus = 500))
        other.openAvatarGenerateDialog()
        other.onAvatarGeneratePromptChange("描述")
        other.submitAvatarGenerate()
        assertEquals(
            AvatarGenerateFailure.Other("服务器开小差"),
            other.uiState.value.avatarGenerateError,
        )
    }

    @Test
    fun `描述为空被拦截_超长本地截断到500`() = runTest {
        val fake = FakeAgentRepository()
        val vm = newViewModel(fake)
        runCurrent()

        vm.openAvatarGenerateDialog()
        vm.submitAvatarGenerate()
        assertTrue(vm.uiState.value.avatarGeneratePromptEmpty)
        assertEquals(0, fake.generatedPrompts.size)

        vm.onAvatarGeneratePromptChange("长".repeat(501))
        assertEquals(500, vm.uiState.value.avatarGeneratePrompt.length)
    }

    @Test
    fun `选图后预览是所选图片`() = runTest {
        val fake = FakeAgentRepository().apply { uploadResult = Result.success("file-7") }
        val vm = newViewModel(fake)
        runCurrent()
        val bytes = byteArrayOf(1, 2, 3)
        vm.onAvatarPicked(bytes)
        val state = vm.uiState.value
        assertEquals("file-7", state.avatarFileId)
        assertTrue("选图后应预览本地字节", state.avatarPreviewModel === bytes)
    }
}
