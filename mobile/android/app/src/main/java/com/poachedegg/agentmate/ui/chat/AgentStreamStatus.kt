package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageStatus

/**
 * 对话过程反馈（状态行）的纯逻辑口径：正文第一个字到达前，告诉用户智能体
 * 正在做什么（思考中 / 调用工具中）以及已经等了多少秒。只透出这两种阶段，
 * 不透出工具名与内部阶段名（如「正在检索知识库」）。
 */

/** 状态行的阶段；状态行只在正文未开始时存在 */
internal sealed interface AgentStreamPhase {
    /** 思考中：还没有正文，也没有在途工具调用 */
    data object Thinking : AgentStreamPhase

    /** 调用工具中：有调用尚未返回结果，或处于敏感操作确认态 */
    data object ToolCalling : AgentStreamPhase
}

/**
 * 状态推导（纯函数，可单测）：输入本轮是否在生成与当前流式消息，返回状态行阶段；
 * 返回 null 表示不渲染状态行。
 *
 * - 还没有任何正文、没有在途工具调用 → 思考中。message.start 刚到（无任何增量）、
 *   思考增量阶段、工具轮次结束后模型再次思考（正文仍未出）同属这一态；
 * - 有工具调用尚未全部返回结果（或处于确认态）→ 调用工具中（确认态的调用必无结果，
 *   success == null 一并覆盖）；
 * - 正文已开始 → null（反馈职责移交正文气泡下的「正在输入」提示）。与网站端同口径：
 *   纯空白的增量（如模型先吐一个换行）不算正文，状态行不撤；
 * - 不在生成中（含失败/停止等非 GENERATING 状态）→ null。
 */
internal fun agentStreamPhase(generating: Boolean, message: ChatMessage?): AgentStreamPhase? {
    if (!generating || message == null) return null
    if (message.status != MessageStatus.GENERATING) return null
    // isBlank 而非 isNotEmpty：首个增量是空白时不能只剩空气泡
    if (!message.content.isBlank()) return null
    val toolInFlight = message.toolCalls.any { it.success == null }
    return if (toolInFlight) AgentStreamPhase.ToolCalling else AgentStreamPhase.Thinking
}

/**
 * 状态行的已用秒数（纯函数）：从本轮生成的开始时刻**整条消息累计**，不因
 * 思考→工具→再思考的阶段切换归零——状态行回答的是「这轮回答已经等了多久」，
 * 阶段切换文案已表达；秒数回跳会让等待被低估、也显得像重新开始。不足 1 秒
 * 按 0 计；start 无效（<=0，未在生成）恒为 0。
 */
internal fun streamElapsedSeconds(startedAtMs: Long, nowMs: Long): Int {
    if (startedAtMs <= 0L) return 0
    return ((nowMs - startedAtMs).coerceAtLeast(0L) / 1000L).toInt()
}
