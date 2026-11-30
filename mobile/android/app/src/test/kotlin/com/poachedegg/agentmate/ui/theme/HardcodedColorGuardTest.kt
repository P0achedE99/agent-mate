package com.poachedegg.agentmate.ui.theme

import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.File

/**
 * 硬编码颜色守卫：深色主题下「深底深字」的根因是把前景色写死。这条测试扫
 * src/main 的 Kotlin 源码（ui/theme 除外，主题令牌本来就定义在那里）：
 * 1. 禁止 Color.Black / Color.DarkGray / Color.Gray / Color(0xFF000000) 一类
 *    黑色系写死——前景色一律用 MaterialTheme.colorScheme 或 LocalExtendedColors；
 * 2. 禁止在主题包之外出现任何 Color(0x……) 字面量构造——装饰性固定色
 *    （LOGO_PLATE_*、预设色板等）只允许定义在 ui/theme 里；
 * 3. BrandPalette 的文字/表面类令牌（light、dark、onSurface、surfacePanel……）
 *    不允许在主题包之外直接当颜色用；只放行随应用图标固定的装饰常量
 *    （ACCENT_GRADIENT_*、LOGO_PLATE_*）。
 * 正则只用 JVM 与 Android 都兼容的写法（参照 RegexPortabilityTest 的约定）。
 */
class HardcodedColorGuardTest {

    @Test
    fun `主题之外没有写死的黑色前景`() {
        val bad = scan { source -> source.matchesAny(BLACK_PATTERNS) }
        if (bad.isNotEmpty()) {
            fail("以下位置写死了黑色系颜色（深色主题下会变成黑字黑底）：\n" + bad.joinToString("\n"))
        }
    }

    @Test
    fun `主题之外没有内联的十六进制颜色构造`() {
        val bad = scan { source -> source.matchesAny(listOf(HEX_CONSTRUCTOR)) }
        if (bad.isNotEmpty()) {
            fail(
                "以下位置在 ui/theme 之外用 Color(0x…) 写死颜色（固定色一律收进主题令牌）：\n" +
                    bad.joinToString("\n"),
            )
        }
    }

    @Test
    fun `BrandPalette 的文字与表面令牌不在主题之外使用`() {
        val bad = scan { source -> brandPaletteViolations(source) }
        if (bad.isNotEmpty()) {
            fail(
                "以下位置把 BrandPalette 的主题令牌（亮/暗/文字/表面）当固定值使用：\n" +
                    bad.joinToString("\n"),
            )
        }
    }

    @Test
    fun `守卫自身能识别违例写法`() {
        val sample = """
            val a = Color.Black
            val b = Color(0xFF101010)
            val c = BrandPalette.dark.onSurface
            val ok1 = Color.White
            val ok2 = BrandPalette.LOGO_PLATE_START
            val ok3 = BrandPalette.ACCENT_GRADIENT_END
        """.trimIndent()
        assertTrue(sample.matchesAny(BLACK_PATTERNS).isNotEmpty())
        assertTrue(sample.matchesAny(listOf(HEX_CONSTRUCTOR)).isNotEmpty())
        assertTrue(brandPaletteViolations(sample).isNotEmpty())
        assertTrue(brandPaletteViolations("val ok = BrandPalette.LOGO_PLATE_START").isEmpty())
    }

    // ---- 实现 ----

    private val BLACK_PATTERNS = listOf(
        Regex("""Color\.Black"""),
        Regex("""Color\.DarkGray"""),
        Regex("""Color\.Gray"""),
    )

    /** 任何 Color(0x…) 字面量：固定色只允许出现在 ui/theme 里 */
    private val HEX_CONSTRUCTOR = Regex("""Color\(0x[0-9a-fA-F]+""")

    /** BrandPalette 允许出主题包的装饰常量（随应用图标固定的品牌资产） */
    private val BRAND_DECORATIVE = setOf(
        "ACCENT_GRADIENT_START",
        "ACCENT_GRADIENT_END",
        "LOGO_PLATE_START",
        "LOGO_PLATE_END",
        "LOGO_PLATE_RADIUS_FRACTION",
    )

    /** 匹配 BrandPalette.<标识符>，把标识符捕获出来再判断（不用前瞻，Android 兼容） */
    private val BRAND_ACCESS = Regex("""BrandPalette\.([A-Za-z_][A-Za-z0-9_]*)""")

    private fun scan(violationOf: (String) -> List<String>): List<String> {
        val root = sequenceOf(File("src/main/java"), File("app/src/main/java"))
            .firstOrNull { it.isDirectory }
            ?: File("src/main/java")
        val files = root.walkTopDown()
            .filter { it.isFile && it.extension == "kt" }
            .filter { it.absolutePath.replace('\\', '/').contains("/ui/theme/").not() }
            .toList()
        assertTrue("没找到源码目录：${root.absolutePath}", files.isNotEmpty())
        return files.flatMap { file -> violationOf(file.readText()).map { "${file.name}: $it" } }
    }

    private fun String.matchesAny(patterns: List<Regex>): List<String> =
        patterns.flatMap { pattern -> pattern.findAll(this).map { it.value } }.distinct()

    private fun brandPaletteViolations(source: String): List<String> =
        BRAND_ACCESS.findAll(source)
            .map { it.groupValues[1] }
            .filter { it !in BRAND_DECORATIVE }
            .map { token -> "BrandPalette.$token" }
            .toList()
}
