package com.poachedegg.agentmate.ui.agents

import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.FamiliarityLevel
import com.poachedegg.agentmate.model.FamiliarityMetrics
import com.poachedegg.agentmate.model.MemoryScope
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 熟悉度纯逻辑单测：等级 / 建议 → 文案资源、说明句各种数据组合的拼法
 * （全 0、只有会话、只有全局记忆、有画像无记忆、未开记忆）、记得的事的
 * 口径选择、进度环的进度夹取与等级色阶。
 */
class AgentFamiliarityLogicTest {

    // ---- 等级与建议 → 文案资源 ----

    @Test
    fun `五个等级各有专属文案`() {
        val resList = FamiliarityLevel.entries.map { familiarityLevelRes(it) }
        assertEquals(5, resList.distinct().size)
        assertEquals(R.string.agents_familiarity_level_stranger, familiarityLevelRes(FamiliarityLevel.STRANGER))
        assertEquals(R.string.agents_familiarity_level_kindred, familiarityLevelRes(FamiliarityLevel.KINDRED))
    }

    @Test
    fun `三条建议各有专属文案`() {
        val resList = com.poachedegg.agentmate.model.FamiliarityTip.entries.map { familiarityTipRes(it) }
        assertEquals(3, resList.distinct().size)
        assertEquals(R.string.agents_familiarity_tip_chat_more, familiarityTipRes(com.poachedegg.agentmate.model.FamiliarityTip.CHAT_MORE))
    }

    // ---- 说明句拼法 ----

    @Test
    fun `全零给引导句不拼指标`() {
        val metrics = FamiliarityMetrics()
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 0)
        assertEquals(listOf(R.string.agents_familiarity_summary_none), parts.map { it.resId })
        assertTrue(parts.single().args.isEmpty())
    }

    @Test
    fun `只有会话没有记忆与画像时只拼交流片段`() {
        val metrics = FamiliarityMetrics(conversations = 3, messages = 56)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 0)
        assertEquals(listOf(R.string.agents_familiarity_summary_chat), parts.map { it.resId })
        // 会话片段带 conversations 与 messages 两个参数
        assertEquals(listOf(3L, 56L), parts.single().args)
    }

    @Test
    fun `未开记忆时即使有画像也不提记忆`() {
        val metrics = FamiliarityMetrics(conversations = 1, messages = 2, profileReady = true)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = false, memoryCount = 9)
        assertEquals(
            listOf(
                R.string.agents_familiarity_summary_chat,
                R.string.agents_familiarity_summary_profile,
            ),
            parts.map { it.resId },
        )
    }

    @Test
    fun `开了记忆且有条数才提记忆`() {
        val metrics = FamiliarityMetrics(conversations = 20, messages = 56)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 3)
        assertEquals(
            listOf(
                R.string.agents_familiarity_summary_chat,
                R.string.agents_familiarity_summary_memory,
            ),
            parts.map { it.resId },
        )
        assertEquals(listOf(3L), parts[1].args)
    }

    @Test
    fun `记忆条数为零时不提记忆`() {
        val metrics = FamiliarityMetrics(conversations = 1, messages = 1)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 0)
        assertEquals(listOf(R.string.agents_familiarity_summary_chat), parts.map { it.resId })
    }

    @Test
    fun `齐活时按聊了多少到记得多少到有画像的顺序拼`() {
        val metrics = FamiliarityMetrics(conversations = 20, messages = 56, profileReady = true)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 3)
        assertEquals(
            listOf(
                R.string.agents_familiarity_summary_chat,
                R.string.agents_familiarity_summary_memory,
                R.string.agents_familiarity_summary_profile,
            ),
            parts.map { it.resId },
        )
    }

    @Test
    fun `聊过但只有消息没有会话也按聊过处理`() {
        // 系统投递不计会话但可能计消息？契约上两者同源，防御一种口径先有值
        val metrics = FamiliarityMetrics(conversations = 0, messages = 5)
        val parts = familiaritySummaryParts(metrics, memoryEnabled = true, memoryCount = 0)
        assertEquals(listOf(R.string.agents_familiarity_summary_chat), parts.map { it.resId })
    }

    // ---- 记得的事的口径 ----

    @Test
    fun `独立池取专属记忆条数`() {
        val metrics = FamiliarityMetrics(memoriesOwn = 3, memoriesShared = 9)
        assertEquals(3L, familiarityMemoryCount(metrics, MemoryScope.ISOLATED))
        assertEquals(R.string.agents_familiarity_memory_own_value, familiarityMemoryValueRes(MemoryScope.ISOLATED))
    }

    @Test
    fun `全局范围取通用记忆条数`() {
        val metrics = FamiliarityMetrics(memoriesOwn = 0, memoriesShared = 9)
        assertEquals(9L, familiarityMemoryCount(metrics, MemoryScope.GLOBAL))
        assertEquals(R.string.agents_familiarity_memory_shared_value, familiarityMemoryValueRes(MemoryScope.GLOBAL))
    }

    // ---- 进度环 ----

    @Test
    fun `进度按分数换算并防御性夹取`() {
        assertEquals(0f, familiarityRingProgress(0), 1e-6f)
        assertEquals(0.5f, familiarityRingProgress(50), 1e-6f)
        assertEquals(1f, familiarityRingProgress(100), 1e-6f)
        assertEquals("负数不出圈", 0f, familiarityRingProgress(-5), 1e-6f)
        assertEquals("超 100 不出圈", 1f, familiarityRingProgress(120), 1e-6f)
    }

    @Test
    fun `环色阶按等级由浅到深`() {
        val order = listOf(
            FamiliarityLevel.STRANGER,
            FamiliarityLevel.ACQUAINTED,
            FamiliarityLevel.FAMILIAR_WITH,
            FamiliarityLevel.CLOSE,
            FamiliarityLevel.KINDRED,
        )
        val alphas = order.map { familiarityRingAlpha(it) }
        assertEquals("按等级递增不回退", alphas.sorted(), alphas)
        assertEquals("初识最浅不为 0（还能看出有环）", 0.30f, alphas.first(), 1e-6f)
        assertEquals("默契最深为主色本身", 1.00f, alphas.last(), 1e-6f)
    }
}
