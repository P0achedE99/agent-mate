package com.poachedegg.agentmate.ui.automation

import com.poachedegg.agentmate.data.remote.dto.Automation
import com.poachedegg.agentmate.data.remote.dto.AutomationAction
import com.poachedegg.agentmate.data.remote.dto.AutomationActionType
import com.poachedegg.agentmate.data.remote.dto.AutomationCreateInput
import com.poachedegg.agentmate.data.remote.dto.AutomationDraft
import com.poachedegg.agentmate.data.remote.dto.AutomationRun
import com.poachedegg.agentmate.data.remote.dto.AutomationRunStatus
import com.poachedegg.agentmate.data.remote.dto.AutomationTrigger
import com.poachedegg.agentmate.data.remote.dto.AutomationTriggerType
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant

/**
 * 自动化页纯逻辑单测：cron 解析与「下次运行」（UTC+8 口径）、人话摘要描述符、
 * 表单校验与提交入参、分页合并、耗时与输出摘要的展示形状。不连任何服务。
 */
class AutomationFormLogicTest {

    // ---- parseCron ----

    @Test
    fun `五段之外的不是 cron`() {
        assertNull(parseCron("0 9 * *"))
        assertNull(parseCron("0 9 * * * *"))
        assertNull(parseCron(""))
    }

    @Test
    fun `字段越界或不合法返回 null`() {
        assertNull(parseCron("70 9 * * *"))
        assertNull(parseCron("0 25 * * *"))
        assertNull(parseCron("0 9 32 * *"))
        assertNull(parseCron("0 9 * 13 *"))
        assertNull(parseCron("0 9 * * 8"))
        assertNull(parseCron("0 9-3 * * *")) // 区间倒置
        assertNull(parseCron("a 9 * * *"))
        assertNull(parseCron("0 9 * * MON")) // 不支持英文缩写
        assertNull(parseCron("*/0 * * * *"))
    }

    @Test
    fun `周字段 7 归一为周日 0`() {
        val cron = parseCron("0 9 * * 7")!!
        assertEquals(setOf(0), cron.daysOfWeek)
        val cron6 = parseCron("0 9 * * 0,6,7")!!
        assertEquals(setOf(0, 6), cron6.daysOfWeek)
    }

    @Test
    fun `单值带步进展开成 a-上限n`() {
        val cron = parseCron("15/20 * * * *")!!
        assertEquals(setOf(15, 35, 55), cron.minutes)
        val starStep = parseCron("*/15 * * * *")!!
        assertEquals(setOf(0, 15, 30, 45), starStep.minutes)
    }

    @Test
    fun `星号字段不限定记为 null`() {
        val cron = parseCron("0 9 * * 1-5")!!
        assertNull(cron.daysOfMonth)
        assertNull(cron.months)
        assertEquals(setOf(1, 2, 3, 4, 5), cron.daysOfWeek)
    }

    // ---- nextCronRun（UTC+8 口径）----

    @Test
    fun `每天九点按北京时间算下一个触发点`() {
        // 2026-11-27 10:30 北京时间之后，下一个每天 09:00 是 11-28 09:00 北京时间
        val after = Instant.parse("2026-11-27T02:30:00Z") // 北京时间 10:30
        val next = nextCronRun("0 9 * * *", after)!!
        assertEquals("2026-11-28T01:00:00Z", next.toString())
    }

    @Test
    fun `当天还没到点时返回当天时刻`() {
        val after = Instant.parse("2026-11-27T00:30:00Z") // 北京时间 08:30
        val next = nextCronRun("0 9 * * *", after)!!
        assertEquals("2026-11-27T01:00:00Z", next.toString())
    }

    @Test
    fun `永远不触发的表达式返回 null`() {
        // 2 月 30 日不存在：4 年窗口内没有触发点
        assertNull(nextCronRun("0 9 30 2 *", Instant.parse("2026-11-27T00:00:00Z")))
    }

    @Test
    fun `日字段受限时找下一个匹配日`() {
        // 从 11-27 00:00（北京时间）起，下一个「每月 28 日 09:00」是 11-28
        val after = Instant.parse("2026-11-26T16:00:00Z")
        val next = nextCronRun("0 9 28 * *", after)!!
        assertEquals("2026-11-28T01:00:00Z", next.toString())
    }

    // ---- describeCron ----

    @Test
    fun `全星号是每分钟`() {
        assertEquals(CronPhrase.EVERY_MINUTE, describeCron("* * * * *")?.phrase)
        assertEquals(CronPhrase.EVERY_MINUTE, describeCron("0/1 * * * *")?.phrase)
    }

