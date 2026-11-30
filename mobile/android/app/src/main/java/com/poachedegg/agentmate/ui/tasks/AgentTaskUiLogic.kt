package com.poachedegg.agentmate.ui.tasks

import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskCreateInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason
import com.poachedegg.agentmate.data.remote.dto.AgentTaskResumeInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStep
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus
import com.poachedegg.agentmate.data.remote.dto.isTerminal

/**
 * 自主任务界面的展示与表单纯逻辑（口径对齐网站端 agentTaskDisplay.ts）：
 * 页签与状态映射、进行中判定与轮询开关、时长与费用的格式化、步骤排序与
 * 进度、干预按钮的可用性、新建表单校验与提交体、可派发的智能体筛选。
 * 无 Android 依赖（JVM 单测覆盖）；文案由界面层按描述符映射到 strings.xml。
 */

// ---- 页签：进行中 = 排队 + 运行中；已结束 = 失败 / 超时 / 已取消 ----

enum class AgentTaskTab {
    /** 进行中（排队中 + 运行中） */
    ACTIVE,

    /** 已暂停 */
    PAUSED,

    /** 已完成 */
    COMPLETED,

    /** 已结束（失败 / 超时 / 已取消） */
    ENDED,
}

/** 页签覆盖的状态集合（列表查询按它展开） */
fun statusesOfTab(tab: AgentTaskTab): List<AgentTaskStatus> = when (tab) {
    AgentTaskTab.ACTIVE -> listOf(AgentTaskStatus.QUEUED, AgentTaskStatus.RUNNING)
    AgentTaskTab.PAUSED -> listOf(AgentTaskStatus.PAUSED)
    AgentTaskTab.COMPLETED -> listOf(AgentTaskStatus.COMPLETED)
    AgentTaskTab.ENDED -> listOf(AgentTaskStatus.FAILED, AgentTaskStatus.CANCELLED, AgentTaskStatus.TIMEOUT)
}

/** 单个状态归属哪个页签（卡片本地过滤与测试用） */
fun tabOfStatus(status: AgentTaskStatus): AgentTaskTab = when (status) {
    AgentTaskStatus.QUEUED, AgentTaskStatus.RUNNING -> AgentTaskTab.ACTIVE
    AgentTaskStatus.PAUSED -> AgentTaskTab.PAUSED
    AgentTaskStatus.COMPLETED -> AgentTaskTab.COMPLETED
    AgentTaskStatus.FAILED, AgentTaskStatus.CANCELLED, AgentTaskStatus.TIMEOUT -> AgentTaskTab.ENDED
}

// ---- 进行中判定与轮询控制 ----

/** 排队 / 运行中即「进行中」：列表与详情的轮询都以此为开关 */
fun isTaskActive(status: AgentTaskStatus): Boolean =
    status == AgentTaskStatus.QUEUED || status == AgentTaskStatus.RUNNING

fun hasActiveTask(tasks: List<AgentTask>): Boolean = tasks.any { isTaskActive(it.status) }

/** 页面上有进行中的任务且页面可见才轮询；隐藏或全部到终态即停 */
fun shouldPoll(hasActive: Boolean, visible: Boolean): Boolean = hasActive && visible

// ---- 步骤：排序与进度 ----

/** 按步骤序号升序（契约本就升序，本地再排一道兜底乱序响应；sortBy 稳定） */
fun sortSteps(steps: List<AgentTaskStep>): List<AgentTaskStep> =
    steps.sortedBy { it.index }

/** 已完成的步骤数（只有 done 计入；failed / skipped 不算完成） */
fun doneStepCount(steps: List<AgentTaskStep>): Int =
    steps.count { it.status == AgentTaskStepStatus.DONE }

/** 卡片的步骤进度形状（done 只有完成态计入） */
data class TaskStepProgress(val done: Int, val total: Int)

/** 卡片的步骤进度：无步骤时返回 null（卡片显示「准备中」） */
fun stepProgressOf(steps: List<AgentTaskStep>): TaskStepProgress? =
    if (steps.isEmpty()) null else TaskStepProgress(done = doneStepCount(steps), total = steps.size)

// ---- 时长与费用 ----

