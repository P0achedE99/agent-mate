import { describe, expect, it } from 'vitest'
import {
  buildCreateBody,
  buildResumeInput,
  canCancelTask,
  canPauseTask,
  canResumeTask,
  dispatchableAgents,
  doneStepCount,
  elapsedMsOf,
  elapsedTextOf,
  emptyAgentTaskForm,
  emptyResumeForm,
  formatCostCents,
  formatDurationText,
  hasActiveTask,
  isAwaitingConfirm,
  isPauseRequested,
  isTaskActive,
  isTaskTerminal,
  parseYuanToCents,
  shouldPoll,
  sortSteps,
  statusesOfTab,
  stepProgressOf,
  statusBadgeVariant,
  statusText,
  suggestResumeMaxRounds,
  tabOfStatus,
  validateAgentTaskForm,
  validateResumeForm,
  type AgentTaskFormState,
  type AgentTaskResumeFormState,
} from '@/components/agentTasks/agentTaskDisplay'
import type { AgentTaskItem, AgentTaskStatus, AgentTaskStepItem } from '@/api/agentTasks'

/**
 * 自主任务界面的展示与表单纯逻辑：页签与状态映射、进行中判定与轮询控制、
 * 步骤排序与进度、时长与费用格式化、干预按钮可用性、新建表单校验与提交体。
 * 文案断言用假 t 原样返回「键|参数」避免依赖具体语言文件。
 */

function fakeT(key: string, params?: Record<string, unknown>): string {
  if (!params) return key
  const args = Object.entries(params)
    .map(([k, v]) => `${k}=${String(v)}`)
    .join(',')
  return `${key}|${args}`
}

function step(over: Partial<AgentTaskStepItem> = {}): AgentTaskStepItem {
  return {
    index: 1,
    type: 'think',
    title: '拆解目标',
    inputSummary: null,
    outputSummary: null,
    status: 'done',
    durationMs: null,
    createdAt: '2026-11-28T00:00:00Z',
    ...over,
  }
}

function task(over: Partial<AgentTaskItem> = {}): AgentTaskItem {
  return {
    id: 'task-1',
    conversationId: null,
    agentId: 'agent-1',
    goal: '调研并总结',
    context: null,
    timeLimitMinutes: 90,
    maxRounds: null,
    costLimit: null,
    status: 'queued',
    pauseReason: null,
    guidance: null,
    roundsUsed: 0,
    stepsTotal: 0,
    durationMs: null,
    usage: null,
    costAmount: null,
    result: null,
    errorMessage: null,
    reportStatus: 'skipped',
    dispatchMessageId: null,
    reportMessageId: null,
    startedAt: null,
    finishedAt: null,
    createdAt: '2026-11-28T09:00:00Z',
    updatedAt: '2026-11-28T09:00:00Z',
    ...over,
  }
}

const ALL_STATUSES: AgentTaskStatus[] = [
  'queued',
  'running',
  'paused',
  'completed',
  'failed',
  'cancelled',
  'timeout',
]

describe('页签与状态映射', () => {
  it('每个状态都归属唯一页签', () => {
    expect(tabOfStatus('queued')).toBe('active')
    expect(tabOfStatus('running')).toBe('active')
    expect(tabOfStatus('paused')).toBe('paused')
    expect(tabOfStatus('completed')).toBe('completed')
    expect(tabOfStatus('failed')).toBe('ended')
    expect(tabOfStatus('cancelled')).toBe('ended')
    expect(tabOfStatus('timeout')).toBe('ended')
  })

  it('页签覆盖全部状态且不重叠', () => {
    const covered = new Set<AgentTaskStatus>()
    for (const tab of ['active', 'paused', 'completed', 'ended'] as const) {
      for (const status of statusesOfTab(tab)) {
        expect(covered.has(status), `${tab} 与其他页签重叠：${status}`).toBe(false)
        covered.add(status)
      }
    }
    expect([...covered].sort()).toEqual([...ALL_STATUSES].sort())
  })

  it('进行中 = 排队 + 运行中', () => {
    expect(statusesOfTab('active')).toEqual(['queued', 'running'])
  })

  it('状态文案与徽标变体', () => {
    expect(statusText('queued', fakeT)).toBe('agentTasks.status.queued')
    expect(statusBadgeVariant('running')).toBe('primary')
    expect(statusBadgeVariant('completed')).toBe('success')
    expect(statusBadgeVariant('failed')).toBe('danger')
    expect(statusBadgeVariant('paused')).toBe('warning')
    expect(statusBadgeVariant('timeout')).toBe('warning')
    expect(statusBadgeVariant('queued')).toBe('neutral')
    expect(statusBadgeVariant('cancelled')).toBe('neutral')
  })
})

