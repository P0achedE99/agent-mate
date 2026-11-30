package com.poachedegg.agentmate.ui.tasks

import com.poachedegg.agentmate.data.remote.dto.AgentTask
import com.poachedegg.agentmate.data.remote.dto.AgentTaskPauseReason
import com.poachedegg.agentmate.data.remote.dto.AgentTaskResumeInput
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStep
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepStatus
import com.poachedegg.agentmate.data.remote.dto.AgentTaskStepType
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 自主任务页纯逻辑单测（口径对齐网站端 agentTaskDisplay）：页签与状态映射、
 * 进行中判定与轮询开关、步骤排序与进度、时长与费用的格式化、干预按钮可用性、
 * 新建表单校验与提交体、可派发智能体筛选、分页合并与排序。
 */
class AgentTaskUiLogicTest {

    private fun task(
        id: String,
        status: AgentTaskStatus,
        createdAt: String = "2026-01-01T00:00:00Z",
        durationMs: Long? = null,
        startedAt: String? = null,
        costCents: Long? = null,
        pauseReason: AgentTaskPauseReason? = null,
        roundsUsed: Int = 0,
        maxRounds: Int? = null,
    ) = AgentTask(
        id = id,
        conversationId = null,
        agentId = "agent-1",
        goal = "目标 $id",
        context = null,
        timeLimitMinutes = 90,
        maxRounds = maxRounds,
        status = status,
        pauseReason = pauseReason,
        guidance = null,
        roundsUsed = roundsUsed,
        durationMs = durationMs,
        usage = null,
        costCents = costCents,
        result = null,
        errorMessage = null,
        startedAt = startedAt,
        finishedAt = null,
        createdAt = createdAt,
    )

    private fun step(index: Int, status: AgentTaskStepStatus) = AgentTaskStep(
        index = index,
        type = AgentTaskStepType.TOOL,
        title = "步骤 $index",
        inputSummary = null,
        outputSummary = null,
        status = status,
        durationMs = null,
        createdAt = "2026-01-01T00:00:00Z",
    )

    // ---- 页签与状态映射 ----

    @Test
    fun `进行中页签覆盖排队与运行_已结束页签覆盖失败超时取消`() {
        assertEquals(
            listOf(AgentTaskStatus.QUEUED, AgentTaskStatus.RUNNING),
            statusesOfTab(AgentTaskTab.ACTIVE),
        )
        assertEquals(listOf(AgentTaskStatus.PAUSED), statusesOfTab(AgentTaskTab.PAUSED))
        assertEquals(listOf(AgentTaskStatus.COMPLETED), statusesOfTab(AgentTaskTab.COMPLETED))
        assertEquals(
            listOf(AgentTaskStatus.FAILED, AgentTaskStatus.CANCELLED, AgentTaskStatus.TIMEOUT),
            statusesOfTab(AgentTaskTab.ENDED),
        )
    }

    @Test
    fun `每个状态归属唯一页签`() {
        assertEquals(AgentTaskTab.ACTIVE, tabOfStatus(AgentTaskStatus.QUEUED))
        assertEquals(AgentTaskTab.ACTIVE, tabOfStatus(AgentTaskStatus.RUNNING))
        assertEquals(AgentTaskTab.PAUSED, tabOfStatus(AgentTaskStatus.PAUSED))
        assertEquals(AgentTaskTab.COMPLETED, tabOfStatus(AgentTaskStatus.COMPLETED))
        assertEquals(AgentTaskTab.ENDED, tabOfStatus(AgentTaskStatus.FAILED))
        assertEquals(AgentTaskTab.ENDED, tabOfStatus(AgentTaskStatus.CANCELLED))
        assertEquals(AgentTaskTab.ENDED, tabOfStatus(AgentTaskStatus.TIMEOUT))
    }

    // ---- 进行中判定与轮询开关 ----

