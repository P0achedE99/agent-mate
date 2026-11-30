package com.poachedegg.agentmate.ui.knowledge

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseVisibility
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
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 知识库文档列表页 ViewModel 单测（假仓库，不连真实服务）：三态、上传的
 * 本地预判（类型 / 大小 / 读不出字节）与成功链路（传文件 → 加入知识库 →
 * 刷新）、删除、处理状态 3 秒轮询（假调度器推进虚拟时间，全部到终态自停）。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class KnowledgeDocumentsViewModelTest {

    private fun docsTest(block: suspend TestScope.() -> Unit): TestResult {
        val main = UnconfinedTestDispatcher()
        Dispatchers.setMain(main)
        try {
            return runTest(main) { block() }
        } finally {
            Dispatchers.resetMain()
        }
    }

    /** 用例共用的文档构造 */
    private fun doc(
        id: String = "d-1",
        status: KnowledgeDocumentStatus = KnowledgeDocumentStatus.PENDING,
    ) = KnowledgeDocument(
        id = id,
        knowledgeBaseId = "kb-1",
        title = "文档$id",
        source = KnowledgeDocumentSource.UPLOAD,
        sourceUrl = null,
        filename = "文件$id.pdf",
        contentType = "application/pdf",
        sizeBytes = 2048,
        kind = KnowledgeDocumentKind.PDF,
        status = status,
        stage = null,
        progress = 0,
        errorMessage = null,
        ocrApplied = false,
        pageCount = 0,
        chunkCount = 0,
        tokenCount = 0,
        charCount = 0,
        attempts = 0,
        createdAt = "2026-11-27T10:00:00+08:00",
        updatedAt = "2026-11-27T10:00:00+08:00",
    )

    private fun pageOf(vararg items: KnowledgeDocument, total: Int = items.size) =
        KnowledgeDocumentPage(items = items.toList(), total = total, page = 1, pageSize = 20)

    /** 知识库假仓库：记录调用，列表结果按队列吐出，队列空时返回成功空页 */
    private class FakeKnowledgeRepository : KnowledgeRepository {
        val listCalls = mutableListOf<Int>()
        val listResults = ArrayDeque<Result<KnowledgeDocumentPage>>()
        val getCalls = mutableListOf<String>()
        val uploadCalls = mutableListOf<Triple<String, String, Int>>()
        val uploadResults = ArrayDeque<Result<String>>()
        val addCalls = mutableListOf<Triple<String, String, String?>>()
        val addResults = ArrayDeque<Result<KnowledgeDocument>>()
        val deleteDocCalls = mutableListOf<String>()
        val deleteDocResults = ArrayDeque<Result<Unit>>()

        override suspend fun list(page: Int, pageSize: Int) = throw UnsupportedOperationException()

        override suspend fun create(input: com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseCreateInput) =
            throw UnsupportedOperationException()

        private fun kbOf(id: String) = KnowledgeBase(
            id = id,
            name = "产品手册",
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
            return Result.success(kbOf(kbId))
        }

        override suspend fun delete(kbId: String, cascade: Boolean) = throw UnsupportedOperationException()

        override suspend fun listDocuments(
            kbId: String,
            page: Int,
            pageSize: Int,
        ): Result<KnowledgeDocumentPage> {
            listCalls += page
            return listResults.removeFirstOrNull()
                ?: Result.success(KnowledgeDocumentPage(emptyList(), 0, page, pageSize))
        }

        override suspend fun uploadFile(bytes: ByteArray, fileName: String, mimeType: String): Result<String> {
            uploadCalls += Triple(fileName, mimeType, bytes.size)
            return uploadResults.removeFirstOrNull() ?: Result.success("file-1")
        }

        override suspend fun addDocument(kbId: String, fileId: String, title: String?): Result<KnowledgeDocument> {
            addCalls += Triple(kbId, fileId, title)
            return addResults.removeFirstOrNull() ?: Result.success(pendingDoc())
        }

        /** 假仓库的默认新文档（嵌套类拿不到外部用例的 doc() 构造，就地给一份） */
        private fun pendingDoc() = KnowledgeDocument(
            id = "d-new",
            knowledgeBaseId = "kb-1",
            title = "文档d-new",
            source = KnowledgeDocumentSource.UPLOAD,
            sourceUrl = null,
            filename = "文件d-new.pdf",
            contentType = "application/pdf",
            sizeBytes = 0,
            kind = KnowledgeDocumentKind.PDF,
            status = KnowledgeDocumentStatus.PENDING,
            stage = null,
            progress = 0,
            errorMessage = null,
            ocrApplied = false,
            pageCount = 0,
            chunkCount = 0,
            tokenCount = 0,
            charCount = 0,
            attempts = 0,
            createdAt = "2026-11-27T10:00:00+08:00",
            updatedAt = "2026-11-27T10:00:00+08:00",
        )

        override suspend fun getDocument(kbId: String, docId: String) = throw UnsupportedOperationException()

        override suspend fun deleteDocument(kbId: String, docId: String): Result<Unit> {
            deleteDocCalls += docId
            return deleteDocResults.removeFirstOrNull() ?: Result.success(Unit)
        }

        override suspend fun listChunks(kbId: String, docId: String, page: Int, pageSize: Int): Result<KnowledgeChunkPage> =
            throw UnsupportedOperationException()
    }

    private lateinit var repo: FakeKnowledgeRepository

    @Before
    fun setUp() {
        repo = FakeKnowledgeRepository()
    }

    @Test
    fun `首屏加载成功与页头知识库信息`() = docsTest {
        repo.listResults += Result.success(pageOf(doc("d-1"), total = 2))
        val vm = KnowledgeDocumentsViewModel(androidx.lifecycle.SavedStateHandle(mapOf("kbId" to "kb-1")), repo)

        assertFalse(vm.uiState.value.isLoading)
        assertEquals(1, vm.uiState.value.items.size)
        assertTrue(vm.uiState.value.hasMore)
        assertEquals("kb-1", vm.uiState.value.kbId)
        assertEquals("产品手册", vm.uiState.value.kb?.name)
        assertEquals(listOf(1), repo.listCalls)
    }

    @Test
    fun `首屏加载失败进入失败态可重试`() = docsTest {
        repo.listResults += Result.failure(RuntimeException("网络开小差了"))
        val vm = KnowledgeDocumentsViewModel(androidx.lifecycle.SavedStateHandle(mapOf("kbId" to "kb-1")), repo)

        assertEquals("网络开小差了", vm.uiState.value.error)

        repo.listResults += Result.success(pageOf(doc("d-1")))
        vm.refresh()
        assertNull(vm.uiState.value.error)
        assertEquals(1, vm.uiState.value.items.size)
    }

    @Test
    fun `上传预判 - 类型不支持不发请求`() = docsTest {
        val vm = newVm()
        vm.onFilePicked("旧文档.doc", 100, ByteArray(10))

        assertEquals(R.string.knowledge_error_file_type, vm.uiState.value.uploadErrorRes)
        assertTrue(repo.uploadCalls.isEmpty())
    }

    @Test
    fun `上传预判 - 超过大小上限不发请求`() = docsTest {
        val vm = newVm()
        vm.onFilePicked("大文件.pdf", 20L * 1024 * 1024 + 1, ByteArray(10))

        assertEquals(R.string.knowledge_error_file_too_large, vm.uiState.value.uploadErrorRes)
        assertTrue(repo.uploadCalls.isEmpty())
    }

    @Test
    fun `上传预判 - 读不出字节给本地文案`() = docsTest {
        val vm = newVm()
        vm.onFilePicked("文件.pdf", 100, null)

        assertEquals(R.string.knowledge_error_file_read, vm.uiState.value.uploadErrorRes)
        assertTrue(repo.uploadCalls.isEmpty())
    }

    @Test
    fun `上传成功链路 - 传文件按扩展名定 MIME 再加入知识库并刷新`() = docsTest {
        val vm = newVm()
        repo.uploadResults += Result.success("file-9")
        repo.addResults += Result.success(doc("d-new", status = KnowledgeDocumentStatus.PENDING))
        repo.listResults += Result.success(pageOf(doc("d-new")))

        vm.onFilePicked("手册.PDF", 2048, ByteArray(2048))
        advanceUntilIdle()

        assertFalse(vm.uiState.value.uploading)
        assertEquals(R.string.knowledge_uploaded_toast, vm.uiState.value.infoRes)
        assertEquals("手册.PDF" to "application/pdf", repo.uploadCalls.single().let { it.first to it.second })
        assertEquals("kb-1" to "file-9", repo.addCalls.single().let { it.first to it.second })
        assertNull(repo.addCalls.single().third) // 标题省略，服务端缺省取文件名
        assertEquals(listOf("d-new"), vm.uiState.value.items.map { it.id })
    }

    @Test
    fun `上传失败给后端中文说明`() = docsTest {
        val vm = newVm()
        repo.uploadResults += Result.failure(RuntimeException("文件太大"))
        vm.onFilePicked("手册.pdf", 100, ByteArray(10))
        advanceUntilIdle()

        assertFalse(vm.uiState.value.uploading)
        assertEquals("文件太大", vm.uiState.value.actionError)
    }

    @Test
    fun `删除成功移除条目`() = docsTest {
        repo.listResults += Result.success(pageOf(doc("d-1"), doc("d-2")))
        val vm = newVm()
        vm.requestDelete(vm.uiState.value.items.first())

        vm.confirmDelete()
        assertNull(vm.uiState.value.deleteTarget)
        assertEquals(R.string.knowledge_doc_deleted_toast, vm.uiState.value.infoRes)
        assertEquals(listOf("d-2"), vm.uiState.value.items.map { it.id })
        assertEquals(listOf("d-1"), repo.deleteDocCalls)
    }

    @Test
    fun `删除失败提示后端说明（如处理中 409 的中文）`() = docsTest {
        repo.listResults += Result.success(pageOf(doc("d-1")))
        val vm = newVm()
        vm.requestDelete(vm.uiState.value.items.first())
        repo.deleteDocResults += Result.failure(RuntimeException("这个文档正在处理中，请等处理完成或先停止"))

        vm.confirmDelete()
        assertFalse(vm.uiState.value.deleting)
        assertEquals("这个文档正在处理中，请等处理完成或先停止", vm.uiState.value.actionError)
        assertEquals(1, vm.uiState.value.items.size)
    }

    @Test
    fun `处理中每 3 秒轮询到全部终态自停`() = docsTest {
        repo.listResults += Result.success(pageOf(doc("d-1", status = KnowledgeDocumentStatus.PENDING)))
        val vm = newVm()
        assertTrue(hasDocumentInFlight(vm.uiState.value.items))

        val job = launch { vm.polling().collect { /* 状态经 uiState 上屏 */ } }

        // 第一轮：3 秒后拉到 processing
        repo.listResults += Result.success(pageOf(doc("d-1", status = KnowledgeDocumentStatus.PROCESSING)))
        advanceTimeBy(KNOWLEDGE_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(KnowledgeDocumentStatus.PROCESSING, vm.uiState.value.items.single().status)

        // 第二轮：拉到 ready（终态）
        repo.listResults += Result.success(pageOf(doc("d-1", status = KnowledgeDocumentStatus.READY)))
        advanceTimeBy(KNOWLEDGE_POLL_INTERVAL_MS)
        runCurrent()
        assertEquals(KnowledgeDocumentStatus.READY, vm.uiState.value.items.single().status)

        // 终态后不再轮询：把时间推到很远，列表接口也不会再多调
        advanceTimeBy(KNOWLEDGE_POLL_INTERVAL_MS * 10)
        advanceUntilIdle()
        // refresh 首屏 1 次 + 轮询 2 次
        assertEquals(3, repo.listCalls.size)

        job.cancel()
    }

    private fun TestScope.newVm(): KnowledgeDocumentsViewModel =
        KnowledgeDocumentsViewModel(androidx.lifecycle.SavedStateHandle(mapOf("kbId" to "kb-1")), repo)
}
