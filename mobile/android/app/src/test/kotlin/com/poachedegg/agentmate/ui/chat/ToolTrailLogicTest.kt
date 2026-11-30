package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.model.ToolCallRecord
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 工具过程条与联网引用的分组纯逻辑（用户反馈：连续联网搜索逐条平铺太占屏）。
 * 切分规则、组状态口径、联网来源的收起集合都在这里定死；组合层只按结果渲染。
 */
class ToolTrailLogicTest {

    private fun call(id: String, tool: String, success: Boolean? = true) = ToolCallRecord(
        callId = id,
        toolName = tool,
        argumentsJson = "{}",
        success = success,
        resultSummary = null,
    )

    // ---- 相邻联网调用合并（验收：3 次 web_search + 1 次 fetch_url 合成一组 4 步） ----

    @Test
    fun `相邻的联网调用合并成一组`() {
        val segments = splitToolTrail(
            listOf(
                call("c1", "web_search"),
                call("c2", "web_search"),
                call("c3", "web_search"),
                call("c4", "fetch_url"),
            ),
        )
        assertEquals(1, segments.size)
        val group = segments.single() as ToolTrailSegment.WebGroup
        assertEquals(listOf("c1", "c2", "c3", "c4"), group.calls.map { it.callId })
    }

    @Test
    fun `中间夹着其它工具断成两组`() {
        // 计算器前后的联网调用各自成段：前段两个合并成组，后段只有一条按普通行输出
        val segments = splitToolTrail(
            listOf(
                call("c1", "web_search"),
                call("c2", "fetch_url"),
                call("c3", "calculator"),
                call("c4", "web_search"),
            ),
        )
        val group = segments[0] as ToolTrailSegment.WebGroup
        assertEquals(listOf("c1", "c2"), group.calls.map { it.callId })
        assertEquals("c3", (segments[1] as ToolTrailSegment.Single).call.callId)
        assertEquals("c4", (segments[2] as ToolTrailSegment.Single).call.callId)
    }

    @Test
    fun `只有一条联网调用不套分组头`() {
        val segments = splitToolTrail(listOf(call("c1", "web_search")))
        assertEquals(1, segments.size)
        assertTrue(segments.single() is ToolTrailSegment.Single)
    }

    @Test
    fun `knowledge_search 不并入联网组`() {
        // 非联网族工具即便与联网调用相邻也各自独立成行
        val segments = splitToolTrail(
            listOf(
                call("c1", "web_search"),
                call("c2", "knowledge_search"),
                call("c3", "web_search"),
            ),
        )
        assertEquals(3, segments.size)
        segments.forEach { assertTrue(it is ToolTrailSegment.Single) }
    }

    @Test
    fun `空列表与纯其它工具不受影响`() {
        assertEquals(emptyList<ToolTrailSegment>(), splitToolTrail(emptyList()))
        val segments = splitToolTrail(listOf(call("c1", "calculator"), call("c2", "get_weather")))
        assertEquals(2, segments.size)
        segments.forEach { assertTrue(it is ToolTrailSegment.Single) }
    }

    // ---- 联网组的整体状态（组内进行中 > 全部失败 > 成功） ----

    @Test
    fun `组内有进行中的整组算进行中`() {
        assertNull(webGroupSuccess(listOf(call("c1", "web_search", success = true), call("c2", "web_search", success = null))))
    }

    @Test
    fun `全部失败才算失败`() {
        assertEquals(
            false,
            webGroupSuccess(listOf(call("c1", "web_search", success = false), call("c2", "fetch_url", success = false))),
        )
    }

    @Test
    fun `部分失败仍算成功`() {
        assertEquals(
            true,
            webGroupSuccess(listOf(call("c1", "web_search", success = false), call("c2", "web_search", success = true))),
        )
    }

    // ---- 流式过程：组从一条长成多条（验收：步数与状态实时更新、展开键不变） ----

    @Test
    fun `流式中新到的联网调用让单条长成组且首键不变`() {
        val first = call("c1", "web_search")
        // 第一条到达时是普通一行；第二条到达后才变成分组
        assertTrue(splitToolTrail(listOf(first)).single() is ToolTrailSegment.Single)
        val second = call("c2", "fetch_url", success = null)
        val group = (splitToolTrail(listOf(first, second)).single() as ToolTrailSegment.WebGroup)
        // 展开状态以组内第一个 callId 记住，组变长时键不变，已展开的不会被收起
        assertEquals("c1", group.calls.first().callId)
        // 新调用还没返回 → 整组显示进行中
        assertNull(webGroupSuccess(group.calls))
        // 第二条返回成功 → 整组转成功，同一次重组内完成
        assertEquals(
            true,
            webGroupSuccess(listOf(first, second.copy(success = true))),
        )
    }

    // ---- 联网来源引用的收起集合（验收：默认只显示第一条，可展开；知识库引用不受影响） ----

    private fun webCitation(title: String) = Citation(title = title, url = "https://a.example/$title", snippet = null)

    @Test
    fun `收起时隐藏除第一条外的全部联网来源`() {
        val hidden = hiddenWebCitationIndexes(
            listOf(webCitation("一"), webCitation("二"), webCitation("三")),
        )
        assertEquals(setOf(1, 2), hidden)
    }

    @Test
    fun `知识库与附件引用不进收起集合`() {
        val kb = Citation(title = "知识库", url = null, snippet = null, knowledgeBaseId = "kb-1")
        val attachment = Citation(title = "附件", url = "https://a.example/att", snippet = null, fileId = "f-1")
        val citations = listOf(kb, webCitation("一"), attachment, webCitation("二"), webCitation("三"))
        // 只有真正的联网来源（2、4）参与收起，附件引用（下标 2，带 url 也不算）
        assertEquals(setOf(3, 4), hiddenWebCitationIndexes(citations))
    }

    @Test
    fun `单条或无联网来源没有可收起的条目`() {
        assertTrue(hiddenWebCitationIndexes(listOf(webCitation("一"))).isEmpty())
        assertTrue(hiddenWebCitationIndexes(emptyList()).isEmpty())
        val kbOnly = listOf(Citation(title = "知识库", url = null, snippet = null, knowledgeBaseId = "kb-1"))
        assertTrue(hiddenWebCitationIndexes(kbOnly).isEmpty())
    }

    @Test
    fun `联网引用的判定按定位字段`() {
        assertTrue(isWebCitation(webCitation("一")))
        assertFalse(isWebCitation(Citation(title = "知识库", url = null, snippet = null, knowledgeBaseId = "kb-1")))
        assertFalse(isWebCitation(Citation(title = "附件", url = "https://a.example/att", snippet = null, fileId = "f-1")))
    }
}