    @Test
    fun `排队与运行算进行中_终态不算`() {
        assertTrue(isTaskActive(AgentTaskStatus.QUEUED))
        assertTrue(isTaskActive(AgentTaskStatus.RUNNING))
        assertFalse(isTaskActive(AgentTaskStatus.PAUSED))
        assertFalse(isTaskActive(AgentTaskStatus.COMPLETED))
        assertFalse(isTaskActive(AgentTaskStatus.FAILED))
        assertFalse(isTaskActive(AgentTaskStatus.CANCELLED))
        assertFalse(isTaskActive(AgentTaskStatus.TIMEOUT))
    }

    @Test
    fun `有进行中的任务才轮询_页面不可见也停`() {
        assertTrue(shouldPoll(hasActive = true, visible = true))
        assertFalse(shouldPoll(hasActive = true, visible = false))
        assertFalse(shouldPoll(hasActive = false, visible = true))
        assertFalse(shouldPoll(hasActive = false, visible = false))
        assertTrue(hasActiveTask(listOf(task("1", AgentTaskStatus.COMPLETED), task("2", AgentTaskStatus.QUEUED))))
        assertFalse(hasActiveTask(listOf(task("1", AgentTaskStatus.COMPLETED))))
    }

    // ---- 步骤排序与进度 ----

    @Test
    fun `步骤按序号升序_乱序响应兜底`() {
        val sorted = sortSteps(listOf(step(3, AgentTaskStepStatus.DONE), step(1, AgentTaskStepStatus.DONE), step(2, AgentTaskStepStatus.RUNNING)))
        assertEquals(listOf(1, 2, 3), sorted.map { it.index })
    }

    @Test
    fun `步骤进度只有 done 计入_无步骤为 null`() {
        val steps = listOf(
            step(1, AgentTaskStepStatus.DONE),
            step(2, AgentTaskStepStatus.FAILED),
            step(3, AgentTaskStepStatus.SKIPPED),
            step(4, AgentTaskStepStatus.RUNNING),
        )
        assertEquals(TaskStepProgress(done = 1, total = 4), stepProgressOf(steps))
        assertNull(stepProgressOf(emptyList()))
        assertEquals(1, doneStepCount(steps))
    }

    // ---- 时长与费用 ----

    @Test
    fun `时长折算秒分小时_非法值返回null`() {
        assertEquals(TaskDuration.Seconds(59), taskDurationOf(59_000))
        assertEquals(TaskDuration.Minutes(2), taskDurationOf(120_000))
        assertEquals(TaskDuration.HoursMinutes(hours = 1, minutes = 5), taskDurationOf(3_900_000))
        assertNull(taskDurationOf(null))
        assertNull(taskDurationOf(-1))
    }

    @Test
    fun `已用时长优先后端折算_进行中按开始时间现算`() {
        val fixed = task("1", AgentTaskStatus.COMPLETED, durationMs = 66_000)
        assertEquals(66_000L, elapsedMsOf(fixed, nowMs = 0))
        val started = task("2", AgentTaskStatus.RUNNING, startedAt = "2026-01-01T00:00:00Z")
        assertEquals(30_000L, elapsedMsOf(started, nowMs = 1_767_225_600_000L + 30_000))
        val queued = task("3", AgentTaskStatus.QUEUED)
        assertNull(elapsedMsOf(queued, nowMs = 1))
        // 开始时间解析失败：返回 null 而不是抛错
        val broken = task("4", AgentTaskStatus.RUNNING, startedAt = "not-a-time")
        assertNull(elapsedMsOf(broken, nowMs = 1))
    }

    @Test
    fun `费用分转元去尾零`() {
        assertEquals("10.5", formatCostCents(1050))
        assertEquals("10", formatCostCents(1000))
        assertEquals("0.05", formatCostCents(5))
        assertEquals("0", formatCostCents(0))
        assertEquals("-1.2", formatCostCents(-120))
    }

    // ---- 干预按钮可用性 ----

