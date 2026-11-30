package com.poachedegg.agentmate.ui.automation

import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationCreateInput
import com.poachedegg.agentmate.data.remote.dto.AutomationDraft
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationRunStatus
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType

/**
 * 自动化页的纯逻辑（无 Android 依赖，JVM 单测覆盖）：
 * - cron（5 段）解析、「下次运行」与「人话摘要」描述符（口径对齐网站端
 *   cronDescribe.ts：服务端按 UTC+8 解释 cron，最短间隔 1 分钟，4 年内无
 *   触发点视为永不触发）；
 * - 新建表单的状态、前置校验与提交入参组装（首版只有 schedule 触发器，
 *   动作固定「运行后通知」；自然语言定时先经 /automations/parse 解析出
 *   cron 才允许提交，直接输入 5 段 cron 的走本地校验）；
 * - 分页合并、运行耗时与输出摘要的展示形状。
 * 文案全部由界面层按描述符 / 枚举映射到 strings.xml，这里不出现用户可见句子。
 */

const val UTC8_OFFSET_SECONDS = 8 * 60 * 60

/** 人话摘要的形状；参数由界面层按语言填进对应的 strings.xml 条目 */
enum class CronPhrase {
    EVERY_MINUTE,
    EVERY_MINUTES,
    EVERY_HOUR,
    EVERY_HOURS,
    DAILY,
    WEEKDAYS,
    WEEKLY,
    WEEKLY_MULTI,
    MONTHLY,
}

/** 人话摘要描述符；weekdays 是 0=周日的星期序号（升序） */
data class CronDescriptor(
    val phrase: CronPhrase,
    /** 每 n 分钟 / 每 n 小时的 n */
    val n: Int? = null,
    /** 固定时刻类短语的 HH:mm（北京时间口径） */
    val time: String? = null,
    /** 每月某日的「日」 */
    val dayOfMonth: Int? = null,
    val weekdays: List<Int> = emptyList(),
)

private class FieldSpec(val min: Int, val max: Int, val isDow: Boolean)

private val FIELDS = listOf(
    FieldSpec(0, 59, isDow = false),
    FieldSpec(0, 23, isDow = false),
    FieldSpec(1, 31, isDow = false),
    FieldSpec(1, 12, isDow = false),
    FieldSpec(0, 7, isDow = true),
)

/** 单个字段 → 匹配值集合；不合法（越界/非数字/空项）返回 null */
private fun parseField(field: String, spec: FieldSpec): Set<Int>? {
    val values = mutableSetOf<Int>()
    for (term in field.split(',')) {
        if (term.isEmpty()) return null
        var body = term
        var step = 1
        var hasStep = false
        val slash = term.indexOf('/')
        if (slash != -1) {
            body = term.substring(0, slash)
            hasStep = true
            val stepPart = term.substring(slash + 1)
            if (!isAsciiDigits(stepPart)) return null
            step = stepPart.toInt()
            if (step < 1) return null
        }
        var lo: Int
        var hi: Int
        var isRange = false
        if (body == "*") {
            lo = spec.min
            hi = spec.max
        } else if (isAsciiDigits(body)) {
            lo = body.toInt()
            hi = lo
        } else {
            val range = splitRange(body) ?: return null
            lo = range.first
            hi = range.second
            isRange = true
        }
        if (lo < spec.min || hi > spec.max || lo > hi) return null
        // 单值带步进与后端同义：展开成 a-上限/n（15/5 → 15,20,…,55），而不是单值 15
        if (hasStep && body != "*" && !isRange) hi = spec.max
        var v = lo
        while (v <= hi) {
            values.add(if (spec.isDow && v == 7) 0 else v)
            v += step
        }
    }
    return if (values.isNotEmpty()) values else null
}

/** 只收 ASCII 数字（Character.isDigit 会放过全角与阿拉伯-印度数字，toInt 会炸） */
private fun isAsciiDigits(text: String): Boolean =
    text.isNotEmpty() && text.all { it in '0'..'9' }

/** 「a-b」→ (a, b)；不是区间形状返回 null */
private fun splitRange(body: String): Pair<Int, Int>? {
    val dash = body.indexOf('-')
    if (dash <= 0 || dash == body.length - 1) return null
    val loPart = body.substring(0, dash)
    val hiPart = body.substring(dash + 1)
    if (!isAsciiDigits(loPart) || !isAsciiDigits(hiPart)) return null
    return loPart.toInt() to hiPart.toInt()
}

