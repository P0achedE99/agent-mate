package com.poachedegg.agentmate

import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.File

/**
 * 安卓的正则引擎是 ICU，与桌面 JVM 的规则不一样：单独的 `}` 在 JVM 里是字面量，
 * 在 ICU 里却是语法错误。单元测试跑在 JVM 上抓不到这种错，而 Kotlin 的 `Regex`
 * 在类初始化时才编译，一错就是整页闪退（智能体编辑页曾经因此一打开就崩）。
 * 所以这里不测运行结果，直接扫主代码里全部 `Regex("…")` 字面量。
 */
class RegexPortabilityTest {

    @Test
    fun `主代码里的正则字面量没有不配对的右花括号`() {
        // 单元测试的工作目录是模块目录；万一不是，退一步按仓库根的相对路径找
        val root = sequenceOf(File("src/main/java"), File("app/src/main/java"))
            .firstOrNull { it.isDirectory }
            ?: File("src/main/java")
        val files = root.walkTopDown().filter { it.isFile && it.extension == "kt" }.toList()
        assertTrue("没找到源码目录：${root.absolutePath}", files.isNotEmpty())

        val bad = files.flatMap { file -> violations(file.readText()).map { "${file.name}: $it" } }
        if (bad.isNotEmpty()) {
            fail("以下正则在安卓上会抛 PatternSyntaxException：\n" + bad.joinToString("\n"))
        }
    }

    /** 找出文件里每个 `Regex("…")` 字面量中不配对的右花括号，返回「正则（位置）」。 */
    private fun violations(source: String): List<String> {
        val out = mutableListOf<String>()
        var from = 0
        while (true) {
            val at = source.indexOf("Regex(", from)
            if (at < 0) break
            val quote = at + "Regex(".length
            from = at + "Regex(".length
            if (quote >= source.length || source[quote] != '"') continue

            // 还原 Kotlin 字符串字面量：把转义序列换回它代表的字符
            val pattern = StringBuilder()
            var i = quote + 1
            while (i < source.length && source[i] != '"') {
                if (source[i] == '\\' && i + 1 < source.length) {
                    val esc = source[i + 1]
                    when (esc) {
                        'n' -> pattern.append('\n')
                        't' -> pattern.append('\t')
                        'r' -> pattern.append('\r')
                        'u' -> {
                            val hex = source.substring(i + 2, minOf(i + 6, source.length))
                            hex.toIntOrNull(16)?.let { pattern.append(it.toChar()) }
                            i += 4
                        }
                        else -> pattern.append(esc)
                    }
                    i += 2
                } else {
                    pattern.append(source[i])
                    i++
                }
            }
            from = i + 1
            unpairedClosingBrace(pattern.toString())?.let { pos ->
                out.add("$pattern（位置 $pos）")
            }
        }
        return out
    }

    /**
     * 返回第一个「不在方括号类里、前面没有配对的未转义 `{`」的 `}` 的位置。
     * 合法的量词（如 `{2,}`）有未转义的 `{` 与之配对；转义过的 `\{` 不算。
     */
    private fun unpairedClosingBrace(pattern: String): Int? {
        val opens = ArrayList<Unit>()
        var inClass = false
        var i = 0
        while (i < pattern.length) {
            val c = pattern[i]
            if (c == '\\' && i + 1 < pattern.length) {
                i += 2
                continue
            }
            if (inClass) {
                if (c == ']') inClass = false
            } else {
                when (c) {
                    '[' -> inClass = true
                    '{' -> opens.add(Unit)
                    '}' -> if (opens.isEmpty()) return i else opens.removeAt(opens.size - 1)
                }
            }
            i++
        }
        return null
    }
}
