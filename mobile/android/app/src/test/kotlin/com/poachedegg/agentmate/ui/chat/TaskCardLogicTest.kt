package com.poachedegg.agentmate.ui.chat

import com.poachedegg.agentmate.model.MessageCard
import com.poachedegg.agentmate.model.MessageOrigin
import com.poachedegg.agentmate.model.TaskCardAction
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 子 agent 任务卡片纯逻辑单测：task_confirm 的状态机（服务端 resolution 回写
 * 优先、actions 置空失效兜底、本地提交过渡与失效细分）、确认接口失败按业务码
 * 归类、卡片渲染有效性、origin=task 的小标按卡片类型细分。
 */
class TaskCardLogicTest {

    private fun confirmCard(
        resolution: String? = null,
        actions: List<String> = listOf("approve", "reject"),
    ) = MessageCard(
        type = "task_confirm",
        taskId = "t-1",
        conversationId = "conv-head",
        callId = "call-1",
        toolName = "web_search",
        summary = "执行敏感操作",
        actions = actions,
        resolution = resolution,
    )

    // ---- task_confirm 状态机 ----

    @Test
    fun `未回答的确认是等待态_渲染按钮`() {
        val status = taskConfirmCardStatus(confirmCard(), ui = null)
        assertEquals(TaskConfirmCardStatus.PENDING, status)
        assertFalse(isTaskConfirmReadonly(confirmCard(), null))
    }

    @Test
    fun `服务端resolution回写优先_本地过渡态让位`() {
        // 本地已提交 approved，但服务端回写 rejected：以消息为准
        val local = TaskConfirmCardUi(answered = true)
        assertEquals(
            TaskConfirmCardStatus.REJECTED,
            taskConfirmCardStatus(confirmCard(resolution = "rejected"), local),
        )
        assertEquals(
            TaskConfirmCardStatus.APPROVED,
            taskConfirmCardStatus(confirmCard(resolution = "approved"), null),
        )
        // expired 回写 → 超时提示（任务已按拒绝继续）
        assertEquals(
            TaskConfirmCardStatus.TIMEOUT,
            taskConfirmCardStatus(confirmCard(resolution = "expired"), null),
        )
        // 回写后只读
        assertTrue(isTaskConfirmReadonly(confirmCard(resolution = "approved"), null))
    }

    @Test
    fun `actions为空且无resolution按失效只读`() {
        assertEquals(
            TaskConfirmCardStatus.INVALID,
            taskConfirmCardStatus(confirmCard(actions = emptyList()), null),
        )
        assertTrue(isTaskConfirmReadonly(confirmCard(actions = emptyList()), null))
    }

