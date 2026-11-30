package com.poachedegg.agentmate.ui.components

import androidx.compose.runtime.Composable
import androidx.compose.ui.res.stringResource
import com.poachedegg.agentmate.R

/**
 * 工具标识 → 文案资源；未知标识返回 null，调用方原样展示标识。
 * 过程行与敏感操作确认卡共用这一份映射（收口在一个函数里，避免两处各维护
 * 一份导致口径漂移）；覆盖全部内置工具，与确认卡的展示规则一致。
 */
fun toolNameResource(toolName: String): Int? = when (toolName) {
    "web_search" -> R.string.tool_web_search
    "fetch_url" -> R.string.tool_fetch_url
    "get_current_time" -> R.string.tool_current_time
    "calculator" -> R.string.tool_calculator
    "get_weather" -> R.string.tool_weather
    "knowledge_search" -> R.string.tool_knowledge_search
    "image_generation" -> R.string.tool_image_generation
    "todo_manage" -> R.string.tool_todo_manage
    "expense_manage" -> R.string.tool_expense_manage
    // 记忆工具（T1 主对话）：对话里让它记东西时过程条显示「记忆」
    "memory_manage" -> R.string.tool_memory_manage
    // 速记与自动化工具：过程条按能力域显示，不露出 manage 后缀的原始标识
    "voice_note_manage" -> R.string.tool_voice_note_manage
    "automation_manage" -> R.string.tool_automation_manage
    "read_attachment" -> R.string.tool_read_attachment
    // generate_image 与 image_generation 是同一能力的两个标识（历史遗留），一起收进来
    "generate_image" -> R.string.tool_generate_image
    // 契约 EnabledTool 枚举里生视频的标识是 video_generation（generate_video 是历史别名）
    "video_generation" -> R.string.tool_generate_video
    // 历史对话检索 / 读取与网页剪藏（过程条与确认卡共用同一份映射）
    "history_search" -> R.string.tool_history_search
    "history_read" -> R.string.tool_history_read
    "clip_page" -> R.string.tool_clip_page
    // 生视频（后端第二棒接入中，名字已定）
    "generate_video" -> R.string.tool_generate_video
    // 派发子 agent 任务的隐式工具（过程行不露出 task_dispatch 原始标识）
    "task_dispatch" -> R.string.tool_task_dispatch
    // 读取技能包（命中触发词时的注入摘要与模型主动读取共用同一标识）
    "skill_read" -> R.string.tool_skill_read
    else -> null
}

/** 工具可读名称；未知标识（自定义 / MCP 工具）原样展示 */
@Composable
fun toolLabel(toolName: String): String {
    val res = toolNameResource(toolName) ?: return toolName
    return stringResource(res)
}