data class ParsedCron(
    val minutes: Set<Int>,
    val hours: Set<Int>,
    /** null 表示字段是 *（不限定）；日与周同时受限时按 cron 语义「命中其一即可」 */
    val daysOfMonth: Set<Int>?,
    val months: Set<Int>?,
    val daysOfWeek: Set<Int>?,
)

/**
 * 解析 5 段 cron；支持星号、星号加步进、单值、单值带步进（a/n 展开成
 * a-上限/n，与后端一致）、区间及逗号组合，不支持英文缩写。
 */
fun parseCron(expr: String): ParsedCron? {
    val parts = expr.trim().split(WHITESPACE)
    if (parts.size != 5) return null
    val domRaw = parts[2]
    val monRaw = parts[3]
    val dowRaw = parts[4]
    val minute = parseField(parts[0], FIELDS[0]) ?: return null
    val hour = parseField(parts[1], FIELDS[1]) ?: return null
    val dom = parseField(domRaw, FIELDS[2]) ?: return null
    val mon = parseField(monRaw, FIELDS[3]) ?: return null
    val dow = parseField(dowRaw, FIELDS[4]) ?: return null
    return ParsedCron(
        minutes = minute,
        hours = hour,
        daysOfMonth = if (domRaw == "*") null else dom,
        months = if (monRaw == "*") null else mon,
        daysOfWeek = if (dowRaw == "*") null else dow,
    )
}

private val WHITESPACE = Regex("\\s+")

/** cron 在 `after` 之后（按 UTC+8 解释）的下一个触发点；解析失败或 4 年内没有触发点返回 null */
fun nextCronRun(expr: String, after: java.time.Instant): java.time.Instant? {
    val cron = parseCron(expr) ?: return null
    val zone = java.time.ZoneOffset.ofTotalSeconds(UTC8_OFFSET_SECONDS)
    // 从下一分钟开始找（cron 最短间隔 1 分钟，秒级不参与）
    val floorMinute = Math.floorDiv(after.epochSecond, 60) * 60
    val start = java.time.Instant.ofEpochSecond(floorMinute + 60)
    val startWall = start.atZone(zone)
    val startHour = startWall.hour
    val startMinute = startWall.minute
    val hours = cron.hours.sorted()
    val minutes = cron.minutes.sorted()
    // 与后端一致：在可预见的将来（4 年，含闰年）找第一个触发点
    val startDate = startWall.toLocalDate()
    for (d in 0 until 1461) {
        val day = startDate.plusDays(d.toLong())
        if (cron.months != null && day.monthValue !in cron.months) continue
        val dow = day.dayOfWeek.value % 7 // java 周一=1…周日=7；cron 0=周日
        val dayMatch = when {
            cron.daysOfMonth != null && cron.daysOfWeek != null ->
                day.dayOfMonth in cron.daysOfMonth || dow in cron.daysOfWeek
            cron.daysOfMonth != null -> day.dayOfMonth in cron.daysOfMonth
            cron.daysOfWeek != null -> dow in cron.daysOfWeek
            else -> true
        }
        if (!dayMatch) continue
        for (h in hours) {
            // 当天（d=0）只从起始时刻之后找
            if (d == 0 && h < startHour) continue
            for (m in minutes) {
                if (d == 0 && h == startHour && m < startMinute) continue
                return day.atTime(h, m).atZone(zone).toInstant()
            }
        }
    }
    return null
}

/**
 * 人话摘要；翻译不出来（复杂组合）返回 null，由调用方展示原始表达式。
 * 只覆盖常用形状：每 n 分钟 / 每 n 小时 / 每天 / 工作日 / 每周某几 / 每月某日 的固定时刻。
 */