    @Test
    fun `本地提交成功是回写前的过渡态`() {
        assertEquals(
            TaskConfirmCardStatus.APPROVED,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(answered = true)),
        )
        assertEquals(
            TaskConfirmCardStatus.REJECTED,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(answered = false)),
        )
        assertTrue(isTaskConfirmReadonly(confirmCard(), TaskConfirmCardUi(answered = true)))
    }

    @Test
    fun `本地失效细分透出且只读`() {
        assertEquals(
            TaskConfirmCardStatus.ANSWERED,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(invalid = TaskConfirmCardStatus.ANSWERED)),
        )
        assertEquals(
            TaskConfirmCardStatus.TIMEOUT,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(invalid = TaskConfirmCardStatus.TIMEOUT)),
        )
        assertEquals(
            TaskConfirmCardStatus.INVALID,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(invalid = TaskConfirmCardStatus.INVALID)),
        )
    }

    @Test
    fun `可重试错误不改变等待态_按钮保留`() {
        assertEquals(
            TaskConfirmCardStatus.PENDING,
            taskConfirmCardStatus(confirmCard(), TaskConfirmCardUi(error = "网络开小差了")),
        )
        assertFalse(isTaskConfirmReadonly(confirmCard(), TaskConfirmCardUi(error = "网络开小差了")))
    }

    // ---- 确认接口失败归类 ----

    @Test
    fun `失败按业务码归类_其余可重试`() {
        assertEquals(TaskConfirmCardStatus.ANSWERED, taskConfirmInvalidOnFailure(11520, httpStatus = 409))
        assertEquals(TaskConfirmCardStatus.TIMEOUT, taskConfirmInvalidOnFailure(11524, httpStatus = 409))
        assertEquals(TaskConfirmCardStatus.INVALID, taskConfirmInvalidOnFailure(11521, httpStatus = 404))
        assertNull(taskConfirmInvalidOnFailure(0, httpStatus = 500))
        assertNull(taskConfirmInvalidOnFailure(11500, httpStatus = 422))
    }

    // ---- 卡片渲染有效性 ----

    @Test
    fun `task卡主键齐全才渲染`() {
        assertTrue(
            TaskCardAction.isTaskRenderable(
                MessageCard(type = "task", taskId = "t-1", status = "completed", title = "目标"),
            ),
        )
        assertFalse(
            TaskCardAction.isTaskRenderable(
                MessageCard(type = "task", taskId = null, status = "completed", title = "目标"),
            ),
        )
        assertFalse(
            TaskCardAction.isTaskRenderable(
                MessageCard(type = "task", taskId = "t-1", status = null, title = "目标"),
            ),
        )
    }

    @Test
    fun `task_confirm卡缺会话或调用ID不渲染`() {
        assertTrue(TaskCardAction.isTaskConfirmRenderable(confirmCard()))
        assertFalse(
            TaskCardAction.isTaskConfirmRenderable(
                confirmCard().copy(conversationId = null),
            ),
        )
        assertFalse(
            TaskCardAction.isTaskConfirmRenderable(
                confirmCard().copy(callId = null),
            ),
        )
        // 非 task_confirm 类型不渲染
        assertFalse(
            TaskCardAction.isTaskConfirmRenderable(
                MessageCard(type = "task", taskId = "t-1", status = "completed"),
            ),
        )
    }

    // ---- task 卡实时状态的终态保护 ----

    @Test
    fun `task卡实时状态不冲掉已汇报的终态快照`() {
        val card = MessageCard(type = "task", taskId = "t-1", status = "completed", title = "目标")
        val running = com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.RUNNING
        // 卡片已是终态：恢复重跑的运行中事件不能把终态冲掉
        assertEquals(
            com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.COMPLETED,
            taskCardDisplayStatus(card, running),
        )
        // 没有事件：显示卡片自带状态
        assertEquals(
            com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.COMPLETED,
            taskCardDisplayStatus(card, null),
        )
        // 卡片不是终态（防御形状）：让位给实时状态
        val queuedCard = card.copy(status = "queued")
        assertEquals(
            com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus.RUNNING,
            taskCardDisplayStatus(queuedCard, running),
        )
    }

    // ---- 确认卡按钮按 actions 渲染 ----

    @Test
    fun `确认卡按钮按actions渲染_缺省回落两个`() {
        val card = confirmCard()
        assertTrue(showsTaskConfirmApprove(card))
        assertTrue(showsTaskConfirmReject(card))
        // 只建议批准：不渲染拒绝
        val approveOnly = confirmCard(actions = listOf("approve"))
        assertTrue(showsTaskConfirmApprove(approveOnly))
        assertFalse(showsTaskConfirmReject(approveOnly))
        // actions 为空说明服务端已裁决（状态机按失效只读），按钮回落规则不影响
        val empty = confirmCard(actions = emptyList())
        assertTrue(showsTaskConfirmApprove(empty))
        assertTrue(showsTaskConfirmReject(empty))
    }

    // ---- 来源小标 ----

    @Test
    fun `origin_task按卡片类型细分小标`() {
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_confirm,
            originBadgeRes(MessageOrigin.TASK, confirmCard()),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            originBadgeRes(MessageOrigin.TASK, MessageCard(type = "task", taskId = "t-1", status = "completed")),
        )
        // 没有卡片也按任务汇报兜底
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            originBadgeRes(MessageOrigin.TASK, null),
        )
        assertEquals(
            com.poachedegg.agentmate.R.string.chat_origin_task_report,
            originBadgeRes(MessageOrigin.TASK_REPORT, null),
        )
        // 普通对话不显示小标
        assertNull(originBadgeRes(MessageOrigin.CHAT, confirmCard()))
    }
}