/**
 * 毫秒 → 人话时长的形状：< 1 分钟按秒、< 1 小时按分、其余「X 小时 Y 分钟」。
 * 无法折算（null / 负数）返回 null，调用方决定不显示还是给占位。
 */
sealed interface TaskDuration {
    data class Seconds(val value: Long) : TaskDuration
    data class Minutes(val value: Long) : TaskDuration
    data class HoursMinutes(val hours: Long, val minutes: Long) : TaskDuration
}

fun taskDurationOf(ms: Long?): TaskDuration? {
    if (ms == null || ms < 0) return null
    val totalSeconds = ms / 1000
    if (totalSeconds < 60) return TaskDuration.Seconds(totalSeconds)
    val minutes = totalSeconds / 60
    if (minutes < 60) return TaskDuration.Minutes(minutes)
    return TaskDuration.HoursMinutes(hours = minutes / 60, minutes = minutes % 60)
}

/** 已用时长（毫秒）：优先后端折算的 duration_ms；进行中的任务按开始时间现算 */
fun elapsedMsOf(task: AgentTask, nowMs: Long): Long? {
    task.durationMs?.let { return it }
    val startedAt = task.startedAt ?: return null
    val started = parseApiMillis(startedAt) ?: return null
    return (nowMs - started).coerceAtLeast(0)
}

/** ISO-8601 时间 → 毫秒；解析失败返回 null */
fun parseApiMillis(iso: String?): Long? = iso?.let {
    runCatching { java.time.Instant.parse(it).toEpochMilli() }.getOrNull()
}

/**
 * 费用（单位「分」的整数）→「元」文本。只做字符串折算不做浮点运算，
 * 最多两位小数并去掉尾零：1050 → 10.5、1000 → 10、5 → 0.05。
 */
fun formatCostCents(cents: Long): String {
    val sign = if (cents < 0) "-" else ""
    val abs = kotlin.math.abs(cents)
    val whole = abs / 100
    val frac = (abs % 100).toString().padStart(2, '0').trimEnd('0')
    return if (frac.isEmpty()) "$sign$whole" else "$sign$whole.$frac"
}

// ---- 干预按钮的可用性 ----

/** 可暂停 = 排队中或运行中（运行中是「请求暂停」，执行侧在轮间收口） */
fun canPauseTask(status: AgentTaskStatus): Boolean =
    status == AgentTaskStatus.QUEUED || status == AgentTaskStatus.RUNNING

/** 可恢复 = 已暂停 */
fun canResumeTask(status: AgentTaskStatus): Boolean = status == AgentTaskStatus.PAUSED

/** 可取消 = 排队中或运行中；终态任务不允许任何干预 */
fun canCancelTask(status: AgentTaskStatus): Boolean =
    status == AgentTaskStatus.QUEUED || status == AgentTaskStatus.RUNNING

/** 可删除 = 终态任务（completed / failed / cancelled / timeout） */
fun canDeleteTask(status: AgentTaskStatus): Boolean = status.isTerminal

/**
 * 运行中的任务已请求暂停（执行侧在轮间收口成 paused，与「用户暂停」的
 * 已暂停态区分）：pause_reason=user 且还在 running 即视为请求中。
 */
fun isPauseRequested(task: AgentTask): Boolean =
    task.status == AgentTaskStatus.RUNNING && task.pauseReason == AgentTaskPauseReason.USER

// ---- 新建表单 ----

const val GOAL_MAX_LENGTH = 4000
const val CONTEXT_MAX_LENGTH = 4000
const val TIME_LIMIT_DEFAULT = 90
const val TIME_LIMIT_MIN = 1
const val TIME_LIMIT_MAX = 480

/** 新建表单状态 */
data class AgentTaskFormState(
    val goal: String = "",
    val context: String = "",
    val agentId: String = "",
    val agentName: String = "",
    /** 输入框里的原始字符串；空串表示用服务端缺省 90 */
    val timeLimit: String = TIME_LIMIT_DEFAULT.toString(),
    /** 费用上限输入（单位「元」）；空串表示不限 */
    val costLimit: String = "",
)

/** 新建表单校验错误（逐项短路，第一条错误即返回） */
enum class AgentTaskFormError {
    GOAL_REQUIRED,
    GOAL_TOO_LONG,
    CONTEXT_TOO_LONG,
    AGENT_REQUIRED,
    TIME_LIMIT_INVALID,
    COST_LIMIT_INVALID,
}

