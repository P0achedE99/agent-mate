package com.poachedegg.agentmate.ui.knowledge

import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentKind
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentSource
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatus
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatusCounts
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseVisibility
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 知识库页纯逻辑单测：表单校验与提交入参、状态形状、轮询条件、分页合并
 * 与下一页页码、文件预判、分块预览裁剪。
 */
class KnowledgeUiLogicTest {

    // ---- 表单 ----

    @Test
    fun `表单校验 - 名称必填`() {
        val error = validateKnowledgeForm(KnowledgeFormState(name = "  "))
        assertEquals(KnowledgeFormError.NAME_REQUIRED, error)
    }

    @Test
    fun `表单校验 - 名称超长`() {
        val error = validateKnowledgeForm(KnowledgeFormState(name = "名".repeat(KNOWLEDGE_NAME_MAX + 1)))
        assertEquals(KnowledgeFormError.NAME_TOO_LONG, error)
    }

    @Test
    fun `表单校验 - 描述超长`() {
        val error = validateKnowledgeForm(
            KnowledgeFormState(name = "产品手册", description = "字".repeat(KNOWLEDGE_DESCRIPTION_MAX + 1)),
        )
        assertEquals(KnowledgeFormError.DESCRIPTION_TOO_LONG, error)
    }

    @Test
    fun `表单校验 - 边界长度通过`() {
        assertNull(
            validateKnowledgeForm(
                KnowledgeFormState(
                    name = "名".repeat(KNOWLEDGE_NAME_MAX),
                    description = "字".repeat(KNOWLEDGE_DESCRIPTION_MAX),
                ),
            ),
        )
    }

    @Test
    fun `提交入参 - 去首尾空白并保留共享标志`() {
        val input = toKnowledgeCreateInput(
            KnowledgeFormState(name = " 手册 ", description = " 说明 ", shared = true),
        )
        assertEquals("手册", input.name)
        assertEquals("说明", input.description)
        assertTrue(input.shared)
    }

    // ---- 状态形状 ----

    @Test
    fun `状态形状 - 四种状态各自映射`() {
        assertTrue(statusShapeOf(document(status = KnowledgeDocumentStatus.PENDING)) is KnowledgeStatusShape.Pending)
        assertTrue(statusShapeOf(document(status = KnowledgeDocumentStatus.READY)) is KnowledgeStatusShape.Ready)
        val failed = statusShapeOf(document(status = KnowledgeDocumentStatus.FAILED, errorMessage = "解析失败"))
        assertEquals("解析失败", (failed as KnowledgeStatusShape.Failed).errorMessage)
        val processing = statusShapeOf(
            document(status = KnowledgeDocumentStatus.PROCESSING, stage = "embed", progress = 60),
        ) as KnowledgeStatusShape.Processing
        assertEquals(KnowledgeDocumentStage.EMBED, processing.stage)
        assertEquals(60, processing.progress)
    }

    @Test
    fun `状态形状 - 未知阶段为 null`() {
        val processing = statusShapeOf(
            document(status = KnowledgeDocumentStatus.PROCESSING, stage = null, progress = 0),
        ) as KnowledgeStatusShape.Processing
        assertNull(processing.stage)
    }

    @Test
    fun `轮询条件 - 只有排队与处理中需要轮询`() {
        val pending = document(status = KnowledgeDocumentStatus.PENDING)
        val processing = document(status = KnowledgeDocumentStatus.PROCESSING)
        val ready = document(status = KnowledgeDocumentStatus.READY)
        val failed = document(status = KnowledgeDocumentStatus.FAILED)
        assertTrue(hasDocumentInFlight(listOf(pending)))
        assertTrue(hasDocumentInFlight(listOf(ready, failed, processing)))
        assertFalse(hasDocumentInFlight(listOf(ready, failed)))
        assertFalse(hasDocumentInFlight(emptyList()))
    }

    @Test
    fun `处理中数量 - 排队与处理中合计`() {
        val kb = knowledgeBase(
            pending = 1,
            processing = 2,
            ready = 3,
            failed = 4,
        )
        assertEquals(3, processingCountOf(kb))
    }

    // ---- 分页 ----

    @Test
    fun `分页合并 - 按 id 去重`() {
        val merged = appendUnique(
            listOf(document(id = "d1"), document(id = "d2")),
            listOf(document(id = "d2"), document(id = "d3")),
            idOf = { it.id },
        )
        assertEquals(listOf("d1", "d2", "d3"), merged.map { it.id })
    }

    @Test
    fun `下一页页码 - 按已加载条数折算`() {
        assertEquals(2, nextPageAfter(loadedCount = 20, pageSize = 20))
        assertEquals(3, nextPageAfter(loadedCount = 40, pageSize = 20))
    }

    // ---- 文件预判 ----

    @Test
    fun `文件预判 - 类型白名单`() {
        assertNull(validatePickedFile("手册.pdf", 100))
        assertNull(validatePickedFile("notes.MD", 100))
        assertNull(validatePickedFile("表格.xlsx", 100))
        assertEquals(PickedFileError.UNSUPPORTED_TYPE, validatePickedFile("旧文档.doc", 100))
        assertEquals(PickedFileError.UNSUPPORTED_TYPE, validatePickedFile("程序.exe", 100))
        assertEquals(PickedFileError.UNSUPPORTED_TYPE, validatePickedFile("无扩展名", 100))
    }

    @Test
    fun `文件预判 - 大小上限 20MB 边界`() {
        val limit = 20L * 1024 * 1024
        assertNull(validatePickedFile("a.pdf", limit))
        assertEquals(PickedFileError.TOO_LARGE, validatePickedFile("a.pdf", limit + 1))
    }

    // ---- 分块预览 ----

    @Test
    fun `分块预览 - 裁剪与去首尾空白`() {
        assertEquals("正文", chunkPreviewText("  正文  "))
        val long = "字".repeat(601)
        assertEquals(600, chunkPreviewText(long).length)
    }

    // ---- 构造辅助 ----

    private fun document(
        id: String = "d1",
        status: KnowledgeDocumentStatus = KnowledgeDocumentStatus.PENDING,
        stage: String? = null,
        progress: Int = 0,
        errorMessage: String? = null,
    ) = KnowledgeDocument(
        id = id,
        knowledgeBaseId = "kb-1",
        title = "文档$id",
        source = KnowledgeDocumentSource.UPLOAD,
        sourceUrl = null,
        filename = "文件$id.pdf",
        contentType = "application/pdf",
        sizeBytes = 1024,
        kind = KnowledgeDocumentKind.PDF,
        status = status,
        stage = KnowledgeDocumentStage.fromWire(stage),
        progress = progress,
        errorMessage = errorMessage,
        ocrApplied = false,
        pageCount = 3,
        chunkCount = 5,
        tokenCount = 800,
        charCount = 1200,
        attempts = 1,
        createdAt = "2026-11-27T10:00:00+08:00",
        updatedAt = "2026-11-27T10:30:00+08:00",
    )

    private fun knowledgeBase(
        pending: Int,
        processing: Int,
        ready: Int,
        failed: Int,
    ) = KnowledgeBase(
        id = "kb-1",
        name = "产品手册",
        description = "说明书",
        visibility = KnowledgeBaseVisibility.PRIVATE,
        isOwner = true,
        rerank = true,
        documentCount = pending + processing + ready + failed,
        chunkCount = 0,
        statusCounts = KnowledgeDocumentStatusCounts(
            pending = pending,
            processing = processing,
            ready = ready,
            failed = failed,
        ),
        updatedAt = "2026-11-27T10:00:00+08:00",
    )
}
