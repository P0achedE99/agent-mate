package com.poachedegg.agentmate.entrypoints

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * 桌面小组件入口 extras → 入口计划（appEntryPlanFor）的固化测试：
 * 新增的「已授权速记」「待办新建」落点映射，以及聚焦 / 预填两种参数的
 * 换算口径（预填复用分享草稿的整备逻辑，聚焦只对主对话落点生效）。
 */
class AppEntryPlanTest {

    // ---- 新落点的 ID 映射 ----

    @Test
    fun `小组件专用ID映射到对应落点`() {
        assertEquals(
            AppEntryTarget.VOICE_NOTE_RECORD_AUTO,
            appEntryTargetFor(APP_ENTRY_ID_VOICE_NOTE_AUTO),
        )
        assertEquals(
            AppEntryTarget.TODO_CREATE,
            appEntryTargetFor(APP_ENTRY_ID_TODO_CREATE),
        )
    }

    @Test
    fun `既有三个快捷方式ID不受小组件扩量影响`() {
        assertEquals(AppEntryTarget.MAIN_CHAT, appEntryTargetFor(APP_ENTRY_ID_MAIN_CHAT))
        assertEquals(AppEntryTarget.VOICE_NOTE_RECORD, appEntryTargetFor(APP_ENTRY_ID_VOICE_NOTE))
        assertEquals(AppEntryTarget.TODO, appEntryTargetFor(APP_ENTRY_ID_TODO))
    }

    // ---- 「提问」按钮：聚焦请求 ----

    @Test
    fun `提问按钮换算为主对话落点加聚焦`() {
        val plan = appEntryPlanFor(APP_ENTRY_ID_MAIN_CHAT, focusInput = true, prefillText = null)
        assertEquals(AppEntryTarget.MAIN_CHAT, plan?.target)
        assertEquals(true, plan?.focusInput)
        assertNull(plan?.prefillDraft)
    }

    @Test
    fun `无聚焦标记时按普通落点处理`() {
        val plan = appEntryPlanFor(APP_ENTRY_ID_VOICE_NOTE, focusInput = false, prefillText = null)
        assertEquals(AppEntryTarget.VOICE_NOTE_RECORD, plan?.target)
        assertEquals(false, plan?.focusInput)
        assertNull(plan?.prefillDraft)
    }

    @Test
    fun `聚焦标记只对主对话落点生效`() {
        // 速记 / 待办落点不消费聚焦（小组件也从不在这些入口带聚焦 extra）
        val plan = appEntryPlanFor(APP_ENTRY_ID_TODO, focusInput = true, prefillText = null)
        assertEquals(AppEntryTarget.TODO, plan?.target)
        assertEquals(false, plan?.focusInput)
    }

    // ---- 推荐问题：预填草稿 ----

    @Test
    fun `推荐问题换算为预填草稿且不带聚焦`() {
        val plan = appEntryPlanFor(
            APP_ENTRY_ID_MAIN_CHAT,
            focusInput = false,
            prefillText = "帮我总结今天的会议",
        )
        assertEquals(AppEntryTarget.MAIN_CHAT, plan?.target)
        assertEquals(false, plan?.focusInput)
        assertEquals("帮我总结今天的会议", plan?.prefillDraft)
    }

    @Test
    fun `预填文本按分享口径整备`() {
        // 首尾空白压掉、连续空行压成一个；与 buildSharedDraft 的整备一致
        val plan = appEntryPlanFor(
            APP_ENTRY_ID_MAIN_CHAT,
            focusInput = true,
            prefillText = "  第一行\n\n\n第二行  ",
        )
        assertEquals("第一行\n\n第二行", plan?.prefillDraft)
        // 带了预填就不再聚焦（两个入口互斥）
        assertEquals(false, plan?.focusInput)
    }

    @Test
    fun `空白预填文本视为没有回退到聚焦`() {
        val plan = appEntryPlanFor(APP_ENTRY_ID_MAIN_CHAT, focusInput = true, prefillText = "   ")
        assertEquals(true, plan?.focusInput)
        assertNull(plan?.prefillDraft)
    }

    @Test
    fun `超长预填截断到分享上限`() {
        val longText = "问".repeat(MAX_SHARED_DRAFT_LENGTH + 100)
        val plan = appEntryPlanFor(APP_ENTRY_ID_MAIN_CHAT, focusInput = false, prefillText = longText)
        assertEquals(MAX_SHARED_DRAFT_LENGTH, plan?.prefillDraft?.length)
    }

    @Test
    fun `非主对话落点不带预填`() {
        val plan = appEntryPlanFor(APP_ENTRY_ID_TODO, focusInput = false, prefillText = "问题")
        assertNull(plan?.prefillDraft)
    }

    // ---- 兜底 ----

    @Test
    fun `未知ID返回null按普通启动处理`() {
        assertNull(appEntryPlanFor("bogus", focusInput = true, prefillText = "问题"))
        assertNull(appEntryPlanFor(null, focusInput = false, prefillText = null))
    }

    @Test
    fun `纯链接预填不额外换行`() {
        val plan = appEntryPlanFor(
            APP_ENTRY_ID_MAIN_CHAT,
            focusInput = false,
            prefillText = "https://example.com/a",
        )
        assertEquals("https://example.com/a", plan?.prefillDraft)
        assertFalse(plan?.prefillDraft.orEmpty().contains('\n'))
    }
}
