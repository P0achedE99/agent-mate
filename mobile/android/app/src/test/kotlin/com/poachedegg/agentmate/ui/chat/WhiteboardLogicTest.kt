package com.poachedegg.agentmate.ui.chat

import androidx.compose.ui.graphics.Color
import com.poachedegg.agentmate.ui.theme.WhiteboardPalette
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 手绘白板纯逻辑（笔画模型、撤销 / 重做栈、导出尺寸、空白判定、粗细收口、
 * 归一化坐标）与主题色板（7 色、前景色打头）。画布本身的绘制不做单测。
 */

private val ink = Color.Black

private fun stroke(
    x: Float,
    y: Float,
    eraser: Boolean = false,
    width: Float = 4f,
) = WhiteboardStroke(
    color = ink,
    width = width,
    eraser = eraser,
    points = listOf(WhiteboardPoint(x, y, 1f)),
)

class WhiteboardLogicTest {

    // ---- 归一化坐标 ----

    @Test
    fun `事件坐标归一化到 0 到 1`() {
        val point = whiteboardPoint(offsetX = 250f, offsetY = 750f, width = 1000f, height = 1000f)
        assertEquals(0.25f, point.x, 1e-6f)
        assertEquals(0.75f, point.y, 1e-6f)
        assertEquals(1f, point.pressure, 1e-6f)
    }

    @Test
    fun `越界坐标收口到 0 到 1`() {
        val point = whiteboardPoint(offsetX = -30f, offsetY = 1200f, width = 1000f, height = 1000f)
        assertEquals(0f, point.x, 1e-6f)
        assertEquals(1f, point.y, 1e-6f)
    }

    @Test
    fun `画布尺寸未量出时落到原点`() {
        val point = whiteboardPoint(offsetX = 100f, offsetY = 100f, width = 0f, height = 0f)
        assertEquals(0f, point.x, 1e-6f)
        assertEquals(0f, point.y, 1e-6f)
    }

    @Test
    fun `无压感按满压处理_压感笔取有效压力`() {
        assertEquals(1f, whiteboardPoint(1f, 1f, 10f, 10f, pressure = 0f).pressure, 1e-6f)
        assertEquals(0.5f, whiteboardPoint(1f, 1f, 10f, 10f, pressure = 0.5f).pressure, 1e-6f)
    }

    // ---- 粗细收口 ----

    @Test
    fun `粗细越界截到上下限_非法值回落默认`() {
        assertEquals(WHITEBOARD_MIN_WIDTH, clampWhiteboardWidth(0.2f))
        assertEquals(WHITEBOARD_MAX_WIDTH, clampWhiteboardWidth(99f))
        assertEquals(WHITEBOARD_DEFAULT_WIDTH, clampWhiteboardWidth(Float.NaN))
    }

    // ---- 撤销 / 重做栈 ----

    @Test
    fun `空文档不能撤销或重做`() {
        val doc = WhiteboardDoc()
        assertFalse(canUndoWhiteboard(doc))
        assertFalse(canRedoWhiteboard(doc))
        assertEquals(doc, undoWhiteboardStroke(doc))
        assertEquals(doc, redoWhiteboardStroke(doc))
    }

    @Test
    fun `新笔画入栈并作废重做栈`() {
        val doc = pushWhiteboardStroke(WhiteboardDoc(redoStack = listOf(stroke(0f, 0f))), stroke(1f, 1f))
        assertEquals(1, doc.strokes.size)
        assertTrue(doc.redoStack.isEmpty())
        assertTrue(canUndoWhiteboard(doc))
        assertFalse(canRedoWhiteboard(doc))
    }

    @Test
    fun `撤销把笔画挪进重做栈_重做取回`() {
        var doc = pushWhiteboardStroke(WhiteboardDoc(), stroke(1f, 1f))
        doc = undoWhiteboardStroke(doc)
        assertTrue(whiteboardIsEmpty(doc.strokes))
        assertEquals(1, doc.redoStack.size)
        doc = redoWhiteboardStroke(doc)
        assertEquals(1, doc.strokes.size)
        assertTrue(doc.redoStack.isEmpty())
    }