fun describeCron(expr: String): CronDescriptor? {
    val parts = expr.trim().split(WHITESPACE)
    if (parts.size != 5) return null
    val minRaw = parts[0]
    val hourRaw = parts[1]
    val domRaw = parts[2]
    val monRaw = parts[3]
    val dowRaw = parts[4]
    val cron = parseCron(expr) ?: return null
    val restUnrestricted = domRaw == "*" && monRaw == "*" && dowRaw == "*"
    // 步进从字段下限（0）开始时展开结果正好是「每 n 个一刻」，与 a/n 的展开
    // 语义一致；从其他值起步（如 5/10）不是均匀刻度，不做人话摘要
    val minuteStep = stepFromZero(minRaw)
    val hourStep = stepFromZero(hourRaw)
    // 全星号 = 每分钟
    if (minRaw == "*" && hourRaw == "*" && restUnrestricted) {
        return CronDescriptor(CronPhrase.EVERY_MINUTE)
    }
    if (minuteStep != null && hourRaw == "*" && restUnrestricted) {
        return if (minuteStep == 1) {
            CronDescriptor(CronPhrase.EVERY_MINUTE)
        } else {
            CronDescriptor(CronPhrase.EVERY_MINUTES, n = minuteStep)
        }
    }
    // 每小时 = 分钟为 0、小时字段是 * 或 */n（* 即步进 1）
    val hourStepN = hourStep ?: if (hourRaw == "*") 1 else null
    if (hourStepN != null && minRaw == "0" && restUnrestricted) {
        return if (hourStepN == 1) {
            CronDescriptor(CronPhrase.EVERY_HOUR)
        } else {
            CronDescriptor(CronPhrase.EVERY_HOURS, n = hourStepN)
        }
    }
    // 固定时刻类：分钟与小时各取单值，月不限定
    if (cron.minutes.size != 1 || cron.hours.size != 1 || cron.months != null) return null
    val hour = cron.hours.first()
    val minute = cron.minutes.first()
    val time = "%02d:%02d".format(java.util.Locale.ROOT, hour, minute)
    if (cron.daysOfMonth == null && cron.daysOfWeek == null) {
        return CronDescriptor(CronPhrase.DAILY, time = time)
    }
    if (cron.daysOfMonth == null && cron.daysOfWeek != null) {
        val days = cron.daysOfWeek.sorted()
        if (days == listOf(1, 2, 3, 4, 5)) {
            return CronDescriptor(CronPhrase.WEEKDAYS, time = time)
        }
        if (days.size == 1) {
            return CronDescriptor(CronPhrase.WEEKLY, time = time, weekdays = days)
        }
        return CronDescriptor(CronPhrase.WEEKLY_MULTI, time = time, weekdays = days)
    }
    if (cron.daysOfWeek == null && cron.daysOfMonth != null && cron.daysOfMonth.size == 1) {
        return CronDescriptor(CronPhrase.MONTHLY, time = time, dayOfMonth = cron.daysOfMonth.first())
    }
    return null
}

/** 「星号/n」「0/n」→ n；其余形状返回 null（与网站端 minuteStep/hourStep 同口径） */
private fun stepFromZero(field: String): Int? {
    val slash = field.indexOf('/')
    if (slash <= 0 || slash == field.length - 1) return null
    val base = field.substring(0, slash)
    if (base != "*" && base != "0") return null
    val stepPart = field.substring(slash + 1)
    if (!isAsciiDigits(stepPart)) return null
    val n = stepPart.toInt()
    return if (n >= 1) n else null
}

/** 提示性校验结果：INVALID 语法不合法；NEVER 合法但 4 年内不会触发；null 通过 */
enum class CronValidity { INVALID, NEVER }

fun validateCron(expr: String): CronValidity? {
    if (parseCron(expr) == null) return CronValidity.INVALID
    return if (nextCronRun(expr, java.time.Instant.now()) == null) CronValidity.NEVER else null
}

// ---- 新建表单 ----

/** 触发方式（Webhook 首版不支持，表单不出现）：定时或只跑一次 */
enum class AutomationFormTriggerMode { SCHEDULE, ONCE }

/**
 * 新建表单状态。定时字段是自然语言或 5 段 cron 的原文；[parsedCron] 是
 * 「检查」成功后解析出的 cron（直接输入 cron 时不经解析），null 表示定时
 * 还没有着落。只跑一次模式选本地的日期时间（[runAt]），提交时合成带时区
 * ISO-8601。首版不做编辑与 Webhook 触发器，动作固定「运行后通知」。
 */