    @Test
    fun `排队与运行可暂停_已暂停可恢复_排队运行可取消_终态可删除`() {
        assertTrue(canPauseTask(AgentTaskStatus.QUEUED))
        assertTrue(canPauseTask(AgentTaskStatus.RUNNING))
        assertFalse(canPauseTask(AgentTaskStatus.PAUSED))
        assertFalse(canPauseTask(AgentTaskStatus.COMPLETED))

        assertTrue(canResumeTask(AgentTaskStatus.PAUSED))
        assertFalse(canResumeTask(AgentTaskStatus.QUEUED))

        assertTrue(canCancelTask(AgentTaskStatus.QUEUED))
        assertTrue(canCancelTask(AgentTaskStatus.RUNNING))
        assertFalse(canCancelTask(AgentTaskStatus.PAUSED))
        assertFalse(canCancelTask(AgentTaskStatus.COMPLETED))
        assertFalse(canCancelTask(AgentTaskStatus.FAILED))

        assertTrue(canDeleteTask(AgentTaskStatus.COMPLETED))
        assertTrue(canDeleteTask(AgentTaskStatus.FAILED))
        assertTrue(canDeleteTask(AgentTaskStatus.CANCELLED))
        assertTrue(canDeleteTask(AgentTaskStatus.TIMEOUT))
        assertFalse(canDeleteTask(AgentTaskStatus.QUEUED))
        assertFalse(canDeleteTask(AgentTaskStatus.RUNNING))
        assertFalse(canDeleteTask(AgentTaskStatus.PAUSED))
    }

    @Test
    fun `运行中带user标记即暂停请求中_其余不算`() {
        assertTrue(
            isPauseRequested(
                task("1", AgentTaskStatus.RUNNING, pauseReason = AgentTaskPauseReason.USER),
            ),
        )
        assertFalse(
            isPauseRequested(
                task("2", AgentTaskStatus.PAUSED, pauseReason = AgentTaskPauseReason.USER),
            ),
        )
        assertFalse(isPauseRequested(task("3", AgentTaskStatus.RUNNING)))
        assertFalse(
            isPauseRequested(
                task("4", AgentTaskStatus.RUNNING, pauseReason = AgentTaskPauseReason.CONFIRM),
            ),
        )
    }

    // ---- 费用输入折算 ----

    @Test
    fun `元转分_空串0_两位小数_超上限null`() {
        assertEquals(0, parseYuanToCents(""))
        assertEquals(0, parseYuanToCents("  "))
        assertEquals(500, parseYuanToCents("5"))
        assertEquals(550, parseYuanToCents("5.5"))
        assertEquals(5, parseYuanToCents("0.05"))
        assertEquals(123, parseYuanToCents("1.23"))
        assertEquals(null, parseYuanToCents("1.234"))
        assertEquals(null, parseYuanToCents("-1"))
        assertEquals(null, parseYuanToCents("abc"))
        assertEquals(null, parseYuanToCents("１"))
        assertEquals(COST_LIMIT_INPUT_MAX_CENTS, parseYuanToCents("10000"))
        assertEquals(null, parseYuanToCents("10000.01"))
    }

    @Test
    fun `元转分_超长数字按格式不正确拒绝不崩溃不回绕`() {
        // 18–19 位能装进 Long，但乘 100 会回绕成负数——必须在上限判断前拦住
        assertEquals(null, parseYuanToCents("123456789012345678"))
        assertEquals(null, parseYuanToCents("1234567890123456789"))
        // 20 位超出 Long，toLong 会抛 NumberFormatException——任何非法输入都按 null 处理
        assertEquals(null, parseYuanToCents("12345678901234567890"))
        assertEquals(null, parseYuanToCents("99999999999999999999.99"))
        assertEquals(null, parseYuanToCents("100000"))
        assertEquals(null, parseYuanToCents("100000.5"))
        // 上限内的最大值仍然可用（9999.99 元 = 999999 分）
        assertEquals(999_999, parseYuanToCents("9999.99"))
    }

    // ---- 恢复表单 ----

    @Test
    fun `恢复预填为当前上限与已用轮数较大者加5且夹到100`() {
        assertEquals(15, suggestedResumeMaxRounds(roundsUsed = 8, currentMaxRounds = 10))
        assertEquals(13, suggestedResumeMaxRounds(roundsUsed = 8, currentMaxRounds = null))
        assertEquals(100, suggestedResumeMaxRounds(roundsUsed = 97, currentMaxRounds = 100))
        // 预填必大于已用轮数，否则必然校验失败
        assertTrue(suggestedResumeMaxRounds(roundsUsed = 8, currentMaxRounds = 10) > 8)
    }

