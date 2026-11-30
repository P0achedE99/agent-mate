package com.poachedegg.agentmate.ui.automation

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationAction
import com.poachedegg.agentmate.data.remote.dto.AutomationActionType
import com.poachedegg.agentmate.data.remote.dto.AutomationCreateInput
import com.poachedegg.agentmate.data.remote.dto.AutomationDraft
import com.poachedegg.agentmate.data.remote.dto.AutomationPage
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationRunPage
import com.poachedegg.agentmate.data.remote.dto.AutomationRunStatus
import com.poachedegg.agentmate.data.remote.dto.AutomationTrigger
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType
import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.AutomationRepository
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.ConversationUsageSummary
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.MessagePage
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 自动化页 ViewModel 单测（假仓库，不连真实服务）：三态、分页合并、下拉
 * 刷新、开关的成功与失败回显、手动运行的排队回填、删除、新建表单的定时
 * 解析（cron 直填 / 自然语言 / 失败兜底）与保存、运行记录抽屉的分页。
 */

/** 用例共用的自动化条目构造 */
private fun automation(id: String, enabled: Boolean = true) = Automation(
    id = id,
    name = "自动化$id",
    description = "",
    enabled = enabled,
    agentId = "agent-1",
    prompt = "提示词",
    trigger = AutomationTrigger(AutomationTriggerType.SCHEDULE, "0 9 * * *"),
    actions = listOf(AutomationAction(AutomationActionType.NOTIFY)),
    webhookTokenSet = false,
    nextRunAt = "2026-11-28T01:00:00Z",
    lastRunAt = null,
    createdAt = "2026-11-27T00:00:00+08:00",
)

private fun run(id: String, automationId: String, status: AutomationRunStatus) = AutomationRun(
    id = id,
    automationId = automationId,
    status = status,
    triggerType = com.poachedegg.agentmate.data.remote.dto.AutomationRunTriggerType.MANUAL,
    startedAt = null,
    finishedAt = null,
    durationMs = null,
    output = null,
    errorMessage = null,
    conversationId = null,
    createdAt = "2026-11-27T09:00:00+08:00",
)

private fun agent(id: String, builtin: Boolean) = Agent(
    id = id,
    name = "智能体$id",
    description = "",
    systemPrompt = "",
    modelConfig = AgentModelConfig(providerId = "p", modelId = "m", temperature = 0.7, topP = 1.0, maxOutputTokens = 1024),
    greeting = "",
    suggestedQuestions = emptyList(),
    enabledTools = emptyList(),
    isBuiltin = builtin,
)

