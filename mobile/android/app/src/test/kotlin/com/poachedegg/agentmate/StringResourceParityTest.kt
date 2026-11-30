package com.poachedegg.agentmate

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.io.File

/**
 * 中英字符串资源守卫：values/（中文默认）与 values-en/ 的每对字符串文件的
 * key 集合必须完全一致——两边漏一个 key 就会在另一种语言下崩资源或回退错乱。
 * 同时检查：单文件内重复 key、同一 key 两侧的占位符（%n$s / %n$d）集合一致
 * （占位符错位会在运行时抛 MissingFormatArgumentException）。
 * 覆盖 strings.xml、strings_agents.xml、strings_settings.xml 三对文件。
 */
class StringResourceParityTest {

    /** 匹配 string 节点的 name 属性（正则无花括号，规避 ICU 兼容问题） */
    private val keyPattern = Regex("<string\\s+name=\"([^\"]+)\"")

    /** 提取值里的位置占位符（%1$s、%2$d 这类） */
    private val placeholderPattern = Regex("%\\d+\\$[sdf]")

    /** 覆盖的三对字符串文件（values/ 为中文默认，values-en/ 为英文） */
    private val files = listOf("strings.xml", "strings_agents.xml", "strings_settings.xml")

    @Test
    fun `中英字符串 key 集合一致`() {
        val root = sequenceOf(File("src/main/res"), File("app/src/main/res"))
            .firstOrNull { it.isDirectory }
            ?: File("src/main/res")

        files.forEach { name ->
            val zh = entries(File(root, "values/$name"))
            val en = entries(File(root, "values-en/$name"))

            val missingInEn = zh.keys - en.keys
            val missingInZh = en.keys - zh.keys
            if (missingInEn.isNotEmpty() || missingInZh.isNotEmpty()) {
                fail(
                    "$name 中英字符串 key 不一致：" +
                        "英文缺失 ${missingInEn.sorted()}；中文缺失 ${missingInZh.sorted()}",
                )
            }
            assertEquals("$name 两侧 key 集合应一致", zh.keys, en.keys)

            // 占位符一致：同一 key 的两侧格式参数集合必须相同
            zh.forEach { (key, value) ->
                val zhArgs = placeholderPattern.findAll(value).map { it.value }.toSet()
                val enArgs = placeholderPattern.findAll(en.getValue(key)).map { it.value }.toSet()
                if (zhArgs != enArgs) {
                    fail("$name 的「$key」中英占位符不一致：中文 $zhArgs，英文 $enArgs")
                }
            }
        }
    }

    /** 返回文件里的 key → 值文本；重复 key 一并报出 */
    private fun entries(file: File): Map<String, String> {
        assertTrue("资源文件不存在：${file.absolutePath}", file.isFile)
        val content = file.readText()
        val counts = mutableMapOf<String, Int>()
        val values = mutableMapOf<String, String>()
        keyPattern.findAll(content).forEach { match ->
            val key = match.groupValues[1]
            counts[key] = (counts[key] ?: 0) + 1
            if (key !in values) values[key] = content.substring(match.range.last + 1).substringBefore("</string>")
        }
        val duplicated = counts.filterValues { it > 1 }.keys
        if (duplicated.isNotEmpty()) {
            fail("资源文件里有重复 key：$duplicated（文件 ${file.name}）")
        }
        return values
    }
}