    @Test
    fun `步进分钟与小时`() {
        assertEquals(CronPhrase.EVERY_MINUTES, describeCron("*/5 * * * *")?.phrase)
        assertEquals(5, describeCron("*/5 * * * *")?.n)
        assertEquals(CronPhrase.EVERY_HOUR, describeCron("0 * * * *")?.phrase)
        assertEquals(CronPhrase.EVERY_HOURS, describeCron("0 */3 * * *")?.phrase)
        assertEquals(3, describeCron("0 */3 * * *")?.n)
    }

    @Test
    fun `固定时刻各类形状`() {
        assertEquals(CronPhrase.DAILY, describeCron("0 9 * * *")?.phrase)
        assertEquals("09:00", describeCron("0 9 * * *")?.time)
        assertEquals(CronPhrase.WEEKDAYS, describeCron("0 9 * * 1-5")?.phrase)
        assertEquals(CronPhrase.WEEKLY, describeCron("30 8 * * 1")?.phrase)
        assertEquals(listOf(1), describeCron("30 8 * * 1")?.weekdays)
        assertEquals(CronPhrase.WEEKLY_MULTI, describeCron("0 20 * * 2,4,6")?.phrase)
        assertEquals(listOf(2, 4, 6), describeCron("0 20 * * 2,4,6")?.weekdays)
        assertEquals(CronPhrase.MONTHLY, describeCron("0 9 1 * *")?.phrase)
        assertEquals(1, describeCron("0 9 1 * *")?.dayOfMonth)
        assertEquals("08:30", describeCron("30 8 * * *")?.time)
    }

    @Test
    fun `复杂组合不做人话翻译`() {
        assertNull(describeCron("5,35 9 * * *")) // 双分钟
        assertNull(describeCron("0 9 1,15 * *")) // 双日
        assertNull(describeCron("0 9 * 1 *")) // 限月
        assertNull(describeCron("5/10 9 * * *")) // 从非 0 起步的步进不是均匀刻度
        assertEquals(CronPhrase.DAILY, describeCron("5 9 * * *")?.phrase)
        assertEquals("09:05", describeCron("5 9 * * *")?.time)
    }

    // ---- validateCron ----

    @Test
    fun `提示性校验区分不合法与永不触发`() {
        assertEquals(CronValidity.INVALID, validateCron("70 9 * * *"))
        assertEquals(CronValidity.NEVER, validateCron("0 9 30 2 *"))
        assertNull(validateCron("0 9 * * *"))
    }

    // ---- isCronExpression / resolvedCron ----

    @Test
    fun `自然语言句子即使五个词也不是 cron`() {
        assertFalse(isCronExpression("每天 早上 八点 喝水 提醒"))
        assertTrue(isCronExpression("0 9 * * 1-5"))
        assertTrue(isCronExpression("  0   9 * * *  "))
    }

    @Test
    fun `cron 形状判定与合法性分离`() {
        // 形状像 cron 的（含非法值）走本地校验，不再送自然语言解析
        assertTrue(isCronShaped("70 9 * * *"))
        assertFalse(isCronExpression("70 9 * * *"))
        // 汉字句子不命中形状
        assertFalse(isCronShaped("每天 早上 八点 喝水 提醒"))
        assertFalse(isCronShaped("0 9 * * * extra"))
    }

    @Test
    fun `生效的 cron 原文优先于解析结果`() {
        val form = AutomationFormState(scheduleInput = "0 10 * * *", parsedCron = "0 9 * * *")
        assertEquals("0 10 * * *", resolvedCron(form))
        val parsed = AutomationFormState(scheduleInput = "每天早上九点", parsedCron = "0 9 * * *")
        assertEquals("0 9 * * *", resolvedCron(parsed))
        val unresolved = AutomationFormState(scheduleInput = "每天早上九点")
        assertNull(resolvedCron(unresolved))
    }

    // ---- validateAutomationForm ----

    private fun okForm(): AutomationFormState = AutomationFormState(
        name = "每天邮件摘要",
        agentId = "agent-1",
        scheduleInput = "0 9 * * *",
        prompt = "看看邮件并给我一份摘要",
    )

    @Test
    fun `校验通过（cron 直填）`() {
        assertNull(validateAutomationForm(okForm()))
    }

    @Test
    fun `校验通过（自然语言已解析出 cron）`() {
        assertNull(validateAutomationForm(okForm().copy(scheduleInput = "每天早上九点", parsedCron = "0 9 * * *")))
    }

