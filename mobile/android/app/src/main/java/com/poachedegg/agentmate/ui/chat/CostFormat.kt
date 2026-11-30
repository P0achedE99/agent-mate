package com.poachedegg.agentmate.ui.chat

/**
 * 费用金额展示格式化（与网站端 lib/cost-format.ts 同一规则）：后端费用是
 * 十进制字符串（元），只做字符串处理、不做浮点运算。规则：最多保留 4 位小数
 * （直接截断不进位），再去掉小数尾零；没有小数部分时只留整数。
 * 非十进制数字串（异常值）原样返回，不在展示层造数。
 */

/** 十进制金额：最多 4 位小数去尾零，如 0.045 → 0.045、3.0000 → 3、12.500 → 12.5 */
fun formatCostAmount(raw: String): String {
    val trimmed = raw.trim()
    // 与网站端同一写法的正则（无花括号量词，JVM 与 Android ICU 通用）
    val match = Regex("^(\\d+)(?:\\.(\\d+))?$").find(trimmed) ?: return trimmed
    val whole = match.groupValues[1]
    val frac = match.groupValues[2].take(4).trimEnd('0')
    return if (frac.isEmpty()) whole else "$whole.$frac"
}

/** 费用列的展示值：cost 非空显示 ¥ + 金额，null（还没对上实际金额）显示「-」，不按 0 展示 */
fun costDisplayText(cost: String?): String =
    cost?.let { "¥" + formatCostAmount(it) } ?: "-"
