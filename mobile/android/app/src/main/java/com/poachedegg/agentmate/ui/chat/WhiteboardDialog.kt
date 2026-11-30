package com.poachedegg.agentmate.ui.chat

import android.graphics.Bitmap
import android.graphics.Paint
import android.graphics.PorterDuff
import android.graphics.PorterDuffXfermode
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.Redo
import androidx.compose.material.icons.automirrored.outlined.Undo
import androidx.compose.material.icons.outlined.Brush
import androidx.compose.material.icons.outlined.CleaningServices
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Slider
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import com.poachedegg.agentmate.ui.theme.WhiteboardPalette
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream

/**
 * 手绘白板弹层（S20，对话「＋」面板 → 手绘）：画布支持手指与触控笔（压感），
 * 色板 7 色、粗细滑杆、橡皮、撤销 / 重做 / 清空（清空要确认）。笔迹用数据
 * 模型保存（点序列 + 颜色 + 粗细 + 橡皮标记），撤销 / 重做在数据层
 * （WhiteboardLogic.kt，纯 JVM 单测覆盖），窗口尺寸变化时按归一化坐标重绘。
 * 「加入对话」导出 PNG（长边 ≤1568px、背景不透明），走「选择图片」同一条
 * 附件路径；空白画布时禁用；加入后关闭弹层。「取消」有未加入笔迹时先弹
 * 应用内确认（AlertDialog，不用原生 dialog）。
 */
