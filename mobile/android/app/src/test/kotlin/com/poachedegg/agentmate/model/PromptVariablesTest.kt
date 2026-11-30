package com.poachedegg.agentmate.model

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** 提示词变量解析（C2）：规则与后端一致——首次出现顺序去重、非法占位符拦截 */
class PromptVariablesTest {

    @Test
    fun `按首次出现顺序去重`() {
        val parsed = PromptVariables.parse("你好 {{名字}}，我是 {{角色}}。再见 {{名字}}。")
        assertEquals(listOf("名字", "角色"), parsed.valid)
        assertFalse(parsed.hasInvalid)
    }

    @Test
    fun `中文名与下划线数字可用`() {
        val parsed = PromptVariables.parse("{{用户_名1}}和{{count_2}}")
        assertEquals(listOf("用户_名1", "count_2"), parsed.valid)
    }

    @Test
    fun `非法占位符被识别`() {
        val parsed = PromptVariables.parse("{{a b}} 和 {{}} 和 {{好 好}}")
        assertTrue(parsed.hasInvalid)
        assertEquals(listOf("{{a b}}", "{{}}", "{{好 好}}"), parsed.invalid)
        assertTrue(parsed.valid.isEmpty())
    }

    @Test
    fun `超长变量名非法`() {
        val long = "a".repeat(33)
        val parsed = PromptVariables.parse("{{$long}}")
        assertTrue(parsed.hasInvalid)
    }

    @Test
    fun `三十二个字符的变量名合法`() {
        val name = "a".repeat(32)
        val parsed = PromptVariables.parse("{{$name}}")
        assertEquals(listOf(name), parsed.valid)
    }

    @Test
    fun `未闭合的双花括号与服务端一致判为不合法`() {
        val parsed = PromptVariables.parse("前面 {{没有闭合")
        assertTrue(parsed.hasInvalid)
        assertTrue(parsed.valid.isEmpty())
    }

    @Test
    fun `unicode 字母类别的字母也合法`() {
        val parsed = PromptVariables.parse("{{Naïve_é}}")
        assertEquals(listOf("Naïve_é"), parsed.valid)
    }

    @Test
    fun `合法与非法混合时都保留`() {
        val parsed = PromptVariables.parse("{{合法}} 和 {{不 合法}} 和 {{合法2}}")
        assertEquals(listOf("合法", "合法2"), parsed.valid)
        assertEquals(listOf("{{不 合法}}"), parsed.invalid)
    }

    @Test
    fun `变量名校验`() {
        assertTrue(PromptVariables.isValidName("名字_1"))
        assertFalse(PromptVariables.isValidName(""))
        assertFalse(PromptVariables.isValidName("a b"))
    }
}