describe('进行中判定与轮询控制', () => {
  it('isTaskActive：只有 queued / running', () => {
    expect(isTaskActive('queued')).toBe(true)
    expect(isTaskActive('running')).toBe(true)
    for (const status of ['paused', 'completed', 'failed', 'cancelled', 'timeout'] as const) {
      expect(isTaskActive(status)).toBe(false)
    }
  })

  it('hasActiveTask：任一进行中即真', () => {
    expect(hasActiveTask([task({ status: 'completed' }), task({ status: 'running' })])).toBe(true)
    expect(hasActiveTask([task({ status: 'completed' }), task({ status: 'failed' })])).toBe(false)
    expect(hasActiveTask([])).toBe(false)
  })

  it('shouldPoll：有进行中且页面可见才轮询', () => {
    expect(shouldPoll({ hasActive: true, visible: true })).toBe(true)
    expect(shouldPoll({ hasActive: true, visible: false })).toBe(false)
    expect(shouldPoll({ hasActive: false, visible: true })).toBe(false)
    expect(shouldPoll({ hasActive: false, visible: false })).toBe(false)
  })
})

describe('步骤排序与进度', () => {
  it('sortSteps 按序号升序且不改原数组', () => {
    const input = [step({ index: 3 }), step({ index: 1 }), step({ index: 2 })]
    const sorted = sortSteps(input)
    expect(sorted.map((s) => s.index)).toEqual([1, 2, 3])
    expect(input.map((s) => s.index)).toEqual([3, 1, 2])
  })

  it('doneStepCount 只计 done', () => {
    const steps = [step({ index: 1, status: 'done' }), step({ index: 2, status: 'running' }), step({ index: 3, status: 'failed' }), step({ index: 4, status: 'skipped' })]
    expect(doneStepCount(steps)).toBe(1)
  })

  it('stepProgressOf：无步骤返回 null（显示准备中），有步骤给 done/total', () => {
    expect(stepProgressOf([])).toBeNull()
    const steps = [
      step({ index: 1, status: 'done' }),
      step({ index: 2, status: 'done' }),
      step({ index: 3, status: 'running' }),
    ]
    expect(stepProgressOf(steps)).toEqual({ done: 2, total: 3 })
  })
})

describe('时长与费用格式化', () => {
  it('formatDurationText：秒 / 分 / 时分三档，非法输入返回 null', () => {
    expect(formatDurationText(null, fakeT)).toBeNull()
    expect(formatDurationText(undefined, fakeT)).toBeNull()
    expect(formatDurationText(-5, fakeT)).toBeNull()
    expect(formatDurationText(Number.NaN, fakeT)).toBeNull()
    expect(formatDurationText(0, fakeT)).toBe('agentTasks.duration.seconds|n=0')
    expect(formatDurationText(59_000, fakeT)).toBe('agentTasks.duration.seconds|n=59')
    expect(formatDurationText(60_000, fakeT)).toBe('agentTasks.duration.minutes|n=1')
    expect(formatDurationText(90_000, fakeT)).toBe('agentTasks.duration.minutes|n=1')
    expect(formatDurationText(3_600_000, fakeT)).toBe('agentTasks.duration.hoursMinutes|h=1,m=0')
    expect(formatDurationText(3_900_000, fakeT)).toBe('agentTasks.duration.hoursMinutes|h=1,m=5')
  })

  it('elapsedMsOf：优先后端折算值，进行中按开始时间现算', () => {
    const now = new Date('2026-11-28T10:00:00Z').getTime()
    expect(elapsedMsOf(task({ durationMs: 65_000 }), now)).toBe(65_000)
    expect(
      elapsedMsOf(task({ durationMs: null, startedAt: '2026-11-28T09:59:40Z' }), now),
    ).toBe(20_000)
    expect(elapsedMsOf(task({ durationMs: null, startedAt: null }), now)).toBeNull()
    // 排队中的任务还没开始
    expect(elapsedMsOf(task({ status: 'queued' }), now)).toBeNull()
    // 开始时间在未来（时钟偏差）不出现负数
    expect(elapsedMsOf(task({ startedAt: '2026-11-28T10:00:05Z' }), now)).toBe(0)
  })

  it('elapsedTextOf：接力 formatDurationText', () => {
    const now = new Date('2026-11-28T10:00:00Z').getTime()
    expect(
      elapsedTextOf(task({ startedAt: '2026-11-28T09:58:00Z' }), now, fakeT),
    ).toBe('agentTasks.duration.minutes|n=2')
  })

  it('formatCostCents：字符串折算，去尾零', () => {
    expect(formatCostCents(0)).toBe('0')
    expect(formatCostCents(5)).toBe('0.05')
    expect(formatCostCents(50)).toBe('0.5')
    expect(formatCostCents(1050)).toBe('10.5')
    expect(formatCostCents(1000)).toBe('10')
    expect(formatCostCents(123_456)).toBe('1234.56')
    expect(formatCostCents(-1050)).toBe('-10.5')
  })
})