    @Test
    fun `逐项短路的校验错误`() {
        assertEquals(AutomationFormError.NAME_REQUIRED, validateAutomationForm(okForm().copy(name = "  ")))
        assertEquals(
            AutomationFormError.NAME_TOO_LONG,
            validateAutomationForm(okForm().copy(name = "长".repeat(65))),
        )
        assertEquals(AutomationFormError.AGENT_REQUIRED, validateAutomationForm(okForm().copy(agentId = "")))
        assertEquals(AutomationFormError.PROMPT_REQUIRED, validateAutomationForm(okForm().copy(prompt = "")))
        assertEquals(
            AutomationFormError.PROMPT_TOO_LONG,
            validateAutomationForm(okForm().copy(prompt = "字".repeat(8001))),
        )
        assertEquals(
            AutomationFormError.SCHEDULE_REQUIRED,
            validateAutomationForm(okForm().copy(scheduleInput = " ")),
        )
        assertEquals(
            AutomationFormError.SCHEDULE_UNRESOLVED,
            validateAutomationForm(okForm().copy(scheduleInput = "每天早上九点")),
        )
        assertEquals(
            AutomationFormError.SCHEDULE_INVALID,
            validateAutomationForm(okForm().copy(scheduleInput = "0 9 30 2 *")),
        )
        assertEquals(
            AutomationFormError.SCHEDULE_INVALID,
            validateAutomationForm(okForm().copy(scheduleInput = "70 9 * * *")),
        )
    }

    @Test
    fun `提交入参裁剪原文并带上生效 cron`() {
        val input = toAutomationCreateInput(
            okForm().copy(name = " 邮件摘要 ", prompt = " 看看邮件 ", enabled = false),
        )
        assertEquals("邮件摘要", input.name)
        assertEquals("看看邮件", input.prompt)
        assertEquals("0 9 * * *", input.cron)
        assertEquals("agent-1", input.agentId)
        assertFalse(input.enabled)
        assertEquals(
            AutomationCreateInput(name = "n", enabled = true, agentId = "agent-1", prompt = "p", cron = "0 9 * * *"),
            toAutomationCreateInput(okForm().copy(name = "n", prompt = "p", scheduleInput = "0 9 * * *")),
        )
    }

    @Test
    fun `解析回填替换旧 cron`() {
        val form = AutomationFormState(scheduleInput = "每天九点", parsedCron = "0 8 * * *").withResolvedCron("0 9 * * *")
        assertEquals("0 9 * * *", form.parsedCron)
        assertNull(form.withResolvedCron(null).parsedCron)
    }

    // ---- 只跑一次（once）----

    private fun onceForm(runAt: java.time.LocalDateTime?): AutomationFormState = AutomationFormState(
        name = "明晚跑一次",
        agentId = "agent-1",
        prompt = "看一次邮件",
        triggerMode = AutomationFormTriggerMode.ONCE,
        runAt = runAt,
    )

    @Test
    fun `once 模式校验通过（选了未来的时间）`() {
        assertNull(validateAutomationForm(onceForm(java.time.LocalDateTime.now().plusHours(2))))
    }

    @Test
    fun `once 模式缺时间与过去时间的错误`() {
        assertEquals(AutomationFormError.ONCE_REQUIRED, validateAutomationForm(onceForm(null)))
        assertEquals(AutomationFormError.ONCE_PAST, validateAutomationForm(onceForm(java.time.LocalDateTime.now().minusMinutes(5))))
    }

    @Test
    fun `once 模式优先校验名称与提示词再校验时间`() {
        assertEquals(
            AutomationFormError.NAME_REQUIRED,
            validateAutomationForm(onceForm(null).copy(name = " ")),
        )
    }

    @Test
    fun `once 提交入参带 trigger 类型与运行时间不带 cron`() {
        val zone = java.time.ZoneId.of("Asia/Shanghai")
        val runAt = java.time.LocalDateTime.of(2026, 12, 25, 20, 0)
        val input = toAutomationCreateInput(onceForm(runAt), zone)
        assertEquals(AutomationTriggerType.ONCE, input.triggerType)
        assertNull(input.cron)
        assertEquals("2026-12-25T12:00:00Z", input.runAt)
    }

    @Test
    fun `schedule 提交入参缺省触发类型与运行时间为空`() {
        val input = toAutomationCreateInput(okForm())
        assertEquals(AutomationTriggerType.SCHEDULE, input.triggerType)
        assertEquals("0 9 * * *", input.cron)
        assertNull(input.runAt)
    }

