package com.poachedegg.agentmate.ui.chat

import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.model.Citation
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 对话页界面行为的纯逻辑口径：思考块引导与折叠、流式跟随判定、
 * 末尾锚点下标、气泡宽度上限、知识库引用卡片的文案。
 */
class ChatScreenLogicTest {

    // ---- 思考块引导（用户指出：思考结束后三个点仍在闪动） ----

    @Test
    fun `思考进行中显示动画光标`() {
        assertEquals(ThinkingLead.AnimatedCursor, thinkingLead(thinkingActive = true))
    }

    @Test
    fun `思考结束后换成静态图标不再动画`() {
        assertEquals(ThinkingLead.StaticIcon, thinkingLead(thinkingActive = false))
    }

    @Test
    fun `思考结束只自动折叠一次`() {
        // 刚结束且还没折过 → 折叠；之后不再强制折叠（用户手动展开的状态不被覆盖）
        assertTrue(shouldAutoCollapseThinking(thinkingActive = false, alreadyCollapsed = false))
        assertFalse(shouldAutoCollapseThinking(thinkingActive = false, alreadyCollapsed = true))
        assertFalse(shouldAutoCollapseThinking(thinkingActive = true, alreadyCollapsed = false))
    }

    // ---- 流式跟随（挂起状态机：发送恢复、高度变化保持贴底、仅用户上滑暂停） ----

    @Test
    fun `只有用户主动上滑才暂停跟随`() {
        assertTrue(shouldFollowStream(followSuspended = false, pathSize = 3))
        assertFalse(shouldFollowStream(followSuspended = true, pathSize = 3))
        assertFalse(shouldFollowStream(followSuspended = false, pathSize = 0))
    }

    @Test
    fun `发送新消息无条件恢复跟随`() {
        assertFalse(nextFollowSuspended(current = true, event = FollowEvent.SEND_MESSAGE, atStrictBottom = false))
        assertFalse(nextFollowSuspended(current = true, event = FollowEvent.SEND_MESSAGE, atStrictBottom = true))
        assertFalse(nextFollowSuspended(current = false, event = FollowEvent.SEND_MESSAGE, atStrictBottom = false))
    }

    @Test
    fun `拖拽开始挂起跟随`() {
        assertTrue(nextFollowSuspended(current = false, event = FollowEvent.DRAG_START, atStrictBottom = false))
        assertTrue(nextFollowSuspended(current = true, event = FollowEvent.DRAG_START, atStrictBottom = false))
    }

    @Test
    fun `松手或惯性停在贴底才恢复跟随`() {
        // 松手时已在绝对贴底（无法继续前滚）→ 恢复；停在半路 → 继续挂起
        assertFalse(nextFollowSuspended(current = true, event = FollowEvent.DRAG_STOP, atStrictBottom = true))
        assertTrue(nextFollowSuspended(current = true, event = FollowEvent.DRAG_STOP, atStrictBottom = false))
        assertTrue(nextFollowSuspended(current = true, event = FollowEvent.DRAG_CANCEL, atStrictBottom = false))
        assertFalse(nextFollowSuspended(current = false, event = FollowEvent.DRAG_STOP, atStrictBottom = false))
        // 惯性滚动最终停在贴底 → 恢复
        assertFalse(nextFollowSuspended(current = true, event = FollowEvent.REACH_BOTTOM, atStrictBottom = true))
    }

    @Test
    fun `用户挂起跟随才显示回到底部按钮`() {
        assertTrue(shouldShowScrollToBottom(followSuspended = true, pathSize = 2))
        assertFalse(shouldShowScrollToBottom(followSuspended = false, pathSize = 2))
        assertFalse(shouldShowScrollToBottom(followSuspended = true, pathSize = 0))
    }

    @Test
    fun `块内贴底判定留像素容差`() {
        assertTrue(isAtScrollBottom(offset = 100, maxOffset = 100))
        assertTrue(isAtScrollBottom(offset = 97, maxOffset = 100))
        assertFalse(isAtScrollBottom(offset = 90, maxOffset = 100))
        // 内容不足一屏（无可滚动距离）视为贴底
        assertTrue(isAtScrollBottom(offset = 0, maxOffset = 0))
    }

    @Test
    fun `滚动目标锚点是列表最后一项`() {
        assertEquals(9, chatAnchorIndex(totalItems = 10))
        assertEquals(0, chatAnchorIndex(totalItems = 1))
        assertEquals(0, chatAnchorIndex(totalItems = 0))
    }

    // ---- 气泡宽度（用户气泡写死 300dp、助手气泡固定占满整行） ----

    @Test
    fun `气泡不超过可用宽度的八成`() {
        assertEquals(320.dp, bubbleMaxWidth(availableWidth = 400.dp))
        assertEquals(240.dp, bubbleMaxWidth(availableWidth = 300.dp))
    }

    // ---- 知识库引用卡片文案（标题 + 页码 + 片段首行） ----

    @Test
    fun `卡片标题行_有页码时拼接页码文案`() {
        // 页码文案由资源按语言格式化后传入，这里覆盖中英文两种形状
        assertEquals("部署手册 · 第 3 页", citationCardTitleLine("部署手册", "第 3 页"))
        assertEquals("Manual · Page 3", citationCardTitleLine("Manual", "Page 3"))
    }

    @Test
    fun `卡片标题行_无页码时省略页码`() {
        assertEquals("部署手册", citationCardTitleLine("部署手册", null))
        assertEquals("部署手册", citationCardTitleLine("部署手册", ""))
    }

    @Test
    fun `卡片片段首行取换行前的第一行并去掉空白`() {
        assertEquals("第一步", citationSnippetFirstLine("第一步\n第二步\n第三步"))
        assertEquals("只有一行", citationSnippetFirstLine("只有一行"))
        assertEquals("前导空白", citationSnippetFirstLine("\n  前导空白  \n后续"))
        assertNull(citationSnippetFirstLine(null))
        assertNull(citationSnippetFirstLine("   \n  "))
    }

    @Test
    fun `联网引用不带knowledge_base_id_知识库引用带`() {
        val web = Citation(title = "网页", url = "https://a.example/1", snippet = null)
        val kb = Citation(title = "文档", url = null, snippet = null, knowledgeBaseId = "kb-1")
        assertFalse(isKnowledgeCitation(web))
        assertTrue(isKnowledgeCitation(kb))
    }

    // ---- 语音通话入口的授权折算（授权成功直接开始通话） ----

    @Test
    fun `点了通话按钮申请权限_授权回来直接开始通话`() {
        // 部分 ROM 不回调权限结果，ON_RESUME 兜底也按同一口径：刚申请过（pendingStart）
        // 且已授权 → 自动开始
        assertTrue(shouldAutoStartCall(pendingStart = true, granted = true))
    }

    @Test
    fun `权限被拒不自动开始通话`() {
        assertFalse(shouldAutoStartCall(pendingStart = true, granted = false))
    }

    @Test
    fun `不是刚申请的授权不自动开始_从系统设置返回维持只清说明`() {
        // 从设置返回授权（pendingStart=false）、以及闲置时的无关 ON_RESUME 都不触发通话
        assertFalse(shouldAutoStartCall(pendingStart = false, granted = true))
        assertFalse(shouldAutoStartCall(pendingStart = false, granted = false))
    }
}