/** 输入是不是只含 ASCII 数字（Character.isDigit 会放过全角数字，toInt 会炸） */
private fun isAsciiDigits(text: String): Boolean =
    text.isNotEmpty() && text.all { it in '0'..'9' }

/** 新建表单校验：null 表示通过 */
fun validateAgentTaskForm(form: AgentTaskFormState): AgentTaskFormError? {
    val goal = form.goal.trim()
    if (goal.isEmpty()) return AgentTaskFormError.GOAL_REQUIRED
    if (goal.length > GOAL_MAX_LENGTH) return AgentTaskFormError.GOAL_TOO_LONG
    if (form.context.length > CONTEXT_MAX_LENGTH) return AgentTaskFormError.CONTEXT_TOO_LONG
    if (form.agentId.isEmpty()) return AgentTaskFormError.AGENT_REQUIRED
    // 时限留空 = 交给服务端缺省 90；给了值就必须是 1–480 的整数
    val limit = form.timeLimit.trim()
    if (limit.isNotEmpty()) {
        if (!isAsciiDigits(limit)) return AgentTaskFormError.TIME_LIMIT_INVALID
        val parsed = limit.toLongOrNull() ?: return AgentTaskFormError.TIME_LIMIT_INVALID
        if (parsed < TIME_LIMIT_MIN || parsed > TIME_LIMIT_MAX) return AgentTaskFormError.TIME_LIMIT_INVALID
    }
    // 费用留空 = 不限；给了值必须是合法金额（最多两位小数，上限 10000 元）
    if (form.costLimit.trim().isNotEmpty() && parseYuanToCents(form.costLimit) == null) {
        return AgentTaskFormError.COST_LIMIT_INVALID
    }
    return null
}

/** 表单 → 创建入参。goal / context 去空白、为空就不带；时限显式传递（等于缺省也带） */
fun toAgentTaskCreateInput(form: AgentTaskFormState): AgentTaskCreateInput {
    val context = form.context.trim()
    val parsedLimit = form.timeLimit.trim().toLongOrNull()
    val limit = parsedLimit?.takeIf { it in TIME_LIMIT_MIN.toLong()..TIME_LIMIT_MAX.toLong() }
    val costCents = if (form.costLimit.trim().isEmpty()) null else parseYuanToCents(form.costLimit)
    return AgentTaskCreateInput(
        agentId = form.agentId,
        goal = form.goal.trim(),
        context = context.takeIf { it.isNotEmpty() },
        timeLimitMinutes = limit?.toInt() ?: TIME_LIMIT_DEFAULT,
        costLimitCents = costCents?.takeIf { it > 0 },
    )
}

// ---- 可派发的智能体 ----

/** 可派发的智能体形状（列表页只需这几个字段） */
data class DispatchableAgent(
    val id: String,
    val name: String,
    val isBuiltin: Boolean,
    val allowSubagent: Boolean,
)

/** 只列本人自建且允许派发的智能体（内置智能体后端按 422/14101 拒绝） */
fun dispatchableAgents(agents: List<DispatchableAgent>): List<DispatchableAgent> =
    agents.filter { !it.isBuiltin && it.allowSubagent }

/** 干预（恢复）指示的最大长度（契约 guidance 上限） */
const val GUIDANCE_MAX_LENGTH = 2000

// ---- 费用输入（单位「元」→「分」，整数运算不做浮点） ----

/** 费用上限输入的折算上限：10000 元（100 万分），防手滑输入超长数值 */
const val COST_LIMIT_INPUT_MAX_CENTS = 1_000_000

/**
 * 「元」字符串 → 「分」整数。空串返回 0（调用方据此区分「不限」）；
 * 只接受 1–5 位整数（最多两位小数，恰好覆盖 0–10000 元上限），任何其它
 * 输入——包括超长数字——都按「格式不正确」返回 null，不抛异常也不发垃圾值
 * （20 位数字 toLong 会炸、18–19 位乘 100 会回绕成负数，必须在乘法前拦住）。
 * 正则只用 ASCII 兼容写法。
 */
