package com.poachedegg.agentmate.ui.navigation

import com.poachedegg.agentmate.entrypoints.AppEntryTarget
import com.poachedegg.agentmate.notifications.NotificationDestination
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.assertEquals
import org.junit.Test

/**
 * 通知目的地 → 导航路由（跳转规则的落点：功能页直达对应顶级页，
 * 会话直达对话页；2026-11-28 导航重构后不再有 home?tab 深链）。
 */
class DestinationRoutingTest {

    @Test
    fun `提醒任务带taskId落待办页并定位任务`() {
        assertEquals(
            "todo?taskId=t-1",
            routeForDestination(NotificationDestination.TodoTask("t-1")),
        )
    }

    @Test
    fun `提醒任务无taskId只进待办页`() {
        assertEquals(
            "todo",
            routeForDestination(NotificationDestination.TodoTask(null)),
        )
    }

    @Test
    fun `自动化与记账直达对应功能页`() {
        assertEquals("automation", routeForDestination(NotificationDestination.Automation))
        assertEquals("finance", routeForDestination(NotificationDestination.Finance))
    }

    @Test
    fun `会话直达对话页`() {
        assertEquals("chat/c-9?topLevel=false", routeForDestination(NotificationDestination.Conversation("c-9")))
    }

    @Test
    fun `系统类通知落全部会话页`() {
        assertEquals("sessions", routeForDestination(NotificationDestination.Chat))
    }

    @Test
    fun `快捷方式落点映射到对应路由`() {
        // 主对话的落点就是主对话引导本身（引导页再用缓存进主对话）
        assertEquals("main", routeForAppEntry(AppEntryTarget.MAIN_CHAT))
        assertEquals("voiceNoteRecord", routeForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD))
        assertEquals(Routes.todo(null), routeForAppEntry(AppEntryTarget.TODO))
    }

    @Test
    fun `落点路由模式与目的地模式串一致`() {
        // 「已在落点页」的比对对象是 currentDestination.route（模式串，非解析值）：
        // 待办目的地带 taskId 参数，导航用解析值、比对必须用模式串
        assertEquals("main", routePatternForAppEntry(AppEntryTarget.MAIN_CHAT))
        // 小组件「已授权速记」落点与普通落点共用录音页目的地（动作走信号总线），
        // 「已在落点页」比对用的模式串必须与 Routes 常量一致
        assertEquals(Routes.VOICE_NOTE_RECORD, routePatternForAppEntry(AppEntryTarget.VOICE_NOTE_RECORD))
        assertEquals(Routes.TODO, routePatternForAppEntry(AppEntryTarget.TODO))
    }

    @Test
    fun `是否主对话按会话id判断`() {
        // 主对话：当前会话 id 与主对话缓存相等
        assertTrue(isMainConversation("c-main", "c-main"))
        // 普通会话页：同为 chat 目的地但 id 不同
        assertFalse(isMainConversation("c-other", "c-main"))
        // 嵌套页 / 非会话页：没有 sessionId 参数
        assertFalse(isMainConversation(null, "c-main"))
        // 未登录 / 引导未完成：主对话缓存为空
        assertFalse(isMainConversation("c-main", null))
        assertFalse(isMainConversation(null, null))
    }

    @Test
    fun `已在落点页时决策为原地不动`() {
        assertEquals(
            AppEntryNavAction.None,
            appEntryNavAction(
                target = AppEntryTarget.TODO,
                forceNavigate = true,
                atMainConversation = false,
                atTargetPage = true,
                mainChatEntryInBackStack = false,
            ),
        )
        // 主对话落点在主对话页 / 引导页本身时同样不动
        assertEquals(
            AppEntryNavAction.None,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = true,
                atMainConversation = true,
                atTargetPage = true,
                mainChatEntryInBackStack = true,
            ),
        )
    }

    @Test
    fun `主对话落点优先弹回栈里已有的主对话条目`() {
        // 从普通会话 / 通知中心等处点磁贴或主对话快捷方式：栈里有主对话条目 → 弹回，
        // 保留该页未发送的草稿；栈里没有 → 顶级切换口径重建
        assertEquals(
            AppEntryNavAction.PopToExistingMainChat,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = true,
                atMainConversation = false,
                atTargetPage = false,
                mainChatEntryInBackStack = true,
            ),
        )
        assertEquals(
            AppEntryNavAction.Navigate,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = true,
                atMainConversation = false,
                atTargetPage = false,
                mainChatEntryInBackStack = false,
            ),
        )
    }

    @Test
    fun `分享随行落点只在不在主对话时动且优先弹回已有条目`() {
        // 已在主对话：只带入内容，不动
        assertEquals(
            AppEntryNavAction.None,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = false,
                atMainConversation = true,
                atTargetPage = false,
                mainChatEntryInBackStack = true,
            ),
        )
        // 离开主对话页但条目还在栈里：弹回（草稿保留）
        assertEquals(
            AppEntryNavAction.PopToExistingMainChat,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = false,
                atMainConversation = false,
                atTargetPage = false,
                mainChatEntryInBackStack = true,
            ),
        )
        // 条目不在栈里：清到主对话引导重建
        assertEquals(
            AppEntryNavAction.Navigate,
            appEntryNavAction(
                target = AppEntryTarget.MAIN_CHAT,
                forceNavigate = false,
                atMainConversation = false,
                atTargetPage = false,
                mainChatEntryInBackStack = false,
            ),
        )
    }

    @Test
    fun `速记与待办快捷方式显式跳转`() {
        assertEquals(
            AppEntryNavAction.Navigate,
            appEntryNavAction(
                target = AppEntryTarget.VOICE_NOTE_RECORD,
                forceNavigate = true,
                atMainConversation = false,
                atTargetPage = false,
                mainChatEntryInBackStack = true,
            ),
        )
    }

    @Test
    fun `Routes构造函数与路由模式对齐`() {
        assertEquals("todo?taskId=t2", Routes.todo("t2"))
        assertEquals("todo", Routes.todo(null))
        assertEquals("sessions", Routes.sessions())
        assertEquals("sessions?select=true", Routes.sessions(select = true))
        assertEquals("sessions?filter=archived", Routes.sessions(archived = true))
        assertEquals("sessions?select=true&filter=archived", Routes.sessions(select = true, archived = true))
    }

    @Test
    fun `对话路由的顶级参数构造`() {
        assertEquals("chat/c-1?topLevel=true", Routes.chat("c-1", topLevel = true))
        assertEquals("chat/c-1?topLevel=false", Routes.chat("c-1"))
    }

    @Test
    fun `知识库与记忆路由带顶级参数`() {
        assertEquals("knowledge?topLevel=true", Routes.knowledge(topLevel = true))
        assertEquals("knowledge?topLevel=false", Routes.knowledge(topLevel = false))
        assertEquals("memory?topLevel=true", Routes.memory(topLevel = true))
        assertEquals("memory?topLevel=false", Routes.memory(topLevel = false))
    }

    @Test
    fun `自动化路由构造无参与按 ID 打开运行记录`() {
        assertEquals("automation", Routes.automation())
        // 对话卡片深链：按 ID 打开运行记录抽屉；名称做百分号编码
        assertEquals("automation?automationId=a-1", Routes.automation(automationId = "a-1"))
        assertEquals(
            "automation?automationId=a-1&automationName=%E6%AF%8F%E5%A4%A9%E9%82%AE%E4%BB%B6%E6%91%98%E8%A6%81",
            Routes.automation(automationId = "a-1", automationName = "每天邮件摘要"),
        )
    }
}