    @Test
    fun `撤销重做后进先出`() {
        var doc = pushWhiteboardStroke(WhiteboardDoc(), stroke(1f, 1f))
        doc = pushWhiteboardStroke(doc, stroke(2f, 2f))
        doc = pushWhiteboardStroke(doc, stroke(3f, 3f))
        doc = undoWhiteboardStroke(doc)
        doc = undoWhiteboardStroke(doc)
        assertEquals(listOf(stroke(3f, 3f), stroke(2f, 2f)), doc.redoStack)
        doc = redoWhiteboardStroke(doc)
        // 重做取回的是最后一次撤销的笔画（后进先出）
        assertEquals(listOf(stroke(1f, 1f), stroke(2f, 2f)), doc.strokes)
        assertEquals(2, doc.strokes.size)
    }

    @Test
    fun `在途空笔画提交不入栈`() {
        val doc = commitWhiteboardStroke(WhiteboardDoc(), null)
        assertTrue(whiteboardIsEmpty(doc.strokes))
        val emptyStroke = WhiteboardStroke(color = ink, width = 4f, eraser = false, points = emptyList())
        assertTrue(whiteboardIsEmpty(commitWhiteboardStroke(WhiteboardDoc(), emptyStroke).strokes))
    }

    @Test
    fun `清空连历史一起作废`() {
        val doc = undoWhiteboardStroke(pushWhiteboardStroke(WhiteboardDoc(), stroke(1f, 1f)))
        assertTrue(canRedoWhiteboard(doc))
        assertTrue(whiteboardIsEmpty(clearWhiteboard().strokes))
        assertFalse(canRedoWhiteboard(clearWhiteboard()))
    }

    // ---- 空白判定（决定「加入对话」是否可点） ----

    @Test
    fun `空白画布判定`() {
        assertTrue(whiteboardIsEmpty(emptyList()))
        assertFalse(whiteboardIsEmpty(listOf(stroke(0f, 0f))))
    }

    // ---- 导出尺寸（长边 ≤1568，等比缩放；异常尺寸兜底 1×1） ----

    @Test
    fun `小画布按原尺寸导出`() {
        val size = whiteboardExportSize(800f, 600f)
        assertEquals(800, size.width)
        assertEquals(600, size.height)
    }

    @Test
    fun `长边超过上限等比缩小`() {
        val size = whiteboardExportSize(3136f, 1568f)
        assertEquals(1568, size.width)
        assertEquals(784, size.height)
    }

    @Test
    fun `竖版长边同样收口`() {
        val size = whiteboardExportSize(1000f, 4000f)
        assertEquals(392, size.width)
        assertEquals(1568, size.height)
    }

    @Test
    fun `dpr 放大后再收口`() {
        val size = whiteboardExportSize(400f, 400f, dpr = 2f)
        assertEquals(800, size.width)
        assertEquals(800, size.height)
        val scaled = whiteboardExportSize(400f, 400f, dpr = 4f)
        assertEquals(1568, scaled.width)
        assertEquals(1568, scaled.height)
    }

    @Test
    fun `异常尺寸兜底为 1x1`() {
        assertEquals(1, whiteboardExportSize(0f, 0f).width)
        assertEquals(1, whiteboardExportSize(Float.NaN, Float.NaN).height)
        assertNotEquals(0, whiteboardExportSize(-5f, 100f).width)
    }

    // ---- 色板（主题包）：7 色、前景色打头、白色可用 ----

    @Test
    fun `色板固定 7 色且前景色打头`() {
        val palette = WhiteboardPalette.palette(foreground = Color.Black)
        assertEquals(WHITEBOARD_PALETTE_SIZE, palette.size)
        assertEquals(Color.Black, palette.first())
        assertTrue("色板应包含白色（深色主题下可用）", palette.contains(Color.White))
        assertEquals(WHITEBOARD_PALETTE_SIZE - 1, WhiteboardPalette.FIXED_COUNT)
    }

    @Test
    fun `橡皮标记随笔画保存`() {
        assertTrue(stroke(0f, 0f, eraser = true).eraser)
        assertFalse(stroke(0f, 0f).eraser)
    }
}
