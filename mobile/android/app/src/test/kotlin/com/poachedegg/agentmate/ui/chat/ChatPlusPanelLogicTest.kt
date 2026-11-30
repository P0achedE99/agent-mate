package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 对话页「+」扩展面板的纯逻辑口径：宫格条目清单与折行、可用性判定（朗读置灰）、
 * 可朗读目标选取、展开/收起互斥状态机（面板 ↔ 键盘等事件源）、跳转路由映射。
 */
class ChatPlusPanelLogicTest {

    // ---- 条目清单（微信式宫格：图片/文件/手绘/通话/朗读/速记/记账/待办，每行 4 个） ----

    @Test
    fun `条目清单固定为八个且顺序稳定`() {
        assertEquals(
            listOf(
                ChatPlusEntry.IMAGE,
                ChatPlusEntry.DOCUMENT,
                ChatPlusEntry.DRAW,
                ChatPlusEntry.CALL,
                ChatPlusEntry.SPEAK,
                ChatPlusEntry.VOICE_NOTE,
                ChatPlusEntry.FINANCE,
                ChatPlusEntry.TODO,
            ),
            chatPlusEntries,
        )
    }

    @Test
    fun `宫格按四列折行_两行各四个`() {
        val rows = chatPlusEntryRows()
        assertEquals(2, rows.size)
        assertEquals(4, rows[0].size)
        assertEquals(4, rows[1].size)
        // 手绘排在「选择图片」「附加文档」之后
        assertEquals(ChatPlusEntry.DRAW, rows[0][2])
        assertEquals(ChatPlusEntry.TODO, rows[1].last())
    }

    // ---- 可用性（没有可朗读的回答时只有「朗读」置灰） ----

    @Test
    fun `只有朗读依赖可朗读目标_其余恒可用`() {
        for (entry in chatPlusEntries) {
            assertEquals(
                "条目 $entry 在无可朗读回答时的可用性不正确",
                entry != ChatPlusEntry.SPEAK,
                isPlusEntryEnabled(entry, speakable = false),
            )
            assertTrue(isPlusEntryEnabled(entry, speakable = true))
        }
    }

    // ---- 可朗读目标（最后一条成形且正文非空的助手回答） ----

    @Test
    fun `取路径上最后一条正文非空的助手回答`() {
        val path = listOf(
            msg("m1", MessageRole.USER, content = "你好"),
            msg("m2", MessageRole.ASSISTANT, content = "第一轮回答"),
            msg("m3", MessageRole.USER, content = "继续"),
            msg("m4", MessageRole.ASSISTANT, content = "第二轮回答"),
        )
        assertEquals("m4", speakableAnswerId(path, isStreaming = false))
    }

    @Test
    fun `空正文或只有思考过程的回答不可朗读`() {
        val path = listOf(
            msg("m1", MessageRole.ASSISTANT, content = ""),
            msg("m2", MessageRole.ASSISTANT, content = "   "),
        )
        assertNull(speakableAnswerId(path, isStreaming = false))
    }

    @Test
    fun `失败与用户消息不算可朗读目标`() {
        val path = listOf(
            msg("m1", MessageRole.ASSISTANT, content = "失败的回答", status = MessageStatus.FAILED),
            msg("m2", MessageRole.USER, content = "用户的话"),
        )
        assertNull(speakableAnswerId(path, isStreaming = false))
    }

    @Test
    fun `生成中不提供朗读_与消息操作条口径一致`() {
        val path = listOf(
            msg("m1", MessageRole.ASSISTANT, content = "已成形的回答"),
            msg("m2", MessageRole.ASSISTANT, content = "正在流式生成的回答", status = MessageStatus.GENERATING),
        )
        assertNull(speakableAnswerId(path, isStreaming = true))
        // 同一条路径生成结束后即可朗读最后一条
        assertEquals("m2", speakableAnswerId(path, isStreaming = false))
    }

    @Test
    fun `空路径无可朗读目标`() {
        assertNull(speakableAnswerId(emptyList(), isStreaming = false))
    }

    // ---- 展开/收起状态机（面板 ↔ 键盘互斥，一切收起事件只收不涨） ----

    @Test
    fun `加号按钮翻转开关`() {
        // 收起态点「+」→ 展开；展开态再点「+」→ 收起
        assertTrue(nextPlusPanelVisible(current = false, event = PlusPanelEvent.TOGGLE_BUTTON))
        assertFalse(nextPlusPanelVisible(current = true, event = PlusPanelEvent.TOGGLE_BUTTON))
    }

    @Test
    fun `键盘弹出时面板让位`() {
        // 面板与键盘互斥（二选一）：键盘弹出 → 面板收起且不再翻转
        assertFalse(nextPlusPanelVisible(current = true, event = PlusPanelEvent.KEYBOARD_SHOWN))
        assertFalse(nextPlusPanelVisible(current = false, event = PlusPanelEvent.KEYBOARD_SHOWN))
    }

    @Test
    fun `点面板外_返回键_点条目都收起面板`() {
        for (event in listOf(PlusPanelEvent.TAP_OUTSIDE, PlusPanelEvent.BACK_PRESSED, PlusPanelEvent.ITEM_CLICKED)) {
            assertFalse("事件 $event 后面板应收起", nextPlusPanelVisible(current = true, event = event))
        }
    }

    @Test
    fun `切换会话时面板收起`() {
        assertFalse(nextPlusPanelVisible(current = true, event = PlusPanelEvent.SESSION_SWITCHED))
    }

    // ---- 跳转映射（速记/记账/待办直达对应页面；其余是就地动作） ----

    @Test
    fun `速记跳速记列表页`() {
        assertEquals("voiceNotes", plusEntryRoute(ChatPlusEntry.VOICE_NOTE))
    }

    @Test
    fun `记账与待办直达对应功能页`() {
        assertEquals("finance", plusEntryRoute(ChatPlusEntry.FINANCE))
        assertEquals("todo", plusEntryRoute(ChatPlusEntry.TODO))
    }

    @Test
    fun `选图_选文档_手绘_通话_朗读是就地动作无路由`() {
        assertNull(plusEntryRoute(ChatPlusEntry.IMAGE))
        assertNull(plusEntryRoute(ChatPlusEntry.DOCUMENT))
        assertNull(plusEntryRoute(ChatPlusEntry.DRAW))
        assertNull(plusEntryRoute(ChatPlusEntry.CALL))
        assertNull(plusEntryRoute(ChatPlusEntry.SPEAK))
    }

    /** 测试消息工厂：只填面板逻辑用得到的字段 */
    private fun msg(
        id: String,
        role: MessageRole,
        content: String,
        status: MessageStatus = MessageStatus.COMPLETED,
    ) = ChatMessage(
        id = id,
        conversationId = "c-1",
        role = role,
        content = content,
        reasoningContent = null,
        toolCalls = emptyList(),
        citations = emptyList(),
        attachments = emptyList(),
        status = status,
        usage = null,
        model = null,
        errorMessage = null,
        parentMessageId = null,
        createdAt = "2026-01-01T00:00:00Z",
    )
}