describe('干预按钮的可用性', () => {
  it('可暂停 = 排队中或运行中（运行中是「请求暂停」标记）', () => {
    expect(canPauseTask('queued')).toBe(true)
    expect(canPauseTask('running')).toBe(true)
    expect(canPauseTask('paused')).toBe(false)
    expect(canPauseTask('completed')).toBe(false)
  })

  it('可恢复 = 已暂停', () => {
    expect(canResumeTask('paused')).toBe(true)
    for (const status of ['queued', 'running', 'completed', 'failed', 'cancelled', 'timeout'] as const) {
      expect(canResumeTask(status)).toBe(false)
    }
  })

  it('可取消 = 排队中或运行中，终态一律不可', () => {
    expect(canCancelTask('queued')).toBe(true)
    expect(canCancelTask('running')).toBe(true)
    for (const status of ['paused', 'completed', 'failed', 'cancelled', 'timeout'] as const) {
      expect(canCancelTask(status)).toBe(false)
    }
  })

  it('isPauseRequested：运行中 + pause_reason=user 才算已请求暂停', () => {
    expect(isPauseRequested(task({ status: 'running', pauseReason: 'user' }))).toBe(true)
    expect(isPauseRequested(task({ status: 'running', pauseReason: null }))).toBe(false)
    expect(isPauseRequested(task({ status: 'paused', pauseReason: 'user' }))).toBe(false)
    expect(isPauseRequested(task({ status: 'queued', pauseReason: 'user' }))).toBe(false)
  })

  it('isAwaitingConfirm：paused + pause_reason=confirm 才算等待确认', () => {
    expect(isAwaitingConfirm(task({ status: 'paused', pauseReason: 'confirm' }))).toBe(true)
    expect(isAwaitingConfirm(task({ status: 'paused', pauseReason: 'user' }))).toBe(false)
    expect(isAwaitingConfirm(task({ status: 'running', pauseReason: 'confirm' }))).toBe(false)
  })

  it('isTaskTerminal：四个终态为真（可删除），queued / running / paused 为假', () => {
    expect(isTaskTerminal('completed')).toBe(true)
    expect(isTaskTerminal('failed')).toBe(true)
    expect(isTaskTerminal('cancelled')).toBe(true)
    expect(isTaskTerminal('timeout')).toBe(true)
    expect(isTaskTerminal('queued')).toBe(false)
    expect(isTaskTerminal('running')).toBe(false)
    expect(isTaskTerminal('paused')).toBe(false)
  })
})

