package com.poachedegg.agentmate.ui.agents

import androidx.lifecycle.SavedStateHandle
import com.poachedegg.agentmate.data.repository.AgentCapabilityRepository
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.CustomTool
import com.poachedegg.agentmate.data.repository.KnowledgeBase
import com.poachedegg.agentmate.data.repository.McpServer
import com.poachedegg.agentmate.data.repository.ProviderRepository
import com.poachedegg.agentmate.data.repository.SkillRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderForm
import com.poachedegg.agentmate.model.ProviderTestResult
import com.poachedegg.agentmate.model.Skill
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 智能体编辑页技能包区单测：清单与挂载回显、停用与上限的勾选门控、新建的
 * 元数据回退分支与创建参数记录、启停（只带 name/content/enabled、停用移出清单、
 * 在途保护）、删除、挂载清单加载失败时保存跳过 PUT、新建后挂载失败重试不重复
 * 创建、空勾选且原本为空时跳过 PUT、导入的类型 / 大小 / 长度校验。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AgentEditorSkillsTest {

    private val mainDispatcher = UnconfinedTestDispatcher()

    @Before
    fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
    }

    /** 智能体仓库桩：编辑对象固定为自建智能体（可切内置） */
    private class FakeAgentRepository : AgentRepository {
        var createdAgent = Agent(
            id = "a-new",
            name = "新智能体",
            description = "",
            systemPrompt = "",
            modelConfig = AgentModelConfig("p", "m", 0.7, 1.0, 4096),
            greeting = "",
            suggestedQuestions = emptyList(),
            enabledTools = emptyList(),
            isBuiltin = false,
        )
        var updateResult: Result<Agent> = Result.success(createdAgent)
        val updatedForms = mutableListOf<com.poachedegg.agentmate.model.AgentForm>()
        var createCalls = 0
        var updateCalls = 0

        override suspend fun listAgents(): Result<List<Agent>> = Result.success(emptyList())
        override suspend fun getAgent(agentId: String): Result<Agent> = Result.success(createdAgent)
        override suspend fun createAgent(form: com.poachedegg.agentmate.model.AgentForm): Result<Agent> {
            createCalls++
            createdAgent = createdAgent.copy(name = form.name)
            return Result.success(createdAgent)
        }

        override suspend fun updateAgent(
            agentId: String,
            form: com.poachedegg.agentmate.model.AgentForm,
        ): Result<Agent> {
            updateCalls++
            updatedForms += form
            return updateResult
        }

        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> =
            Result.success(Unit)

        override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> =
            Result.failure(UnsupportedOperationException())

        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            Result.failure(UnsupportedOperationException())
         override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
             Result.failure(UnsupportedOperationException())

    }

    private class FakeCapabilityRepository : AgentCapabilityRepository {
        override suspend fun listCustomTools(): Result<List<CustomTool>> = Result.success(emptyList())
        override suspend fun listMcpServers(): Result<List<McpServer>> = Result.success(emptyList())
        override suspend fun listKnowledgeBases(): Result<List<KnowledgeBase>> = Result.success(emptyList())
    }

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

    /** 技能包仓库桩：清单、挂载读写与各操作结果按用例改写 */
    private class FakeSkillRepository : SkillRepository {
        var skills: List<Skill> = listOf(skill("s-1"), skill("s-2"), skill("s-3", enabled = false))
        var mountedResult: Result<List<String>> = Result.success(listOf("s-1"))
        var replaceResult: Result<List<String>> = Result.success(emptyList())
        /** createSkill 返回的 metadata_generated（用例切回退形态） */
        var createMetadataGenerated = true
        /** 非空时 updateSkill 挂起直到 complete（启停在途保护用） */
        var updateGate: CompletableDeferred<Unit>? = null
        val replaceCalls = mutableListOf<List<String>>()
        val createCalls = mutableListOf<CreateArgs>()
        val updateCalls = mutableListOf<UpdateArgs>()
        val deletedIds = mutableListOf<String>()

        class CreateArgs(
            val name: String,
            val content: String,
            val description: String?,
            val triggers: List<String>?,
        )

        class UpdateArgs(
            val skillId: String,
            val name: String,
            val content: String,
            val description: String?,
            val triggers: List<String>?,
            val enabled: Boolean?,
        )

        override suspend fun listSkills(query: String?): Result<List<Skill>> = Result.success(skills)

        override suspend fun getSkill(skillId: String): Result<Skill> =
            Result.failure(UnsupportedOperationException())

        override suspend fun createSkill(
            name: String,
            content: String,
            description: String?,
            triggers: List<String>?,
        ): Result<Skill> {
            createCalls += CreateArgs(name, content, description, triggers)
            val saved = skill("s-new", metadataGenerated = createMetadataGenerated).copy(
                name = name,
                // 服务端回退形态：描述取正文首段、触发词为空
                description = if (createMetadataGenerated) "描述s-new" else "正文首段",
                triggers = if (createMetadataGenerated) listOf("ts-new") else emptyList(),
            )
            skills = skills + saved
            return Result.success(saved)
        }

        override suspend fun updateSkill(
            skillId: String,
            name: String,
            content: String,
            description: String?,
            triggers: List<String>?,
            enabled: Boolean?,
        ): Result<Skill> {
            updateGate?.await()
            updateCalls += UpdateArgs(skillId, name, content, description, triggers, enabled)
            skills = skills.map { s ->
                if (s.id == skillId) {
                    s.copy(
                        name = name,
                        content = content,
                        description = description ?: s.description,
                        triggers = triggers ?: s.triggers,
                        enabled = enabled ?: s.enabled,
                    )
                } else {
                    s
                }
            }
            return Result.success(skills.first { it.id == skillId })
        }

        override suspend fun deleteSkill(skillId: String): Result<Unit> {
            deletedIds += skillId
            skills = skills.filter { it.id != skillId }
            return Result.success(Unit)
        }

        override suspend fun listAgentSkills(agentId: String): Result<List<String>> =
            mountedResult

        override suspend fun replaceAgentSkills(agentId: String, skillIds: List<String>): Result<List<String>> {
            replaceCalls += skillIds
            return replaceResult
        }
    }

    private fun TestScope.newViewModel(
        agentRepo: FakeAgentRepository = FakeAgentRepository(),
        skillRepo: FakeSkillRepository = FakeSkillRepository(),
        agentId: String? = "a-1",
    ): AgentEditorViewModel = AgentEditorViewModel(
        savedStateHandle = if (agentId == null) SavedStateHandle(emptyMap()) else SavedStateHandle(mapOf("agentId" to agentId)),
        agentRepository = agentRepo,
        providerRepository = FakeProviderRepository(),
        capabilityRepository = FakeCapabilityRepository(),
        skillRepository = skillRepo,
        // 导入读取挂到测试调度器：runCurrent 即可驱动
        ioDispatcher = UnconfinedTestDispatcher(testScheduler),
    )

    @Test
    fun `清单与挂载勾选正确加载`() = runTest {
        val vm = newViewModel()
        runCurrent()

        assertEquals(3, vm.uiState.value.skills.size)
        assertEquals(setOf("s-1"), vm.uiState.value.fields.mountedSkillIds)
        assertEquals(CapabilityListState.READY, vm.uiState.value.mountedSkillsState)
    }

    @Test
    fun `停用的技能包不可勾选`() = runTest {
        val vm = newViewModel()
        runCurrent()

        vm.onSkillToggle("s-3", true)

        assertFalse(vm.uiState.value.fields.mountedSkillIds.contains("s-3"))
    }

    @Test
    fun `满20个后其余勾选被拒绝`() = runTest {
        val skillRepo = FakeSkillRepository().apply {
            skills = (1..20).map { skill("s-$it") }
            mountedResult = Result.success((1..20).map { "s-$it" })
        }
        val vm = newViewModel(skillRepo = skillRepo)
        runCurrent()
        assertEquals(20, vm.uiState.value.fields.mountedSkillIds.size)

        vm.onSkillToggle("s-extra", true)

        assertFalse(vm.uiState.value.fields.mountedSkillIds.contains("s-extra"))
    }

    @Test
    fun `新建时留空描述与触发词提交为null走自动生成`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        vm.openSkillCreate()
        vm.onSkillNameChange("新技能")
        vm.onSkillContentChange("# 正文")

        vm.saveSkill()
        runCurrent()

        assertFalse("对话框应关闭", vm.uiState.value.skillDialogOpen)
        assertFalse(vm.uiState.value.skillMetaFallback)
        // 桩记录创建参数：留空字段按契约以 null 提交（服务端据此自动生成一次）
        val args = skillRepo.createCalls.single()
        assertEquals("新技能", args.name)
        assertNull(args.description)
        assertNull(args.triggers)
    }

    @Test
    fun `元数据回退时留在表单并回填提示补全`() = runTest {
        val skillRepo = FakeSkillRepository().apply { createMetadataGenerated = false }
        val vm = newViewModel(skillRepo = skillRepo)
        vm.openSkillCreate()
        vm.onSkillNameChange("新技能")
        vm.onSkillContentChange("# 正文")

        vm.saveSkill()
        runCurrent()

        val state = vm.uiState.value
        assertTrue("应留在表单", state.skillDialogOpen)
        assertTrue("应有回退提示", state.skillMetaFallback)
        assertEquals("s-new", state.skillEditingId)
        assertEquals("回退的描述已回填", "正文首段", state.skillDescription)
        assertEquals("触发词回退为空", "", state.skillTriggersText)

        // 用户补全后保存走更新路径，对话框关闭
        vm.onSkillDescriptionChange("补全的描述")
        vm.onSkillTriggersChange("路由器,wifi")
        vm.saveSkill()
        runCurrent()

        val update = skillRepo.updateCalls.single()
        assertEquals("s-new", update.skillId)
        assertEquals("补全的描述", update.description)
        assertEquals(listOf("路由器", "wifi"), update.triggers)
        assertFalse(vm.uiState.value.skillDialogOpen)
    }

    @Test
    fun `表单校验错误拦住保存`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        vm.openSkillCreate()
        vm.onSkillNameChange("")
        vm.onSkillContentChange("")

        vm.saveSkill()

        val errors = vm.uiState.value.skillErrors
        assertNotNull(errors)
        assertTrue(errors!!.nameRequired)
        assertTrue(errors.contentRequired)
        assertTrue(skillRepo.createCalls.isEmpty())
    }

    @Test
    fun `描述超限与触发词太短给出对应错误位`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        vm.openSkillCreate()
        vm.onSkillNameChange("名称")
        vm.onSkillContentChange("正文")
        vm.onSkillDescriptionChange("描".repeat(201))
        vm.onSkillTriggersChange("ai，🚀🚀🚀")

        vm.saveSkill()

        val errors = vm.uiState.value.skillErrors
        assertNotNull(errors)
        assertTrue(errors!!.descriptionTooLong)
        assertTrue(errors.triggerTooShort)
        assertTrue(skillRepo.createCalls.isEmpty())
    }

    @Test
    fun `编辑保存携带描述与触发词_空即清空`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        runCurrent()

        vm.openSkillEdit(skillRepo.skills.first { it.id == "s-1" })
        vm.onSkillDescriptionChange("")
        vm.onSkillTriggersChange("")
        vm.saveSkill()
        runCurrent()

        val call = skillRepo.updateCalls.single()
        assertEquals("", call.description)
        assertEquals(emptyList<String>(), call.triggers)
        assertNull("表单保存不碰启停", call.enabled)
    }

    @Test
    fun `启停开关只带name_content_enabled且停用移出挂载清单`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        runCurrent()
        vm.onSkillToggle("s-1", false)
        vm.onSkillToggle("s-1", true)

        vm.toggleSkillEnabled(skillRepo.skills.first { it.id == "s-1" })
        runCurrent()

        val call = skillRepo.updateCalls.single()
        assertEquals("s-1", call.skillId)
        assertEquals(false, call.enabled)
        assertNull("启停不应携带描述（缺省保持原值）", call.description)
        assertNull("启停不应携带触发词（缺省保持原值）", call.triggers)
        assertEquals("# 正文 s-1", call.content)
        // 停用成功后从挂载清单移除（后端按 15103 拒绝挂已停用的）
        assertFalse(vm.uiState.value.fields.mountedSkillIds.contains("s-1"))
    }

    @Test
    fun `启停在途时重复开关被忽略`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        runCurrent()

        // 第一个启停挂起在闸门上：第二个开关应被在途保护挡掉
        skillRepo.updateGate = CompletableDeferred()
        vm.toggleSkillEnabled(skillRepo.skills.first { it.id == "s-1" })
        vm.toggleSkillEnabled(skillRepo.skills.first { it.id == "s-2" })
        assertEquals("在途保护应挡掉第二个请求", 0, skillRepo.updateCalls.size)

        skillRepo.updateGate?.complete(kotlin.Unit)
        runCurrent()
        assertEquals(1, skillRepo.updateCalls.size)
        assertNull("请求结束后在途标记应复位", vm.uiState.value.skillTogglingId)
    }

    @Test
    fun `删除带确认且从挂载清单移除`() = runTest {
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(skillRepo = skillRepo)
        runCurrent()

        vm.confirmDeleteSkill(skillRepo.skills.first { it.id == "s-1" })
        assertNotNull(vm.uiState.value.deletingSkill)
        vm.deleteSkill()
        runCurrent()

        assertEquals(listOf("s-1"), skillRepo.deletedIds)
        assertFalse(vm.uiState.value.fields.mountedSkillIds.contains("s-1"))
        assertNull(vm.uiState.value.deletingSkill)
    }

    @Test
    fun `保存智能体时挂载清单按勾选整体替换`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        vm.onNameChange("改名")
        vm.onSkillToggle("s-2", true)
        vm.onSkillToggle("s-1", false)
        vm.submit()
        runCurrent()

        assertEquals("s-2 已勾选、s-1 已取消、s-3 停用被剔除", listOf(listOf("s-2")), skillRepo.replaceCalls)
        assertNull("保存应成功", vm.uiState.value.submitError)
    }

    @Test
    fun `挂载保存失败留在表单且勾选不丢_重试不重复更新智能体`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository().apply {
            replaceResult = Result.failure(com.poachedegg.agentmate.data.remote.ApiException(15102, "一个智能体最多挂载 20 个技能包"))
        }
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        val events = mutableListOf<Unit>()
        val job = launch(start = CoroutineStart.UNDISPATCHED) {
            vm.saved.collect { events += Unit }
        }
        vm.onNameChange("改名")
        vm.onSkillToggle("s-2", true)
        vm.submit()
        runCurrent()

        val state = vm.uiState.value
        assertTrue("应留在表单（mountFailed 标记）", state.mountFailed)
        assertTrue("应展示后端中文说明", state.submitError?.contains("最多挂载") == true)
        assertEquals("勾选不丢", setOf("s-1", "s-2"), state.fields.mountedSkillIds)
        assertEquals("不应发出保存成功事件", 0, events.size)
        assertEquals(1, agentRepo.updateCalls)

        // 重试：只补发挂载，智能体本体不再更新
        skillRepo.replaceResult = Result.success(listOf("s-1", "s-2"))
        vm.submit()
        runCurrent()

        assertEquals("重试不应再次更新智能体", 1, agentRepo.updateCalls)
        assertEquals(2, skillRepo.replaceCalls.size)
        assertEquals(1, events.size)
        job.cancel()
    }

    @Test
    fun `新建后挂载失败重试不会再次创建智能体`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository().apply {
            replaceResult = Result.failure(com.poachedegg.agentmate.data.remote.ApiException(15102, "挂载超限"))
        }
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo, agentId = null)
        runCurrent()

        vm.onNameChange("新智能体")
        vm.onSkillToggle("s-2", true)
        vm.submit()
        runCurrent()

        assertEquals("第一次提交应创建智能体", 1, agentRepo.createCalls)
        assertTrue(vm.uiState.value.mountFailed)

        // 重试：不再重复创建，只补挂载
        skillRepo.replaceResult = Result.success(listOf("s-2"))
        vm.submit()
        runCurrent()

        assertEquals("重试不应再次创建智能体", 1, agentRepo.createCalls)
        assertEquals(2, skillRepo.replaceCalls.size)
        assertNull(vm.uiState.value.submitError)
        assertFalse(vm.uiState.value.mountFailed)
    }

    @Test
    fun `挂载清单加载失败时保存跳过PUT且提示未同步`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository().apply {
            mountedResult = Result.failure(com.poachedegg.agentmate.data.remote.ApiException(404, "智能体不存在"))
        }
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        assertEquals(CapabilityListState.FAILED, vm.uiState.value.mountedSkillsState)

        vm.onNameChange("改名")
        vm.submit()
        runCurrent()

        assertTrue("加载失败不应发起挂载 PUT", skillRepo.replaceCalls.isEmpty())
        assertTrue("应提示挂载未同步", vm.uiState.value.mountNotSynced)
        assertNull("智能体本体仍应保存成功", vm.uiState.value.submitError)
        assertEquals(1, agentRepo.updateCalls)

        // 重试挂载清单加载成功后，保存才会携带 PUT
        skillRepo.mountedResult = Result.success(listOf("s-1"))
        vm.retryMountedSkills()
        runCurrent()
        assertEquals(CapabilityListState.READY, vm.uiState.value.mountedSkillsState)

        vm.submit()
        runCurrent()
        assertEquals(listOf(listOf("s-1")), skillRepo.replaceCalls)
        assertFalse(vm.uiState.value.mountNotSynced)
    }

    @Test
    fun `空勾选且原本没挂载时保存跳过PUT`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository().apply {
            mountedResult = Result.success(emptyList())
        }
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        vm.onNameChange("改名")
        vm.submit()
        runCurrent()

        assertTrue("没有可改动的挂载时不应发起 PUT", skillRepo.replaceCalls.isEmpty())
        assertNull(vm.uiState.value.submitError)
    }

    @Test
    fun `取消全部勾选仍按空清单PUT清空挂载`() = runTest {
        val agentRepo = FakeAgentRepository()
        val skillRepo = FakeSkillRepository() // 原本挂了 s-1
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        vm.onNameChange("改名")
        vm.onSkillToggle("s-1", false)
        vm.submit()
        runCurrent()

        // 用户明确取消全部挂载：PUT 空数组是正确语义，不能跳过
        assertEquals(listOf(listOf<String>()), skillRepo.replaceCalls)
    }

    @Test
    fun `内置智能体不提交挂载清单`() = runTest {
        val agentRepo = FakeAgentRepository().apply {
            createdAgent = createdAgent.copy(isBuiltin = true)
        }
        val skillRepo = FakeSkillRepository()
        val vm = newViewModel(agentRepo = agentRepo, skillRepo = skillRepo)
        runCurrent()

        vm.onNameChange("内置改名")
        vm.submit()
        runCurrent()

        assertTrue("内置智能体不应调用挂载接口", skillRepo.replaceCalls.isEmpty())
    }

    @Test
    fun `导入文件_类型在读取前判断且超长按正文超限报错`() = runTest {
        val vm = newViewModel()
        vm.openSkillCreate()

        // 类型不接受：读取器根本不应被调用
        var readCalled = false
        vm.onSkillFileSelected("photo.png", "image/png") {
            readCalled = true
            byteArrayOf(1)
        }
        runCurrent()
        assertTrue(vm.uiState.value.skillFileTypeUnsupported)
        assertFalse("类型不接受就不读内容", readCalled)

        // 超过 2MB：读取有界返回超限字节数
        vm.onSkillFileSelected("big.md", "text/markdown") {
            ByteArray(2 * 1024 * 1024 + 1)
        }
        runCurrent()
        assertTrue(vm.uiState.value.skillFileTooLarge)
        assertEquals("", vm.uiState.value.skillContent)

        // 正文超限（≤2MB 但字数 >20000）：不回填输入框，按正文超限报错
        vm.onSkillFileSelected("long.md", "text/markdown") {
            "字".repeat(20001).toByteArray()
        }
        runCurrent()
        assertTrue(vm.uiState.value.skillErrors?.contentTooLong == true)
        assertEquals("", vm.uiState.value.skillContent)

        // 合法 .md 读入正文并剥 BOM
        vm.onSkillFileSelected("技能.md", null) { "\uFEFF# 正文内容".toByteArray() }
        runCurrent()
        assertEquals("# 正文内容", vm.uiState.value.skillContent)
    }

    @Test
    fun `导入读流失败单独提示`() = runTest {
        val vm = newViewModel()
        vm.openSkillCreate()

        vm.onSkillFileSelected("技能.md", "text/markdown") { null }
        runCurrent()

        assertTrue(vm.uiState.value.skillFileReadFailed)
        assertEquals("", vm.uiState.value.skillContent)
    }
}

/** 技能包夹具：嵌套仓库桩与用例共用（文件级函数，嵌套类里也可调用） */
private fun skill(
    id: String,
    enabled: Boolean = true,
    metadataGenerated: Boolean = true,
    name: String = "技能$id",
) = Skill(
    id = id,
    name = name,
    description = "描述$id",
    content = "# 正文 $id",
    triggers = listOf("t$id"),
    enabled = enabled,
    metadataGenerated = metadataGenerated,
    createdAt = "2026-01-01T00:00:00Z",
    updatedAt = "2026-01-01T00:00:00Z",
)
