package com.poachedegg.agentmate.ui.drawer

import com.poachedegg.agentmate.data.repository.AgentRepository
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.data.repository.InboxRepository
import com.poachedegg.agentmate.data.repository.UserRepository
import com.poachedegg.agentmate.data.sync.SyncEventSource
import com.poachedegg.agentmate.model.Agent
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.AgentModelConfig
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.ConversationUsageSummary
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.MessagePage
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.model.User
import com.poachedegg.agentmate.notifications.FakeSystemNotifier
import com.poachedegg.agentmate.notifications.ForegroundTracker
import com.poachedegg.agentmate.notifications.NotificationCenter
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.launch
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
import java.io.File

/**
 * 抽屉 ViewModel（假仓库）：分区装载与组装（三路并行请求全部落定后一次性发布）、
 * 打开时的回顶信号、翻页去重、新对话流程、新建文件夹、列表失败的重试与登出清空。
 * 不连真实服务。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AppDrawerViewModelTest {

    private fun drawerTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 可脚本化的会话仓库 */
    private class StubConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        var mainResult: Result<Conversation> = Result.failure(UnsupportedOperationException())
        val mainCalls = mutableListOf<Int>()
        val createFolderCalls = mutableListOf<String>()
        val createdAgents = mutableListOf<Pair<String, Map<String, String>?>>()
        var createdConversation: Conversation? = null

        /** 列表注入失败（网络故障场景） */
        var listFailure: Boolean = false

        /** 主对话接口的延迟毫秒（虚拟时间，模拟「最近先返回、主对话后到」） */
        var mainDelayMs: Long = 0

        /** 页号 → 固定响应；未命中回空页 */
        val pagesByNumber = mutableMapOf<Int, ConversationPage>()

        /** 置顶筛选（pinned=true）的固定一页 */
        var pinnedPage: List<Conversation> = emptyList()

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> {
            if (listFailure) return Result.failure(RuntimeException("网络不可用"))
            if (pinned == true) return Result.success(ConversationPage(pinnedPage, pinnedPage.size, false))
            pagesByNumber[page]?.let { return Result.success(it) }
            return Result.success(ConversationPage(emptyList(), 0, false))
        }

        override suspend fun getConversation(conversationId: String) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> {
            mainCalls += 1
            if (mainDelayMs > 0) delay(mainDelayMs)
            return mainResult
        }

        override suspend fun usageSummary(conversationId: String) =
            Result.failure<ConversationUsageSummary>(UnsupportedOperationException())

        override suspend fun createConversation(
            agentId: String,
            title: String?,
            variables: Map<String, String>?,
        ): Result<Conversation> {
            createdAgents += agentId to variables
            val created = createdConversation ?: error("测试未注入 createConversation 结果")
            return Result.success(created)
        }

        override suspend fun updateConversation(
            conversationId: String,
            title: String?,
            pinned: Boolean?,
            archived: Boolean?,
            agentId: String?,
            variables: Map<String, String>?,
            memoryEnabled: Boolean?,
        ) = Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun deleteConversation(conversationId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun listMessages(conversationId: String, beforeId: String?, limit: Int) =
            Result.failure<MessagePage>(UnsupportedOperationException())

        override suspend fun stopGeneration(conversationId: String) = Result.success(Unit)

        override suspend fun confirmToolCall(conversationId: String, callId: String, approve: Boolean) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun rateMessage(messageId: String, rating: FeedbackRating) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun deleteMessage(messageId: String) =
            Result.failure<Unit>(UnsupportedOperationException())

        override suspend fun batchDeleteConversations(ids: List<String>) =
            Result.success(BatchDeleteResult(deleted = ids.size))

        override suspend fun listFolders() = Result.success(emptyList<Folder>())

        override suspend fun createFolder(name: String): Result<Folder> {
            createFolderCalls += name
            return Result.success(
                Folder(
                    id = "f-1",
                    name = name,
                    conversationCount = 0,
                    createdAt = "2026-01-01T00:00:00Z",
                    updatedAt = "2026-01-01T00:00:00Z",
                ),
            )
        }

        override suspend fun renameFolder(folderId: String, name: String) =
            Result.failure<Folder>(UnsupportedOperationException())

        override suspend fun deleteFolder(folderId: String) = Result.success(Unit)

        override suspend fun moveConversationToFolder(conversationId: String, folderId: String?) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun uploadImage(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun uploadDocument(bytes: ByteArray, fileName: String, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun presignedUrl(fileId: String) =
            Result.failure<String>(UnsupportedOperationException())

        override suspend fun openChatStream(
            request: ChatStreamRequest,
            lastEventId: String?,
            onEvent: (ChatEvent) -> Unit,
        ) = throw UnsupportedOperationException()
    }

    /** 同步事件源桩：agent.updated 用例直接注入事件 */
    private class FakeSyncEventSource : SyncEventSource {
        val flow = MutableSharedFlow<SyncEvent>(extraBufferCapacity = 8)
        override val events: SharedFlow<SyncEvent> = flow

        fun emit(event: SyncEvent) {
            flow.tryEmit(event)
        }
    }

    private class FakeAgentRepository(private val agents: List<Agent>) : AgentRepository {
        /** agent.updated 用例脚本的事件后最新智能体；id 不符或未脚本时按失败处理 */
        var latestOnGet: Agent? = null

        override suspend fun listAgents() = Result.success(agents)
        override suspend fun getAgent(agentId: String): Result<Agent> =
            latestOnGet?.takeIf { it.id == agentId }?.let { Result.success(it) }
                ?: Result.failure(UnsupportedOperationException())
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

    private class FakeUserRepository(private val user: User) : UserRepository {
        val avatarUrlCalls = mutableListOf<String>()

        /** 拉取资料的结果脚本：null 时按成功处理（既有用例口径） */
        var currentUserResult: Result<User>? = null

        override suspend fun getCurrentUser(): Result<User> = currentUserResult ?: Result.success(user)
        override suspend fun updateProfile(nickname: String?, avatarFileId: String?) =
            Result.failure<User>(UnsupportedOperationException())
        override suspend fun changePassword(oldPassword: String, newPassword: String) =
            Result.failure<Unit>(UnsupportedOperationException())
        override suspend fun uploadAvatar(file: File, mimeType: String) =
            Result.failure<String>(UnsupportedOperationException())
        override suspend fun fetchAvatarUrl(fileId: String): Result<String> {
            avatarUrlCalls += fileId
            return Result.success("http://example.com/$fileId")
        }
    }

    /** 记录与脚本账号资料缓存的桩：预置 cached 模拟「离线冷启动时库里已有」 */
    private class FakeProfileCache : com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore {
        var cached: com.poachedegg.agentmate.data.local.cache.CachedAccountProfile? = null

        override suspend fun putUser(user: User) {}
        override suspend fun putAvatarUrl(fileId: String, url: String) {}
        override suspend fun read() = cached
        override suspend fun clear() {
            cached = null
        }
    }

    private class FakeInboxRepository(private val unread: Int) : InboxRepository {
        override suspend fun list(
            kind: com.poachedegg.agentmate.data.remote.dto.InboxKind?,
            state: com.poachedegg.agentmate.data.remote.dto.InboxState?,
            type: String?,
            page: Int,
            pageSize: Int,
        ) = Result.failure<com.poachedegg.agentmate.data.remote.dto.InboxPage>(UnsupportedOperationException())

        override suspend fun summary() = Result.success(
            com.poachedegg.agentmate.data.remote.dto.InboxSummary(
                unread = unread,
                openTotal = 0,
                openConfirms = 0,
                openReminders = 0,
                byKind = emptyMap(),
            ),
        )

        override suspend fun markRead(notificationId: String) =
            Result.failure<com.poachedegg.agentmate.data.remote.dto.InboxItem>(UnsupportedOperationException())
        override suspend fun archive(notificationId: String) =
            Result.failure<com.poachedegg.agentmate.data.remote.dto.InboxItem>(UnsupportedOperationException())
        override suspend fun restore(notificationId: String) =
            Result.failure<com.poachedegg.agentmate.data.remote.dto.InboxItem>(UnsupportedOperationException())
        override suspend fun act(
            notificationId: String,
            action: com.poachedegg.agentmate.data.remote.dto.InboxAction,
            snoozeMinutes: Int?,
        ) = Result.failure<com.poachedegg.agentmate.data.remote.dto.InboxItem>(UnsupportedOperationException())
        override suspend fun markAllRead() = Result.success(Unit)
        override suspend fun archiveAll(kind: com.poachedegg.agentmate.data.remote.dto.InboxKind?, state: com.poachedegg.agentmate.data.remote.dto.InboxState?) =
            Result.success(0)
    }

    private fun conversation(
        id: String,
        pinned: Boolean = false,
        isMain: Boolean = false,
    ) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = "会话 $id",
        pinned = pinned,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    private fun agent(id: String, variables: List<String> = emptyList()) = Agent(
        id = id,
        name = "智能体$id",
        description = "",
        avatarFileId = null,
        variables = variables,
        systemPrompt = "",
        modelConfig = AgentModelConfig("p", "m", 0.7, 1.0, 1024),
        greeting = "",
        suggestedQuestions = emptyList(),
        enabledTools = emptyList(),
        isBuiltin = false,
    )

    private class Rig(
        val repo: StubConversationRepository,
        val agentRepo: FakeAgentRepository,
        val sync: FakeSyncEventSource,
        val userRepo: FakeUserRepository,
        val profileCache: FakeProfileCache,
        val vm: AppDrawerViewModel,
        val center: NotificationCenter,
    )

    private fun TestScope.newRig(
        repo: StubConversationRepository = StubConversationRepository(),
        agents: List<Agent> = emptyList(),
        sync: FakeSyncEventSource = FakeSyncEventSource(),
    ): Rig {
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        val agentRepo = FakeAgentRepository(agents)
        val userRepo = FakeUserRepository(
            User(
                id = "u-1",
                email = "u@example.com",
                nickname = "测试用户",
                avatarFileId = "file-9",
                role = "user",
            ),
        )
        val profileCache = FakeProfileCache()
        val vm = AppDrawerViewModel(
            conversationRepository = repo,
            agentRepository = agentRepo,
            userRepository = userRepo,
            inboxRepository = FakeInboxRepository(unread = 7),
            notificationCenter = center,
            syncEventSource = sync,
            profileCache = profileCache,
        )
        advanceUntilIdle()
        return Rig(repo, agentRepo, sync, userRepo, profileCache, vm, center)
    }

    @Test
    fun `打开抽屉装载三分区_角标与资料`() = drawerTest {
        val repo = StubConversationRepository()
        val main = conversation("c-main", isMain = true)
        repo.mainResult = Result.success(main)
        repo.pinnedPage = listOf(conversation("c-p1", pinned = true))
        repo.pagesByNumber[1] = ConversationPage(
            listOf(main, conversation("c-p1", pinned = true), conversation("c-1"), conversation("c-2")),
            total = 4,
            hasMore = true,
        )
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertEquals("c-main", state.main?.id)
        assertEquals(listOf("c-p1"), state.pinned.map { it.id })
        assertEquals(listOf("c-1", "c-2"), state.recent.map { it.id })
        assertTrue(state.hasMore)
        assertFalse(state.isLoading)
        assertEquals("测试用户", state.nickname)
        assertEquals("http://example.com/file-9", state.avatarUrl)
        assertEquals(7, rig.vm.unreadCount.value)
    }

    @Test
    fun `最近先返回主对话后到_只发一次完整状态`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        // 主对话接口慢于列表接口：状态流里不允许出现「有列表数据但没有主对话」的中间态
        repo.mainDelayMs = 5_000
        repo.pinnedPage = listOf(conversation("c-p1", pinned = true))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        val rig = newRig(repo)
        val emissions = mutableListOf<AppDrawerUiState>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            rig.vm.uiState.collect { emissions += it }
        }

        rig.vm.onOpen()
        advanceUntilIdle()

        // 带数据的发布只有最终一次，且分区与转圈结束并进同一次更新
        val complete = emissions.filter { it.recent.isNotEmpty() || it.pinned.isNotEmpty() }
        assertEquals(1, complete.size)
        assertEquals("c-main", complete.single().main?.id)
        assertEquals(listOf("c-p1"), complete.single().pinned.map { it.id })
        assertEquals(listOf("c-1"), complete.single().recent.map { it.id })
        assertFalse(complete.single().isLoading)
        assertTrue(emissions.none { it.main == null && (it.recent.isNotEmpty() || it.pinned.isNotEmpty()) })
        assertFalse(rig.vm.uiState.value.isLoading)
    }

    @Test
    fun `打开抽屉递增回顶信号`() = drawerTest {
        val rig = newRig()
        assertEquals(0, rig.vm.scrollToTop.value)

        rig.vm.onOpen()
        advanceUntilIdle()
        assertEquals(1, rig.vm.scrollToTop.value)

        // 已有数据的静默刷新同样递增：每次打开都把列表拉回顶部
        rig.vm.onOpen()
        advanceUntilIdle()
        assertEquals(2, rig.vm.scrollToTop.value)
    }

    @Test
    fun `最近滚到底翻页并去重`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 3, hasMore = true)
        repo.pagesByNumber[2] = ConversationPage(
            // 翻页漂移：第二页重复带回 c-1，还要排除置顶区已有的 c-p1
            listOf(conversation("c-1"), conversation("c-2")),
            total = 3,
            hasMore = false,
        )
        repo.pinnedPage = listOf(conversation("c-p1", pinned = true))
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()
        rig.vm.loadMore()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertEquals(listOf("c-1", "c-2"), state.recent.map { it.id })
        assertEquals(listOf("c-p1"), state.pinned.map { it.id })
        assertFalse(state.hasMore)
        assertFalse(state.isLoadingMore)
    }

    @Test
    fun `取或建失败不阻塞分区装载`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.failure(RuntimeException("网络不可用"))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertNull(state.main)
        assertEquals(listOf("c-1"), state.recent.map { it.id })
        assertNull(state.error)
    }

    @Test
    fun `列表拉失败给错误态_重试走完整装载`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        repo.listFailure = true
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()
        assertEquals("网络不可用", rig.vm.uiState.value.error)

        repo.listFailure = false
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertNull(state.error)
        assertEquals("c-main", state.main?.id)
        assertEquals(listOf("c-1"), state.recent.map { it.id })
    }

    @Test
    fun `新对话_选无变量智能体直接建会话并发事件`() = drawerTest {
        val rig = newRig(agents = listOf(agent("a-1")))
        rig.repo.createdConversation = conversation("c-new")
        val opened = mutableListOf<String>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) {
            rig.vm.events.collect { if (it is AppDrawerEvent.OpenConversation) opened += it.conversationId }
        }

        rig.vm.createNewChat()
        advanceUntilIdle()
        assertTrue(rig.vm.uiState.value.showAgentPicker)
        assertTrue(rig.vm.uiState.value.agents.isNotEmpty())

        rig.vm.onAgentSelected(rig.vm.uiState.value.agents.first())
        advanceUntilIdle()

        assertFalse(rig.vm.uiState.value.showAgentPicker)
        assertEquals(listOf("a-1" to emptyMap<String, String>()), rig.repo.createdAgents)
        assertEquals(listOf("c-new"), opened)
        // 新建的会话前置进最近区（非置顶非主对话）
        assertEquals("c-new", rig.vm.uiState.value.recent.firstOrNull()?.id)
    }

    @Test
    fun `新对话_带变量智能体先弹表单确认后再建`() = drawerTest {
        val rig = newRig(agents = listOf(agent("a-2", variables = listOf("称呼"))))
        rig.repo.createdConversation = conversation("c-new-2")

        rig.vm.createNewChat()
        advanceUntilIdle()
        rig.vm.onAgentSelected(rig.vm.uiState.value.agents.first())

        assertEquals("a-2", rig.vm.uiState.value.pendingVariablesAgent?.id)
        assertTrue(rig.repo.createdAgents.isEmpty())

        rig.vm.confirmVariablesForm(mapOf("称呼" to "老板"))
        advanceUntilIdle()

        assertEquals(listOf("a-2" to mapOf("称呼" to "老板")), rig.repo.createdAgents)
        assertNull(rig.vm.uiState.value.pendingVariablesAgent)
    }

    @Test
    fun `新建文件夹调仓库并关对话框`() = drawerTest {
        val rig = newRig()
        rig.vm.openCreateFolder()
        assertTrue(rig.vm.uiState.value.showCreateFolder)

        rig.vm.createFolder("工作")
        advanceUntilIdle()

        assertEquals(listOf("工作"), rig.repo.createFolderCalls)
        assertFalse(rig.vm.uiState.value.showCreateFolder)
    }

    @Test
    fun `登出清空抽屉数据`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        repo.pinnedPage = listOf(conversation("c-p1", pinned = true))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = true)
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()
        rig.vm.clear()

        val state = rig.vm.uiState.value
        assertNull(state.main)
        assertTrue(state.pinned.isEmpty())
        assertTrue(state.recent.isEmpty())
        assertTrue(state.nickname.isEmpty())
        assertNull(state.avatarUrl)
        assertFalse(state.hasMore)
    }

    @Test
    fun `再次打开静默刷新不清空已有数据`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        val rig = newRig(repo)

        rig.vm.onOpen()
        advanceUntilIdle()
        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertFalse(state.isLoading)
        assertEquals(listOf("c-1"), state.recent.map { it.id })
    }

    @Test
    fun `agent_updated 重拉后摘要的主题色就地更新`() = drawerTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main", isMain = true))
        repo.pinnedPage = listOf(conversation("c-p1", pinned = true))
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        val rig = newRig(repo, agents = listOf(agent("a-1")))

        rig.vm.onOpen()
        advanceUntilIdle()
        // 选择清单在「新对话」展开时才装载，这里先铺上
        rig.vm.createNewChat()
        advanceUntilIdle()

        // 初始：三个分区的摘要都还没有主题色（老形态，只同步头像地址的口径）
        assertNull(rig.vm.uiState.value.main?.agent?.themeColor)
        assertNull(rig.vm.uiState.value.pinned.single().agent.themeColor)
        assertNull(rig.vm.uiState.value.recent.single().agent.themeColor)
        assertNull(rig.vm.uiState.value.agents.single().themeColor)

        // agent.updated 到达：重拉的智能体带上了主题色（服务端提取完成 / 内置预设）
        rig.agentRepo.latestOnGet =
            agent("a-1").copy(avatarUrl = "https://cdn/a-1.png", themeColor = "#fdd450")
        rig.sync.emit(SyncEvent.AgentUpdated("a-1"))
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertEquals("#fdd450", state.main?.agent?.themeColor)
        assertEquals("#fdd450", state.pinned.single().agent.themeColor)
        assertEquals("#fdd450", state.recent.single().agent.themeColor)
        assertEquals("#fdd450", state.agents.single().themeColor)
        assertEquals("https://cdn/a-1.png", state.recent.single().agent.avatarUrl)

        // 重复事件幂等：结果不变
        rig.sync.emit(SyncEvent.AgentUpdated("a-1"))
        advanceUntilIdle()
        assertEquals("#fdd450", rig.vm.uiState.value.recent.single().agent.themeColor)
    }

    @Test
    fun `agent_updated 重拉失败时摘要保持原样`() = drawerTest {
        val repo = StubConversationRepository()
        repo.pagesByNumber[1] = ConversationPage(listOf(conversation("c-1")), total = 1, hasMore = false)
        val rig = newRig(repo, agents = listOf(agent("a-1")))

        rig.vm.onOpen()
        advanceUntilIdle()

        // 没有脚本最新智能体：getAgent 失败，摘要原样保留（不崩、不丢会话）
        rig.sync.emit(SyncEvent.AgentUpdated("a-1"))
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertEquals(listOf("c-1"), state.recent.map { it.id })
        assertNull(state.recent.single().agent.themeColor)
    }

    @Test
    fun `资料拉取失败时回退缓存的昵称与头像`() = drawerTest {
        val rig = newRig()
        // 离线缓存里已有上次在线拿到的资料
        rig.profileCache.cached = com.poachedegg.agentmate.data.local.cache.CachedAccountProfile(
            userId = "u-1",
            email = "u@example.com",
            nickname = "缓存昵称",
            avatarFileId = "file-9",
            avatarUrl = "http://example.com/file-9",
        )

        // 断网：资料拉取失败
        rig.userRepo.currentUserResult = Result.failure(java.io.IOException("网络不可用"))
        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertEquals("缓存昵称", state.nickname)
        assertEquals("http://example.com/file-9", state.avatarUrl)
    }

    @Test
    fun `资料拉取失败且无缓存时保持通用占位`() = drawerTest {
        val rig = newRig()
        rig.userRepo.currentUserResult = Result.failure(java.io.IOException("网络不可用"))
        rig.vm.onOpen()
        advanceUntilIdle()

        val state = rig.vm.uiState.value
        assertTrue(state.nickname.isEmpty())
        assertNull(state.avatarUrl)
    }
}