@Composable
internal fun WhiteboardDialog(
    /** 「加入对话」：携带导出的 PNG 字节（与选择图片同一条路径进待发送附件） */
    onJoin: (ByteArray) -> Unit,
    /** 关闭弹层（取消且确认丢弃 / 导出失败放弃 / 加入完成） */
    onDismiss: () -> Unit,
) {
    // 数据层的文档（strokes + redoStack）：撤销 / 重做就是在这份数据上挪数组；
    // 弹层是一次性的覆盖层（切会话即摘除），不做跨进程重建恢复
    var doc by remember { mutableStateOf(WhiteboardDoc()) }
    var currentStroke by remember { mutableStateOf<WhiteboardStroke?>(null) }
    var canvasSize by remember { mutableStateOf(IntSize.Zero) }
    var selectedColorIndex by remember { mutableStateOf(0) }
    var width by remember { mutableStateOf(WHITEBOARD_DEFAULT_WIDTH) }
    var eraser by remember { mutableStateOf(false) }
    var exporting by remember { mutableStateOf(false) }
    var exportFailed by remember { mutableStateOf(false) }
    var showClearConfirm by remember { mutableStateOf(false) }
    var showDiscardConfirm by remember { mutableStateOf(false) }
    val density = LocalDensity.current
    val scope = rememberCoroutineScope()
    // 色板 7 色：前景色打头（随主题），红 / 蓝 / 绿 / 黄 / 紫 / 白固定在后
    val palette = WhiteboardPalette.palette(foreground = MaterialTheme.colorScheme.onSurface)
    // 导出 PNG 的不透明底色 = 画布面板色（在组合期解析，onClick 里不能读 MaterialTheme）
    val exportBackground = MaterialTheme.colorScheme.surfaceContainer.toArgb()
    val hasStrokes = doc.strokes.isNotEmpty() || currentStroke != null

    /** 取消路径：画布上有未加入笔迹先问是否丢弃，空白画布直接关 */
    fun requestClose() {
        if (hasStrokes) showDiscardConfirm = true else onDismiss()
    }

    // 返回键与「取消」同一条路径（有未加入笔迹先弹丢弃确认）
    androidx.activity.compose.BackHandler { requestClose() }

    Surface(
        color = MaterialTheme.colorScheme.surface,
        modifier = Modifier.fillMaxSize(),
    ) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .systemBarsPadding(),
        ) {
            Text(
                text = stringResource(R.string.whiteboard_title),
                style = MaterialTheme.typography.titleLarge,
                modifier = Modifier.padding(horizontal = Spacing.xl, vertical = Spacing.sm),
            )
            Text(
                text = stringResource(R.string.whiteboard_empty_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(horizontal = Spacing.xl),
            )
            Spacer(Modifier.height(Spacing.sm))

            // 画布：透明笔画层（橡皮挖洞），面板色当底
            Surface(
                shape = RoundedCornerShape(Radii.card),
                color = MaterialTheme.colorScheme.surfaceContainer,
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.xl),
            ) {
                Canvas(
                    modifier = Modifier
                        .fillMaxSize()
                        .onSizeChanged { canvasSize = it }
                        .pointerInput(palette, selectedColorIndex, width, eraser) {
                            awaitEachGesture {
                                val down = awaitFirstDown(requireUnconsumed = false)
                                var stroke = WhiteboardStroke(
                                    color = palette[selectedColorIndex],
                                    width = width,
                                    eraser = eraser,
                                    points = listOf(
                                        whiteboardPoint(
                                            offsetX = down.position.x,
                                            offsetY = down.position.y,
                                            width = size.width.toFloat(),
                                            height = size.height.toFloat(),
                                            pressure = down.pressure,
                                        ),
                                    ),
                                )
                                currentStroke = stroke
                                down.consume()
                                // 按住期间的移动追加归一化点；全部抬起后提交笔画
                                while (true) {
                                    val event = awaitPointerEvent()
                                    if (event.changes.none { it.pressed }) {
                                        event.changes.forEach { it.consume() }
                                        break
                                    }
                                    event.changes.forEach { change ->
                                        stroke = stroke.copy(
                                            points = stroke.points + whiteboardPoint(
                                                offsetX = change.position.x,
                                                offsetY = change.position.y,
                                                width = size.width.toFloat(),
                                                height = size.height.toFloat(),
                                                pressure = change.pressure,
                                            ),
                                        )
                                        change.consume()
                                    }
                                    currentStroke = stroke
                                }
                                doc = commitWhiteboardStroke(doc, stroke)
                                currentStroke = null
                            }
                        },
                ) {
                    // 窗口尺寸变化时自动按归一化坐标重绘（Canvas 重组即重画）
                    for (stroke in doc.strokes) drawWhiteboardStroke(stroke)
                    currentStroke?.let { drawWhiteboardStroke(it) }
                }
            }

            if (exportFailed) {
                Text(
                    text = stringResource(R.string.whiteboard_export_failed),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier
                        .padding(horizontal = Spacing.xl, vertical = Spacing.xxs),
                )
            }

            // 工具行：色板 7 色 + 橡皮开关
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.xl, vertical = Spacing.xs),
            ) {
                palette.forEachIndexed { index, color ->
                    val isSelected = !eraser && index == selectedColorIndex
                    Box(
                        modifier = Modifier
                            .size(28.dp)
                            .border(
                                width = if (isSelected) 2.dp else 1.dp,
                                color = if (isSelected) {
                                    MaterialTheme.colorScheme.primary
                                } else {
                                    MaterialTheme.colorScheme.outlineVariant
                                },
                                shape = CircleShape,
                            )
                            .padding(5.dp)
                            .clickable {
                                selectedColorIndex = index
                                eraser = false
                            },
                        contentAlignment = Alignment.Center,
                    ) {
                        Box(
                            modifier = Modifier
                                .size(18.dp)
                                .background(color = color, shape = CircleShape),
                        )
                    }
                }
                Spacer(Modifier.weight(1f))
                // 橡皮：开 = 下一笔挖掉已画内容
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Icon(
                        Icons.Outlined.Brush,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.size(18.dp),
                    )
                    Switch(
                        checked = eraser,
                        onCheckedChange = { eraser = it },
                        modifier = Modifier.padding(start = Spacing.xxs),
                    )
                    Text(
                        text = stringResource(R.string.whiteboard_eraser),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(start = Spacing.xxs),
                    )
                }
            }

            // 粗细滑杆 + 撤销 / 重做 / 清空
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.xl),
            ) {
                Text(
                    text = stringResource(R.string.whiteboard_width_label),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Slider(
                    value = width,
                    onValueChange = { width = clampWhiteboardWidth(it) },
                    valueRange = WHITEBOARD_MIN_WIDTH..WHITEBOARD_MAX_WIDTH,
                    modifier = Modifier
                        .weight(1f)
                        .padding(horizontal = Spacing.sm),
                )
                IconButton(onClick = { doc = undoWhiteboardStroke(doc) }, enabled = canUndoWhiteboard(doc)) {
                    Icon(
                        Icons.AutoMirrored.Outlined.Undo,
                        contentDescription = stringResource(R.string.whiteboard_undo),
                    )
                }
                IconButton(onClick = { doc = redoWhiteboardStroke(doc) }, enabled = canRedoWhiteboard(doc)) {
                    Icon(
                        Icons.AutoMirrored.Outlined.Redo,
                        contentDescription = stringResource(R.string.whiteboard_redo),
                    )
                }
                IconButton(onClick = { showClearConfirm = true }, enabled = doc.strokes.isNotEmpty()) {
                    Icon(
                        Icons.Outlined.CleaningServices,
                        contentDescription = stringResource(R.string.whiteboard_clear),
                    )
                }
            }

            // 底部动作：取消（有未加入笔迹先确认丢弃）/ 加入对话（空白画布禁用）
            Row(
                horizontalArrangement = Arrangement.spacedBy(Spacing.sm),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = Spacing.xl, vertical = Spacing.sm),
            ) {
                OutlinedButton(
                    onClick = { requestClose() },
                    enabled = !exporting,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.weight(1f),
                ) {
                    Text(stringResource(R.string.common_cancel))
                }
                Button(
                    onClick = {
                        if (exporting || whiteboardIsEmpty(doc.strokes) || canvasSize.width <= 0) return@Button
                        exporting = true
                        exportFailed = false
                        val snapshot = doc.strokes
                        val widthPx = canvasSize.width.toFloat()
                        val heightPx = canvasSize.height.toFloat()
                        val densityF = density.density
                        scope.launch {
                            val bytes = withContext(Dispatchers.IO) {
                                exportWhiteboardPng(snapshot, widthPx, heightPx, densityF, exportBackground)
                            }
                            exporting = false
                            if (bytes != null) {
                                // 与「选择图片」同一条路径进入待发送附件，随后关闭弹层
                                onJoin(bytes)
                                onDismiss()
                            } else {
                                exportFailed = true
                            }
                        }
                    },
                    enabled = !exporting && doc.strokes.isNotEmpty(),
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.weight(1f),
                ) {
                    if (exporting) {
                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                    } else {
                        Text(stringResource(R.string.whiteboard_submit))
                    }
                }
            }
        }
    }

    // 清空确认：历史一并作废（clearWhiteboard），避免「清空后撤销」出现半途状态
    if (showClearConfirm) {
        AlertDialog(
            onDismissRequest = { showClearConfirm = false },
            title = { Text(stringResource(R.string.whiteboard_confirm_clear_title)) },
            text = { Text(stringResource(R.string.whiteboard_clear_confirm)) },
            confirmButton = {
                TextButton(onClick = {
                    doc = clearWhiteboard()
                    currentStroke = null
                    showClearConfirm = false
                }) {
                    Text(stringResource(R.string.whiteboard_clear_action))
                }
            },
            dismissButton = {
                TextButton(onClick = { showClearConfirm = false }) {
                    Text(stringResource(R.string.whiteboard_keep_action))
                }
            },
        )
    }

    // 取消时若画布上有未加入的笔迹：应用内确认弹层问是否丢弃
    if (showDiscardConfirm) {
        AlertDialog(
            onDismissRequest = { showDiscardConfirm = false },
            title = { Text(stringResource(R.string.whiteboard_confirm_discard_title)) },
            text = { Text(stringResource(R.string.whiteboard_discard_confirm)) },
            confirmButton = {
                TextButton(onClick = {
                    showDiscardConfirm = false
                    onDismiss()
                }) {
                    Text(stringResource(R.string.whiteboard_discard_action))
                }
            },
            dismissButton = {
                TextButton(onClick = { showDiscardConfirm = false }) {
                    Text(stringResource(R.string.whiteboard_keep_action))
                }
            },
        )
    }
}

