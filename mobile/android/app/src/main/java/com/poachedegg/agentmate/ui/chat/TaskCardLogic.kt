package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.data.remote.dto.isTerminal
import com.poachedegg.agentmate.model.MessageCard
import com.poachedegg.agentmate.model.TaskCardAction

/**
 * 子 agent 任务卡片（task / task_confirm）的展示纯逻辑：task_confirm 的状态机
 * （服务端 resolution 回写优先、actions 置空兜底、本地提交结果过渡）、确认
 * 接口失败按业务码归类、来源小标按卡片类型细分、task 卡的实时状态覆盖。
 * 无 Android 依赖（R 资源常量除外），配 TaskCardLogicTest 单测。
 */

// ---- task_confirm 卡的确认结果（契约 resolution）----

const val TASK_CONFIRM_RESOLUTION_APPROVED = "approved"
const val TASK_CONFIRM_RESOLUTION_REJECTED = "rejected"
const val TASK_CONFIRM_RESOLUTION_EXPIRED = "expired"

/** task_confirm 卡的按钮取值（契约 actions） */
const val TASK_CONFIRM_ACTION_APPROVE = "approve"
const val TASK_CONFIRM_ACTION_REJECT = "reject"

/** 确认接口重复回答的业务码（409）：这个确认已被回答过（含其他设备先答） */
const val TASK_CONFIRM_CODE_ANSWERED = 11520

/** 确认接口超时晚答的业务码（409）：等待窗口内未回答，任务已按拒绝继续 */
const val TASK_CONFIRM_CODE_TIMED_OUT = 11524

/**
 * task_confirm 卡的展示状态。只读态有五种：服务端回写的 approved / rejected /
 * expired，本地判定的已回答（11520）与失效（404）。
 */
enum class TaskConfirmCardStatus {
    /** 等待回答（渲染按钮） */
    PENDING,

    /** 已批准（服务端回写） */
    APPROVED,

    /** 已拒绝（服务端回写） */
    REJECTED,

    /** 已超时，任务已按拒绝继续（服务端回写 expired 或晚答 409/11524） */
    TIMEOUT,

    /** 已被回答（重复回答 409/11520） */
    ANSWERED,

    /** 已失效或超时（404 / actions 置空且无 resolution） */
    INVALID,
}

/** task_confirm 卡的本地提交状态（提交成功与失败都只是过渡，回写到达后让位） */
data class TaskConfirmCardUi(
    /** 提交在途：界面据此禁用按钮防连点 */
    val busy: Boolean = false,
    /** 提交成功后的本地即时反馈；null 未提交（resolution 回写前的过渡态） */
    val answered: Boolean? = null,
    /** 提交失败后不再可答的细分：已被回答 / 已超时 / 已失效 */
    val invalid: TaskConfirmCardStatus? = null,
    /** 可重试失败（网络等）的后端中文说明；按钮保留 */
    val error: String? = null,
)

/**
 * task_confirm 卡的展示状态（优先级从高到低）：
 * 1. 服务端回写的 resolution——最可信，本地即时反馈让位（message.updated
 *    整条替换后以消息为准）；
 * 2. actions 为空且无 resolution——服务端已裁决但形状未知（旧快照），按只读失效；
 * 3. 本地提交的失效细分（11520 / 11524 / 404）；
 * 4. 本地提交成功（approved / rejected 过渡态）；
 * 5. 其余为等待回答。
 */
fun taskConfirmCardStatus(card: MessageCard, ui: TaskConfirmCardUi?): TaskConfirmCardStatus {
    when (card.resolution) {
        TASK_CONFIRM_RESOLUTION_APPROVED -> return TaskConfirmCardStatus.APPROVED
        TASK_CONFIRM_RESOLUTION_REJECTED -> return TaskConfirmCardStatus.REJECTED
        TASK_CONFIRM_RESOLUTION_EXPIRED -> return TaskConfirmCardStatus.TIMEOUT
        else -> Unit
    }
    if (card.actions.isEmpty()) return TaskConfirmCardStatus.INVALID
    ui?.invalid?.let { return it }
    when (ui?.answered) {
        true -> return TaskConfirmCardStatus.APPROVED
        false -> return TaskConfirmCardStatus.REJECTED
        else -> Unit
    }
    return TaskConfirmCardStatus.PENDING
}

/** 确认卡是否只读（不渲染按钮） */
fun isTaskConfirmReadonly(card: MessageCard, ui: TaskConfirmCardUi?): Boolean =
    taskConfirmCardStatus(card, ui) != TaskConfirmCardStatus.PENDING

/**
 * 确认接口失败 → 本地失效细分（不再可答）：业务码 11520 已回答、11524 已超时、
 * HTTP 404 已失效；其余失败返回 null（显示后端中文说明，按钮保留可重试）。
 */
fun taskConfirmInvalidOnFailure(businessCode: Int, httpStatus: Int?): TaskConfirmCardStatus? =
    when {
        businessCode == TASK_CONFIRM_CODE_ANSWERED -> TaskConfirmCardStatus.ANSWERED
        businessCode == TASK_CONFIRM_CODE_TIMED_OUT -> TaskConfirmCardStatus.TIMEOUT
        httpStatus == 404 -> TaskConfirmCardStatus.INVALID
        else -> null
    }

/**
 * 确认卡的按钮渲染取值：按契约 actions 渲染（只画服务端建议的按钮）；
 * actions 缺省为空时回落为两个按钮（与网站端同口径）。未知取值不渲染。
 */
fun showsTaskConfirmApprove(card: MessageCard): Boolean =
    card.actions.isEmpty() || TASK_CONFIRM_ACTION_APPROVE in card.actions

fun showsTaskConfirmReject(card: MessageCard): Boolean =
    card.actions.isEmpty() || TASK_CONFIRM_ACTION_REJECT in card.actions

/**
 * task 卡的展示状态：卡片自带的终态快照优先（汇报消息随终态发出，之后的
 * progress 事件可能是恢复重跑的中间态，不能把已汇报的终态冲掉）；卡片本身
 * 不是终态（防御形状）时才让位给实时状态。
 */
fun taskCardDisplayStatus(
    card: MessageCard,
    liveStatus: com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus?,
): com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus {
    val cardStatus = com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.fromWire(card.status)
    if (liveStatus == null || cardStatus.isTerminal) return cardStatus
    return liveStatus
}

// ---- 来源小标：origin=task 按卡片类型细分（任务确认 / 任务汇报） ----
// originBadgeRes(origin, card) 收口在 ChatCardLogic.kt，此处不重复维护。
