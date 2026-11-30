package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.AttachmentTextStatus
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.MessageAttachment
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 文档附件的本地预判与展示口径：扩展名白名单（11517）、大小/数量预判
 * （11518/11519）、文件大小格式化、文件卡片读取状态折算、附件引用卡片文案。
 */
class DocumentAttachLogicTest {

    // ---- 扩展名（11517 口径：旧版 Office 不收） ----

    @Test
    fun `支持的扩展名全部通过`() {
        DOCUMENT_EXTENSIONS.forEach { ext ->
            assertTrue(ext, isSupportedDocument("文件.$ext"))
            assertTrue("大写扩展名也放行", isSupportedDocument("file.${ext.uppercase()}"))
        }
    }

    @Test
    fun `旧版 Office 与未知扩展名被拒`() {
        listOf("a.doc", "a.xls", "a.ppt", "a.exe", "a.pdf.exe", "a", "a.", ".pdf").forEach {
            assertFalse(it, isSupportedDocument(it))
        }
    }

    @Test
    fun `扩展名取最后一个点之后并转小写`() {
        assertEquals("pdf", fileExtension("手册.PDF"))
        assertEquals("md", fileExtension("a.b.md"))
        assertNull(fileExtension("无扩展名"))
        assertNull(fileExtension(".hidden"))
        assertNull(fileExtension("结尾点."))
    }

    // ---- 大小与数量预判（11518/11519 口径） ----

    @Test
    fun `文档超过 20MB 判超限_等于上限放行`() {
        assertTrue(isDocumentTooLarge(MAX_DOCUMENT_BYTES + 1))
        assertFalse(isDocumentTooLarge(MAX_DOCUMENT_BYTES))
        assertFalse(isDocumentTooLarge(0))
    }

    @Test
    fun `文档到 3 个判超限_2 个放行`() {
        assertTrue(isDocumentCountExceeded(3))
        assertTrue(isDocumentCountExceeded(4))
        assertFalse(isDocumentCountExceeded(2))
    }

    @Test
    fun `扩展名映射上传 MIME_白名单外兜底二进制流`() {
        assertEquals("application/pdf", documentMimeType("a.pdf"))
        assertEquals(
            "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
            documentMimeType("a.docx"),
        )
        assertEquals(
            "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
            documentMimeType("a.xlsx"),
        )
        assertEquals(
            "application/vnd.openxmlformats-officedocument.presentationml.presentation",
            documentMimeType("a.pptx"),
        )
        assertEquals("text/plain", documentMimeType("a.txt"))
        assertEquals("text/markdown", documentMimeType("a.md"))
        assertEquals("text/html", documentMimeType("a.html"))
        assertEquals("text/csv", documentMimeType("a.csv"))
        assertEquals("application/octet-stream", documentMimeType("a.exe"))
    }

    // ---- 文件大小格式化 ----

    @Test
    fun `文件大小按 B KB MB 分档`() {
        assertEquals("500B", formatFileSize(500))
        assertEquals("1KB", formatFileSize(1024))
        assertEquals("1.5KB", formatFileSize(1536))
        assertEquals("2KB", formatFileSize(2048))
        assertEquals("1MB", formatFileSize(1024L * 1024))
        assertEquals("1.2MB", formatFileSize((1024L * 1024 * 1.2).toLong()))
        assertEquals("20MB", formatFileSize(MAX_DOCUMENT_BYTES))
    }

    // ---- 文件卡片读取状态 ----

    private fun docAttachment(textStatus: AttachmentTextStatus?, pageCount: Int? = null) = MessageAttachment(
        fileId = "f-1",
        fileName = "手册.pdf",
        mimeType = "application/pdf",
        sizeBytes = 100,
        textStatus = textStatus,
        pageCount = pageCount,
    )

    @Test
    fun `没有提取结果显示读取中`() {
        assertEquals(DocumentCardStatus.Reading, documentCardStatus(docAttachment(textStatus = null)))
    }

    @Test
    fun `ready 带页数与不带页数两种形状`() {
        assertEquals(DocumentCardStatus.Ready(3), documentCardStatus(docAttachment(AttachmentTextStatus.READY, 3)))
        // txt/md 等没有页码概念
        assertEquals(DocumentCardStatus.Ready(null), documentCardStatus(docAttachment(AttachmentTextStatus.READY, null)))
        // 提取失败页数为 0：卡片按失败态呈现，页数不外露
        assertEquals(DocumentCardStatus.Failed, documentCardStatus(docAttachment(AttachmentTextStatus.FAILED, 0)))
    }

    @Test
    fun `图片走缩略图_文档走文件卡片`() {
        assertTrue(isImageAttachment(docAttachment(null).copy(mimeType = "image/jpeg")))
        assertFalse(isImageAttachment(docAttachment(null)))
        assertFalse(isImageAttachment(docAttachment(null).copy(mimeType = "application/pdf")))
    }

    // ---- 附件引用卡片文案（file_id 非空） ----

    @Test
    fun `附件引用标题行为文件名加页码`() {
        val fileCitation = Citation(
            title = "部署手册.pdf",
            url = null,
            snippet = "第一步\n第二步",
            fileId = "f-1",
            pageNumber = 3,
        )
        // 与知识库引用共用标题行口径：文件名 · 第 N 页（页码文案由资源格式化）
        assertEquals("部署手册.pdf · 第 3 页", citationCardTitleLine(fileCitation.title, "第 3 页"))
        assertEquals("部署手册.pdf · Page 3", citationCardTitleLine(fileCitation.title, "Page 3"))
        // 无页码的附件引用只有文件名
        assertEquals("notes.txt", citationCardTitleLine("notes.txt", null))
        // 片段首行取第一行
        assertEquals("第一步", citationSnippetFirstLine(fileCitation.snippet))
    }
}