    @Test
    fun `恢复表单校验_轮数范围与大于已用_费用格式`() {
        // 通过
        assertNull(validateResumeForm(AgentTaskResumeFormState(), roundsUsed = 5))
        assertNull(validateResumeForm(AgentTaskResumeFormState(maxRounds = "10"), roundsUsed = 5))
        assertNull(validateResumeForm(AgentTaskResumeFormState(costLimit = "0"), roundsUsed = 5))
        // 轮数非法
        assertEquals(
            AgentTaskResumeFormError.MAX_ROUNDS_INVALID,
            validateResumeForm(AgentTaskResumeFormState(maxRounds = "0"), roundsUsed = 5),
        )
        assertEquals(
            AgentTaskResumeFormError.MAX_ROUNDS_INVALID,
            validateResumeForm(AgentTaskResumeFormState(maxRounds = "101"), roundsUsed = 5),
        )
        assertEquals(
            AgentTaskResumeFormError.MAX_ROUNDS_INVALID,
            validateResumeForm(AgentTaskResumeFormState(maxRounds = "abc"), roundsUsed = 5),
        )
        assertEquals(
            AgentTaskResumeFormError.MAX_ROUNDS_INVALID,
            validateResumeForm(AgentTaskResumeFormState(maxRounds = "１０"), roundsUsed = 5),
        )
        // 必须大于已用轮数
        assertEquals(
            AgentTaskResumeFormError.MAX_ROUNDS_BELOW_USED,
            validateResumeForm(AgentTaskResumeFormState(maxRounds = "5"), roundsUsed = 5),
        )
        // 费用非法
        assertEquals(
            AgentTaskResumeFormError.COST_LIMIT_INVALID,
            validateResumeForm(AgentTaskResumeFormState(costLimit = "1.234"), roundsUsed = 5),
        )
        assertEquals(
            AgentTaskResumeFormError.COST_LIMIT_INVALID,
            validateResumeForm(AgentTaskResumeFormState(costLimit = "-1"), roundsUsed = 5),
        )
    }

    @Test
    fun `恢复提交体留空不发_填0发0_金额折分`() {
        // 全留空：什么都不带（服务端沿用原约束）
        assertEquals(AgentTaskResumeInput(), toAgentTaskResumeInput(AgentTaskResumeFormState()))
        // 指示去空白
        assertEquals(
            AgentTaskResumeInput(guidance = "跳过第二步"),
            toAgentTaskResumeInput(AgentTaskResumeFormState(guidance = "  跳过第二步 ")),
        )
        // 填 0 也发送（= 不限制）
        assertEquals(
            AgentTaskResumeInput(costLimitCents = 0),
            toAgentTaskResumeInput(AgentTaskResumeFormState(costLimit = "0")),
        )
        // 金额折分
        assertEquals(
            AgentTaskResumeInput(maxRounds = 20, costLimitCents = 1050),
            toAgentTaskResumeInput(AgentTaskResumeFormState(maxRounds = "20", costLimit = "10.5")),
        )
    }

    // ---- 新建表单 ----

    @Test
    fun `表单校验目标必填与长度`() {
        assertEquals(
            AgentTaskFormError.GOAL_REQUIRED,
            validateAgentTaskForm(AgentTaskFormState(goal = "  ")),
        )
        assertEquals(
            AgentTaskFormError.GOAL_TOO_LONG,
            validateAgentTaskForm(AgentTaskFormState(goal = "目".repeat(GOAL_MAX_LENGTH + 1))),
        )
    }

    @Test
    fun `表单校验智能体必选与背景长度`() {
        assertEquals(
            AgentTaskFormError.AGENT_REQUIRED,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标")),
        )
        assertEquals(
            AgentTaskFormError.CONTEXT_TOO_LONG,
            validateAgentTaskForm(
                AgentTaskFormState(goal = "目标", agentId = "a", context = "背".repeat(CONTEXT_MAX_LENGTH + 1)),
            ),
        )
    }

