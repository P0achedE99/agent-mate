package com.poachedegg.agentmate.widgets

import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.dto.Task
import com.poachedegg.agentmate.data.remote.dto.TaskStatus
import java.io.IOException
import java.time.LocalDate
import java.time.ZoneId
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import retrofit2.HttpException
import retrofit2.Response

/**
 * 待办小组件纯逻辑的固化测试：条目筛选（今天到期 + 已过期未完成、排序、
 * 截断）、快照线格式编解码、勾选完成的乐观状态机（先置灰、成功以重拉为准、
 * 失败回滚）、正文形态决策，以及刷新失败的下一步（401/15201 先续期、
 * 小组件路径绝不触发登出）。
 */
class WidgetTodoLogicTest {

    private val zone = ZoneId.of("Asia/Shanghai")
    private val today = LocalDate.of(2026, 11, 29)

    /** 造一条待办：dueAt 为本地墙上时间的 ISO 带时区串 */
    private fun task(
        id: String,
        due: String? = null,
        status: TaskStatus = TaskStatus.PENDING,
        createdAt: String = "2026-11-20T09:00:00+08:00",
        remindAt: String? = null,
    ) = Task(
        id = id,
        title = "任务$id",
        notes = "",
        dueAt = due,
        remindAt = remindAt,
        repeatRule = null,
        status = status,
        completedAt = null,
        createdAt = createdAt,
    )

    // ---- 条目筛选 ----

    @Test
    fun `今天到期与已过期未完成的都保留`() {
        val tasks = listOf(
            task("today", due = "2026-11-29T18:00:00+08:00"),
            task("overdue", due = "2026-11-25T08:00:00+08:00"),
        )
        assertEquals(listOf("overdue", "today"), selectWidgetTodos(tasks, zone, today, 10).map { it.id })
    }

    @Test
    fun `明天到期与无截止时间的不显示`() {
        val tasks = listOf(
            task("tomorrow", due = "2026-11-30T09:00:00+08:00"),
            task("no-due"),
        )
        assertTrue(selectWidgetTodos(tasks, zone, today, 10).isEmpty())
    }

