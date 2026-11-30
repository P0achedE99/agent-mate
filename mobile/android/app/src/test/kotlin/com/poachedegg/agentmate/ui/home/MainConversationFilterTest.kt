package com.poachedegg.agentmate.ui.home

import com.poachedegg.agentmate.model.AgentBrief
import com.poachedegg.agentmate.model.Conversation
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 首页主对话相关纯逻辑：普通列表的数据层过滤（excludeMainConversations）
 * 与入口卡片选中判定（isMainEntrySelected）。不依赖 ViewModel 与协程。
 */
class MainConversationFilterTest {

    private fun conversation(id: String, isMain: Boolean = false) = Conversation(
        id = id,
        agentId = "a-1",
        agent = AgentBrief("a-1", "助手", null),
        title = if (isMain) "主对话" else "会话 $id",
        pinned = false,
        archived = false,
        lastMessageAt = null,
        createdAt = "2026-01-01T00:00:00Z",
        updatedAt = "2026-01-01T00:00:00Z",
        isMain = isMain,
    )

    // ---- excludeMainConversations：过滤 ----

    @Test
    fun `过滤剔除主对话并保持原有顺序`() {
        val input = listOf(
            conversation("c-main", isMain = true),
            conversation("c-1"),
            conversation("c-2"),
        )
        assertEquals(listOf("c-1", "c-2"), excludeMainConversations(input).map { it.id })
    }

    @Test
    fun `过滤后没有普通会话时得到空列表（空态判定依据）`() {
        assertTrue(excludeMainConversations(listOf(conversation("c-main", isMain = true))).isEmpty())
    }

    @Test
    fun `没有主对话时过滤结果与输入一致`() {
        val input = listOf(conversation("c-1"), conversation("c-2"))
        assertEquals(input, excludeMainConversations(input))
    }

    @Test
    fun `空列表过滤仍为空`() {
        assertTrue(excludeMainConversations(emptyList()).isEmpty())
    }

    // ---- isMainEntrySelected：入口卡片选中判定 ----

    @Test
    fun `正在看主对话时选中`() {
        assertTrue(isMainEntrySelected("c-main", "c-main"))
    }

    @Test
    fun `看的是普通会话时不选中`() {
        assertFalse(isMainEntrySelected("c-main", "c-9"))
    }

    @Test
    fun `还没进过主对话（id 未知）时不选中`() {
        assertFalse(isMainEntrySelected(null, null))
        assertFalse(isMainEntrySelected(null, "c-main"))
    }
}