data class AutomationFormState(
    val name: String = "",
    val agentId: String = "",
    val agentName: String = "",
    /** 触发方式：定时（默认）或只跑一次 */
    val triggerMode: AutomationFormTriggerMode = AutomationFormTriggerMode.SCHEDULE,
    /** 定时的原文输入（自然语言或 cron），只对 schedule 模式有意义 */
    val scheduleInput: String = "",
    /** 解析 / 校验成功后的 cron；null 表示还没解析出 */
    val parsedCron: String? = null,
    /** once 模式的运行时间（本地墙钟），提交时合成 ISO-8601 带时区 */
    val runAt: java.time.LocalDateTime? = null,
    val prompt: String = "",
    val enabled: Boolean = true,
)

/** 前置校验的错误类型（逐项短路，第一条错误即返回） */
enum class AutomationFormError {
    NAME_REQUIRED,
    NAME_TOO_LONG,
    AGENT_REQUIRED,
    PROMPT_REQUIRED,
    PROMPT_TOO_LONG,
    SCHEDULE_REQUIRED,
    SCHEDULE_UNRESOLVED,
    SCHEDULE_INVALID,
    ONCE_REQUIRED,
    ONCE_INVALID,
    ONCE_PAST,
}

/**
 * 输入是不是一段 cron 形状的 5 段表达式（每段只含数字与 * - / ,）。
 * 形状像 cron 的按 cron 本地校验，不再送自然语言解析；中文句子即使恰好
 * 被空格分成五段（含汉字）也不会命中。
 */
fun isCronShaped(text: String): Boolean {
    val parts = text.trim().split(WHITESPACE)
    if (parts.size != 5) return false
    val cronChars = "0123456789*-/,"
    return parts.all { part -> part.isNotEmpty() && part.all { it in cronChars } }
}

/** 输入是不是一段可本地校验的合法 5 段 cron（形状像且解析通过） */
fun isCronExpression(text: String): Boolean = isCronShaped(text) && parseCron(text) != null

/**
 * 表单里实际生效的 cron：原文本身就是 cron 用原文；否则取解析结果。
 * 都没有返回 null（校验不过）。
 */
fun resolvedCron(form: AutomationFormState): String? {
    val input = form.scheduleInput.trim()
    if (isCronExpression(input)) return input
    return form.parsedCron
}

/** 表单前置校验：null 表示通过 */
fun validateAutomationForm(form: AutomationFormState): AutomationFormError? {
    val name = form.name.trim()
    if (name.isEmpty()) return AutomationFormError.NAME_REQUIRED
    if (name.length > 64) return AutomationFormError.NAME_TOO_LONG
    if (form.agentId.isEmpty()) return AutomationFormError.AGENT_REQUIRED
    val prompt = form.prompt.trim()
    if (prompt.isEmpty()) return AutomationFormError.PROMPT_REQUIRED
    if (prompt.length > 8000) return AutomationFormError.PROMPT_TOO_LONG
    if (form.triggerMode == AutomationFormTriggerMode.ONCE) {
        val runAt = form.runAt ?: return AutomationFormError.ONCE_REQUIRED
        // 与后端同口径（422/13800）：必须晚于当前时刻；365 天上限交给后端说明
        if (!runAt.isAfter(java.time.LocalDateTime.now())) {
            return AutomationFormError.ONCE_PAST
        }
        return null
    }
    val schedule = form.scheduleInput.trim()
    if (schedule.isEmpty()) return AutomationFormError.SCHEDULE_REQUIRED
    if (isCronShaped(schedule)) {
        // 与后端同口径：语法不合法或 4 年内没有触发点都算「不会触发」
        return if (isCronExpression(schedule) && validateCron(schedule) == null) {
            null
        } else {
            AutomationFormError.SCHEDULE_INVALID
        }
    }
    if (form.parsedCron == null) return AutomationFormError.SCHEDULE_UNRESOLVED
    return null
}

/** 校验通过后组装提交入参（动作固定「运行后通知」，由仓库层合成） */
fun toAutomationCreateInput(
    form: AutomationFormState,
    zone: java.time.ZoneId = java.time.ZoneId.systemDefault(),
): AutomationCreateInput = AutomationCreateInput(
    name = form.name.trim(),
    enabled = form.enabled,
    agentId = form.agentId,
    prompt = form.prompt.trim(),
    triggerType = if (form.triggerMode == AutomationFormTriggerMode.ONCE) {
        AutomationTriggerType.ONCE
    } else {
        AutomationTriggerType.SCHEDULE
    },
    cron = if (form.triggerMode == AutomationFormTriggerMode.SCHEDULE) {
        // schedule 模式校验已保证非空
        resolvedCron(form).orEmpty()
    } else {
        null
    },
    runAt = if (form.triggerMode == AutomationFormTriggerMode.ONCE) {
        // 本地墙钟合成带时区的 ISO-8601（偏移量格式，服务端按 date-time 解析）
        form.runAt?.atZone(zone)?.toInstant()?.toString()
    } else {
        null
    },
)

