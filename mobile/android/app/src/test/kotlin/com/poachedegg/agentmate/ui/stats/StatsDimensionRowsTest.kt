package com.poachedegg.agentmate.ui.stats

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 统计页渠道 / 模型维度展示整理的纯逻辑：同名「未知渠道」行合并计数、
 * 未记录模型行需要业务类型后缀。
 */
class StatsDimensionRowsTest {

    @Test
    fun `同名未知渠道行合并且次数相加`() {
        // 渠道被删后：每个残留渠道 ID 各自成行、名称都兜底为「未知渠道」
        val merged = StatsLogic.mergeProviderRows(
            listOf(
                StatsLogic.ProviderUsageRow("未知渠道", 3),
                StatsLogic.ProviderUsageRow("我的主渠道", 5),
                StatsLogic.ProviderUsageRow("未知渠道", 2),
            ),
        )
        assertEquals(2, merged.size)
        assertEquals("未知渠道", merged[0].name)
        assertEquals(5, merged[0].calls)
        assertEquals("我的主渠道", merged[1].name)
        assertEquals(5, merged[1].calls)
    }

    @Test
    fun `没有渠道ID的行与其他未知渠道归并为一行`() {
        // 无渠道用量（provider_id 为空）名称同样是「未知渠道」：并入同一行
        val merged = StatsLogic.mergeProviderRows(
            listOf(
                StatsLogic.ProviderUsageRow("未知渠道", 4),
                StatsLogic.ProviderUsageRow("未知渠道", 1),
            ),
        )
        assertEquals(1, merged.size)
        assertEquals(5, merged[0].calls)
    }

    @Test
    fun `不同名称的行不合并且保留首次出现顺序`() {
        val merged = StatsLogic.mergeProviderRows(
            listOf(
                StatsLogic.ProviderUsageRow("B 渠道", 1),
                StatsLogic.ProviderUsageRow("A 渠道", 2),
                StatsLogic.ProviderUsageRow("B 渠道", 3),
            ),
        )
        assertEquals(listOf("B 渠道", "A 渠道"), merged.map { it.name })
        assertEquals(listOf(4, 2), merged.map { it.calls })
    }

    @Test
    fun `空列表合并仍为空`() {
        assertTrue(StatsLogic.mergeProviderRows(emptyList()).isEmpty())
    }

    @Test
    fun `未记录模型行需要业务类型后缀`() {
        // 空模型名（语音识别、搜索等）：多条同名行靠后缀才分得清
        assertTrue(StatsLogic.modelNeedsTypeSuffix(""))
        assertTrue(StatsLogic.modelNeedsTypeSuffix("  "))
        // 有模型名的行有名字可辨，不拼后缀
        assertFalse(StatsLogic.modelNeedsTypeSuffix("deepseek-chat"))
    }
}
