package com.poachedegg.agentmate.widgets

import java.io.File
import javax.xml.parsers.DocumentBuilderFactory
import org.junit.Assert.assertEquals
import org.junit.Test
import org.w3c.dom.Element

/**
 * 小组件纵向预算常量与布局 XML 的一致性守卫：
 * - 待办（64 / 96 / 44）：与 widget_todo.xml、widget_todo_item.xml 的 dp 属性逐项相加钉死；
 * - 问智能体（104 / 36）：根内边距、按钮高度与上边距、问题区顶距、胶囊内边距与条间距从
 *   widget_ask_agent.xml 直接解析求和，外加 12sp/13sp 文字行高估算（16dp / 18dp）与常量比对。
 */
class WidgetTodoBudgetGuardTest {

    @Test
    fun `待办头部开销64dp与布局逐项一致`() {
        val root = parseLayout("widget_todo.xml")
        val padTop = root.dpAttr("android:paddingTop")
        val padBottom = root.dpAttr("android:paddingBottom")
        val header = root.firstLinearLayoutWith { it.getAttribute("android:layout_height") == "44dp" }
        val headerHeight = header.dpAttr("android:layout_height")
        val body = root.firstLinearLayoutWith {
            it.getAttribute("android:layout_weight") == "1" &&
                it.getAttribute("android:layout_height") == "0dp"
        }
        val bodyMarginTop = body.dpAttr("android:layout_marginTop")
        assertEquals(TODO_HEADER_OVERHEAD_DP, padTop + padBottom + headerHeight + bodyMarginTop)
    }

    @Test
    fun `待办底栏开销96dp与布局逐项一致`() {
        val root = parseLayout("widget_todo.xml")
        val more = root.findElementsById("widget_todo_more").single()
        val moreHeight = more.dpAttr("android:layout_height")
        val moreMarginTop = more.dpAttr("android:layout_marginTop")
        assertEquals(TODO_FOOTER_OVERHEAD_DP, TODO_HEADER_OVERHEAD_DP + moreHeight + moreMarginTop)
    }

    @Test
    fun `待办单行高44dp与行模板一致`() {
        val item = parseLayout("widget_todo_item.xml")
        assertEquals(TODO_ROW_DP, item.dpAttr("android:layout_height"))
    }

    @Test
    fun `问智能体默认档布局与预算常量104和36一致`() {
        val root = parseLayout("widget_ask_agent.xml")
        val pad = root.dpAttr("android:padding")
        val button = root.findElementsById("widget_ask_button").single()
        val buttonHeight = button.dpAttr("android:layout_height")
        val buttonMarginTop = button.dpAttr("android:layout_marginTop")
        val questions = root.findElementsById("widget_ask_questions").single()
        val questionsPadTop = questions.dpAttr("android:paddingTop")
        // 12sp 标签行估算行高 16dp（其余四项直接取自 XML）
        val labelLineEstimateDp = 16
        assertEquals(
            ASK_COMPACT_FIXED_DP,
            pad * 2 + labelLineEstimateDp + buttonMarginTop + buttonHeight + questionsPadTop,
        )

        val chip = root.findElementsById("widget_ask_question_1").single()
        val chipPadTop = chip.dpAttr("android:paddingTop")
        val chipPadBottom = chip.dpAttr("android:paddingBottom")
        val chipGap = chip.dpAttr("android:layout_marginBottom")
        // 13sp 胶囊单行估算行高 18dp
        val chipTextLineEstimateDp = 18
        assertEquals(ASK_CHIP_DP, chipTextLineEstimateDp + chipPadTop + chipPadBottom)
        assertEquals(ASK_ROW_GAP_DP, chipGap)
        assertEquals(ASK_ROW_STRIDE_DP, ASK_CHIP_DP + chipGap)
    }

    // ---- 实现 ----

    private fun layoutFile(name: String): File =
        sequenceOf(File("src/main/res/layout/$name"), File("app/src/main/res/layout/$name"))
            .firstOrNull { it.isFile }
            ?: error("找不到布局文件：$name")

    private fun parseLayout(name: String): Element =
        DocumentBuilderFactory.newInstance().newDocumentBuilder()
            .parse(layoutFile(name)).documentElement

    private fun Element.dpAttr(name: String): Int {
        val raw = getAttribute(name)
        check(raw.endsWith("dp")) { "属性 $name 不是 dp：$raw" }
        return raw.removeSuffix("dp").toInt()
    }

    private fun Element.allElements(): Sequence<Element> = sequence {
        suspend fun SequenceScope<Element>.walk(node: Element) {
            yield(node)
            var child = node.firstChild
            while (child != null) {
                if (child is Element) walk(child)
                child = child.nextSibling
            }
        }
        walk(this@allElements)
    }

    private fun Element.findElementsById(viewId: String): List<Element> =
        allElements().filter { it.getAttribute("android:id") == "@+id/$viewId" }.toList()

    private fun Element.firstLinearLayoutWith(predicate: (Element) -> Boolean): Element =
        allElements().filter { it.tagName == "LinearLayout" }.first(predicate)
}