describe('新建表单校验与提交体', () => {
  function form(over: Partial<AgentTaskFormState> = {}): AgentTaskFormState {
    return {
      goal: '整理这份材料',
      context: '',
      agentId: 'agent-1',
      timeLimit: '90',
      costLimit: '',
      ...over,
    }
  }

  it('目标必填（空白也算空）', () => {
    expect(validateAgentTaskForm(form({ goal: '' }))).toBe('agentTasks.field.goalRequired')
    expect(validateAgentTaskForm(form({ goal: '   ' }))).toBe('agentTasks.field.goalRequired')
  })

  it('智能体必选', () => {
    expect(validateAgentTaskForm(form({ agentId: '' }))).toBe('agentTasks.field.agentRequired')
  })

  it('时限必须是 1–480 的整数，允许留空走服务端缺省', () => {
    expect(validateAgentTaskForm(form({ timeLimit: '' }))).toBeNull()
    expect(validateAgentTaskForm(form({ timeLimit: '1' }))).toBeNull()
    expect(validateAgentTaskForm(form({ timeLimit: '480' }))).toBeNull()
    expect(validateAgentTaskForm(form({ timeLimit: '0' }))).toBe('agentTasks.field.timeLimitInvalid')
    expect(validateAgentTaskForm(form({ timeLimit: '481' }))).toBe('agentTasks.field.timeLimitInvalid')
    expect(validateAgentTaskForm(form({ timeLimit: '90.5' }))).toBe('agentTasks.field.timeLimitInvalid')
    expect(validateAgentTaskForm(form({ timeLimit: 'abc' }))).toBe('agentTasks.field.timeLimitInvalid')
  })

  it('费用上限（元）留空不设；非法金额（负数、三位小数、非数字）给校验文案', () => {
    expect(validateAgentTaskForm(form({ costLimit: '' }))).toBeNull()
    expect(validateAgentTaskForm(form({ costLimit: '5' }))).toBeNull()
    expect(validateAgentTaskForm(form({ costLimit: '5.5' }))).toBeNull()
    expect(validateAgentTaskForm(form({ costLimit: '5.55' }))).toBeNull()
    expect(validateAgentTaskForm(form({ costLimit: '-1' }))).toBe('agentTasks.field.costLimitInvalid')
    expect(validateAgentTaskForm(form({ costLimit: '5.555' }))).toBe('agentTasks.field.costLimitInvalid')
    expect(validateAgentTaskForm(form({ costLimit: 'abc' }))).toBe('agentTasks.field.costLimitInvalid')
  })

  it('parseYuanToCents：字符串折算成整数分，空串返回 0，非法返回 null', () => {
    expect(parseYuanToCents('')).toBe(0)
    expect(parseYuanToCents('  ')).toBe(0)
    expect(parseYuanToCents('10')).toBe(1000)
    expect(parseYuanToCents('10.5')).toBe(1050)
    expect(parseYuanToCents('0.05')).toBe(5)
    expect(parseYuanToCents('10000')).toBe(1_000_000)
    expect(parseYuanToCents('10000.01')).toBeNull()
    expect(parseYuanToCents('-1')).toBeNull()
    expect(parseYuanToCents('1.234')).toBeNull()
    expect(parseYuanToCents('abc')).toBeNull()
  })

  it('buildCreateBody：去空白、目标必带、context 为空就不带', () => {
    expect(buildCreateBody(form({ context: '  ' }))).toEqual({
      agentId: 'agent-1',
      goal: '整理这份材料',
      timeLimitMinutes: 90,
    })
    expect(buildCreateBody(form({ context: ' 背景：A 项目  ' }))).toEqual({
      agentId: 'agent-1',
      goal: '整理这份材料',
      context: '背景：A 项目',
      timeLimitMinutes: 90,
    })
    expect(buildCreateBody(form({ goal: '  摘要  ', timeLimit: '120' }))).toEqual({
      agentId: 'agent-1',
      goal: '摘要',
      timeLimitMinutes: 120,
    })
  })

  it('buildCreateBody：费用上限（元）折「分」携带，留空或 0 不带字段', () => {
    expect(buildCreateBody(form({ costLimit: '10.5' })).costLimit).toBe(1050)
    expect(buildCreateBody(form({ costLimit: '0' })).costLimit).toBeUndefined()
    expect(buildCreateBody(form({ costLimit: '' })).costLimit).toBeUndefined()
  })

  it('buildCreateBody：时限解析失败兜底为缺省 90', () => {
    expect(buildCreateBody(form({ timeLimit: 'abc' })).timeLimitMinutes).toBe(90)
  })

  it('emptyAgentTaskForm：目标空、时限给缺省 90、费用上限留空', () => {
    expect(emptyAgentTaskForm()).toEqual({ goal: '', context: '', agentId: '', timeLimit: '90', costLimit: '' })
  })
})

