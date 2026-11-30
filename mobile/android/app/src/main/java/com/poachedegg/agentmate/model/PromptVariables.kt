package com.poachedegg.agentmate.model

/**
 * 提示词变量解析（C2）：与后端 `agents/variables.go` 的规则逐条对齐。
 *
 * - 扫描 `{{...}}`：从每个 `{{` 找最近的 `}}`，花括号内不允许再有花括号；
 * - 变量名 1 到 32 个字符（按字符数），每个字符是字母、数字或下划线
 *   （`Character.isLetterOrDigit` 覆盖中文与各语言字母，与 Go 的
 *   `unicode.IsLetter/IsDigit` 一致），不允许空格与符号；
 * - 合法变量按首次出现顺序去重；
 * - 没有闭合的 `{{` 视为不合法占位符（服务端写路径会 422，客户端实时拦截）；
 * - 读取路径只分类不抛错，合法性由编辑器提交前拦截 + 服务端 422 兜底。
 */
object PromptVariables {

    private const val MAX_NAME_CODE_POINTS = 32

    /** 占位符整体：{{...}}，内部不允许出现花括号。
     *  右花括号必须转义：桌面 JVM 的正则把单独的 `}` 当字面量，安卓的 ICU
     *  正则却当成语法错误，不转义的话一进编辑页就因类初始化失败而闪退。 */
    private val PLACEHOLDER = Regex("\\{\\{([^{}]*)\\}\\}")

    data class ParsedVariables(
        /** 合法变量名，按首次出现顺序去重 */
        val valid: List<String>,
        /** 不合法占位符的原文（含 `{{a b}}`、`{{}}` 与没有闭合的 `{{…`），提交前应拦截 */
        val invalid: List<String>,
    ) {
        val hasInvalid: Boolean get() = invalid.isNotEmpty()
    }

    fun parse(systemPrompt: String): ParsedVariables {
        val valid = LinkedHashSet<String>()
        val invalid = LinkedHashSet<String>()
        PLACEHOLDER.findAll(systemPrompt).forEach { match ->
            val name = match.groupValues[1]
            if (isValidName(name)) {
                valid += name
            } else {
                invalid += match.value
            }
        }
        // 与服务端 scanPlaceholders 一致：{{ 之后找不到 }} 是悬空占位符，也算不合法
        val dangling = systemPrompt.indexOf("{{")
        if (dangling >= 0) {
            val closedAfter = systemPrompt.indexOf("}}", dangling + 2)
            if (closedAfter < 0) {
                invalid += truncate(systemPrompt.substring(dangling))
            }
        }
        return ParsedVariables(valid = valid.toList(), invalid = invalid.toList())
    }

    /** 变量名是否合法（会话变量键、表单校验用） */
    fun isValidName(name: String): Boolean {
        val runes = name.codePointCount(0, name.length)
        if (runes < 1 || runes > MAX_NAME_CODE_POINTS) return false
        var i = 0
        while (i < name.length) {
            val codePoint = name.codePointAt(i)
            if (codePoint != '_'.code && !Character.isLetterOrDigit(codePoint)) return false
            i += Character.charCount(codePoint)
        }
        return true
    }

    /** 错误说明里的片段截断：超长截断加省略号，避免超长提示词撑爆提示 */
    private fun truncate(raw: String, maxCodePoints: Int = 40): String {
        if (raw.codePointCount(0, raw.length) <= maxCodePoints) return raw
        var end = 0
        var runes = 0
        while (end < raw.length && runes < maxCodePoints) {
            val cp = raw.codePointAt(end)
            end += Character.charCount(cp)
            runes++
        }
        return raw.substring(0, end) + "…"
    }
}
