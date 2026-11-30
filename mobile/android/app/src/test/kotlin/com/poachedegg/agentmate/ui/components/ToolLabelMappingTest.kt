package com.poachedegg.agentmate.ui.components

import com.poachedegg.agentmate.R
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 工具显示名映射的收口检查：过程行与确认卡共用 toolNameResource 一份映射，
 * 这里保证全部内置工具都有本地化名称（缺了就会在界面露出原始标识）。
 */
class ToolLabelMappingTest {

    /** 后端内置工具全集（含 generate_image / generate_video 历史别名与任务侧新工具） */
    private val builtinTools = listOf(
        "web_search",
        "fetch_url",
        "get_current_time",
        "calculator",
        "get_weather",
        "knowledge_search",
        "image_generation",
        "todo_manage",
        "expense_manage",
        "read_attachment",
        "generate_image",
        "voice_note_manage",
        "automation_manage",
        // 任务侧新增：历史对话检索 / 读取、网页剪藏、生视频
        "history_search",
        "history_read",
        "clip_page",
        "generate_video",
        // 契约 EnabledTool 枚举里生视频的标识（generate_video 是历史别名）
        "video_generation",
        "task_dispatch",
        // 技能包（触发词注入摘要与模型主动读取共用）
        "skill_read",
    )

    @Test
    fun `全部内置工具都有本地化名称`() {
        builtinTools.forEach { tool ->
            assertNotNull("内置工具 $tool 缺少本地化名称", toolNameResource(tool))
        }
    }

    @Test
    fun `已知工具映射到约定的文案资源`() {
        // 抽查代表：联网族（合并组的族判定对象）与其余各一个
        assertEquals(R.string.tool_web_search, toolNameResource("web_search"))
        assertEquals(R.string.tool_fetch_url, toolNameResource("fetch_url"))
        assertEquals(R.string.tool_knowledge_search, toolNameResource("knowledge_search"))
        assertEquals(R.string.tool_read_attachment, toolNameResource("read_attachment"))
        // 图片生成：详情页 / 编辑页勾选列表与过程行同源（智能体形象切片实测露过原始标识）
        assertEquals(R.string.tool_image_generation, toolNameResource("image_generation"))
        // 契约标识 video_generation 与历史别名 generate_video 同一文案
        assertEquals(R.string.tool_generate_video, toolNameResource("video_generation"))
        assertEquals(R.string.tool_generate_video, toolNameResource("generate_video"))
        // 速记与自动化工具按能力域显示
        assertEquals(R.string.tool_voice_note_manage, toolNameResource("voice_note_manage"))
        assertEquals(R.string.tool_automation_manage, toolNameResource("automation_manage"))
        // 任务侧新增的四个工具名
        assertEquals(R.string.tool_history_search, toolNameResource("history_search"))
        assertEquals(R.string.tool_history_read, toolNameResource("history_read"))
        assertEquals(R.string.tool_clip_page, toolNameResource("clip_page"))
        assertEquals(R.string.tool_task_dispatch, toolNameResource("task_dispatch"))
        // 技能包读取
        assertEquals(R.string.tool_skill_read, toolNameResource("skill_read"))
    }

    @Test
    fun `未知工具返回null由调用方原样展示`() {
        assertNull(toolNameResource("mcp_custom_tool"))
        assertNull(toolNameResource("mcp_server_echo"))
        assertNull(toolNameResource(""))
    }
}
