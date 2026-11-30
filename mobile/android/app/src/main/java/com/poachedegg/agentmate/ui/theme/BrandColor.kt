package com.poachedegg.agentmate.ui.theme

/**
 * 品牌设计令牌（纯 Kotlin，不依赖 Android）。
 *
 * 与 Web 端共用同一份令牌定义（规划书 5.1 节）。抽成纯数据类是为了让
 * 对比度测试可以直接在 JVM 上跑，不需要 Robolectric。
 *
 * 约束（WCAG 2.1 相对亮度公式，由 BrandPaletteContrastTest 固化）：
 * 正文、次要文字与「用作文字的主色/错误色」在其出现的底色（应用底色、面板、
 * 次级面板）上都不低于 4.5:1；占位与禁用文字只出现在面板之上，不低于 3:1；
 * 暗色边框对底色不低于 2.5:1、对面板不低于 2.0:1（肉眼可辨又不发灰）；
 * 暗色面板与底色的层次差不低于 1.25:1（改前仅约 1.1，卡片与底色几乎糊成一片）。
 */

/** ARGB 整数形式的品牌色，避免测试环境引入 Compose */
data class BrandPalette(
    // 底色与面板
    val surface: Int,               // 应用底色
    val surfacePanel: Int,          // 面板（卡片、输入框、弹层）
    val surfacePanelSecondary: Int, // 次级面板
    // 文字
    val onSurface: Int,             // 正文
    val onSurfaceSecondary: Int,    // 次要文字
    val placeholder: Int,           // 占位与禁用
    // 描边
    val outline: Int,               // 边框
    // 品牌色
    val primary: Int,               // 主色（两种模式一致）
    val primaryContainer: Int,      // 主色浅底
    // 语义色（暗色用更亮版本）
    val success: Int,
    val warning: Int,
    val danger: Int,
) {
    companion object {
        /** 强调渐变起点，仅用于发送按钮、流式光标与品牌元素 */
        const val ACCENT_GRADIENT_START: Long = 0xFF3D5EF5

        /** 强调渐变终点 */
        const val ACCENT_GRADIENT_END: Long = 0xFF22D3EE

        /**
         * 星环标志底板的深藏青渐变（左上 → 右下）。亮暗主题共用同一份深色底，
         * 与用户确认的导出图标（docs/branding/export）及 Web 端 brand.logoPlate* 令牌一致。
         */
        const val LOGO_PLATE_START: Long = 0xFF14171F

        /** 星环标志底板渐变终点 */
        const val LOGO_PLATE_END: Long = 0xFF2A314A

        /** 星环标志底板圆角占边长比例，与导出图标的烘焙圆角一致 */
        const val LOGO_PLATE_RADIUS_FRACTION = 0.235f

        /** 亮色主题令牌 */
        val light = BrandPalette(
            surface = 0xFFF7F7F8.toInt(),
            surfacePanel = 0xFFFFFFFF.toInt(),
            surfacePanelSecondary = 0xFFF2F3F5.toInt(),
            onSurface = 0xFF1A1D23.toInt(),
            onSurfaceSecondary = 0xFF5F6672.toInt(),
            placeholder = 0xFF8B93A1.toInt(),
            outline = 0xFFE5E7EB.toInt(),
            primary = 0xFF3D5EF5.toInt(),
            primaryContainer = 0xFFEBEFFE.toInt(),
            success = 0xFF1B9E4B.toInt(),
            warning = 0xFFC77700.toInt(),
            // 错误色兼作文字色：旧值 #D93A3A 对应用底色只有 4.25:1，压到 #C43737 保证全底色 ≥4.5:1
            danger = 0xFFC43737.toInt(),
        )

        /** 暗色主题令牌 */
        val dark = BrandPalette(
            surface = 0xFF0B0D12.toInt(),
            // 面板比底色亮一档、次级面板再亮一档：暗色下卡片/弹层与底色才有层次（旧值几乎糊成一片）
            surfacePanel = 0xFF202737.toInt(),
            surfacePanelSecondary = 0xFF2E384D.toInt(),
            onSurface = 0xFFECEEF2.toInt(),
            onSurfaceSecondary = 0xFFA3ABB8.toInt(),
            placeholder = 0xFF6E7684.toInt(),
            // 边框兼作输入框/Chip 描边：旧值 #262B36 与底色只差 1.37:1，肉眼看不见
            outline = 0xFF4E5A70.toInt(),
            // 暗色下主色大量用作文字（链接、TextButton、选中态）：提亮到对最亮的次级面板也 ≥4.5:1
            primary = 0xFF8EA6FB.toInt(),
            primaryContainer = 0xFF1C2540.toInt(),
            success = 0xFF5BD98A.toInt(),
            warning = 0xFFFFB020.toInt(),
            // 面板提亮后旧值 #FF6B6B 对次级面板跌到 4.22:1，同步提亮保持文字达标
            danger = 0xFFFF7B7B.toInt(),
        )
    }
}