/** 画布上画一条笔画：橡皮用 BlendMode.SrcOut 在透明笔画层挖洞；压感映射到段宽 */
private fun DrawScope.drawWhiteboardStroke(stroke: WhiteboardStroke) {
    val points = stroke.points
    if (points.isEmpty()) return
    val blendMode = if (stroke.eraser) BlendMode.SrcOut else BlendMode.SrcOver
    if (points.size == 1) {
        // 单点（点击）画圆点：零长度线段的渲染行为不稳定，直接画圆
        val point = points.first()
        val radius = maxOf(stroke.width.dp.toPx() * point.pressure / 2f, 0.5.dp.toPx())
        drawCircle(
            color = stroke.color,
            radius = radius,
            center = Offset(point.x * size.width, point.y * size.height),
            blendMode = blendMode,
        )
        return
    }
    for (i in 1 until points.size) {
        val from = points[i - 1]
        val to = points[i]
        // 压感映射到段宽：取两端均值，避免单点宽度跳变
        val segmentWidth = maxOf(stroke.width.dp.toPx() * ((from.pressure + to.pressure) / 2f), 0.5.dp.toPx())
        drawLine(
            color = stroke.color,
            start = Offset(from.x * size.width, from.y * size.height),
            end = Offset(to.x * size.width, to.y * size.height),
            strokeWidth = segmentWidth,
            cap = StrokeCap.Round,
            blendMode = blendMode,
        )
    }
}

