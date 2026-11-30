package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.time.LocalDate

/** 导出文件名解析与缺省名（Content-Disposition 手工解析，正则不进主代码） */
class AccountDataModelsTest {

    @Test
    fun `解析带引号的文件名`() {
        assertEquals(
            "agentmate-export-2026-11-29.json",
            contentDispositionFileName("""attachment; filename="agentmate-export-2026-11-29.json""""),
        )
    }

    @Test
    fun `解析不带引号且大小写不敏感`() {
        assertEquals(
            "agentmate-export-2026-01-02.json",
            contentDispositionFileName("Attachment; FILENAME=agentmate-export-2026-01-02.json"),
        )
    }

    @Test
    fun `引号内的分号不截断文件名`() {
        assertEquals(
            "my export (v2); draft.json",
            contentDispositionFileName("""attachment; filename="my export (v2); draft.json"; size=1"""),
        )
    }

    @Test
    fun `文件名后还有参数时截断到分号`() {
        assertEquals(
            "export.json",
            contentDispositionFileName("""attachment; filename="export.json"; size=123"""),
        )
        assertEquals(
            "export.json",
            contentDispositionFileName("attachment; filename=export.json; size=123"),
        )
    }

    @Test
    fun `土耳其双i等大小写映射不改变串长下标`() {
        // regionMatches 大小写不敏感比较，不经过会改串长的 lowercase
        assertEquals("x.json", contentDispositionFileName("attachment; fiLeNamE=x.json"))
    }

    @Test
    fun `filenameRFC5987扩展形式不误取`() {
        assertNull(contentDispositionFileName("attachment; filename*=UTF-8''a.json"))
    }

    @Test
    fun `路径分隔符与控制字符被清洗`() {
        // 清洗按字符剥离（不解析路径），剩余的合法文件名字符保留
        assertEquals(
            "....evil.json",
            contentDispositionFileName("""attachment; filename="..\..\evil.json""""),
        )
        assertNull(
            "清洗后为空视为解析失败",
            contentDispositionFileName("""attachment; filename="/" """.trim()),
        )
    }

    @Test
    fun `缺失或解析不出时返回null由调用方兜底`() {
        assertNull(contentDispositionFileName(null))
        assertNull(contentDispositionFileName("attachment"))
        assertNull(contentDispositionFileName("attachment; size=1"))
    }

    @Test
    fun `缺省名按日期生成`() {
        assertEquals(
            "agentmate-export-2026-11-29.json",
            defaultExportFileName(LocalDate.of(2026, 11, 29)),
        )
    }
}
