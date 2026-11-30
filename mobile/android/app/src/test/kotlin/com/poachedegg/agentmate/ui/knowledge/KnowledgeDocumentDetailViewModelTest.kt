package com.poachedegg.agentmate.ui.knowledge

import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseVisibility
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunk
import com.poachedegg.agentmate.data.remote.dto.KnowledgeChunkPage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentKind
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentPage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentSource
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatus
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatusCounts
import com.poachedegg.agentmate.data.repository.KnowledgeRepository
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.TestResult
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.setMain
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 文档详情页 ViewModel 单测（假仓库，不连真实服务）：详情与分块三态、
 * 分块翻页合并、删除成功发事件回列表、失败透出中文说明、处理中 3 秒轮询
 * 到 ready 后自动补拉分块。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class KnowledgeDocumentDetailViewModelTest {

    private fun detailTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    private fun doc(status: KnowledgeDocumentStatus, chunkCount: Int = 0) = KnowledgeDocument(
        id = "d-1",
        knowledgeBaseId = "kb-1",
        title = "产品手册",
        source = KnowledgeDocumentSource.UPLOAD,
        sourceUrl = null,
        filename = "手册.pdf",
        contentType = "application/pdf",
        sizeBytes = 4096,
        kind = KnowledgeDocumentKind.PDF,
        status = status,
        stage = null,
        progress = 0,
        errorMessage = null,
        ocrApplied = false,
        pageCount = 2,
        chunkCount = chunkCount,
        tokenCount = 100,
        charCount = 200,
        attempts = 1,
        createdAt = "2026-11-27T10:00:00+08:00",
        updatedAt = "2026-11-27T10:00:00+08:00",
    )

    private fun chunk(index: Int) = KnowledgeChunk(
        id = "c-$index",
        documentId = "d-1",
        chunkIndex = index,
        content = "第 $index 块正文",
        page = 1,
        section = null,
        tokenCount = 64,
    )

    /** 知识库假仓库：记录调用，结果按队列吐出，队列空时给成功默认值 */
    private class FakeKnowledgeRepository : KnowledgeRepository {
        val getDocCalls = mutableListOf<String>()
        val getDocResults = ArrayDeque<Result<KnowledgeDocument>>()
        val chunkCalls = mutableListOf<Pair<Int, Int>>()
        val chunkResults = ArrayDeque<Result<KnowledgeChunkPage>>()
        val deleteCalls = mutableListOf<String>()
        val deleteResults = ArrayDeque<Result<Unit>>()

        override suspend fun list(page: Int, pageSize: Int) = throw UnsupportedOperationException()

        override suspend fun create(input: com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput) =
            throw UnsupportedOperationException()

        override suspend fun get(kbId: String): Result<KnowledgeBase> = throw UnsupportedOperationException()

        override suspend fun delete(kbId: String, cascade: Boolean) = throw UnsupportedOperationException()

        override suspend fun listDocuments(kbId: String, page: Int, pageSize: Int): Result<KnowledgeDocumentPage> =
            Result.success(KnowledgeDocumentPage(emptyList(), 0, page, pageSize))

        override suspend fun uploadFile(bytes: ByteArray, fileName: String, mimeType: String) =
            throw UnsupportedOperationException()

        override suspend fun addDocument(kbId: String, fileId: String, title: String?) =
            throw UnsupportedOperationException()

        override suspend fun getDocument(kbId: String, docId: String): Result<KnowledgeDocument> {
            getDocCalls += docId
            return getDocResults.removeFirstOrNull() ?: Result.success(docDefault())
        }

        private fun docDefault() = KnowledgeDocumentDetailViewModelTestHelper.pendingDoc()

        override suspend fun deleteDocument(kbId: String, docId: String): Result<Unit> {
            deleteCalls += docId
            return deleteResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun listChunks(kbId: String, docId: String, page: Int, pageSize: Int): Result<KnowledgeChunkPage> {
            chunkCalls += page to pageSize
            return chunkResults.removeFirstOrNull()
                ?: Result.success(KnowledgeChunkPage(emptyList(), 0, page, pageSize))
        }
    }

    private lateinit var repo: FakeKnowledgeRepository

    @Before
    fun setUp() {
        repo = FakeKnowledgeRepository()
    }

    private fun newVm(): KnowledgeDocumentDetailViewModel =
        KnowledgeDocumentDetailViewModel(
            androidx.lifecycle.SavedStateHandle(mapOf("kbId" to "kb-1", "docId" to "d-1")),
            repo,
        )

    @Test
    fun `首屏加载详情与分块`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY, chunkCount = 3))
        repo.chunkResults += Result.success(
            KnowledgeChunkPage(listOf(chunk(0), chunk(1)), total = 3, page = 1, pageSize = 20),
        )
        val vm = newVm()

        assertFalse(vm.uiState.value.isLoading)
        assertEquals("产品手册", vm.uiState.value.doc?.title)
        assertEquals(2, vm.uiState.value.chunks.size)
        assertTrue(vm.uiState.value.hasMoreChunks)
        assertEquals(1 to 20, repo.chunkCalls.single())
    }

    @Test
    fun `详情加载失败进入失败态可重试`() = detailTest {
        repo.getDocResults += Result.failure(RuntimeException("不存在或无权访问"))
        val vm = newVm()

        assertEquals("不存在或无权访问", vm.uiState.value.error)
        assertNull(vm.uiState.value.doc)

        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY))
        vm.refresh()
        assertNull(vm.uiState.value.error)
        assertNotNull(vm.uiState.value.doc)
    }

    @Test
    fun `分块加载失败只提示分块区域可重试`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY, chunkCount = 2))
        repo.chunkResults += Result.failure(RuntimeException("网络开小差了"))
        val vm = newVm()

        assertEquals("网络开小差了", vm.uiState.value.chunksError)
        assertNotNull(vm.uiState.value.doc)

        repo.chunkResults += Result.success(KnowledgeChunkPage(listOf(chunk(0)), total = 1, page = 1, pageSize = 20))
        vm.retryChunks()
        assertNull(vm.uiState.value.chunksError)
        assertEquals(1, vm.uiState.value.chunks.size)
    }

    @Test
    fun `分块翻页按 id 合并去重`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY, chunkCount = 3))
        repo.chunkResults += Result.success(
            KnowledgeChunkPage(listOf(chunk(0), chunk(1)), total = 3, page = 1, pageSize = 20),
        )
        val vm = newVm()
        repo.chunkResults += Result.success(
            KnowledgeChunkPage(listOf(chunk(1), chunk(2)), total = 3, page = 2, pageSize = 20),
        )
        vm.loadMoreChunks()

        assertEquals(listOf("c-0", "c-1", "c-2"), vm.uiState.value.chunks.map { it.id })
        assertFalse(vm.uiState.value.hasMoreChunks)
        assertEquals(2, repo.chunkCalls.size)
        assertEquals(2 to 20, repo.chunkCalls.last())
    }

    @Test
    fun `删除成功发事件回文档列表`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY))
        val vm = newVm()
        val events = mutableListOf<KnowledgeDocumentDetailEvent>()
        val job = launch { vm.events.collect { events += it } }

        vm.requestDelete()
        vm.confirmDelete()

        assertEquals(listOf(KnowledgeDocumentDetailEvent.Deleted), events)
        assertEquals(listOf("d-1"), repo.deleteCalls)
        job.cancel()
    }

    @Test
    fun `删除失败提示后端说明`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.PROCESSING))
        val vm = newVm()
        repo.deleteResults += Result.failure(RuntimeException("这个文档正在处理中，请等处理完成或先停止"))

        vm.requestDelete()
        vm.confirmDelete()

        assertEquals("这个文档正在处理中，请等处理完成或先停止", vm.uiState.value.actionError)
        // 与自动化页同口径：失败后确认框保持打开，用户可取消
        assertTrue(vm.uiState.value.deletePending)
    }

    @Test
    fun `处理中每 3 秒轮询到 ready 后补拉分块`() = detailTest {
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.PROCESSING))
        val vm = newVm()
        assertEquals(KnowledgeDocumentStatus.PROCESSING, vm.uiState.value.doc?.status)

        val job = launch { vm.polling().collect { /* 状态经 uiState 到界面 */ } }

        // 3 秒后轮询拉到 ready，且分块还没拉到时自动补拉
        repo.getDocResults += Result.success(doc(KnowledgeDocumentStatus.READY, chunkCount = 1))
        repo.chunkResults += Result.success(KnowledgeChunkPage(listOf(chunk(0)), total = 1, page = 1, pageSize = 20))
        advanceTimeBy(KNOWLEDGE_POLL_INTERVAL_MS)
        runCurrent()

        assertEquals(KnowledgeDocumentStatus.READY, vm.uiState.value.doc?.status)
        assertEquals(1, vm.uiState.value.chunks.size)
        assertEquals(listOf("d-1", "d-1"), repo.getDocCalls)

        // 终态后不再轮询：把时间推到很远，详情接口也不会再多调
        advanceTimeBy(KNOWLEDGE_POLL_INTERVAL_MS * 10)
        advanceUntilIdle()
        assertEquals(2, repo.getDocCalls.size)

        job.cancel()
    }
}

/** 测试辅助：给假仓库的默认 pending 文档（独立顶层函数避免嵌套类限制） */
private object KnowledgeDocumentDetailViewModelTestHelper {
    fun pendingDoc() = KnowledgeDocument(
        id = "d-1",
        knowledgeBaseId = "kb-1",
        title = "产品手册",
        source = KnowledgeDocumentSource.UPLOAD,
        sourceUrl = null,
        filename = "手册.pdf",
        contentType = "application/pdf",
        sizeBytes = 4096,
        kind = KnowledgeDocumentKind.PDF,
        status = KnowledgeDocumentStatus.PROCESSING,
        stage = null,
        progress = 0,
        errorMessage = null,
        ocrApplied = false,
        pageCount = 2,
        chunkCount = 0,
        tokenCount = 0,
        charCount = 0,
        attempts = 1,
        createdAt = "2026-11-27T10:00:00+08:00",
        updatedAt = "2026-11-27T10:00:00+08:00",
    )
}