    @Test
    fun `时限留空交给服务端缺省_给了值必须是1到480的整数`() {
        assertNull(validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "")))
        assertNull(validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "90")))
        assertNull(validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "480")))
        assertEquals(
            AgentTaskFormError.TIME_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "0")),
        )
        assertEquals(
            AgentTaskFormError.TIME_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "481")),
        )
        // 全角数字与非数字都拦下（toInt 会炸的输入在本地拒绝）
        assertEquals(
            AgentTaskFormError.TIME_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "９０")),
        )
        assertEquals(
            AgentTaskFormError.TIME_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", timeLimit = "abc")),
        )
    }

    @Test
    fun `提交体去空白并按时限带约束`() {
        val input = toAgentTaskCreateInput(
            AgentTaskFormState(goal = " 整理周报 ", context = " 背景 ", agentId = "a-1", timeLimit = "60"),
        )
        assertEquals("整理周报", input.goal)
        assertEquals("背景", input.context)
        assertEquals("a-1", input.agentId)
        assertEquals(60, input.timeLimitMinutes)

        // context 空白按未提供处理；时限显式等于缺省也带上（显式等于显式）
        val blank = toAgentTaskCreateInput(
            AgentTaskFormState(goal = "目标", context = "  ", agentId = "a-1", timeLimit = "90"),
        )
        assertNull(blank.context)
        assertEquals(90, blank.timeLimitMinutes)
    }

    @Test
    fun `新建表单费用上限校验与提交折分`() {
        // 留空不限：通过且不带 cost_limit
        assertNull(validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "")))
        assertNull(
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "  ")),
        )
        assertEquals(
            AgentTaskFormError.COST_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "1.234")),
        )
        assertEquals(
            AgentTaskFormError.COST_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "abc")),
        )
        assertEquals(
            AgentTaskFormError.COST_LIMIT_INVALID,
            validateAgentTaskForm(AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "20000")),
        )
        // 合法金额折分携带
        val input = toAgentTaskCreateInput(
            AgentTaskFormState(goal = "目标", agentId = "a", costLimit = "5"),
        )
        assertEquals(500, input.costLimitCents)
        // 留空不带
        val noCost = toAgentTaskCreateInput(AgentTaskFormState(goal = "目标", agentId = "a"))
        assertNull(noCost.costLimitCents)
    }

    // ---- 可派发智能体 ----

    @Test
    fun `只列本人自建且允许派发的智能体`() {
        val agents = listOf(
            DispatchableAgent(id = "1", name = "内置", isBuiltin = true, allowSubagent = true),
            DispatchableAgent(id = "2", name = "自建未开派发", isBuiltin = false, allowSubagent = false),
            DispatchableAgent(id = "3", name = "可派发", isBuiltin = false, allowSubagent = true),
        )
        assertEquals(listOf("3"), dispatchableAgents(agents).map { it.id })
    }

    // ---- 分页合并与排序 ----

    @Test
    fun `分页合并按ID去重`() {
        val merged = appendUniqueTasks(
            listOf(task("1", AgentTaskStatus.QUEUED), task("2", AgentTaskStatus.QUEUED)),
            listOf(task("2", AgentTaskStatus.QUEUED), task("3", AgentTaskStatus.QUEUED)),
        )
        assertEquals(listOf("1", "2", "3"), merged.map { it.id })
    }

    @Test
    fun `合并两状态后按创建时间倒序`() {
        val sorted = sortTasksNewestFirst(
            listOf(
                task("old", AgentTaskStatus.QUEUED, createdAt = "2026-01-01T00:00:00Z"),
                task("new", AgentTaskStatus.RUNNING, createdAt = "2026-01-02T00:00:00Z"),
                task("older", AgentTaskStatus.QUEUED, createdAt = "2025-12-31T00:00:00Z"),
            ),
        )
        assertEquals(listOf("new", "old", "older"), sorted.map { it.id })
    }
}
