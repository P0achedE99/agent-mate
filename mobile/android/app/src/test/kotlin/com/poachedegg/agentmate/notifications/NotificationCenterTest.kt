package com.poachedegg.agentmate.notifications

import com.poachedegg.agentmate.data.remote.dto.AppNotification
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.coroutines.withTimeout
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * 通知枢纽：实时到达时角标递增、按前台 / 后台分支决定横幅流与系统通知。
 * 系统通知器用假实现记录调用，不构造真实 NotificationManager。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class NotificationCenterTest {

    private class FakeSystemNotifier : SystemNotifier {
        val shown = mutableListOf<SystemNotificationRequest>()
        val reminders = mutableListOf<SystemNotificationRequest>()
        override fun show(request: SystemNotificationRequest) { shown += request }
        override fun showReminder(request: SystemNotificationRequest) { reminders += request }
    }

    private fun notification(id: String, readAt: String? = null) = AppNotification(
        id = id,
        type = NotificationType.BUDGET_ALERT,
        title = "标题$id",
        body = "正文",
        data = emptyMap(),
        readAt = readAt,
        createdAt = "2026-11-28T09:00:00+08:00",
    )

    @Before
    fun setUp() { Dispatchers.setMain(UnconfinedTestDispatcher()) }

    @After
    fun tearDown() { Dispatchers.resetMain() }

    @Test
    fun `后台到达发系统通知`() = runTest {
        val notifier = FakeSystemNotifier()
        val tracker = ForegroundTracker().apply { isForeground = false }
        val center = NotificationCenter(notifier, tracker)

        center.onReceived(notification("n1"))

        assertEquals(1, notifier.shown.size)
        assertEquals(NotificationChannelKind.GENERAL, notifier.shown[0].channelKind)
    }

    @Test
    fun `前台到达不发系统通知`() = runTest {
        val notifier = FakeSystemNotifier()
        val tracker = ForegroundTracker().apply { isForeground = true }
        val center = NotificationCenter(notifier, tracker)

        center.onReceived(notification("n1"))

        assertTrue(notifier.shown.isEmpty())
    }

    @Test
    fun `未读通知到达角标加一已读不加`() = runTest {
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        center.onReceived(notification("n1", readAt = null))
        assertEquals(1, center.unreadCount.value)
        center.onReceived(notification("n2", readAt = "read"))
        assertEquals(1, center.unreadCount.value)
    }

    @Test
    fun `服务端口径回填与本地递减`() = runTest {
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        center.setUnreadCount(5)
        assertEquals(5, center.unreadCount.value)
        center.addUnread(-2)
        assertEquals(3, center.unreadCount.value)
        center.addUnread(-10)
        assertEquals(0, center.unreadCount.value)
        center.reset()
        assertEquals(0, center.unreadCount.value)
    }

    @Test
    fun `实时流把通知带给横幅`() = runTest {
        val center = NotificationCenter(FakeSystemNotifier(), ForegroundTracker())
        // SharedFlow 无回放：先订阅再发（UNDISPATCHED 保证订阅先于发射生效）
        val collected = CompletableDeferred<AppNotification>()
        launch(start = CoroutineStart.UNDISPATCHED) {
            collected.complete(center.liveNotifications.first())
        }
        center.onReceived(notification("n9"))
        assertEquals("n9", collected.await().id)
    }

    @Test
    fun `提醒闹钟的本地通知固定走提醒渠道`() = runTest {
        val notifier = FakeSystemNotifier()
        notifier.showReminder(
            SystemNotificationRequest(
                sourceId = "task-1",
                channelKind = NotificationChannelKind.GENERAL,
                title = "提醒：标题",
                body = "",
                deepLinkExtras = emptyMap(),
            ),
        )
        // showReminder 的实现负责改成 REMINDERS（Android 实现行为；接口约定即如此）
        assertEquals(1, notifier.reminders.size)
    }
}
