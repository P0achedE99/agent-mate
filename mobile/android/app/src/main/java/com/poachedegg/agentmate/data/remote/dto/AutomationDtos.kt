package com.poachedegg.agentmate.data.remote.dto

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/**
 * 自动化（契约 automation 组，规划书 N16）的传输对象，字段与
 * server/api/openapi.yaml 一一对应。status / trigger.type / action.type /
 * run 的 status、trigger_type 以字符串承载，换算到领域枚举集中在本文件。
 * 领域模型也放在本文件（与待办 TodoDtos.kt 同一套安排）。
 */

/** 触发器（读取）；schedule 带 cron，once 带 run_at，webhook 无额外字段 */
@Serializable
data class AutomationTriggerDto(
    val type: String,
    val cron: String? = null,
    @SerialName("run_at") val runAt: String? = null,
)

/** 动作（读取）；webhook 动作的 secret 只回是否已设置与掩码 */
@Serializable
data class AutomationActionDto(
    val type: String,
    @SerialName("title_template") val titleTemplate: String? = null,
    val url: String? = null,
    @SerialName("secret_set") val secretSet: Boolean? = null,
    @SerialName("secret_masked") val secretMasked: String? = null,
)

/** 一个自动化 */
@Serializable
data class AutomationDto(
    val id: String,
    val name: String,
    val description: String? = null,
    val enabled: Boolean,
    @SerialName("agent_id") val agentId: String,
    val prompt: String,
    val trigger: AutomationTriggerDto,
    val actions: List<AutomationActionDto> = emptyList(),
    @SerialName("webhook_token_set") val webhookTokenSet: Boolean,
    /** 运行结果是否送回 conversation_id 指向的会话 */
    @SerialName("deliver_to_conversation") val deliverToConversation: Boolean = false,
    /** 结果送回的会话 ID；只在对话里创建自动化时由服务端记录 */
    @SerialName("conversation_id") val conversationId: String? = null,
    @SerialName("next_run_at") val nextRunAt: String? = null,
    @SerialName("last_run_at") val lastRunAt: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("updated_at") val updatedAt: String,
)