fun parseYuanToCents(input: String): Int? {
    val text = input.trim()
    if (text.isEmpty()) return 0
    if (!Regex("^\\d{1,5}(\\.\\d{1,2})?$").matches(text)) return null
    val parts = text.split(".")
    // 正则已保证 ≤ 5 位整数，toLongOrNull 只是双保险（不会为 null）
    val whole = parts[0].toLongOrNull() ?: return null
    val frac = (parts.getOrElse(1) { "" } + "00").take(2).toLongOrNull() ?: return null
    val cents = whole * 100 + frac
    if (cents > COST_LIMIT_INPUT_MAX_CENTS) return null
    return cents.toInt()
}

// ---- 恢复表单（放宽上限只在 paused(limit) 时出现） ----

const val RESUME_MAX_ROUNDS_MIN = 1
const val RESUME_MAX_ROUNDS_MAX = 100

/** 恢复表单状态：空串 = 沿用任务原约束（该字段不发送） */
data class AgentTaskResumeFormState(
    val guidance: String = "",
    /** 放宽后的轮数上限，输入框原始字符串 */
    val maxRounds: String = "",
    /** 放宽后的费用上限（单位「元」），输入框原始字符串 */
    val costLimit: String = "",
)

/** 恢复表单校验错误 */
enum class AgentTaskResumeFormError {
    MAX_ROUNDS_INVALID,
    MAX_ROUNDS_BELOW_USED,
    COST_LIMIT_INVALID,
}

/**
 * 恢复表单预填：min(100, max(当前上限, 已用轮数) + 5)——必大于已用轮数
 * （预填成与已用相同会必然校验失败），再夹到契约上限内；当前上限未给
 * （服务端配置缺省）按已用轮数起算。
 */
fun suggestedResumeMaxRounds(roundsUsed: Int, currentMaxRounds: Int?): Int {
    val base = maxOf(currentMaxRounds ?: 0, roundsUsed)
    return (base + 5).coerceAtMost(RESUME_MAX_ROUNDS_MAX)
}

/** 恢复表单校验：null 表示通过（逐项短路） */
fun validateResumeForm(form: AgentTaskResumeFormState, roundsUsed: Int): AgentTaskResumeFormError? {
    val rounds = form.maxRounds.trim()
    if (rounds.isNotEmpty()) {
        if (!isAsciiDigits(rounds)) return AgentTaskResumeFormError.MAX_ROUNDS_INVALID
        val parsed = rounds.toIntOrNull() ?: return AgentTaskResumeFormError.MAX_ROUNDS_INVALID
        if (parsed < RESUME_MAX_ROUNDS_MIN || parsed > RESUME_MAX_ROUNDS_MAX) {
            return AgentTaskResumeFormError.MAX_ROUNDS_INVALID
        }
        // 放宽后的上限必须大于已用轮数，否则任务会立刻再次撞上限
        if (parsed <= roundsUsed) return AgentTaskResumeFormError.MAX_ROUNDS_BELOW_USED
    }
    if (form.costLimit.trim().isNotEmpty() && parseYuanToCents(form.costLimit) == null) {
        return AgentTaskResumeFormError.COST_LIMIT_INVALID
    }
    return null
}

/**
 * 恢复表单 → 恢复请求入参：留空的字段不带（服务端沿用任务原约束），费用
 * 上限「元」折「分」。填 0 也发送（cost_limit: 0 = 服务端口径的不限制）——
 * 「留空沿用原约束」与「显式放开上限」是两回事，不能静默丢弃用户明确填的 0。
 */
fun toAgentTaskResumeInput(form: AgentTaskResumeFormState): AgentTaskResumeInput {
    val guidance = form.guidance.trim().takeIf { it.isNotEmpty() }
    val rounds = form.maxRounds.trim().toIntOrNull()
        ?.takeIf { it in RESUME_MAX_ROUNDS_MIN..RESUME_MAX_ROUNDS_MAX }
    val costFilled = form.costLimit.trim().isNotEmpty()
    val costCents = parseYuanToCents(form.costLimit)
    return AgentTaskResumeInput(
        guidance = guidance,
        maxRounds = rounds,
        costLimitCents = if (costFilled && costCents != null) costCents else null,
    )
}