/**
 * 导出 PNG：先在透明层画笔画（橡皮 DST_OUT 只挖笔画），再叠到填充了底色的
 * 画布上（直接在底色画布上画会把底色也擦穿）。画布像素经归一化坐标直接
 * 映射；长边超过 1568px 由 whiteboardExportSize 等比缩小；粗细按
 * 目标宽 / 画布宽的比例缩放（dp 基准 × density 已含在画布像素里）。
 */
private fun exportWhiteboardPng(
    strokes: List<WhiteboardStroke>,
    canvasWidthPx: Float,
    canvasHeightPx: Float,
    density: Float,
    backgroundColor: Int,
): ByteArray? = runCatching {
    val size = whiteboardExportSize(canvasWidthPx, canvasHeightPx)
    val scale = size.width / canvasWidthPx
    // 透明笔画层
    val layer = Bitmap.createBitmap(size.width, size.height, Bitmap.Config.ARGB_8888)
    val layerCanvas = android.graphics.Canvas(layer)
    val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeCap = Paint.Cap.ROUND
        strokeJoin = Paint.Join.ROUND
    }
    for (stroke in strokes) {
        val points = stroke.points
        if (points.isEmpty()) continue
        val eraserMode = stroke.eraser
        paint.color = stroke.color.toArgb()
        paint.xfermode = if (eraserMode) PorterDuffXfermode(PorterDuff.Mode.DST_OUT) else null
        if (points.size == 1) {
            val point = points.first()
            paint.style = Paint.Style.FILL
            val radius = maxOf(stroke.width * density * scale * point.pressure / 2f, 0.5f)
            layerCanvas.drawCircle(point.x * size.width, point.y * size.height, radius, paint)
            paint.style = Paint.Style.STROKE
            continue
        }
        for (i in 1 until points.size) {
            val from = points[i - 1]
            val to = points[i]
            paint.strokeWidth = maxOf(stroke.width * density * scale * ((from.pressure + to.pressure) / 2f), 0.5f)
            layerCanvas.drawLine(
                from.x * size.width,
                from.y * size.height,
                to.x * size.width,
                to.y * size.height,
                paint,
            )
        }
    }
    // 底色画布 + 笔画层叠加（背景不透明，避免透明 PNG 在深浅主题下观感不一致）
    val out = Bitmap.createBitmap(size.width, size.height, Bitmap.Config.ARGB_8888)
    val outCanvas = android.graphics.Canvas(out)
    outCanvas.drawColor(backgroundColor)
    outCanvas.drawBitmap(layer, 0f, 0f, null)
    val bytes = ByteArrayOutputStream().use { output ->
        out.compress(Bitmap.CompressFormat.PNG, 100, output)
        output.toByteArray()
    }
    layer.recycle()
    out.recycle()
    bytes
}.getOrNull()