/** 自动化分页数据 */
@Serializable
data class AutomationListDto(
    val list: List<AutomationDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 触发器输入；schedule 必须带 cron，once 必须带 run_at，webhook 不接受 cron 与 run_at */
@Serializable
data class AutomationTriggerInputDto(
    val type: String,
    val cron: String? = null,
    @SerialName("run_at") val runAt: String? = null,
)

/** 动作输入；notify 不带附加字段（首版动作固定为「运行后通知」） */
@Serializable
data class AutomationActionInputDto(
    val type: String,
    @SerialName("title_template") val titleTemplate: String? = null,
    val url: String? = null,
    val secret: String? = null,
)

/** 新增自动化请求体（首版不做编辑，修改接口未接入） */
@Serializable
data class AutomationCreateRequest(
    val name: String,
    val description: String? = null,
    val enabled: Boolean? = null,
    @SerialName("agent_id") val agentId: String,
    val prompt: String,
    val trigger: AutomationTriggerInputDto,
    val actions: List<AutomationActionInputDto>? = null,
)

/** 开关请求体 */
@Serializable
data class AutomationToggleRequest(val enabled: Boolean)

/** 修改自动化的请求体（安卓首版只改 deliver_to_conversation 一项） */
@Serializable
data class AutomationUpdateRequest(
    @SerialName("deliver_to_conversation") val deliverToConversation: Boolean,
)

/** 一条运行记录；usage / action_results 是执行方回填的不透明 JSON，首版不展示 */
@Serializable
data class AutomationRunDto(
    val id: String,
    @SerialName("automation_id") val automationId: String,
    val status: String,
    @SerialName("trigger_type") val triggerType: String,
    @SerialName("started_at") val startedAt: String? = null,
    @SerialName("finished_at") val finishedAt: String? = null,
    @SerialName("duration_ms") val durationMs: Long? = null,
    val output: String? = null,
    @SerialName("error_message") val errorMessage: String? = null,
    @SerialName("conversation_id") val conversationId: String? = null,
    @SerialName("created_at") val createdAt: String,
)

/** 运行记录分页数据 */
@Serializable
data class AutomationRunListDto(
    val list: List<AutomationRunDto>,
    val total: Int,
    val page: Int,
    @SerialName("page_size") val pageSize: Int,
)

/** 草稿里的一个动作（webhook 动作不带 url 与 secret） */
@Serializable
data class AutomationDraftActionDto(
    val type: String,
    @SerialName("title_template") val titleTemplate: String? = null,
)

/** 自然语言起草的草稿（不落库）；cron / run_at 解析不出为 null */
@Serializable
data class AutomationDraftDto(
    val name: String? = null,
    val trigger: AutomationTriggerDto,
    val prompt: String? = null,
    val actions: List<AutomationDraftActionDto> = emptyList(),
)

/** 自然语言起草请求体（1–500 字） */
@Serializable
data class AutomationParseRequest(val text: String)

// ---- 领域模型 ----

enum class AutomationTriggerType(val wire: String) {
    SCHEDULE("schedule"),
    WEBHOOK("webhook"),
    ONCE("once");

    companion object {
        fun fromWire(value: String): AutomationTriggerType =
            entries.firstOrNull { it.wire == value } ?: SCHEDULE
    }
}

enum class AutomationActionType(val wire: String) {
    NOTIFY("notify"),
    CREATE_TODO("create_todo"),
    WEBHOOK("webhook");

    companion object {
        fun fromWire(value: String): AutomationActionType =
            entries.firstOrNull { it.wire == value } ?: NOTIFY
    }
}

enum class AutomationRunStatus(val wire: String) {
    QUEUED("queued"),
    RUNNING("running"),
    SUCCESS("success"),
    FAILED("failed"),
    TIMEOUT("timeout"),
    SKIPPED("skipped");

    companion object {
        fun fromWire(value: String): AutomationRunStatus =
            entries.firstOrNull { it.wire == value } ?: QUEUED
    }
}

enum class AutomationRunTriggerType(val wire: String) {
    SCHEDULE("schedule"),
    WEBHOOK("webhook"),
    MANUAL("manual");

    companion object {
        fun fromWire(value: String): AutomationRunTriggerType =
            entries.firstOrNull { it.wire == value } ?: MANUAL
    }
}

/** 触发器（领域侧）；once 触发器的 runAt 是 ISO-8601 原文（展示时换算本地时区） */
data class AutomationTrigger(
    val type: AutomationTriggerType,
    val cron: String?,
    val runAt: String? = null,
)

/** 动作（领域侧） */
data class AutomationAction(
    val type: AutomationActionType,
    val titleTemplate: String? = null,
    val url: String? = null,
    val secretSet: Boolean = false,
    val secretMasked: String? = null,
)

/** 一个自动化（时间均为带时区 ISO-8601 原文，展示时换算本地时区） */
data class Automation(
    val id: String,
    val name: String,
    val description: String,
    val enabled: Boolean,
    val agentId: String,
    val prompt: String,
    val trigger: AutomationTrigger,
    val actions: List<AutomationAction>,
    val webhookTokenSet: Boolean,
    /** 运行结果是否送回 conversation_id 指向的会话 */
    val deliverToConversation: Boolean = false,
    /** 结果送回的会话 ID；在对话里创建时由服务端记录 */
    val conversationId: String? = null,
    val nextRunAt: String?,
    val lastRunAt: String?,
    val createdAt: String,
)

/** 自动化分页 */
data class AutomationPage(
    val items: List<Automation>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 一次运行记录 */
data class AutomationRun(
    val id: String,
    val automationId: String,
    val status: AutomationRunStatus,
    val triggerType: AutomationRunTriggerType,
    val startedAt: String?,
    val finishedAt: String?,
    val durationMs: Long?,
    val output: String?,
    val errorMessage: String?,
    val conversationId: String?,
    val createdAt: String,
)

/** 运行记录分页 */
data class AutomationRunPage(
    val items: List<AutomationRun>,
    val total: Int,
    val page: Int,
    val pageSize: Int,
)

/** 自然语言起草产出的草稿（未落库） */
data class AutomationDraft(
    val name: String,
    /** 触发器类型；schedule 解析不出 cron / once 解析不出 run_at 时字段为 null（表单里让用户补填） */
    val triggerType: AutomationTriggerType,
    /** schedule 触发器时为 cron 字符串（解析不出为 null），其它触发器恒为 null */
    val cron: String?,
    /** once 触发器时为本次运行时间（RFC3339 原文；解析不出为 null），其它触发器恒为 null */
    val runAt: String?,
    val prompt: String,
    val actions: List<AutomationActionType>,
)

/** 新建表单提交的领域入参（schedule 或 once 触发器 + notify 动作） */
data class AutomationCreateInput(
    val name: String,
    val enabled: Boolean,
    val agentId: String,
    val prompt: String,
    /** schedule 缺省（首版历史口径）；once 必须带 runAt */
    val triggerType: AutomationTriggerType = AutomationTriggerType.SCHEDULE,
    /** schedule 触发器的 cron；once 触发器为 null */
    val cron: String? = null,
    /** once 触发器的运行时间（ISO-8601 带时区）；schedule 触发器为 null */
    val runAt: String? = null,
)

// ---- DTO → 领域模型换算 ----

fun AutomationTriggerDto.toDomain() = AutomationTrigger(
    type = AutomationTriggerType.fromWire(type),
    cron = cron,
    runAt = runAt,
)

fun AutomationActionDto.toDomain() = AutomationAction(
    type = AutomationActionType.fromWire(type),
    titleTemplate = titleTemplate,
    url = url,
    secretSet = secretSet ?: false,
    secretMasked = secretMasked,
)

fun AutomationDto.toDomain() = Automation(
    id = id,
    name = name,
    description = description ?: "",
    enabled = enabled,
    agentId = agentId,
    prompt = prompt,
    trigger = trigger.toDomain(),
    actions = actions.map { it.toDomain() },
    webhookTokenSet = webhookTokenSet,
    deliverToConversation = deliverToConversation,
    conversationId = conversationId,
    nextRunAt = nextRunAt,
    lastRunAt = lastRunAt,
    createdAt = createdAt,
)

fun AutomationListDto.toDomain() = AutomationPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun AutomationRunDto.toDomain() = AutomationRun(
    id = id,
    automationId = automationId,
    status = AutomationRunStatus.fromWire(status),
    triggerType = AutomationRunTriggerType.fromWire(triggerType),
    startedAt = startedAt,
    finishedAt = finishedAt,
    durationMs = durationMs,
    output = output,
    errorMessage = errorMessage,
    conversationId = conversationId,
    createdAt = createdAt,
)

fun AutomationRunListDto.toDomain() = AutomationRunPage(
    items = list.map { it.toDomain() },
    total = total,
    page = page,
    pageSize = pageSize,
)

fun AutomationDraftDto.toDomain() = AutomationDraft(
    name = name ?: "",
    triggerType = AutomationTriggerType.fromWire(trigger.type),
    cron = if (AutomationTriggerType.fromWire(trigger.type) == AutomationTriggerType.SCHEDULE) {
        trigger.cron
    } else {
        null
    },
    runAt = if (AutomationTriggerType.fromWire(trigger.type) == AutomationTriggerType.ONCE) {
        trigger.runAt
    } else {
        null
    },
    prompt = prompt ?: "",
    actions = actions.map { AutomationActionType.fromWire(it.type) },
)
