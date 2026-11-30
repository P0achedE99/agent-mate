package com.poachedegg.agentmate.ui.chat

import androidx.annotation.StringRes
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.ChatMessage
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlin.math.roundToInt

/**
 * 运行轨迹（调试模式）的纯逻辑口径：入口显隐判定、结束原因 / 状态 / 工具
 * 结果的文案资源映射、耗时与占比的展示折算。全部无 Android 依赖（字符串
 * 资源只取 R 常量），组合层 MessageTraceSheet 与对话页入口只负责呈现，
 * 单测直接覆盖这些函数。
 */

/**
 * 「运行轨迹」入口显隐：调试模式打开、非离线，且是普通对话里的助手消息
 * （已完成 / 已停止 / 已失败、已有服务端 ID）。用户消息、提醒 / 自动化 /
 * 任务汇报等系统投递、生成中、乐观本地消息都不显示。
 */
internal fun traceEntryVisible(
    debugMode: Boolean,
    offline: Boolean,
    message: ChatMessage,
    isStreamingMessage: Boolean,
): Boolean =
    debugMode && !offline &&
        message.role == MessageRole.ASSISTANT &&
        message.origin == MessageOrigin.CHAT &&
        message.status != MessageStatus.GENERATING &&
        !isStreamingMessage &&
        message.id.isNotEmpty() &&
        !message.id.startsWith("local-")

/** 轮次结束原因的文案：契约枚举内走资源，枚举外（如 content_filter）返回 null，调用方原样展示 */
@StringRes
internal fun traceFinishReasonLabelRes(reason: String): Int? = when (reason) {
    "tool_calls" -> R.string.chat_trace_finish_tool_calls
    "stop" -> R.string.chat_trace_finish_stop
    "length" -> R.string.chat_trace_finish_length
    "stopped" -> R.string.chat_trace_finish_stopped
    "error" -> R.string.chat_trace_finish_error
    else -> null
}

/** 汇总状态徽标的文案：契约枚举外的取值返回 null，徽标不渲染 */
@StringRes
internal fun traceFinalStatusLabelRes(status: String): Int? = when (status) {
    "completed" -> R.string.chat_trace_status_completed
    "stopped" -> R.string.chat_trace_status_stopped
    "failed" -> R.string.chat_trace_status_failed
    else -> null
}

/** 工具调用状态文案：未执行优先（跳过的调用 success 无意义），其余按成败 */
@StringRes
internal fun traceToolStatusLabelRes(skipped: Boolean, success: Boolean): Int = when {
    skipped -> R.string.chat_trace_tool_skipped
    success -> R.string.chat_trace_tool_success
    else -> R.string.chat_trace_tool_failed
}

/**
 * 耗时按秒展示（与网站端同一规则）：一位小数；超过 20 秒取整，避免无意义
 * 的精度。用 US Locale 固定小数点，不随系统语言变逗号。
 */
internal fun formatTraceSeconds(durationMs: Long): String {
    val seconds = durationMs / 1000.0
    return if (durationMs >= 20_000) {
        seconds.roundToInt().toString()
    } else {
        String.format(java.util.Locale.US, "%.1f", seconds)
    }
}

/**
 * 提示词分段占比条的宽度百分比：按 chars 占总字符的简单比例，四舍五入到
 * 整数百分比；长尾分段给 1% 的最小可见宽度。总字符非正（无分段）返回 0。
 */
internal fun traceSegmentWidthPercent(chars: Int, totalChars: Int): Int {
    if (totalChars <= 0) return 0
    return (chars.toDouble() / totalChars * 100).roundToInt().coerceAtLeast(1)
}

/** 工具入参的展示文本：JSON 对象美化缩进（可展开查看），其余原样输出 */
internal fun formatTraceArguments(arguments: JsonElement): String = when (arguments) {
    is JsonObject -> runCatching {
        prettyTraceJson.encodeToString(JsonElement.serializer(), arguments)
    }.getOrDefault(arguments.toString())
    else -> arguments.toString()
}

private val prettyTraceJson: Json = Json { prettyPrint = true }