@OptIn(ExperimentalCoroutinesApi::class)
class AutomationViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        kotlinx.coroutines.Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            kotlinx.coroutines.Dispatchers.resetMain()
        }
    }

    /** 自动化假仓库：记录调用，结果按队列吐出，队列空时返回成功空页 */
    private class FakeAutomationRepository : AutomationRepository {
        val listCalls = mutableListOf<Int>()
        val listResults = ArrayDeque<Result<AutomationPage>>()
        val createdInputs = mutableListOf<AutomationCreateInput>()
        val createResults = ArrayDeque<Result<Automation>>()
        val updateCalls = mutableListOf<Pair<String, Boolean>>()
        val updateResults = ArrayDeque<Result<Automation>>()
        val deletedIds = mutableListOf<String>()
        val deleteResults = ArrayDeque<Result<Unit>>()
        val toggleCalls = mutableListOf<Pair<String, Boolean>>()
        val toggleResults = ArrayDeque<Result<Automation>>()
        val runIds = mutableListOf<String>()
        val runResults = ArrayDeque<Result<AutomationRun>>()
        val runsCalls = mutableListOf<Pair<String, Int>>()
        val runsResults = ArrayDeque<Result<AutomationRunPage>>()
        val parseCalls = mutableListOf<String>()
        val parseResults = ArrayDeque<Result<AutomationDraft>>()

        override suspend fun list(page: Int, pageSize: Int): Result<AutomationPage> {
            listCalls += page
            return listResults.removeFirstOrNull()
                ?: Result.success(AutomationPage(emptyList(), 0, page, pageSize))
        }

        override suspend fun create(input: AutomationCreateInput): Result<Automation> {
            createdInputs += input
            return createResults.removeFirstOrNull() ?: Result.success(automation("new"))
        }

        override suspend fun update(automationId: String, deliverToConversation: Boolean): Result<Automation> {
            updateCalls += automationId to deliverToConversation
            return updateResults.removeFirstOrNull()
                ?: Result.success(automation(automationId).copy(deliverToConversation = deliverToConversation))
        }

        override suspend fun delete(automationId: String): Result<Unit> {
            deletedIds += automationId
            return deleteResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun toggle(automationId: String, enabled: Boolean): Result<Automation> {
            toggleCalls += automationId to enabled
            return toggleResults.removeFirstOrNull()
                ?: Result.success(automation(automationId, enabled = enabled))
        }

        override suspend fun run(automationId: String): Result<AutomationRun> {
            runIds += automationId
            return runResults.removeFirstOrNull()
                ?: Result.success(run("r-new", automationId, AutomationRunStatus.QUEUED))
        }

        override suspend fun listRuns(automationId: String, page: Int, pageSize: Int): Result<AutomationRunPage> {
            runsCalls += automationId to page
            return runsResults.removeFirstOrNull()
                ?: Result.success(AutomationRunPage(emptyList(), 0, page, pageSize))
        }

        override suspend fun parse(text: String): Result<AutomationDraft> {
            parseCalls += text
            return parseResults.removeFirstOrNull()
                ?: Result.failure(IllegalStateException("未配置解析结果"))
        }
    }

    /** 智能体假仓库：只实现表单下拉用的列表 */
    private class FakeAgentRepository(private val agents: List<Agent>) : AgentRepository {
        override suspend fun listAgents(): Result<List<Agent>> = Result.success(agents)
        override suspend fun getAgent(agentId: String): Result<Agent> = TODO("本页不使用")
        override suspend fun createAgent(form: AgentForm): Result<Agent> = TODO("本页不使用")
        override suspend fun updateAgent(agentId: String, form: AgentForm): Result<Agent> = TODO("本页不使用")
        override suspend fun deleteAgent(agentId: String, force: Boolean): Result<Unit> = TODO("本页不使用")
        override suspend fun cloneAgent(agentId: String, name: String?): Result<Agent> = TODO("本页不使用")
        override suspend fun uploadAvatar(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            TODO("本页不使用")
        override suspend fun generateAvatar(agentId: String, prompt: String): Result<com.poachedegg.agentmate.data.repository.AvatarGeneration> =
            Result.failure(UnsupportedOperationException())

    }

    /** 会话假仓库：只实现主对话查询（「发回到：主对话」判定用），返回固定 ID */
    private class FakeConversationRepository(private val mainId: String) : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> = TODO("本页不使用")

        override suspend fun getConversation(conversationId: String): Result<Conversation> = TODO("本页不使用")

        override suspend fun getMainConversation(): Result<Conversation> =
            Result.success(
                Conversation(
                    id = mainId,
                    agentId = "a",
                    agent = com.poachedegg.agentmate.model.AgentBrief(id = "a", name = "n", avatarFileId = null),
                    title = "主对话",
                    pinned = false,
                    archived = false,
                    lastMessageAt = null,
                    createdAt = "2026-01-01T00:00:00Z",
                    updatedAt = "2026-01-01T00:00:00Z",
                    isMain = true,
                ),
            )

        override suspend fun usageSummary(conversationId: String): Result<ConversationUsageSummary> = TODO("本页不使用")
        override suspend fun createConversation(
            agentId: String,
            title: String?,
            variables: Map<String, String>?,
        ): Result<Conversation> = TODO("本页不使用")

        override suspend fun updateConversation(
            conversationId: String,
            title: String?,
            pinned: Boolean?,
            archived: Boolean?,
            agentId: String?,
            variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ): Result<Conversation> = TODO("本页不使用")

        override suspend fun deleteConversation(conversationId: String): Result<Unit> = TODO("本页不使用")
        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int): Result<MessagePage> =
            TODO("本页不使用")

        override suspend fun stopGeneration(conversationId: String): Result<Unit> = TODO("本页不使用")
        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean): Result<Unit> =
            TODO("本页不使用")

        override suspend fun rateMessage(messageId: String, rating: FeedbackRating): Result<Unit> = TODO("本页不使用")
        override suspend fun deleteMessage(messageId: String): Result<Unit> = TODO("本页不使用")
        override suspend fun batchDeleteConversations(ids: List<String>): Result<BatchDeleteResult> = TODO("本页不使用")
        override suspend fun listFolders(): Result<List<Folder>> = TODO("本页不使用")
        override suspend fun createFolder(name: String): Result<Folder> = TODO("本页不使用")
        override suspend fun renameFolder(folderId: String, name: String): Result<Folder> = TODO("本页不使用")
        override suspend fun deleteFolder(folderId: String): Result<Unit> = TODO("本页不使用")
        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?): Result<Conversation> =
            TODO("本页不使用")

        override suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            TODO("本页不使用")

        override suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String): Result<String> =
            TODO("本页不使用")

        override suspend fun presignedUrl(fileId: String): Result<String> = TODO("本页不使用")
        override suspend fun openChatStream(
            request: com.poachedegg.agentmate.data.repository.ChatStreamRequest,
            lastEventId: String?,
            onEvent: (com.poachedegg.agentmate.model.ChatEvent) -> Unit,
        ): com.poachedegg.agentmate.data.repository.ChatStreamOutcome = TODO("本页不使用")
    }

    private lateinit var repo: FakeAutomationRepository

    @Before
    fun setUp() {
        repo = FakeAutomationRepository()
    }

    private fun viewModel(agents: List<Agent> = listOf(agent("agent-1", builtin = false))): AutomationViewModel =
        AutomationViewModel(repo, FakeAgentRepository(agents), FakeConversationRepository(mainId = "main-c"))

    private fun pageOf(ids: List<String>, total: Int = ids.size) =
        AutomationPage(items = ids.map { automation(it) }, total = total, page = 1, pageSize = 20)

    @Test
    fun `首屏成功装载列表与智能体下拉`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1", "2")))
        val vm = viewModel()
        val s = vm.uiState.value
        assertFalse(s.isLoading)
        assertNull(s.error)
        assertEquals(listOf("1", "2"), s.items.map { it.id })
        assertEquals(2, s.total)
        assertFalse(s.hasMore)
        // 内置智能体不进下拉
        assertEquals(listOf("agent-1"), s.agents.map { it.id })
    }

    @Test
    fun `首屏失败给出三态错误并可重试`() = listTest {
        repo.listResults += Result.failure(IllegalStateException("网络断了"))
        val vm = viewModel()
        assertEquals("网络断了", vm.uiState.value.error)
        repo.listResults += Result.success(pageOf(listOf("1")))
        vm.refresh()
        assertNull(vm.uiState.value.error)
        assertEquals(listOf("1"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `加载更多合并去重并在取满后停`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1"), total = 3))
        val vm = viewModel()
        assertTrue(vm.uiState.value.hasMore)
        // 第二页带一条旧条目（翻页期间漂移）也要去重
        repo.listResults += Result.success(
            AutomationPage(items = listOf(automation("2"), automation("1")), total = 3, page = 2, pageSize = 20),
        )
        vm.loadMore()
        assertEquals(listOf("1", "2"), vm.uiState.value.items.map { it.id })
        assertEquals(3, vm.uiState.value.total)
        assertTrue(vm.uiState.value.hasMore)
        repo.listResults += Result.success(
            AutomationPage(items = listOf(automation("3")), total = 3, page = 3, pageSize = 20),
        )
        vm.loadMore()
        assertEquals(listOf("1", "2", "3"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `下拉刷新失败只提示不进三态`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        repo.listResults += Result.failure(IllegalStateException("刷新失败"))
        vm.pullRefresh()
        assertFalse(vm.uiState.value.isRefreshing)
        assertNull(vm.uiState.value.error)
        assertEquals("刷新失败", vm.uiState.value.actionError)
        vm.clearActionError()
        assertNull(vm.uiState.value.actionError)
    }

    @Test
    fun `开关成功替换条目并提示`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        val item = vm.uiState.value.items.first()
        assertTrue(item.enabled)
        vm.toggleEnabled(item, enabled = false)
        assertEquals(listOf("1" to false), repo.toggleCalls)
        assertFalse(vm.uiState.value.items.first().enabled)
        assertEquals(R.string.automations_disabled_toast, vm.uiState.value.infoRes)
        assertNull(vm.uiState.value.togglingId)
        vm.clearInfo()
        assertNull(vm.uiState.value.infoRes)
    }

    @Test
    fun `开关失败时条目保持原状态（受控等价回滚）并提示`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        val item = vm.uiState.value.items.first()
        repo.toggleResults += Result.failure(IllegalStateException("不能停用唯一启用的自动化"))
        vm.toggleEnabled(item, enabled = false)
        assertTrue(vm.uiState.value.items.first().enabled)
        assertEquals("不能停用唯一启用的自动化", vm.uiState.value.actionError)
        assertNull(vm.uiState.value.togglingId)
    }

    @Test
    fun `手动运行成功把排队记录顶进最近一次运行`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        vm.runNow(vm.uiState.value.items.first())
        assertEquals(listOf("1"), repo.runIds)
        assertEquals(R.string.automations_run_queued_toast, vm.uiState.value.infoRes)
        val summary = vm.lastRunOf(vm.uiState.value.items.first())
        assertEquals(AutomationRunStatus.QUEUED, summary?.status)
        assertEquals("2026-11-27T09:00:00+08:00", summary?.at)
    }

    @Test
    fun `手动运行失败透传后端说明（限频与在途）`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        repo.runResults += Result.failure(IllegalStateException("触发太频繁了，请稍后再试"))
        vm.runNow(vm.uiState.value.items.first())
        assertEquals("触发太频繁了，请稍后再试", vm.uiState.value.actionError)
        assertNull(vm.uiState.value.runningId)
    }

    @Test
    fun `删除确认后移出列表`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1", "2")))
        val vm = viewModel()
        vm.requestDelete(vm.uiState.value.items.first())
        assertEquals("1", vm.uiState.value.deleteTarget?.id)
        vm.dismissDelete()
        assertNull(vm.uiState.value.deleteTarget)
        vm.requestDelete(vm.uiState.value.items.first())
        vm.confirmDelete()
        assertEquals(listOf("1"), repo.deletedIds)
        assertEquals(listOf("2"), vm.uiState.value.items.map { it.id })
        assertEquals(R.string.automations_deleted_toast, vm.uiState.value.infoRes)
    }

    @Test
    fun `删除失败时列表不动`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        vm.requestDelete(vm.uiState.value.items.first())
        repo.deleteResults += Result.failure(IllegalStateException("删除失败"))
        vm.confirmDelete()
        assertEquals(listOf("1"), vm.uiState.value.items.map { it.id })
        assertEquals("删除失败", vm.uiState.value.actionError)
    }

    // ---- 表单：定时解析 ----

    @Test
    fun `定时输入本身就是 cron 时本地校验不调解析接口`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm { it.copy(scheduleInput = "0 9 * * *") }
        vm.checkSchedule()
        assertTrue(repo.parseCalls.isEmpty())
        assertEquals("0 9 * * *", vm.uiState.value.form?.parsedCron)
        // 不合法的 cron 记为本地错误
        vm.updateForm { it.copy(scheduleInput = "70 9 * * *") }
        vm.checkSchedule()
        assertNull(vm.uiState.value.form?.parsedCron)
        assertEquals(R.string.automations_error_schedule_invalid, vm.uiState.value.scheduleHintRes)
    }

    @Test
    fun `自然语言解析出 cron 回填表单`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm { it.copy(scheduleInput = "每天早上九点提醒我喝水") }
        repo.parseResults += Result.success(
            AutomationDraft(name = "喝水提醒", triggerType = AutomationTriggerType.SCHEDULE, cron = "0 9 * * *", runAt = null, prompt = "提醒我喝水", actions = emptyList()),
        )
        vm.checkSchedule()
        assertEquals(listOf("每天早上九点提醒我喝水"), repo.parseCalls)
        assertEquals("0 9 * * *", vm.uiState.value.form?.parsedCron)
        assertNull(vm.uiState.value.scheduleHintRes)
        assertNull(vm.uiState.value.scheduleHintText)
    }

    @Test
    fun `解析成功但没有定时规则时提示换说法`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm { it.copy(scheduleInput = "帮我看看邮件") }
        repo.parseResults += Result.success(
            AutomationDraft(name = "邮件", triggerType = AutomationTriggerType.SCHEDULE, cron = null, runAt = null, prompt = "看邮件", actions = emptyList()),
        )
        vm.checkSchedule()
        assertNull(vm.uiState.value.form?.parsedCron)
        assertEquals(R.string.automations_parse_no_schedule, vm.uiState.value.scheduleHintRes)
    }

    @Test
    fun `解析接口失败透传后端说明并保留原文`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        val original = "每天早上八点看邮件"
        vm.updateForm { it.copy(scheduleInput = original) }
        repo.parseResults += Result.failure(IllegalStateException("暂时无法解析，请换个说法或手动填写"))
        vm.checkSchedule()
        assertEquals(original, vm.uiState.value.form?.scheduleInput)
        assertEquals("暂时无法解析，请换个说法或手动填写", vm.uiState.value.scheduleHintText)
        assertEquals(R.string.automations_parse_failed, vm.uiState.value.scheduleHintRes)
    }

    // ---- 表单：保存 ----

    @Test
    fun `前置校验不过不提交`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.saveForm()
        assertTrue(repo.createdInputs.isEmpty())
        assertEquals(AutomationFormError.NAME_REQUIRED, vm.uiState.value.formValidationError)
        // 定时没解析也不提交
        vm.updateForm { it.copy(name = "n", agentId = "agent-1", prompt = "p", scheduleInput = "每天九点") }
        vm.saveForm()
        assertTrue(repo.createdInputs.isEmpty())
        assertEquals(AutomationFormError.SCHEDULE_UNRESOLVED, vm.uiState.value.formValidationError)
    }

    @Test
    fun `保存成功关闭表单并整页重拉`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm {
            it.copy(name = "邮件摘要", agentId = "agent-1", prompt = "看邮件", scheduleInput = "0 9 * * *")
        }
        repo.listResults += Result.success(pageOf(listOf("1")))
        vm.saveForm()
        assertEquals(1, repo.createdInputs.size)
        assertEquals("0 9 * * *", repo.createdInputs.first().cron)
        assertEquals("邮件摘要", repo.createdInputs.first().name)
        assertNull(vm.uiState.value.form)
        assertEquals(R.string.automations_created_toast, vm.uiState.value.infoRes)
        // 整页重拉后列表有新条目
        assertEquals(listOf("1"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `保存失败保留表单并透传后端说明`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm {
            it.copy(name = "邮件摘要", agentId = "agent-1", prompt = "看邮件", scheduleInput = "0 9 * * *")
        }
        repo.createResults += Result.failure(IllegalStateException("名称已存在"))
        vm.saveForm()
        assertEquals("名称已存在", vm.uiState.value.formError)
        assertEquals("邮件摘要", vm.uiState.value.form?.name)
        assertFalse(vm.uiState.value.formSaving)
    }

    // ---- 运行记录抽屉 ----

    @Test
    fun `运行记录分页加载并回填最近一次运行`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel()
        repo.runsResults += Result.success(
            AutomationRunPage(
                items = listOf(
                    run("r2", "1", AutomationRunStatus.FAILED),
                    run("r1", "1", AutomationRunStatus.SUCCESS),
                ),
                total = 3,
                page = 1,
                pageSize = 20,
            ),
        )
        vm.openRuns(vm.uiState.value.items.first())
        assertEquals("1" to 1, repo.runsCalls.first())
        assertEquals(2, vm.uiState.value.runs.items.size)
        assertTrue(vm.uiState.value.runs.hasMore)
        assertEquals("自动化1", vm.uiState.value.runs.automationName)
        // 最新一条（失败）回填卡片摘要
        assertEquals(AutomationRunStatus.FAILED, vm.lastRunOf(vm.uiState.value.items.first())?.status)
        // 第三页带重复条目（r2 在第一页出现过）也要去重
        repo.runsResults += Result.success(
            AutomationRunPage(
                items = listOf(run("r3", "1", AutomationRunStatus.SUCCESS), run("r2", "1", AutomationRunStatus.FAILED)),
                total = 3,
                page = 2,
                pageSize = 20,
            ),
        )
        vm.loadMoreRuns()
        assertEquals(listOf("r2", "r1", "r3"), vm.uiState.value.runs.items.map { it.id })
        assertFalse(vm.uiState.value.runs.hasMore)
        vm.dismissRuns()
        assertNull(vm.uiState.value.runs.automationId)
    }

    @Test
    fun `智能体清单为空时页面正常打开`() = listTest {
        repo.listResults += Result.success(pageOf(listOf("1")))
        val vm = viewModel(agents = emptyList())
        assertEquals(emptyList<AgentOption>(), vm.uiState.value.agents)
        assertNull(vm.uiState.value.error)
    }

    // ---- 一次性触发（once）与「结果回到对话」 ----

    /** 用例共用的带会话回传与 deliver 状态的条目构造 */
    private fun onceAutomation(
        id: String,
        enabled: Boolean = true,
        deliverToConversation: Boolean = false,
        conversationId: String? = null,
        lastRunAt: String? = null,
    ) = automation(id, enabled = enabled).copy(
        trigger = AutomationTrigger(AutomationTriggerType.ONCE, cron = null, runAt = "2026-12-25T02:00:00Z"),
        deliverToConversation = deliverToConversation,
        conversationId = conversationId,
        lastRunAt = lastRunAt,
    )

    @Test
    fun `once 草稿切到只跑一次并预填运行时间`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm { it.copy(scheduleInput = "明晚八点跑一次") }
        repo.parseResults += Result.success(
            AutomationDraft(
                name = "跑一次",
                triggerType = AutomationTriggerType.ONCE,
                cron = null,
                runAt = "2026-12-25T20:00:00+08:00",
                prompt = "提示词",
                actions = emptyList(),
            ),
        )
        vm.checkSchedule()
        val form = vm.uiState.value.form!!
        assertEquals(AutomationFormTriggerMode.ONCE, form.triggerMode)
        assertNull(form.parsedCron)
        // RFC3339 带时区 → 本地墙钟（测试环境时区偏移不影响字段非空与时刻换算）
        assertEquals(
            java.time.Instant.parse("2026-12-25T12:00:00Z"),
            form.runAt?.atZone(java.time.ZoneId.systemDefault())?.toInstant(),
        )
        assertNull(vm.uiState.value.scheduleHintRes)
    }

    @Test
    fun `once 草稿缺 run_at 时提示换说法`() = listTest {
        repo.listResults += Result.success(AutomationPage(emptyList(), 0, 1, 20))
        val vm = viewModel()
        vm.openCreate()
        vm.updateForm { it.copy(scheduleInput = "明天跑一次") }
        repo.parseResults += Result.success(
            AutomationDraft(
                name = "跑一次",
                triggerType = AutomationTriggerType.ONCE,
                cron = null,
                runAt = null,
                prompt = "提示词",
                actions = emptyList(),
            ),
        )
        vm.checkSchedule()
        assertEquals(AutomationFormTriggerMode.ONCE, vm.uiState.value.form?.triggerMode)
        assertNull(vm.uiState.value.form?.runAt)
        assertEquals(R.string.automations_parse_no_schedule, vm.uiState.value.scheduleHintRes)
    }

    @Test
    fun `运行记录抽屉可按 ID 直接打开并带回开关数据`() = listTest {
        repo.listResults += Result.success(
            AutomationPage(
                items = listOf(
                    onceAutomation("1", deliverToConversation = true, conversationId = "conv-9"),
                ),
                total = 1,
                page = 1,
                pageSize = 20,
            ),
        )
        val vm = viewModel()
        repo.runsResults += Result.success(AutomationRunPage(emptyList(), 0, 1, 20))
        vm.openRunsById("1", "外部名称")
        assertEquals("1" to 1, repo.runsCalls.first())
        assertEquals("外部名称", vm.uiState.value.runs.automationName)
        assertEquals(true, vm.uiState.value.runs.deliverToConversation)
        assertEquals("conv-9", vm.uiState.value.runs.conversationId)
        assertEquals("1", vm.uiState.value.runs.automationId)
    }

    @Test
    fun `结果回到对话开关切换即 PATCH 并同步列表与提示`() = listTest {
        repo.listResults += Result.success(
            AutomationPage(
                items = listOf(onceAutomation("1", deliverToConversation = false, conversationId = "conv-9")),
                total = 1,
                page = 1,
                pageSize = 20,
            ),
        )
        val vm = viewModel()
        repo.runsResults += Result.success(AutomationRunPage(emptyList(), 0, 1, 20))
        vm.openRuns(vm.uiState.value.items.first())
        assertEquals(false, vm.uiState.value.runs.deliverToConversation)
        vm.setDeliverToConversation(true)
        assertEquals(listOf("1" to true), repo.updateCalls)
        assertEquals(true, vm.uiState.value.runs.deliverToConversation)
        assertEquals(R.string.automations_deliver_on_toast, vm.uiState.value.infoRes)
        // 列表条目同步更新
        assertTrue(vm.uiState.value.items.first().deliverToConversation)
        vm.setDeliverToConversation(false)
        assertEquals(listOf("1" to true, "1" to false), repo.updateCalls)
        assertEquals(R.string.automations_deliver_off_toast, vm.uiState.value.infoRes)
    }

    @Test
    fun `结果回到对话开关失败时状态不动并提示`() = listTest {
        repo.listResults += Result.success(
            AutomationPage(
                items = listOf(onceAutomation("1", deliverToConversation = true, conversationId = "conv-9")),
                total = 1,
                page = 1,
                pageSize = 20,
            ),
        )
        val vm = viewModel()
        repo.runsResults += Result.success(AutomationRunPage(emptyList(), 0, 1, 20))
        vm.openRuns(vm.uiState.value.items.first())
        repo.updateResults += Result.failure(IllegalStateException("保存失败"))
        vm.setDeliverToConversation(false)
        assertEquals("保存失败", vm.uiState.value.actionError)
        assertEquals(true, vm.uiState.value.runs.deliverToConversation)
        assertFalse(vm.uiState.value.runs.deliverToggling)
    }
}
