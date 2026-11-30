package com.poachedegg.agentmate.ui.navigation

import com.poachedegg.agentmate.entrypoints.AppEntryTarget
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 桌面小组件专用落点 → 导航路由的固化测试：
 * 「已授权速记」「待办新建」导航到与普通落点相同的页面（不带路由参数），
 * 动作本身由 WidgetActionBus 的一次性信号承载、由页面自己消费——所以
 * 「已在落点页」按普通口径原地不动也不会丢动作；「已在落点页」的比对
 * 仍用目的地模式串（与既有口径一致）。
 */
class WidgetEntryRoutingTest {

    @Test
    fun `带动作的速记落点导航到录音页`() {
        assertEquals("voiceNoteRecord", routeForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD_AUTO))
    }

    @Test
    fun `带动作的待办落点导航到待办页`() {
        assertEquals("todo", routeForAppEntry(AppEntryTarget.TODO_CREATE))
    }

    @Test
    fun `速记两个落点共用同一目的地模式串`() {
        // 模式串用于「已在落点页」判断（currentDestination.route 返回模式串）：
        // 普通 / 已授权速记都在录音页，已在页面时都按原地不动处理（动作由信号兜住）
        assertEquals(
            Routes.VOICE_NOTE_RECORD,
            routePatternForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD),
        )
        assertEquals(
            Routes.VOICE_NOTE_RECORD,
            routePatternForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD_AUTO),
        )
        assertEquals("voiceNoteRecord", Routes.VOICE_NOTE_RECORD)
    }

    @Test
    fun `待办两个落点共用同一目的地模式串`() {
        assertEquals(Routes.TODO, routePatternForAppEntry(AppEntryTarget.TODO))
        assertEquals(Routes.TODO, routePatternForAppEntry(AppEntryTarget.TODO_CREATE))
        assertEquals("todo?taskId={taskId}", Routes.TODO)
    }

    @Test
    fun `既有快捷方式落点路由不受扩量影响`() {
        assertEquals("main", routeForAppEntry(AppEntryTarget.MAIN_CHAT))
        assertEquals("voiceNoteRecord", routeForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD))
        assertEquals("todo", routeForAppEntry(AppEntryTarget.TODO))
    }

    @Test
    fun `速记详情落点按id拼路由缺失id回落速记列表`() {
        assertEquals(
            "voiceNote/vn-42",
            routeForAppEntry(AppEntryTarget.VOICE_NOTE_DETAIL, voiceNoteId = "vn-42"),
        )
        assertEquals(
            Routes.VOICE_NOTES,
            routeForAppEntry(AppEntryTarget.VOICE_NOTE_DETAIL, voiceNoteId = null),
        )
        assertEquals(Routes.VOICE_NOTE_DETAIL, routePatternForAppEntry(AppEntryTarget.VOICE_NOTE_DETAIL))
    }
}
