package com.poachedegg.agentmate.ui.theme

import androidx.compose.ui.graphics.Color

/**
 * 手绘白板的画笔色板（守卫测试约定：固定色一律定义在 ui/theme）。
 * 7 色：第 1 色是前景色（随主题），其余固定为红 / 蓝 / 绿 / 黄 / 紫 / 白
 * （深色主题下白色可用），口径对齐网站端 whiteboard.ts 的 whiteboardPalette。
 */
object WhiteboardPalette {

    /** 固定笔画色：红 / 蓝 / 绿 / 黄 / 紫 / 白 */
    private val FIXED = listOf(
        Color(0xFFE5484D), // 红
        Color(0xFF3B82F6), // 蓝
        Color(0xFF22C55E), // 绿
        Color(0xFFEAB308), // 黄
        Color(0xFFA855F7), // 紫
        Color(0xFFFFFFFF), // 白（深色主题下可用）
    )

    /** 完整色板：前景色打头，共 7 色 */
    fun palette(foreground: Color): List<Color> = listOf(foreground) + FIXED

    /** 色板固定部分的颜色个数（不含前景色） */
    val FIXED_COUNT: Int
        get() = FIXED.size
}
