package com.poachedegg.agentmate.ui.theme

/**
 * 个性化的三个本地偏好枚举与预设色板（纯 Kotlin，JVM 可测）。
 * raw 字符串进 DataStore；解析失败一律回退默认值，不抛异常。
 */

/** 配色方式：跟随壁纸（动态取色）/ 品牌默认 / 自定义主副色 */
enum class ColorMode(val raw: String) {
    WALLPAPER("wallpaper"),
    BRAND("brand"),
    CUSTOM("custom");

    companion object {
        val DEFAULT_RAW = WALLPAPER.raw

        /**
         * 从存储读回；null（从未设置）时按旧「动态取色」开关迁移：
         * 老开关为 false 的存量用户落在品牌默认，其余跟随壁纸。
         */
        fun resolve(raw: String?, legacyDynamicColor: Boolean?): ColorMode = when (raw) {
            BRAND.raw -> BRAND
            CUSTOM.raw -> CUSTOM
            WALLPAPER.raw -> WALLPAPER
            else -> if (legacyDynamicColor == false) BRAND else WALLPAPER
        }
    }
}

/** 界面大小三档：经 fontScale 缩放系数作用于全局文字 */
enum class UiSize(val raw: String, val fontScaleFactor: Float) {
    SMALL("small", 0.90f),
    MEDIUM("medium", 1.00f),
    LARGE("large", 1.15f);

    companion object {
        val DEFAULT_RAW = MEDIUM.raw

        /** 与系统字体缩放叠加（相乘而不是替换），系统设置照常生效 */
        fun combinedFontScale(systemFontScale: Float, size: UiSize): Float =
            (systemFontScale.coerceAtLeast(0.5f) * size.fontScaleFactor).coerceAtMost(2.0f)

        fun fromRaw(raw: String?): UiSize = when (raw) {
            SMALL.raw -> SMALL
            LARGE.raw -> LARGE
            else -> MEDIUM
        }
    }
}

/**
 * 自定义主/副色的预设色块（12 个）。放在 theme 包随守卫测试一起管理：
 * 色板定义只允许出现在这里，界面侧按索引引用，不再散写字面量色值。
 */
object PresetColors {

    /** 主色候选：中高饱和、亮暗主题都可作主色的 12 档色相 */
    val primary: List<Int> = listOf(
        0xFF3D5EF5.toInt(), // 品牌蓝
        0xFF6366F1.toInt(), // 靛蓝
        0xFF0EA5E9.toInt(), // 天蓝
        0xFF14B8A6.toInt(), // 青
        0xFF22C55E.toInt(), // 绿
        0xFF84CC16.toInt(), // 草绿
        0xFFEAB308.toInt(), // 黄
        0xFFF97316.toInt(), // 橙
        0xFFEF4444.toInt(), // 红
        0xFFEC4899.toInt(), // 粉
        0xFFA855F7.toInt(), // 紫
        0xFF8D6E63.toInt(), // 棕
    )

    /** 副色候选：与主色候选同一色环，独立选择 */
    val secondary: List<Int> = primary
}
