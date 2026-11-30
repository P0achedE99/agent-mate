package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 自主任务（契约 agent-task 组）的传输对象与领域模型，字段与
 * server/api/openapi.yaml 一一对应。执行是异步的：创建后为 queued，
 * 结果、用量与耗时由执行侧回填，状态经列表 / 详情与同步事件获取。
 */

// ---- 传输对象 ----

/** 执行约束；max_rounds / cost_limit 为恢复放宽与新建可选约束（费用单位「分」） */
@Serializable
data class AgentTaskConstraintsDto(
    @SerialName("max_rounds") val maxRounds: Int? = null,
    @SerialName("time_limit_minutes") val timeLimitMinutes: Int? = null,
    /** 费用上限（单位「分」）；0 表示不限制 */
    @SerialName("cost_limit") val costLimit: Int? = null,
)

/** 一个子 agent 任务 */
@Serializable
data class AgentTaskDto(
    val id: String,
    @SerialName("conversation_id") val conversationId: String? = null,
    @SerialName("agent_id") val agentId: String,
    val goal: String,
    val context: String? = null,
    val constraints: AgentTaskConstraintsDto? = null,
    val status: String,
    @SerialName("pause_reason") val pauseReason: String? = null,
    val guidance: String? = null,
    @SerialName("rounds_used") val roundsUsed: Int = 0,
    /** 已落库的步骤总数（只读） */
    @SerialName("steps_total") val stepsTotal: Int = 0,
    @SerialName("interrupted_count") val interruptedCount: Int = 0,
    @SerialName("duration_ms") val durationMs: Long? = null,
    val usage: AgentTaskUsageDto? = null,
    /** 按用量汇总的费用（单位「分」）；无法计费或未回填为 null */
    @SerialName("cost_amount") val costAmount: Long? = null,
    val result: String? = null,
    @SerialName("error_message") val errorMessage: String? = null,
    /** 汇报状态：pending / reported / skipped / failed */
    @SerialName("report_status") val reportStatus: String = "skipped",
    /** 派发任务的消息 ID（主 agent 经 task_dispatch 派发时挂载）；用户直接下达为 null */
    @SerialName("dispatch_message_id") val dispatchMessageId: String? = null,
    /** 汇报消息 ID（终态汇报发出后回填）；未汇报为 null */
    @SerialName("report_message_id") val reportMessageId: String? = null,
    @SerialName("started_at") val startedAt: String? = null,
    @SerialName("finished_at") val finishedAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 用量汇总（执行侧回填；未回填为 null） */
@Serializable
data class AgentTaskUsageDto(
    @SerialName("input_tokens") val inputTokens: Long,
    @SerialName("output_tokens") val outputTokens: Long,
    val cost: String? = null,
)

/** 任务的一个步骤（与事件步骤结构 TaskStep 同形） */
@Serializable
data class AgentTaskStepDto(
    val index: Int,
    val type: String,
    val title: String,
    @SerialName("input_summary") val inputSummary: String? = null,
    @SerialName("output_summary") val outputSummary: String? = null,
    val status: String,
    @SerialName("duration_ms") val durationMs: Long? = null,
    @SerialName("created_at") val createdAt: String,
)

/** 任务详情：任务本体 + 全部步骤（契约 AgentTaskDetail） */
@Serializable
data class AgentTaskDetailDto(
    val id: String,
    @SerialName("conversation_id") val conversationId: String? = null,
    @SerialName("agent_id") val agentId: String,
    val goal: String,
    val context: String? = null,
    val constraints: AgentTaskConstraintsDto? = null,
    val status: String,
    @SerialName("pause_reason") val pauseReason: String? = null,
    val guidance: String? = null,
    @SerialName("rounds_used") val roundsUsed: Int = 0,
    /** 已落库的步骤总数（只读） */
    @SerialName("steps_total") val stepsTotal: Int = 0,
    @SerialName("interrupted_count") val interruptedCount: Int = 0,
    @SerialName("duration_ms") val durationMs: Long? = null,
    val usage: AgentTaskUsageDto? = null,
    @SerialName("cost_amount") val costAmount: Long? = null,
    val result: String? = null,
    @SerialName("error_message") val errorMessage: String? = null,
    /** 汇报状态：pending / reported / skipped / failed */
    @SerialName("report_status") val reportStatus: String = "skipped",
    /** 派发任务的消息 ID（主 agent 经 task_dispatch 派发时挂载）；用户直接下达为 null */
    @SerialName("dispatch_message_id") val dispatchMessageId: String? = null,
    /** 汇报消息 ID（终态汇报发出后回填）；未汇报为 null */
    @SerialName("report_message_id") val reportMessageId: String? = null,
    @SerialName("started_at") val startedAt: String? = null,
    @SerialName("finished_at") val finishedAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
    val steps: List<AgentTaskStepDto> = emptyList(),
)

/** 任务分页列表 */
@Serializable
data class AgentTaskListDto(
    val list: List<AgentTaskDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 步骤分页列表（详情接口已内嵌全部步骤，本端不单独翻步骤页） */
@Serializable
data class AgentTaskStepListDto(
    val list: List<AgentTaskStepDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 下达目标请求体：context 为空省略（explicitNulls=false 自动省略），constraints 可整省 */
@Serializable
data class AgentTaskCreateRequest(
    @SerialName("agent_id") val agentId: String,
    val goal: String,
    val context: String? = null,
    val constraints: AgentTaskConstraintsDto? = null,
)

/**
 * 暂停 / 恢复的请求体（可省略请求体；guidance 超过 2000 字被 422 拒绝）。
 * max_rounds / cost_limit 只在恢复时生效：放宽（覆盖）对应约束后续跑；
 * 费用单位「分」，0 表示不限制。字段为 null 时省略（服务端沿用任务原约束）。
 */
@Serializable
data class AgentTaskActionRequest(
    val guidance: String? = null,
    @SerialName("max_rounds") val maxRounds: Int? = null,
    @SerialName("cost_limit") val costLimit: Int? = null,
)

// ---- 领域模型 ----

/** 任务状态 */
enum class AgentTaskStatus(val wire: String) {
    QUEUED("queued"),
    RUNNING("running"),
    PAUSED("paused"),
    COMPLETED("completed"),
    FAILED("failed"),
    CANCELLED("cancelled"),
    TIMEOUT("timeout");

    companion object {
        /** 未知取值兜底为排队中（不让脏数据炸掉列表） */
        fun fromWire(value: String?): AgentTaskStatus =
            entries.firstOrNull { it.wire == value } ?: QUEUED
    }
}

/** 暂停原因（仅在 paused 或已请求暂停时有值） */
enum class AgentTaskPauseReason(val wire: String) {
    USER("user"),
    CONFIRM("confirm"),
    LIMIT("limit"),
    ERROR("error");

    companion object {
        fun fromWire(value: String?): AgentTaskPauseReason? =
            entries.firstOrNull { it.wire == value }
    }
}

/** 步骤类型：think（推理）/ tool（工具调用）/ message（消息与结果总览） */
enum class AgentTaskStepType(val wire: String) {
    THINK("think"),
    TOOL("tool"),
    MESSAGE("message");

    companion object {
        /** 未知取值兜底为消息（按纯文本步骤展示，不让脏数据炸掉时间线） */
        fun fromWire(value: String?): AgentTaskStepType =
            entries.firstOrNull { it.wire == value } ?: MESSAGE
    }
}

/** 步骤状态 */
enum class AgentTaskStepStatus(val wire: String) {
    RUNNING("running"),
    DONE("done"),
    FAILED("failed"),
    SKIPPED("skipped");

    companion object {
        fun fromWire(value: String?): AgentTaskStepStatus =
            entries.firstOrNull { it.wire == value } ?: RUNNING
    }
}

/** 汇报状态：pending（待汇报）/ reported（已汇报）/ skipped（无需汇报）/ failed（放弃） */
enum class AgentTaskReportStatus(val wire: String) {
    PENDING("pending"),
    REPORTED("reported"),
    SKIPPED("skipped"),
    FAILED("failed");

    companion object {
        /** 未知取值兜底为无需汇报（不参与界面判定，防御脏数据） */
        fun fromWire(value: String?): AgentTaskReportStatus =
            entries.firstOrNull { it.wire == value } ?: SKIPPED
    }
}

/** 终态：completed / failed / cancelled / timeout（可删除、轮询与补拉以此停） */
val AgentTaskStatus.isTerminal: Boolean
    get() = this == AgentTaskStatus.COMPLETED || this == AgentTaskStatus.FAILED ||
        this == AgentTaskStatus.CANCELLED || this == AgentTaskStatus.TIMEOUT

/** 用量汇总 */
data class AgentTaskUsage(
    val inputTokens: Long,
    val outputTokens: Long,
    val cost: String?,
)

/** 一个任务（时间为 ISO-8601 原文，展示时换算本地时区） */
data class AgentTask(
    val id: String,
    val conversationId: String?,
    val agentId: String,
    val goal: String,
    val context: String?,
    /** 时长上限（分钟）；服务端缺省 90 */
    val timeLimitMinutes: Int?,
    /** 轮数上限（constraints.max_rounds）；服务端配置缺省，未给为 null */
    val maxRounds: Int? = null,
    /** 费用上限（constraints.cost_limit，单位「分」）；0 表示不限制，未给为 null */
    val costLimitCents: Int? = null,
    val status: AgentTaskStatus,
    val pauseReason: AgentTaskPauseReason?,
    val guidance: String?,
    val roundsUsed: Int,
    /** 已落库的步骤总数（只读） */
    val stepsTotal: Int = 0,
    /** 执行耗时毫秒（后端折算）；未结束为 null */
    val durationMs: Long?,
    val usage: AgentTaskUsage?,
    /** 按用量汇总的费用（单位「分」）；无法计费或未回填为 null */
    val costCents: Long?,
    /** 执行结果（子 agent 的最终回答）；未完成为 null */
    val result: String?,
    /** 失败 / 超时 / 取消的中文原因；成功为 null */
    val errorMessage: String?,
    /** 汇报状态（契约 report_status） */
    val reportStatus: AgentTaskReportStatus = AgentTaskReportStatus.SKIPPED,
    /** 派发任务的消息 ID（主 agent 经 task_dispatch 派发时挂载）；用户直接下达为 null */
    val dispatchMessageId: String? = null,
    /** 汇报消息 ID（终态汇报发出后回填）；未汇报为 null */
    val reportMessageId: String? = null,
    val startedAt: String?,
    val finishedAt: String?,
    val createdAt: String,
)

/** 任务详情：任务本体 + 全部步骤 */
data class AgentTaskDetail(
    val task: AgentTask,
    val steps: List<AgentTaskStep>,
)

/** 一个步骤 */
data class AgentTaskStep(
    val index: Int,
    val type: AgentTaskStepType,
    val title: String,
    val inputSummary: String?,
    val outputSummary: String?,
    val status: AgentTaskStepStatus,
    val durationMs: Long?,
    val createdAt: String,
)

/** 任务分页 */
data class AgentTaskPage(
    val items: List<AgentTask>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 新建表单提交的领域入参（context 为空由仓库层省略） */
data class AgentTaskCreateInput(
    val agentId: String,
    val goal: String,
    /** 背景；空串按未提供处理 */
    val context: String? = null,
    /** 时长上限（分钟）；null 交给服务端缺省 90 */
    val timeLimitMinutes: Int? = null,
    /** 费用上限（单位「分」）；null 不带（服务端不限） */
    val costLimitCents: Int? = null,
)

/** 恢复的领域入参：留空的字段由仓库层省略（服务端沿用任务原约束）；0 也发送（= 不限制） */
data class AgentTaskResumeInput(
    /** 追加指示；null 不带 */
    val guidance: String? = null,
    /** 放宽后的轮数上限；null 不带 */
    val maxRounds: Int? = null,
    /** 放宽后的费用上限（单位「分」）；null 不带 */
    val costLimitCents: Int? = null,
)

// ---- DTO → 领域模型换算 ----

private fun AgentTaskUsageDto?.toDomain() = this?.let {
    AgentTaskUsage(inputTokens = it.inputTokens, outputTokens = it.outputTokens, cost = it.cost)
}

private fun AgentTaskDto.toDomain() = AgentTask(
    id = id,
    conversationId = conversationId,
    agentId = agentId,
    goal = goal,
    context = context,
    timeLimitMinutes = constraints?.timeLimitMinutes,
    maxRounds = constraints?.maxRounds,
    costLimitCents = constraints?.costLimit,
    status = AgentTaskStatus.fromWire(status),
    pauseReason = AgentTaskPauseReason.fromWire(pauseReason),
    guidance = guidance,
    roundsUsed = roundsUsed,
    stepsTotal = stepsTotal,
    durationMs = durationMs,
    usage = usage.toDomain(),
    costCents = costAmount,
    result = result,
    errorMessage = errorMessage,
    reportStatus = AgentTaskReportStatus.fromWire(reportStatus),
    dispatchMessageId = dispatchMessageId,
    reportMessageId = reportMessageId,
    startedAt = startedAt,
    finishedAt = finishedAt,
    createdAt = createdAt,
)

fun AgentTaskStepDto.toDomain() = AgentTaskStep(
    index = index,
    type = AgentTaskStepType.fromWire(type),
    title = title,
    inputSummary = inputSummary,
    outputSummary = outputSummary,
    status = AgentTaskStepStatus.fromWire(status),
    durationMs = durationMs,
    createdAt = createdAt,
)

fun AgentTaskListDto.toDomain() = AgentTaskPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun AgentTaskDetailDto.toDomain() = AgentTaskDetail(
    task = AgentTask(
        id = id,
        conversationId = conversationId,
        agentId = agentId,
        goal = goal,
        context = context,
        timeLimitMinutes = constraints?.timeLimitMinutes,
        maxRounds = constraints?.maxRounds,
        costLimitCents = constraints?.costLimit,
        status = AgentTaskStatus.fromWire(status),
        pauseReason = AgentTaskPauseReason.fromWire(pauseReason),
        guidance = guidance,
        roundsUsed = roundsUsed,
        stepsTotal = stepsTotal,
        durationMs = durationMs,
        usage = usage.toDomain(),
        costCents = costAmount,
        result = result,
        errorMessage = errorMessage,
        reportStatus = AgentTaskReportStatus.fromWire(reportStatus),
        dispatchMessageId = dispatchMessageId,
        reportMessageId = reportMessageId,
        startedAt = startedAt,
        finishedAt = finishedAt,
        createdAt = createdAt,
    ),
    steps = steps.map { it.toDomain() },
)