    @Test
    fun `once 草稿回填切形态并预填时间`() {
        val zone = java.time.ZoneId.of("Asia/Shanghai")
        val draft = AutomationDraft(
            name = "跑一次",
            triggerType = AutomationTriggerType.ONCE,
            cron = null,
            runAt = "2026-12-25T20:00:00+08:00",
            prompt = "提示词",
            actions = emptyList(),
        )
        val form = AutomationFormState(scheduleInput = "明晚八点", parsedCron = "0 9 * * *").withResolvedDraft(draft, zone)
        assertEquals(AutomationFormTriggerMode.ONCE, form.triggerMode)
        assertNull(form.parsedCron)
        assertEquals(java.time.LocalDateTime.of(2026, 12, 25, 20, 0), form.runAt)
        // schedule 草稿回到定时形态并清掉 once 的时间
        val scheduleForm = form.withResolvedDraft(
            AutomationDraft(name = "n", triggerType = AutomationTriggerType.SCHEDULE, cron = "0 8 * * *", runAt = null, prompt = "", actions = emptyList()),
            zone,
        )
        assertEquals(AutomationFormTriggerMode.SCHEDULE, scheduleForm.triggerMode)
        assertNull(scheduleForm.runAt)
        assertEquals("0 8 * * *", scheduleForm.parsedCron)
    }

    @Test
    fun `ISO 时间解析失败返回 null`() {
        assertNull(parseApiInstant("not-a-time", java.time.ZoneId.of("Asia/Shanghai")))
        assertNull(parseApiInstant("", java.time.ZoneId.of("Asia/Shanghai")))
    }

    @Test
    fun `一次性跑完停用的判定`() {
        val enabledOnce = onceAutomationLike(enabled = true, lastRunAt = "2026-11-28T01:00:00Z")
        val finishedOnce = onceAutomationLike(enabled = false, lastRunAt = "2026-11-28T01:00:00Z")
        val enabledNoRun = onceAutomationLike(enabled = false, lastRunAt = null)
        assertFalse(isFinishedOnce(enabledOnce, hasLastRun = true))
        assertTrue(isFinishedOnce(finishedOnce, hasLastRun = true))
        // 从未运行（还没到点就被手动停用）不算「已运行 · 已停用」
        assertFalse(isFinishedOnce(enabledNoRun, hasLastRun = false))
    }

    /** once 形态的列表条目（只为 isFinishedOnce 判定用） */
    private fun onceAutomationLike(enabled: Boolean, lastRunAt: String?) = item("1").copy(
        enabled = enabled,
        trigger = AutomationTrigger(AutomationTriggerType.ONCE, cron = null, runAt = "2026-11-28T01:00:00Z"),
        lastRunAt = lastRunAt,
    )

    // ---- 分页合并与展示形状 ----

    private fun item(id: String) = Automation(
        id = id,
        name = "n$id",
        description = "",
        enabled = true,
        agentId = "a",
        prompt = "p",
        trigger = AutomationTrigger(AutomationTriggerType.SCHEDULE, "0 9 * * *"),
        actions = listOf(AutomationAction(AutomationActionType.NOTIFY)),
        webhookTokenSet = false,
        nextRunAt = null,
        lastRunAt = null,
        createdAt = "2026-11-27T00:00:00+08:00",
    )

    @Test
    fun `分页合并按 id 去重且保序`() {
        val first = listOf(item("1"), item("2"))
        val fresh = listOf(item("2"), item("3"))
        val merged = appendUnique(first, fresh) { it.id }
        assertEquals(listOf("1", "2", "3"), merged.map { it.id })
    }

    @Test
    fun `耗时的展示形状`() {
        assertEquals(RunDuration.NotStarted, runDuration(null))
        assertEquals(RunDuration.MilliSeconds(900), runDuration(900))
        assertEquals(RunDuration.Seconds(12), runDuration(12_400))
        assertEquals(RunDuration.MinutesSeconds(2, 5), runDuration(125_000))
    }

    @Test
    fun `输出摘要取前几行且忽略空白`() {
        assertNull(outputPreview(null))
        assertNull(outputPreview("   \n "))
        assertEquals("第一行\n第二行\n第三行", outputPreview("第一行\n第二行\n第三行\n第四行"))
        assertEquals(2, outputPreview("一\n二\n三", maxLines = 2)!!.lines().size)
    }

    @Test
    fun `最近一次运行的摘要换算`() {
        val run = AutomationRun(
            id = "r1",
            automationId = "a1",
            status = AutomationRunStatus.FAILED,
            triggerType = com.poachedegg.agentmate.data.remote.dto.AutomationRunTriggerType.MANUAL,
            startedAt = "2026-11-27T09:00:00+08:00",
            finishedAt = null,
            durationMs = null,
            output = null,
            errorMessage = "出错",
            conversationId = null,
            createdAt = "2026-11-27T08:59:00+08:00",
        )
        assertEquals(LastRunSummary(AutomationRunStatus.FAILED, "2026-11-27T09:00:00+08:00"), lastRunSummaryOf(run))
        val neverRan = item("1")
        assertNull(lastRunSummaryOf(neverRan))
        assertEquals(
            LastRunSummary(null, "2026-11-27T00:00:00+08:00"),
            lastRunSummaryOf(neverRan.copy(lastRunAt = "2026-11-27T00:00:00+08:00")),
        )
    }
}
