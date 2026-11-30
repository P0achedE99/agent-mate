package com.poachedegg.agentmate.ui.knowledge

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBasePage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseVisibility
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunkPage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentPage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatusCounts
import com.poachedegg.agentmate.data.repository.KnowledgeRepository
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 知识库列表页 ViewModel 单测（假仓库，不连真实服务）：三态、下拉刷新、
 * 分页合并、新建表单的校验与保存（成功 / 后端失败）、删除的成功与 409
 * 挂载被拒（业务码映射出挂载数）后的级联删除。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class KnowledgeBaseListViewModelTest {

    private fun listTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        kotlinx.coroutines.Dispatchers.setMain(main)
        try {
            return kotlinx.coroutines.test.runTest(main) { block() }
        } finally {
            kotlinx.coroutines.Dispatchers.resetMain()
        }
    }

    /** 用例共用的知识库构造 */
    private fun kb(id: String) = KnowledgeBase(
        id = id,
        name = "知识库$id",
        description = "",
        visibility = KnowledgeBaseVisibility.PRIVATE,
        isOwner = true,
        rerank = true,
        documentCount = 0,
        chunkCount = 0,
        statusCounts = KnowledgeDocumentStatusCounts(),
        updatedAt = "2026-11-27T10:00:00+08:00",
    )

    private fun pageOf(vararg items: KnowledgeBase, total: Int = items.size) =
        KnowledgeBasePage(items = items.toList(), total = total, page = 1, pageSize = 20)

    /** 知识库假仓库：记录调用，结果按队列吐出，队列空时返回成功空页 */
    private class FakeKnowledgeRepository : KnowledgeRepository {
        val listCalls = mutableListOf<Int>()
        val listResults = ArrayDeque<Result<KnowledgeBasePage>>()
        val createdInputs = mutableListOf<KnowledgeBaseCreateInput>()
        val createResults = ArrayDeque<Result<KnowledgeBase>>()
        val getCalls = mutableListOf<String>()
        val getResults = ArrayDeque<Result<KnowledgeBase>>()
        val deleteCalls = mutableListOf<Pair<String, Boolean>>()
        val deleteResults = ArrayDeque<Result<Unit>>()

        override suspend fun list(page: Int, pageSize: Int): Result<KnowledgeBasePage> {
            listCalls += page
            return listResults.removeFirstOrNull()
                ?: Result.success(KnowledgeBasePage(emptyList(), 0, page, pageSize))
        }

        override suspend fun create(input: KnowledgeBaseCreateInput): Result<KnowledgeBase> {
            createdInputs += input
            return createResults.removeFirstOrNull() ?: Result.success(kbForCreate("new"))
        }

        private fun kbForCreate(id: String) = KnowledgeBase(
            id = id,
            name = "",
            description = "",
            visibility = KnowledgeBaseVisibility.PRIVATE,
            isOwner = true,
            rerank = true,
            documentCount = 0,
            chunkCount = 0,
            statusCounts = KnowledgeDocumentStatusCounts(),
            updatedAt = "",
        )

        override suspend fun get(kbId: String): Result<KnowledgeBase> {
            getCalls += kbId
            return getResults.removeFirstOrNull() ?: Result.success(kbForCreate(kbId))
        }

        override suspend fun delete(kbId: String, cascade: Boolean): Result<Unit> {
            deleteCalls += kbId to cascade
            return deleteResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun listDocuments(
            kbId: String,
            page: Int,
            pageSize: Int,
        ): Result<KnowledgeDocumentPage> = Result.success(
            KnowledgeDocumentPage(emptyList(), 0, page, pageSize),
        )

        override suspend fun uploadFile(
            bytes: ByteArray,
            fileName: String,
            mimeType: String,
        ): Result<String> = Result.success("file-1")

        override suspend fun addDocument(
            kbId: String,
            fileId: String,
            title: String?,
        ): Result<KnowledgeDocument> = throw UnsupportedOperationException()

        override suspend fun getDocument(kbId: String, docId: String): Result<KnowledgeDocument> =
            throw UnsupportedOperationException()

        override suspend fun deleteDocument(kbId: String, docId: String): Result<Unit> = Result.success(Unit)

        override suspend fun listChunks(
            kbId: String,
            docId: String,
            page: Int,
            pageSize: Int,
        ): Result<KnowledgeChunkPage> = throw UnsupportedOperationException()
    }

    private lateinit var repo: FakeKnowledgeRepository

    @Before
    fun setUp() {
        repo = FakeKnowledgeRepository()
    }

    @Test
    fun `首屏加载成功进入列表态`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1"), kb("kb-2")))
        val vm = KnowledgeBaseListViewModel(repo)

        assertFalse(vm.uiState.value.isLoading)
        assertEquals(2, vm.uiState.value.items.size)
        assertEquals(2, vm.uiState.value.total)
        assertFalse(vm.uiState.value.hasMore)
    }

    @Test
    fun `首屏加载失败进入失败态可重试`() = listTest {
        repo.listResults += Result.failure(RuntimeException("网络开小差了"))
        val vm = KnowledgeBaseListViewModel(repo)

        assertEquals("网络开小差了", vm.uiState.value.error)

        repo.listResults += Result.success(pageOf(kb("kb-1")))
        vm.refresh()
        assertNull(vm.uiState.value.error)
        assertEquals(1, vm.uiState.value.items.size)
    }

    @Test
    fun `下拉刷新失败保留旧列表并提示`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1")))
        val vm = KnowledgeBaseListViewModel(repo)

        repo.listResults += Result.failure(RuntimeException("网络开小差了"))
        vm.pullRefresh()
        assertFalse(vm.uiState.value.isRefreshing)
        assertEquals(1, vm.uiState.value.items.size)
        assertNotNull(vm.uiState.value.actionError)
    }

    @Test
    fun `加载更多按 id 合并去重`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1"), total = 3))
        repo.listResults += Result.success(
            KnowledgeBasePage(listOf(kb("kb-1"), kb("kb-2"), kb("kb-3")), total = 3, page = 2, pageSize = 20),
        )
        val vm = KnowledgeBaseListViewModel(repo)
        vm.loadMore()

        // 翻页期间 kb-1 又出现在第二页，按 id 去重后不再重复
        assertEquals(listOf("kb-1", "kb-2", "kb-3"), vm.uiState.value.items.map { it.id })
        assertFalse(vm.uiState.value.hasMore)
        assertEquals(listOf(1, 2), repo.listCalls)
    }

    @Test
    fun `保存表单 - 校验失败不发请求`() = listTest {
        val vm = KnowledgeBaseListViewModel(repo)
        vm.openCreate()
        vm.updateForm { it.copy(name = "") }
        vm.saveForm()

        assertEquals(KnowledgeFormError.NAME_REQUIRED, vm.uiState.value.formValidationError)
        assertEquals(0, repo.createdInputs.size)
        assertNotNull(vm.uiState.value.form)
    }

    @Test
    fun `保存表单 - 成功关表单置顶新条目`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1")))
        val vm = KnowledgeBaseListViewModel(repo)
        vm.openCreate()
        vm.updateForm { it.copy(name = "新库", description = "说明", shared = true) }
        repo.createResults += Result.success(kb("kb-new"))
        vm.saveForm()

        assertNull(vm.uiState.value.form)
        assertEquals(R.string.knowledge_created_toast, vm.uiState.value.infoRes)
        assertEquals(listOf("kb-new", "kb-1"), vm.uiState.value.items.map { it.id })
        // 提交入参与契约一致：共享时 visibility=shared 由仓库层换算
        assertEquals("新库", repo.createdInputs.single().name)
        assertEquals("说明", repo.createdInputs.single().description)
        assertTrue(repo.createdInputs.single().shared)
    }

    @Test
    fun `保存表单 - 后端失败保留表单并提示`() = listTest {
        val vm = KnowledgeBaseListViewModel(repo)
        vm.openCreate()
        vm.updateForm { it.copy(name = "新库") }
        repo.createResults += Result.failure(RuntimeException("名称已存在"))
        vm.saveForm()

        assertNotNull(vm.uiState.value.form)
        assertEquals("名称已存在", vm.uiState.value.formError)
        assertFalse(vm.uiState.value.formSaving)
    }

    @Test
    fun `删除成功移除条目`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1"), kb("kb-2")))
        val vm = KnowledgeBaseListViewModel(repo)
        vm.requestDelete(vm.uiState.value.items.first())

        vm.confirmDelete()
        assertNull(vm.uiState.value.deleteTarget)
        assertEquals(R.string.knowledge_deleted_toast, vm.uiState.value.infoRes)
        assertEquals(listOf("kb-2"), vm.uiState.value.items.map { it.id })
        assertEquals("kb-1" to false, repo.deleteCalls.single())
    }

    @Test
    fun `删除被 409 拒绝映射出挂载数并级联删除`() = listTest {
        repo.listResults += Result.success(pageOf(kb("kb-1")))
        val vm = KnowledgeBaseListViewModel(repo)
        vm.requestDelete(vm.uiState.value.items.first())

        // 契约：409 且 data.agent_count 是挂载它的智能体数
        val conflict = kotlinx.serialization.json.buildJsonObject {
            put("agent_count", kotlinx.serialization.json.JsonPrimitive(2))
        }
        repo.deleteResults += Result.failure(ApiException(businessCode = 12101, message = "有智能体在用", data = conflict))
        vm.confirmDelete()
        assertFalse(vm.uiState.value.deleting)
        assertNull(vm.uiState.value.actionError)
        assertEquals(2, vm.uiState.value.deleteBlockedAgentCount)
        assertNotNull(vm.uiState.value.deleteTarget)

        // 用户选择级联：先取消挂载再删，成功后移除条目
        repo.deleteResults += Result.success(Unit)
        vm.confirmDeleteCascade()
        assertNull(vm.uiState.value.deleteTarget)
        assertNull(vm.uiState.value.deleteBlockedAgentCount)
        assertEquals(0, vm.uiState.value.items.size)
        assertEquals(listOf("kb-1" to false, "kb-1" to true), repo.deleteCalls)
    }
}