    @Test
    fun `跨时区按设备时区换算判断今天`() {
        // 纽约 11-28 20:00 = 上海 11-29 09:00：在设备时区（上海）算今天到期
        val tasks = listOf(
            task("ny-today", due = "2026-11-28T20:00:00-05:00"),
            task("ny-tomorrow", due = "2026-11-29T20:00:00-05:00"),
        )
        assertEquals(
            listOf("ny-today"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `只有提醒时间的待办按提醒时间判断今天与过期`() {
        // M2：提醒昨天（已过期）→ 入选；提醒明天 → 不选
        val tasks = listOf(
            task("remind-overdue", remindAt = "2026-11-28T08:00:00+08:00"),
            task("remind-tomorrow", remindAt = "2026-11-30T08:00:00+08:00"),
        )
        assertEquals(
            listOf("remind-overdue"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `提醒在明天但截止已过期按截止时间入选`() {
        val tasks = listOf(
            task("due-past", due = "2026-11-26T18:00:00+08:00", remindAt = "2026-11-30T08:00:00+08:00"),
        )
        assertEquals(
            listOf("due-past"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `按生效时间排序且同时间按创建先后`() {
        // 生效时间 = 提醒时间 ?: 截止时间：昨天的提醒排今天到期的截止前面
        val tasks = listOf(
            task("due-today", due = "2026-11-29T18:00:00+08:00"),
            task("remind-earlier", remindAt = "2026-11-28T07:00:00+08:00"),
        )
        assertEquals(
            listOf("remind-earlier", "due-today"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `快照条目带生效时间的短格式文本`() {
        val snapshot = snapshotFromTasks(
            listOf(
                task("remind-only", remindAt = "2026-11-28T08:00:00+08:00"),
                task("no-time"),
            ),
            zone,
        )
        assertEquals("11/28 08:00", snapshot.entries[0].timeText)
        assertNull(snapshot.entries[1].timeText)
    }

    @Test
    fun `零点边界不跨天`() {
        // 今天 00:00 算今天；明天 00:00 算明天
        val tasks = listOf(
            task("today-midnight", due = "2026-11-29T00:00:00+08:00"),
            task("tomorrow-midnight", due = "2026-11-30T00:00:00+08:00"),
        )
        assertEquals(
            listOf("today-midnight"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `已完成与已取消的不显示`() {
        val tasks = listOf(
            task("done", due = "2026-11-29T10:00:00+08:00", status = TaskStatus.DONE),
            task("cancelled", due = "2026-11-29T10:00:00+08:00", status = TaskStatus.CANCELLED),
        )
        assertTrue(selectWidgetTodos(tasks, zone, today, 10).isEmpty())
    }

    @Test
    fun `按截止时间升序排序`() {
        val tasks = listOf(
            task("evening", due = "2026-11-29T20:00:00+08:00"),
            task("past", due = "2026-11-27T09:00:00+08:00"),
            task("morning", due = "2026-11-29T08:00:00+08:00"),
        )
        assertEquals(
            listOf("past", "morning", "evening"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `同截止时间按创建先后排序`() {
        val tasks = listOf(
            task("later", due = "2026-11-29T10:00:00+08:00", createdAt = "2026-11-21T09:00:00+08:00"),
            task("earlier", due = "2026-11-29T10:00:00+08:00", createdAt = "2026-11-20T09:00:00+08:00"),
        )
        assertEquals(
            listOf("earlier", "later"),
            selectWidgetTodos(tasks, zone, today, 10).map { it.id },
        )
    }

    @Test
    fun `超出上限时截断保留排序前缀`() {
        val tasks = (1..5).map { task("t$it", due = "2026-11-2${it}T10:00:00+08:00") }
        assertEquals(
            listOf("t1", "t2", "t3"),
            selectWidgetTodos(tasks, zone, today, 3).map { it.id },
        )
    }

    @Test
    fun `截断保留的是最早到期的前缀而不是先来后到`() {
        val tasks = listOf(
            task("far", due = "2026-11-27T10:00:00+08:00"),
            task("today", due = "2026-11-29T10:00:00+08:00"),
            task("past", due = "2026-11-26T10:00:00+08:00"),
        )
        assertEquals(
            listOf("past", "far"),
            selectWidgetTodos(tasks, zone, today, 2).map { it.id },
        )
    }

    // ---- 快照映射与线格式 ----

    @Test
    fun `快照映射只存小组件要展示的字段`() {
        val snapshot = snapshotFromTasks(listOf(task("a"), task("b", due = "2026-11-29T10:00:00+08:00")), zone)
        assertEquals(2, snapshot.entries.size)
        assertEquals("a", snapshot.entries[0].id)
        assertEquals("任务a", snapshot.entries[0].title)
        assertFalse(snapshot.entries[0].done)
    }

    @Test
    fun `快照线格式往返一致`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(
                WidgetTodoEntry(id = "a", title = "交报告"),
                WidgetTodoEntry(id = "b", title = "带引号的\"标题\"", done = true),
            ),
        )
        val decoded = WidgetTodoSnapshotCodec.decode(WidgetTodoSnapshotCodec.encode(snapshot))
        assertEquals(snapshot, decoded)
    }

    @Test
    fun `失效提示只存刷新令牌的摘要`() {
        // 摘要是 SHA-256 的十六进制（64 位字符），不落令牌原文；同一令牌摘要一致
        val digest = loggedOutTokenDigest("refresh-token-1")
        assertEquals(64, digest.length)
        assertEquals(digest, loggedOutTokenDigest("refresh-token-1"))
        assertTrue("应为小写十六进制：$digest", digest.all { it in "0123456789abcdef" })
        assertTrue(loggedOutTokenDigest("refresh-token-1") != loggedOutTokenDigest("refresh-token-2"))
    }

    @Test
    fun `损坏的快照线格式回退null`() {
        assertNull(WidgetTodoSnapshotCodec.decode(null))
        assertNull(WidgetTodoSnapshotCodec.decode(""))
        assertNull(WidgetTodoSnapshotCodec.decode("not-json"))
        assertNull(WidgetTodoSnapshotCodec.decode("{\"entries\":\"形状不对\"}"))
    }

    // ---- 正文形态决策 ----

    @Test
    fun `未登录优先于任何快照`() {
        val snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "a", title = "x")))
        assertEquals(WidgetTodoBody.LOGGED_OUT, widgetTodoBody(loggedIn = false, snapshot = snapshot))
        assertEquals(WidgetTodoBody.LOGGED_OUT, widgetTodoBody(loggedIn = false, snapshot = WidgetTodoSnapshot()))
    }

    @Test
    fun `登录后有快照是列表空快照是空态`() {
        assertEquals(
            WidgetTodoBody.EMPTY,
            widgetTodoBody(loggedIn = true, snapshot = WidgetTodoSnapshot()),
        )
        assertEquals(
            WidgetTodoBody.ITEMS,
            widgetTodoBody(
                loggedIn = true,
                snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "a", title = "x"))),
            ),
        )
    }

    @Test
    fun `全部乐观置灰的快照仍是列表态`() {
        // 置灰的条目还在等结算（失败会回滚），正文不能闪成空态
        val snapshot = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "a", title = "x", done = true)))
        assertEquals(WidgetTodoBody.ITEMS, widgetTodoBody(loggedIn = true, snapshot = snapshot))
    }

    // ---- 勾选完成的乐观状态机 ----

    @Test
    fun `点击先把该条置灰`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(
                WidgetTodoEntry(id = "a", title = "x"),
                WidgetTodoEntry(id = "b", title = "y"),
            ),
        )
        val marked = markOptimisticDone(snapshot, "a")
        assertNotNull(marked)
        assertTrue(marked!!.entries[0].done)
        assertFalse(marked.entries[1].done)
    }

    @Test
    fun `点击不存在的条目或已置灰的条目被忽略`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(
                WidgetTodoEntry(id = "a", title = "x"),
                WidgetTodoEntry(id = "b", title = "y", done = true),
            ),
        )
        assertNull(markOptimisticDone(snapshot, "missing"))
        // 已在乐观完成中：不重复发起
        assertNull(markOptimisticDone(snapshot, "b"))
    }

    @Test
    fun `失败回滚只恢复被点击的条目`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(
                WidgetTodoEntry(id = "a", title = "x"),
                WidgetTodoEntry(id = "b", title = "y", done = true),
            ),
        )
        val marked = markOptimisticDone(snapshot, "a")!!
        val rolledBack = settleOptimisticDone(marked, "a", success = false, fresh = null)
        assertFalse(rolledBack.entries[0].done)
        // 别的条目的乐观标记不受影响（失败的是 a，b 仍在等它自己的结算）
        assertTrue(rolledBack.entries[1].done)
    }

    @Test
    fun `成功以重拉的快照为准`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(WidgetTodoEntry(id = "a", title = "x"), WidgetTodoEntry(id = "b", title = "y")),
        )
        val marked = markOptimisticDone(snapshot, "a")!!
        val fresh = WidgetTodoSnapshot(entries = listOf(WidgetTodoEntry(id = "c", title = "z")))
        assertEquals(fresh, settleOptimisticDone(marked, "a", success = true, fresh = fresh))
    }

    @Test
    fun `完成成功但重拉失败时就地移除该条`() {
        // 服务端已完成，条目不该再留在「今天」里；其余条目保留
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(WidgetTodoEntry(id = "a", title = "x"), WidgetTodoEntry(id = "b", title = "y")),
        )
        val marked = markOptimisticDone(snapshot, "a")!!
        val settled = settleOptimisticDone(marked, "a", success = true, fresh = null)
        assertEquals(listOf("b"), settled.entries.map { it.id })
    }

    // ---- 刷新失败的下一步（小组件路径绝不触发登出） ----

    @Test
    fun `401与注销码走续期重试`() {
        assertEquals(
            WidgetTokenStep.RetryWithRefresh,
            widgetTokenStepOf(ApiException(businessCode = 0, message = "未授权", httpStatus = 401)),
        )
        assertEquals(
            WidgetTokenStep.RetryWithRefresh,
            widgetTokenStepOf(ApiException(businessCode = 15201, message = "账号已注销")),
        )
        val raw401 = HttpException(Response.error<Any>(401, "{}".toResponseBody("application/json".toMediaType())))
        assertEquals(WidgetTokenStep.RetryWithRefresh, widgetTokenStepOf(raw401))
    }

    @Test
    fun `网络与瞬时故障放弃本次保持现状`() {
        assertEquals(WidgetTokenStep.GiveUp, widgetTokenStepOf(IOException("断网")))
        assertEquals(
            WidgetTokenStep.GiveUp,
            widgetTokenStepOf(ApiException(businessCode = 500, message = "服务端开小差", httpStatus = 500)),
        )
    }

    @Test
    fun `续期结果映射_失效只呈现未登录态`() {
        assertEquals(
            WidgetRefreshResult.GotTokens(TokenPair("a", "b")),
            widgetRefreshResultOf(RefreshOutcome.Success(TokenPair("a", "b"))),
        )
        assertEquals(WidgetRefreshResult.ShowLoggedOut, widgetRefreshResultOf(RefreshOutcome.Invalid))
        assertEquals(WidgetRefreshResult.GiveUp, widgetRefreshResultOf(RefreshOutcome.Transient))
    }

    // ---- 顶部未完成数量角标与按高度分配可视行数 ----

    @Test
    fun `未完成数量角标排除乐观置灰中的条目`() {
        val snapshot = WidgetTodoSnapshot(
            entries = listOf(
                WidgetTodoEntry(id = "a", title = "未完成1"),
                WidgetTodoEntry(id = "b", title = "置灰中", done = true),
                WidgetTodoEntry(id = "c", title = "未完成2"),
            ),
        )
        assertEquals(2, pendingTodoCount(snapshot))
        assertEquals(0, pendingTodoCount(WidgetTodoSnapshot()))
    }

    @Test
    fun `待办可视行数与底部还有N项按高度计算`() {
        // 空列表不显示行也不显示「还有 N 项」
        assertEquals(TodoWidgetLayoutBudget(0, 0, showFooter = false), todoLayoutBudget(180, 0))
        // 头部开销 64dp：2×2（约 180dp）放得下 2 条时全显、无底部提示
        assertEquals(TodoWidgetLayoutBudget(2, 0, showFooter = false), todoLayoutBudget(180, 2))
        // 放不下时优先预留底栏（64 + 44 + 32 = 140 ≤ 180）：1 行 + 「还有 4 项」
        assertEquals(TodoWidgetLayoutBudget(1, 4, showFooter = true), todoLayoutBudget(180, 5))
        // 2×2 偏高档（约 200dp）：3 条刚好全显
        assertEquals(TodoWidgetLayoutBudget(3, 0, showFooter = false), todoLayoutBudget(200, 3))
        // 4×4（约 410dp）：头部+底栏预算内可展示 7 条，超出折叠到「还有 N 项」
        assertEquals(TodoWidgetLayoutBudget(7, 1, showFooter = true), todoLayoutBudget(410, 8))
        assertEquals(TodoWidgetLayoutBudget(7, 5, showFooter = true), todoLayoutBudget(410, 12))
        assertEquals(TodoWidgetLayoutBudget(7, 0, showFooter = false), todoLayoutBudget(410, 7))
        // 矮高度带边界：
        // 95dp（< 96dp 底栏总开销）：连底栏也放不下，只留顶栏
        assertEquals(TodoWidgetLayoutBudget(0, 5, showFooter = false), todoLayoutBudget(95, 5))
        // 96–107dp：一行（64+44=108）放不下，但底栏（96dp）放得下 → 0 行 + 「还有 N 项」
        assertEquals(TodoWidgetLayoutBudget(0, 5, showFooter = true), todoLayoutBudget(96, 5))
        assertEquals(TodoWidgetLayoutBudget(0, 5, showFooter = true), todoLayoutBudget(107, 5))
        // 108–139dp：恰好放下一行（64+44=108）但放不下「一行+底栏」（96+44=140）→ 退掉底栏显 1 行
        assertEquals(TodoWidgetLayoutBudget(1, 0, showFooter = false), todoLayoutBudget(108, 1))
        assertEquals(TodoWidgetLayoutBudget(1, 4, showFooter = false), todoLayoutBudget(108, 5))
        assertEquals(TodoWidgetLayoutBudget(1, 4, showFooter = false), todoLayoutBudget(110, 5))
        assertEquals(TodoWidgetLayoutBudget(1, 1, showFooter = false), todoLayoutBudget(139, 2))
        // 140dp：底栏预算恰好容下一行（96+44=140）
        assertEquals(TodoWidgetLayoutBudget(1, 4, showFooter = true), todoLayoutBudget(140, 5))
        // 184dp：底栏预算恰好容下两行（96+88=184）
        assertEquals(TodoWidgetLayoutBudget(2, 3, showFooter = true), todoLayoutBudget(184, 5))
        // 拿不到高度（0）按 2×2 默认口径（180dp）处理
        assertEquals(TodoWidgetLayoutBudget(1, 2, showFooter = true), todoLayoutBudget(0, 3))
        assertEquals(TodoWidgetLayoutBudget(1, 5, showFooter = true), todoLayoutBudget(0, 6))
    }

    @Test
    fun `窄宽度隐藏行内时间列`() {
        // 拿不到宽度（0）按显示处理
        assertTrue(todoRowShowsTime(0))
        assertTrue(todoRowShowsTime(-1))
        // 行内固定开销约 76dp + 时间列约 74dp：宽度 < 150dp 时标题会被挤成 0dp
        assertFalse(todoRowShowsTime(110))
        assertFalse(todoRowShowsTime(149))
        assertTrue(todoRowShowsTime(150))
        assertTrue(todoRowShowsTime(270))
    }
}
