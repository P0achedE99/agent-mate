package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.Image
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.InlineTextContent
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.State
import androidx.compose.runtime.key
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.Placeholder
import androidx.compose.ui.text.PlaceholderVerticalAlign
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import kotlin.math.roundToInt

/**
 * 公式渲染（离线）：KaTeX 经离屏 WebView 截图成位图后交给 Compose 显示。
 * 位图按（源文本 + 展示形态 + 前景色 + 字号）缓存在 MathRenderCache，
 * 同一公式全应用只渲染一次。
 */

/** 单个公式的位图状态：null 表示尚未渲染完成或渲染失败，由调用方用源文本兜底 */
@Composable
internal fun rememberMathBitmap(
    formula: String,
    display: Boolean,
    colorArgb: Int,
    sizePx: Int,
): State<ImageBitmap?> = produceState<ImageBitmap?>(null, formula, display, colorArgb, sizePx) {
    value = MathRenderCache.get(MathRenderKey(formula, display, colorArgb, sizePx))
}

/** 行内公式的 inlineContent id 前缀 */
internal const val MATH_INLINE_ID_PREFIX = "am_math_"

/** 行内公式的渲染字号（px，超采样基线），随正文字号与屏幕密度变化 */
@Composable
internal fun rememberMathRenderSizePx(fontSize: TextUnit): Int {
    val density = LocalDensity.current
    return remember(fontSize, density) {
        with(density) { (fontSize.toPx() * MATH_RENDER_OVERSAMPLE).roundToInt() }
    }
}

/**
 * 行内公式的 inlineContent：渲染完成前不注册占位（AnnotatedString 里的兜底文本
 * 即公式源文本），完成后以位图占位并保持纵横比。前景色跟主题 onSurface。
 */
@Composable
internal fun rememberMathInlineContents(
    spans: List<MathSpan>,
    style: TextStyle,
): Map<String, InlineTextContent> {
    val colorArgb = MaterialTheme.colorScheme.onSurface.toArgb()
    val density = LocalDensity.current
    val renderPx = rememberMathRenderSizePx(style.fontSize)
    val contents = mutableMapOf<String, InlineTextContent>()
    spans.forEachIndexed { index, span ->
        // 用公式源文本做 key：流式输出在前面插入新公式时索引整体后移，没有 key 的
        // 位置化 remember 会把旧占位套到新公式上，占位尺寸与内容错位
        key(span.formula, span.display, colorArgb, renderPx) {
            val bitmap = rememberMathBitmap(span.formula, span.display, colorArgb, renderPx).value
            if (bitmap != null) {
                // Placeholder 的宽高是 TextUnit（sp），按当前密度把显示像素换回 sp
                val width = with(density) { (bitmap.width / MATH_RENDER_OVERSAMPLE).toSp() }
                val height = with(density) { (bitmap.height / MATH_RENDER_OVERSAMPLE).toSp() }
                contents[MATH_INLINE_ID_PREFIX + index] = InlineTextContent(
                    placeholder = Placeholder(
                        width = width,
                        height = height,
                        placeholderVerticalAlign = PlaceholderVerticalAlign.TextCenter,
                    ),
                    // children 渲进占位框，fillMaxSize 撑满占位宽高
                    children = { _ ->
                        Image(
                            bitmap = bitmap,
                            contentDescription = stringResource(R.string.markdown_math_formula_description, span.formula),
                            modifier = Modifier.fillMaxSize(),
                        )
                    },
                )
            }
        }
    }
    return contents
}

/**
 * 块级公式：居中展示，超宽时横向滚动（与代码块同策略）；渲染中或失败的
 * 场景（常见于流式输出里的半截公式）直接显示源文本，闭合后自动成图。
 */
@Composable
internal fun MathBlockView(latex: String, modifier: Modifier = Modifier) {
    val colorArgb = MaterialTheme.colorScheme.onSurface.toArgb()
    val density = LocalDensity.current
    // 块级公式比正文大半档，接近 LaTeX display 风格
    val renderPx = rememberMathRenderSizePx(MaterialTheme.typography.bodyLarge.fontSize * 1.3f)
    val bitmap = rememberMathBitmap(latex, display = true, colorArgb, renderPx).value
    if (bitmap == null) {
        Text(
            text = latex,
            style = MaterialTheme.typography.bodyLarge.copy(fontFamily = FontFamily.Serif),
            modifier = modifier.fillMaxWidth(),
        )
    } else {
        val widthDp = with(density) { (bitmap.width / MATH_RENDER_OVERSAMPLE).toDp() }
        val heightDp = with(density) { (bitmap.height / MATH_RENDER_OVERSAMPLE).toDp() }
        Row(
            modifier = modifier
                .fillMaxWidth()
                .horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.Center,
        ) {
            Image(
                bitmap = bitmap,
                contentDescription = stringResource(R.string.markdown_math_formula_description, latex),
                modifier = Modifier.width(widthDp).height(heightDp),
            )
        }
    }
}