describe('恢复表单校验与提交体（放宽上限仅 paused(limit) 展示）', () => {
  function form(over: Partial<AgentTaskResumeFormState> = {}): AgentTaskResumeFormState {
    return { guidance: '', maxRounds: '', costLimit: '', ...over }
  }

  it('emptyResumeForm 全空', () => {
    expect(emptyResumeForm()).toEqual({ guidance: '', maxRounds: '', costLimit: '' })
  })

  it('轮数上限必须是 1–100 的整数，留空沿用原约束', () => {
    expect(validateResumeForm(form({ maxRounds: '' }))).toBeNull()
    expect(validateResumeForm(form({ maxRounds: '1' }))).toBeNull()
    expect(validateResumeForm(form({ maxRounds: '100' }))).toBeNull()
    expect(validateResumeForm(form({ maxRounds: '0' }))).toBe('agentTasks.detail.resumeMaxRoundsInvalid')
    expect(validateResumeForm(form({ maxRounds: '101' }))).toBe('agentTasks.detail.resumeMaxRoundsInvalid')
    expect(validateResumeForm(form({ maxRounds: '2.5' }))).toBe('agentTasks.detail.resumeMaxRoundsInvalid')
  })

  it('放宽后的轮数上限必须大于已用轮数', () => {
    // 撞上限暂停的任务 rounds_used == 旧上限：原值原样提交会被拦下
    expect(validateResumeForm(form({ maxRounds: '6' }), 6)).toBe(
      'agentTasks.detail.resumeMaxRoundsBelowUsed',
    )
    expect(validateResumeForm(form({ maxRounds: '3' }), 6)).toBe(
      'agentTasks.detail.resumeMaxRoundsBelowUsed',
    )
    expect(validateResumeForm(form({ maxRounds: '7' }), 6)).toBeNull()
    // 不传已用轮数时按 0 处理（任何合法上限都大于 0）
    expect(validateResumeForm(form({ maxRounds: '1' }))).toBeNull()
    // 留空沿用原约束，不查
    expect(validateResumeForm(form({ maxRounds: '' }), 99)).toBeNull()
  })

  it('费用上限（元）非法金额给校验文案，留空沿用原约束', () => {
    expect(validateResumeForm(form({ costLimit: '' }))).toBeNull()
    expect(validateResumeForm(form({ costLimit: '8.88' }))).toBeNull()
    expect(validateResumeForm(form({ costLimit: '-2' }))).toBe('agentTasks.detail.resumeCostLimitInvalid')
    expect(validateResumeForm(form({ costLimit: '8.888' }))).toBe('agentTasks.detail.resumeCostLimitInvalid')
    expect(validateResumeForm(form({ costLimit: '10000' }))).toBeNull()
    expect(validateResumeForm(form({ costLimit: '10000.01' }))).toBe('agentTasks.detail.resumeCostLimitInvalid')
  })

  it('buildResumeInput：留空的字段不发（服务端沿用原约束），元折分', () => {
    expect(buildResumeInput(form())).toEqual({})
    expect(buildResumeInput(form({ guidance: '  先做小结  ' }))).toEqual({ guidance: '先做小结' })
    expect(buildResumeInput(form({ maxRounds: '50' }))).toEqual({ maxRounds: 50 })
    expect(buildResumeInput(form({ costLimit: '5' }))).toEqual({ costLimit: 500 })
    expect(
      buildResumeInput(form({ guidance: '继续', maxRounds: '30', costLimit: '10.5' })),
    ).toEqual({ guidance: '继续', maxRounds: 30, costLimit: 1050 })
  })

  it('buildResumeInput：费用上限填 0 显式发送（服务端口径 = 不限制），不静默丢弃', () => {
    expect(buildResumeInput(form({ costLimit: '0' }))).toEqual({ costLimit: 0 })
    expect(buildResumeInput(form({ costLimit: '0.00' }))).toEqual({ costLimit: 0 })
  })

  it('suggestResumeMaxRounds：max(上限, 已用轮数) + 5，封顶 100，缺上限按已用起算', () => {
    // 实测撞上限的场景：1 轮 / 上限 1 —— 预填旧上限 1 必然校验失败
    expect(suggestResumeMaxRounds(1, 1)).toBe(6)
    expect(suggestResumeMaxRounds(6, 4)).toBe(11)
    // 当前上限更高时按上限起算
    expect(suggestResumeMaxRounds(20, 1)).toBe(25)
    // 上限缺失（服务端按配置兜底）按已用轮数起算
    expect(suggestResumeMaxRounds(null, 1)).toBe(6)
    expect(suggestResumeMaxRounds(null, 0)).toBe(5)
    // 封顶 100；下限不低于 1
    expect(suggestResumeMaxRounds(98, 99)).toBe(100)
    expect(suggestResumeMaxRounds(100, 99)).toBe(100)
  })
})

describe('可派发的智能体过滤', () => {
  it('只列本人自建且 allow_subagent=true 的', () => {
    const agents = dispatchableAgents([
      { id: 'a', name: '内置', isBuiltin: true, allowSubagent: true },
      { id: 'b', name: '自建未开', isBuiltin: false, allowSubagent: false },
      { id: 'c', name: '自建已开', isBuiltin: false, allowSubagent: true },
      { id: 'd', name: '字段缺失', isBuiltin: false },
    ])
    expect(agents.map((agent) => agent.id)).toEqual(['c'])
  })
})
