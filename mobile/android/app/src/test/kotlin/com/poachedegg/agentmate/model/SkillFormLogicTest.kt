package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** 技能包表单纯逻辑：触发词拆分、校验（含描述限长与触发词下限）、挂载清单、导入文件 */
class SkillFormLogicTest {

    // ---- 触发词拆分 ----

    @Test
    fun `逗号顿号分号与换行都是分隔符`() {
        assertEquals(
            listOf("路由器", "wifi", "断网", "重启"),
            SkillFormLogic.parseTriggers("路由器，wifi、断网;重启"),
        )
        assertEquals(listOf("a", "b"), SkillFormLogic.parseTriggers("a\nb"))
        assertEquals(listOf("a", "b"), SkillFormLogic.parseTriggers("a；b"))
    }

    @Test
    fun `空白段被丢弃且逐段去首尾空白`() {
        assertEquals(listOf("x", "y"), SkillFormLogic.parseTriggers(" x ， ，\n y "))
        assertTrue(SkillFormLogic.parseTriggers("  ").isEmpty())
    }

    // ---- 表单校验 ----

    @Test
    fun `名称与正文必填`() {
        val errors = SkillFormLogic.validate("  ", "", "", emptyList())
        assertTrue(errors.nameRequired)
        assertTrue(errors.contentRequired)
        assertTrue(errors.hasError)
    }

    @Test
    fun `名称超过 60 字报错`() {
        assertTrue(SkillFormLogic.validate("a".repeat(61), "内容", "", emptyList()).nameTooLong)
        assertFalse(SkillFormLogic.validate("a".repeat(60), "内容", "", emptyList()).hasError)
    }

    @Test
    fun `正文超过 20000 字报错`() {
        assertTrue(SkillFormLogic.validate("名称", "字".repeat(20001), "", emptyList()).contentTooLong)
        assertFalse(SkillFormLogic.validate("名称", "字".repeat(20000), "", emptyList()).hasError)
    }

    @Test
    fun `描述超过 200 字报错`() {
        assertTrue(SkillFormLogic.validate("名称", "内容", "描".repeat(201), emptyList()).descriptionTooLong)
        assertFalse(SkillFormLogic.validate("名称", "内容", "描".repeat(200), emptyList()).hasError)
    }

    @Test
    fun `触发词个数与单条长度超限报错`() {
        val tooMany = (1..21).map { "t$it" }
        assertTrue(SkillFormLogic.validate("名称", "内容", "", tooMany).triggerCountTooMany)
        assertTrue(
            SkillFormLogic.validate("名称", "内容", "", listOf("x".repeat(31))).triggerTooLong,
        )
        assertFalse(
            SkillFormLogic.validate("名称", "内容", "", listOf("x".repeat(30))).triggerTooLong,
        )
    }

    @Test
    fun `触发词太短按服务端同款下限报错`() {
        // 含中文的至少 2 个字
        assertTrue(SkillFormLogic.validate("名称", "内容", "", listOf("我")).triggerTooShort)
        assertFalse(SkillFormLogic.validate("名称", "内容", "", listOf("路由")).triggerTooShort)
        // 纯英文 / 数字的至少 3 个字母或数字（按 Unicode 字母数字计）
        assertTrue(SkillFormLogic.validate("名称", "内容", "", listOf("ai")).triggerTooShort)
        assertFalse(SkillFormLogic.validate("名称", "内容", "", listOf("wifi")).triggerTooShort)
        // 全角拉丁按字母计：3 个全角字母有效
        assertFalse(SkillFormLogic.validate("名称", "内容", "", listOf("ＡＢＣ")).triggerTooShort)
        // emoji 不计：三个 emoji 仍无效
        assertTrue(SkillFormLogic.validate("名称", "内容", "", listOf("🚀🚀🚀")).triggerTooShort)
        // 含中文的词按字数下限，标点不影响
        assertFalse(SkillFormLogic.validate("名称", "内容", "", listOf("wi-fi 路由")).triggerTooShort)
    }

    // ---- 挂载清单构造 ----

    @Test
    fun `挂载清单去重且保留首次出现`() {
        val mounted = SkillFormLogic.buildMountList(
            listOf("s-3", "s-1", "s-2", "s-1"),
            disabledIds = emptySet(),
        )
        assertEquals(listOf("s-3", "s-1", "s-2"), mounted)
    }

    @Test
    fun `停用的技能包被剔除`() {
        val mounted = SkillFormLogic.buildMountList(
            listOf("s-1", "s-2", "s-3"),
            disabledIds = setOf("s-2"),
        )
        assertEquals(listOf("s-1", "s-3"), mounted)
    }

    @Test
    fun `挂载清单截到上限 20 个`() {
        val ids = (1..25).map { "s-$it" }
        val mounted = SkillFormLogic.buildMountList(ids, disabledIds = emptySet())
        assertEquals(20, mounted.size)
        assertEquals(ids.take(20), mounted)
    }

    // ---- 导入文件 ----

    @Test
    fun `md扩展名与Markdown纯文本MIME都接受`() {
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile("技能.md", null))
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile("README.MD", null))
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile("note.markdown", null))
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile("note.txt", null))
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile(null, "text/markdown"))
        assertTrue(SkillFormLogic.isAcceptableMarkdownFile("无扩展名", "text/plain"))
    }

    @Test
    fun `其它类型与扩展名拒绝`() {
        assertFalse(SkillFormLogic.isAcceptableMarkdownFile("photo.png", "image/png"))
        assertFalse(SkillFormLogic.isAcceptableMarkdownFile("doc.pdf", "application/pdf"))
        assertFalse(SkillFormLogic.isAcceptableMarkdownFile(null, null))
        assertFalse(SkillFormLogic.isAcceptableMarkdownFile(null, "application/octet-stream"))
    }

    @Test
    fun `导入正文剥掉UTF8BOM`() {
        assertEquals("# 标题", SkillFormLogic.stripBom("\uFEFF# 标题"))
        assertEquals("# 标题", SkillFormLogic.stripBom("# 标题"))
    }
}
