package com.poachedegg.agentmate.data.repository

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/**
 * 对话导出 Word 的落盘辅助单测：Content-Disposition 文件名解析
 * （filename* 优先、百分号解码、回退链）、文件名清洗（非法字符与超长截断）、
 * 导出目录里超过 24 小时旧文件的清理。
 */
class ConversationExportLogicTest {

    // ---- 文件名解析 ----

    @Test
    fun `filename 星号值优先于 filename 且百分号解码`() {
        val disposition =
            "attachment; filename=\"conversation-export.docx\"; " +
                "filename*=UTF-8''%E4%BC%9A%E8%AE%AE%E7%BA%AA%E8%A6%81.docx"
        assertEquals(
            "会议纪要.docx",
            ConversationExportLogic.parseDownloadFilename(disposition, "fallback.docx"),
        )
    }

    @Test
    fun `filename 星号值解码保留字面加号`() {
        // URLDecoder 会把 + 解成空格，文件名里的加号必须原样保留
        val disposition = "attachment; filename*=UTF-8''%E6%8A%A5%E8%A1%A8+v1%20final.docx"
        assertEquals("报表+v1 final.docx", ConversationExportLogic.parseDownloadFilename(disposition, "x.docx"))
    }

    @Test
    fun `filename* 百分号编码异常时回退 filename`() {
        val disposition = "attachment; filename=\"report.docx\"; filename*=UTF-8''%ZZ%ZZ"
        assertEquals("report.docx", ConversationExportLogic.parseDownloadFilename(disposition, "fallback.docx"))
    }

    @Test
    fun `没有 filename* 时回退 filename（带引号与不带引号）`() {
        assertEquals(
            "quoted.docx",
            ConversationExportLogic.parseDownloadFilename(
                "attachment; filename=\"quoted.docx\"",
                "fallback.docx",
            ),
        )
        assertEquals(
            "bare.docx",
            ConversationExportLogic.parseDownloadFilename(
                "attachment; filename=bare.docx",
                "fallback.docx",
            ),
        )
    }

    @Test
    fun `解析不到时用调用方兜底名`() {
        assertEquals("fallback.docx", ConversationExportLogic.parseDownloadFilename(null, "fallback.docx"))
        assertEquals("fallback.docx", ConversationExportLogic.parseDownloadFilename("", "fallback.docx"))
        assertEquals(
            "fallback.docx",
            ConversationExportLogic.parseDownloadFilename("attachment", "fallback.docx"),
        )
    }

    // ---- 文件名清洗 ----

    @Test
    fun `清洗 - 路径分隔符与各平台非法字符`() {
        assertEquals(
            "abcdefghij",
            ConversationExportLogic.sanitize("a/b\\c:d*e?f\"g<h>i|j"),
        )
        // 路径分隔符被剥掉后只剩普通字符：清洗结果不含 /，落盘不构成跨目录；
        // 首尾的点一并剥掉（「....etcpasswd」式的怪名不出现）
        val traversal = ConversationExportLogic.sanitize("../../etc/passwd")
        assertEquals("etcpasswd", traversal)
        assertTrue(!traversal.contains('/'))
    }

    @Test
    fun `清洗 - 控制字符与首尾空白结尾点`() {
        assertEquals("标题", ConversationExportLogic.sanitize("  标题  "))
        assertEquals("标题", ConversationExportLogic.sanitize("标题\u0000\u0007"))
        assertEquals("标题", ConversationExportLogic.sanitize("标题.")) // Windows 目录项不允许结尾点
        assertEquals("标题", ConversationExportLogic.sanitize("\u0000标题"))
    }

    @Test
    fun `清洗 - 超长截断到基部上限且不劈开代理对`() {
        val longTitle = "长".repeat(100)
        assertEquals(80, ConversationExportLogic.sanitize(longTitle).length)
        // emoji 是两个 char 的代理对：按码点截断不会劈开半个字符
        val emojiTitle = "\uD83D\uDE00".repeat(100) // 100 个 emoji = 200 char
        val sanitized = ConversationExportLogic.sanitize(emojiTitle)
        assertEquals(160, sanitized.length) // 80 个码点，每个 emoji 占 2 char
        assertEquals(0, sanitized.length % 2) // 代理对完整（偶数个 char）
        // 全部是非法字符 → 空串（由调用方给兜底名）
        assertEquals("", ConversationExportLogic.sanitize("///"))
        assertEquals("", ConversationExportLogic.sanitize(""))
    }

    @Test
    fun `兜底文件名 - 标题清洗后接扩展名，空标题用 ASCII 兜底`() {
        assertEquals("conversation-export.docx", ConversationExportLogic.fallbackFilename(null))
        assertEquals("conversation-export.docx", ConversationExportLogic.fallbackFilename(""))
        assertEquals("conversation-export.docx", ConversationExportLogic.fallbackFilename("///"))
        assertEquals("周报.docx", ConversationExportLogic.fallbackFilename("周报"))
        assertEquals("周报2026.docx", ConversationExportLogic.fallbackFilename("周报/2026"))
    }

    @Test
    fun `纵深清洗 - 解析后的文件名保留扩展名并去非法字符`() {
        assertEquals("周报.docx", ConversationExportLogic.safeFilename("周报.docx"))
        assertEquals("ab.docx", ConversationExportLogic.safeFilename("a/b.docx")) // 分隔符不落进文件名
        assertEquals("周报2026.docx", ConversationExportLogic.safeFilename("周报/2026.docx"))
        // 没有扩展名：补 .docx（本接口产物恒为 Word）
        assertEquals("周报.docx", ConversationExportLogic.safeFilename("周报"))
        // 基部洗空：回退 ASCII 兜底名
        assertEquals(
            "conversation-export.docx",
            ConversationExportLogic.safeFilename(":*.docx"),
        )
    }

    // ---- 旧文件清理 ----

    @Test
    fun `清理 - 只删超过保留期的文件，返回删除个数`() {
        val dir = File(System.getProperty("java.io.tmpdir"), "agentmate-export-test-${System.nanoTime()}")
        assertTrue(dir.mkdirs() || dir.isDirectory)
        try {
            val now = 1_700_000_000_000L
            val old = File(dir, "old.docx").apply { writeText("old"); setLastModified(now - 25 * 3600_000L) }
            val fresh = File(dir, "fresh.docx").apply { writeText("fresh"); setLastModified(now) }
            val edge = File(dir, "edge.docx").apply { writeText("edge"); setLastModified(now - 24 * 3600_000L + 1) }

            val deleted = ConversationExportLogic.purgeExpiredExports(dir, now)

            assertEquals(1, deleted)
            assertTrue(!old.exists())
            assertTrue(fresh.exists())
            assertTrue(edge.exists())
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun `清理 - 目录不存在按空处理`() {
        val missing = File(System.getProperty("java.io.tmpdir"), "agentmate-export-missing-${System.nanoTime()}")
        assertEquals(0, ConversationExportLogic.purgeExpiredExports(missing, System.currentTimeMillis()))
    }

    @Test
    fun `上限与保留期常量与契约对齐`() {
        assertEquals(64L * 1024 * 1024, ConversationExportLogic.MAX_EXPORT_BYTES)
        assertEquals(24L * 60 * 60 * 1000, ConversationExportLogic.EXPORT_MAX_AGE_MILLIS)
    }
}