/** 解析 / 校验成功的 cron 回填表单（同时清掉上一条解析结果） */
fun AutomationFormState.withResolvedCron(cron: String?): AutomationFormState =
    copy(parsedCron = cron)

/**
 * 自然语言解析的草稿回填：once 草稿切到「只跑一次」并预填日期时间（RFC3339
 * 解析失败保留 null 让用户补选）；schedule 草稿回到定时模式并回填 cron。
 */
fun AutomationFormState.withResolvedDraft(
    draft: AutomationDraft,
    zone: java.time.ZoneId = java.time.ZoneId.systemDefault(),
): AutomationFormState = if (draft.triggerType == AutomationTriggerType.ONCE) {
    copy(
        triggerMode = AutomationFormTriggerMode.ONCE,
        runAt = draft.runAt?.let { parseApiInstant(it, zone) },
        parsedCron = null,
    )
} else {
    copy(
        triggerMode = AutomationFormTriggerMode.SCHEDULE,
        runAt = null,
        parsedCron = draft.cron,
    )
}

/** ISO-8601 带时区时间 → 本地墙钟；解析失败返回 null */
fun parseApiInstant(iso: String, zone: java.time.ZoneId): java.time.LocalDateTime? = runCatching {
    java.time.Instant.parse(iso).atZone(zone).toLocalDateTime()
}.getOrNull()

/**
 * 一次性自动化是否已经跑完停用（trigger=once 且 enabled=false 且已有运行）：
 * 卡片给出明确状态（「已运行 · 已停用」），避免让人以为它坏了。
 */
fun isFinishedOnce(item: Automation, hasLastRun: Boolean): Boolean =
    item.trigger.type == AutomationTriggerType.ONCE && !item.enabled && hasLastRun

// ---- 分页与展示 ----

/** 分页合并：按 id 去重后追加（翻页期间条目漂移会让同一项出现在相邻两页） */
fun <T> appendUnique(existing: List<T>, fresh: List<T>, idOf: (T) -> String): List<T> {
    val known = existing.mapTo(HashSet()) { idOf(it) }
    return existing + fresh.filter { idOf(it) !in known }
}

/** 运行耗时的展示形状；duration_ms 为 null（未结束）按「排队中」展示，与网站一致 */
sealed interface RunDuration {
    data object NotStarted : RunDuration
    data class MilliSeconds(val value: Long) : RunDuration
    data class Seconds(val value: Long) : RunDuration
    data class MinutesSeconds(val minutes: Long, val seconds: Long) : RunDuration
}

fun runDuration(durationMs: Long?): RunDuration = when {
    durationMs == null -> RunDuration.NotStarted
    durationMs < 1000 -> RunDuration.MilliSeconds(durationMs)
    durationMs < 60_000 -> RunDuration.Seconds(durationMs / 1000)
    else -> RunDuration.MinutesSeconds(durationMs / 60_000, durationMs % 60_000 / 1000)
}

/** 输出摘要：取前 [maxLines] 行（视觉截断交给 Text 的 maxLines + Ellipsis） */
fun outputPreview(output: String?, maxLines: Int = 3): String? {
    if (output.isNullOrBlank()) return null
    val lines = output.trim().lines().take(maxLines)
    return lines.joinToString("\n")
}

/** 卡片上的最近一次运行摘要形状：status 为 null 表示只有列表接口的时间（还没有准确状态） */
data class LastRunSummary(
    val status: AutomationRunStatus?,
    val at: String?,
)

/** 从一条运行记录换算卡片摘要（手动运行后立即更新卡片用） */
fun lastRunSummaryOf(run: AutomationRun): LastRunSummary =
    LastRunSummary(status = run.status, at = run.startedAt ?: run.createdAt)

/** 列表项没有缓存时先用列表接口的 last_run_at 顶一下 */
fun lastRunSummaryOf(item: Automation): LastRunSummary? =
    item.lastRunAt?.let { LastRunSummary(status = null, at = it) }
