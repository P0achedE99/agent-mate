package com.poachedegg.agentmate.ui.chat

import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 金额格式化（与网站端 cost-format.ts 同一规则）：纯字符串处理、不做浮点。
 * 最多 4 位小数（直接截断）、去尾零；异常值原样返回；cost 为 null 显示「-」。
 */
class CostFormatTest {

    @Test
    fun `整数金额不加小数点`() {
        assertEquals("0", formatCostAmount("0"))
        assertEquals("3", formatCostAmount("3"))
        assertEquals("12", formatCostAmount("12"))
    }

    @Test
    fun `小数去尾零`() {
        assertEquals("12.5", formatCostAmount("12.500"))
        assertEquals("3", formatCostAmount("3.0000"))
        assertEquals("0.045", formatCostAmount("0.045"))
        assertEquals("0.0001", formatCostAmount("0.0001"))
    }

    @Test
    fun `超过 4 位小数直接截断不进位`() {
        assertEquals("12345.6789", formatCostAmount("12345.678901"))
        assertEquals("0", formatCostAmount("0.00004"))
        assertEquals("1.2345", formatCostAmount("1.23456"))
    }

    @Test
    fun `空白与异常值原样返回`() {
        assertEquals("7", formatCostAmount(" 7 "))
        assertEquals("abc", formatCostAmount("abc"))
        assertEquals("-1.5", formatCostAmount("-1.5"))
        assertEquals("", formatCostAmount(""))
    }

    @Test
    fun `费用列 cost 为 null 显示短横线`() {
        assertEquals("-", costDisplayText(null))
    }

    @Test
    fun `费用列有金额时带人民币符号`() {
        assertEquals("¥12.5", costDisplayText("12.500"))
        assertEquals("¥3", costDisplayText("3.0000"))
        assertEquals("¥0", costDisplayText("0"))
    }
}
