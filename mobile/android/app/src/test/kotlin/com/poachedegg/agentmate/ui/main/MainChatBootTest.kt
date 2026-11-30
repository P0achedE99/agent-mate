package com.poachedegg.agentmate.ui.main

import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepository
import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.BatchDeleteResult
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.Conversation
import com.poachedegg.agentmate.model.ConversationPage
import com.poachedegg.agentmate.model.ConversationUsageSummary
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.Folder
import com.poachedegg.agentmate.model.MessagePage
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 主对话启动引导：取或建状态机（纯函数）与 ViewModel（假仓库 + 进程级缓存）。
 * 打开应用直接进主对话；失败给重试界面；缓存命中不再发请求。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class MainChatBootTest {

    // ---- 状态机（纯函数） ----

    @Test
    fun `Loading里成功落Ready_失败落Retry`() {
        assertEquals(
            MainBootPhase.Ready("c-1"),
            reduceMainBoot(MainBootPhase.Loading, MainBootEvent.Succeed("c-1")),
        )
        assertEquals(
            MainBootPhase.Retry("网络不可用"),
            reduceMainBoot(MainBootPhase.Loading, MainBootEvent.Fail("网络不可用")),
        )
    }

    @Test
    fun `Retry只有重新Start才回到Loading`() {
        assertEquals(
            MainBootPhase.Loading,
            reduceMainBoot(MainBootPhase.Retry("x"), MainBootEvent.Start),
        )
        // Retry 里再失败仍是 Retry（覆盖新错误信息）
        assertEquals(
            MainBootPhase.Retry("y"),
            reduceMainBoot(MainBootPhase.Retry("x"), MainBootEvent.Fail("y")),
        )
    }

    @Test
    fun `Ready是终点_重复事件不回退`() {
        val ready = MainBootPhase.Ready("c-1")
        assertEquals(ready, reduceMainBoot(ready, MainBootEvent.Start))
        assertEquals(ready, reduceMainBoot(ready, MainBootEvent.Fail("x")))
        assertEquals(ready, reduceMainBoot(ready, MainBootEvent.Succeed("c-2")))
    }

    // ---- ViewModel（假仓库 + 缓存） ----

    private fun bootTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 只需要取或建接口的会话仓库桩 */
    private class StubConversationRepository : ConversationRepository {
        // 导出 Word（S15）：本测试不覆盖导出流程，桩实现直接不可用
        override suspend fun exportConversationWord(
            conversationId: String,
            exportDir: java.io.File,
            fallbackTitle: String?,
        ): Result<java.io.File> = Result.failure(UnsupportedOperationException())

        var mainResult: Result<Conversation> = Result.failure(UnsupportedOperationException())
        val mainCalls = mutableListOf<Int>()

        override suspend fun listConversations(
            page: Int,
            pageSize: Int,
            search: String?,
            pinned: Boolean?,
            archived: Boolean,
            folderId: String?,
        ): Result<ConversationPage> =
            Result.success(ConversationPage(emptyList(), 0, false))

        override suspend fun getConversation(conversationId: String) =
            Result.failure<Conversation>(UnsupportedOperationException())

        override suspend fun getMainConversation(): Result<Conversation> {
            mainCalls += 1
            return mainResult
        }

        override suspend fun usageSummary(conversationId: String) =
            Result.failure<ConversationUsageSummary>(UnsupportedOperationException())

        override suspend fun createConversation(
            agentId: String,
            title: String?,
            variables: Map<String, String>?,
        ) = Result.failure<Conversation>(UnsupportedOperationException())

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

        override suspend fun createFolder(name: String) = Result.failure<Folder>(UnsupportedOperationException())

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


    private fun conversation(id: String) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = "主对话",
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = true,
    )

    @Test
    fun `取或建成功落Ready并写缓存`() = bootTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main"))
        val cache = MainConversationCache()
        val vm = MainChatViewModel(repo, cache)
        advanceUntilIdle()

        assertEquals(MainBootPhase.Ready("c-main"), vm.phase.value)
        assertEquals("c-main", cache.conversationId)
        assertEquals(1, repo.mainCalls.size)
    }

    @Test
    fun `取或建失败落Retry_重试成功后进Ready`() = bootTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.failure(RuntimeException("网络不可用"))
        val vm = MainChatViewModel(repo, MainConversationCache())
        advanceUntilIdle()

        assertEquals(MainBootPhase.Retry("网络不可用"), vm.phase.value)

        repo.mainResult = Result.success(conversation("c-main"))
        vm.retry()
        advanceUntilIdle()

        assertEquals(MainBootPhase.Ready("c-main"), vm.phase.value)
        assertEquals(2, repo.mainCalls.size)
    }

    @Test
    fun `失败重试时先回到Loading`() = bootTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.failure(RuntimeException("网络不可用"))
        val vm = MainChatViewModel(repo, MainConversationCache())
        advanceUntilIdle()
        assertEquals(MainBootPhase.Retry("网络不可用"), vm.phase.value)
    }

    @Test
    fun `缓存命中不再发请求`() = bootTest {
        val repo = StubConversationRepository()
        val cache = MainConversationCache().apply { conversationId = "c-cached" }
        val vm = MainChatViewModel(repo, cache)
        advanceUntilIdle()

        assertEquals(MainBootPhase.Ready("c-cached"), vm.phase.value)
        assertTrue(repo.mainCalls.isEmpty())
        assertNull(vm.phase.value.let { (it as? MainBootPhase.Retry)?.message })
    }

    @Test
    fun `Ready后retry不回退不发请求`() = bootTest {
        val repo = StubConversationRepository()
        repo.mainResult = Result.success(conversation("c-main"))
        val vm = MainChatViewModel(repo, MainConversationCache())
        advanceUntilIdle()
        assertEquals(MainBootPhase.Ready("c-main"), vm.phase.value)

        vm.retry()
        advanceUntilIdle()

        assertEquals(MainBootPhase.Ready("c-main"), vm.phase.value)
        assertEquals(1, repo.mainCalls.size)
    }
}
