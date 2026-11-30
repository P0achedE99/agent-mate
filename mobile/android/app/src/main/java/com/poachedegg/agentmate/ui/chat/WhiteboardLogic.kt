package com.poachedegg.agentmate.ui.chat

/**
 * 手绘白板（对话「＋」面板 → 手绘）的纯逻辑：笔画数据模型、撤销 / 重做栈、
 * 导出尺寸与空白判定。笔迹按「笔画」保存（归一化点序列 + 颜色 + 粗细 +
 * 橡皮标记），撤销 / 重做是数据层面的（挪数组），窗口尺寸变化或导出缩放
 * 时按归一化坐标重绘即可，不依赖像素快照。颜色常量在 ui/theme（守卫测试
 * 约定固定色只允许定义在主题包），本文件不出现具体颜色。
 * 口径对齐网站端 lib/chat/whiteboard.ts（S20）。
 */

/** 归一化画布点（0..1，相对画布宽 / 高），尺寸变化时按比例重绘 */
data class WhiteboardPoint(
    val x: Float,
    val y: Float,
    /** 压感 0..1；手指恒为 1，触控笔按事件给出的 pressure */
    val pressure: Float,
)

/**
 * 一条笔画。[width] 是基准粗细（dp）；绘制 / 导出时按目标分辨率缩放。
 * [eraser] 为 true 表示橡皮笔画（渲染时挖掉下层已画内容）。
 * 颜色用 Compose Color（具体色值定义在 ui/theme/WhiteboardPalette）。
 */
data class WhiteboardStroke(
    val color: androidx.compose.ui.graphics.Color,
    val width: Float,
    val eraser: Boolean,
    val points: List<WhiteboardPoint>,
)

/** 撤销 / 重做文档：strokes 是画布内容，redoStack 是被撤销的笔画（后进先出） */
data class WhiteboardDoc(
    val strokes: List<WhiteboardStroke> = emptyList(),
    val redoStack: List<WhiteboardStroke> = emptyList(),
)

const val WHITEBOARD_MIN_WIDTH = 1f
const val WHITEBOARD_MAX_WIDTH = 24f
const val WHITEBOARD_DEFAULT_WIDTH = 4f

/** 导出长边上限：与视觉输入契约一致（长边 1568px） */
const val WHITEBOARD_EXPORT_MAX_EDGE = 1568

/** 色板固定 7 色：第 1 色是前景色（随主题），其余为固定色（红 / 蓝 / 绿 / 黄 / 紫 / 白） */
const val WHITEBOARD_PALETTE_SIZE = 7

private fun clamp01(value: Float): Float = when {
    value.isNaN() -> 0f
    value < 0f -> 0f
    value > 1f -> 1f
    else -> value
}

/**
 * 事件坐标 → 归一化画布点；画布还没有量出尺寸（宽或高为 0）时落到原点。
 * 压感笔的抬笔 / 悬停可能给出 0 或负数：没有有效压感按满压处理。
 */
fun whiteboardPoint(
    offsetX: Float,
    offsetY: Float,
    width: Float,
    height: Float,
    pressure: Float? = null,
): WhiteboardPoint {
    val p = if (pressure != null && !pressure.isNaN() && pressure > 0f) {
        clamp01(pressure)
    } else {
        1f
    }
    if (!(width > 0f) || !(height > 0f)) return WhiteboardPoint(0f, 0f, p)
    return WhiteboardPoint(
        x = clamp01(offsetX / width),
        y = clamp01(offsetY / height),
        pressure = p,
    )
}

/** 粗细收口：非法值回落默认，越界截到上下限 */
fun clampWhiteboardWidth(value: Float): Float = when {
    value.isNaN() -> WHITEBOARD_DEFAULT_WIDTH
    else -> value.coerceIn(WHITEBOARD_MIN_WIDTH, WHITEBOARD_MAX_WIDTH)
}

/** 画布是否空白（决定「加入对话」是否可点）；新笔画必然带至少一个点 */
fun whiteboardIsEmpty(strokes: List<WhiteboardStroke>): Boolean = strokes.isEmpty()

fun canUndoWhiteboard(doc: WhiteboardDoc): Boolean = doc.strokes.isNotEmpty()

fun canRedoWhiteboard(doc: WhiteboardDoc): Boolean = doc.redoStack.isNotEmpty()

/** 新笔画入栈并作废整条重做栈（新动作分支后，旧分支不可再重做） */
fun pushWhiteboardStroke(doc: WhiteboardDoc, stroke: WhiteboardStroke): WhiteboardDoc =
    WhiteboardDoc(strokes = doc.strokes + stroke, redoStack = emptyList())

/** 提交在途笔画（松手）：等价于 push；空笔画（没有点）不入栈 */
fun commitWhiteboardStroke(doc: WhiteboardDoc, stroke: WhiteboardStroke?): WhiteboardDoc =
    if (stroke == null || stroke.points.isEmpty()) doc else pushWhiteboardStroke(doc, stroke)

fun undoWhiteboardStroke(doc: WhiteboardDoc): WhiteboardDoc {
    val last = doc.strokes.lastOrNull() ?: return doc
    return WhiteboardDoc(
        strokes = doc.strokes.dropLast(1),
        redoStack = doc.redoStack + last,
    )
}

fun redoWhiteboardStroke(doc: WhiteboardDoc): WhiteboardDoc {
    val last = doc.redoStack.lastOrNull() ?: return doc
    return WhiteboardDoc(
        strokes = doc.strokes + last,
        redoStack = doc.redoStack.dropLast(1),
    )
}

/** 清空（界面侧有确认兜底）：历史一并作废，避免「清空后撤销」出现半途状态 */
fun clearWhiteboard(): WhiteboardDoc = WhiteboardDoc()

/** 导出像素尺寸（宽、高） */
data class WhiteboardExportSize(val width: Int, val height: Int)

/**
 * 导出像素尺寸：画布像素尺寸经 [dpr] 放大（安卓画布已是像素时传 1）；
 * 长边超过上限（1568）时等比缩小到上限。尺寸异常（0 / NaN）按 1 兜底，
 * 保证结果至少是 1×1 的合法画布。
 */
fun whiteboardExportSize(
    canvasWidth: Float,
    canvasHeight: Float,
    dpr: Float = 1f,
    maxEdge: Int = WHITEBOARD_EXPORT_MAX_EDGE,
): WhiteboardExportSize {
    fun safe(value: Float): Float = if (value.isFinite() && value > 0f) value else 1f
    var width = (safe(canvasWidth) * safe(dpr)).toInt().coerceAtLeast(1)
    var height = (safe(canvasHeight) * safe(dpr)).toInt().coerceAtLeast(1)
    val longEdge = maxOf(width, height)
    if (longEdge > maxEdge) {
        val k = maxEdge.toFloat() / longEdge
        width = (width * k).toInt().coerceAtLeast(1)
        height = (height * k).toInt().coerceAtLeast(1)
    }
    return WhiteboardExportSize(width = width, height = height)
}
