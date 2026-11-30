package com.poachedegg.agentmate.ui.theme

import androidx.compose.material3.Typography
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.LineHeightStyle
import androidx.compose.ui.unit.TextUnit
import androidx.compose.ui.unit.sp

/**
 * 字号令牌（与 Web 一致）：12、14、15、17、20、24、32。
 * 17 号是对话正文字号（规划书 5.1 第 2 条）。
 * 旧表里的 13 号并入 14：按钮文字按跨切片规格统一 14sp；辅助文字最小 12sp。
 * Material 槽位按用途就近映射，不引入表外字号。
 */

/**
 * 统一文本基线：按行高垂直居中，否则中文在固定高度容器里整体偏下。
 * 字体自带 padding（includeFontPadding）在当前 Compose 版本已默认关闭
 * （PlatformStyle API 已移除），无需再显式设置。
 */
private fun mateStyle(fontSize: TextUnit, lineHeight: TextUnit, fontWeight: FontWeight) = TextStyle(
    fontSize = fontSize,
    lineHeight = lineHeight,
    fontWeight = fontWeight,
    lineHeightStyle = LineHeightStyle(
        alignment = LineHeightStyle.Alignment.Center,
        trim = LineHeightStyle.Trim.None,
    ),
)

val AgentMateTypography = Typography(
    // 32
    displayLarge = mateStyle(32.sp, 40.sp, FontWeight.SemiBold),
    displayMedium = mateStyle(32.sp, 40.sp, FontWeight.SemiBold),
    displaySmall = mateStyle(24.sp, 32.sp, FontWeight.SemiBold),
    // 24
    headlineLarge = mateStyle(24.sp, 32.sp, FontWeight.SemiBold),
    headlineMedium = mateStyle(24.sp, 32.sp, FontWeight.SemiBold),
    headlineSmall = mateStyle(20.sp, 28.sp, FontWeight.SemiBold),
    // 20
    titleLarge = mateStyle(20.sp, 28.sp, FontWeight.SemiBold),
    // 17 对话正文
    bodyLarge = mateStyle(17.sp, 26.sp, FontWeight.Normal),
    titleMedium = mateStyle(17.sp, 24.sp, FontWeight.Medium),
    // 15
    bodyMedium = mateStyle(15.sp, 22.sp, FontWeight.Normal),
    titleSmall = mateStyle(15.sp, 20.sp, FontWeight.Medium),
    // 14
    bodySmall = mateStyle(14.sp, 20.sp, FontWeight.Normal),
    // 按钮文字规格字号
    labelLarge = mateStyle(14.sp, 20.sp, FontWeight.Medium),
    // 辅助文字最小 12
    labelMedium = mateStyle(12.sp, 16.sp, FontWeight.Medium),
    labelSmall = mateStyle(12.sp, 16.sp, FontWeight.Normal),
)
