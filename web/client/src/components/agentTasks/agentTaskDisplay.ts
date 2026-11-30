/**
 * 自主任务界面的展示与表单纯逻辑（T3）：页签与状态映射、进行中判定、
 * 步骤排序与进度、时长与费用的格式化、干预按钮可用性、新建表单校验与
 * 提交体。抽成纯函数便于测试；文案经注入的 t 取当前语言。
 */
import type {
  AgentTaskItem,
  AgentTaskStatus,
  AgentTaskStepItem,
  AgentTaskStepStatus,
} from '@/api/agentTasks'

/** 文案函数形状（vue-i18n 的 Composer，够用即可） */
export type Translate = (key: string, params?: Record<string, unknown>) => string

// ---- 页签：进行中 = 排队 + 运行中；已结束 = 失败 / 超时 / 已取消 ----

export type AgentTaskTab = 'active' | 'paused' | 'completed' | 'ended'

export const AGENT_TASK_TABS: readonly AgentTaskTab[] = ['active', 'paused', 'completed', 'ended']

const TAB_STATUSES: Record<AgentTaskTab, readonly AgentTaskStatus[]> = {
  active: ['queued', 'running'],
  paused: ['paused'],
  completed: ['completed'],
  ended: ['failed', 'cancelled', 'timeout'],
}

/** 页签覆盖的状态集合（列表查询按它展开） */
export function statusesOfTab(tab: AgentTaskTab): readonly AgentTaskStatus[] {
  return TAB_STATUSES[tab]
}

/** 单个状态归属哪个页签（卡片在本地过滤与测试用） */
export function tabOfStatus(status: AgentTaskStatus): AgentTaskTab {
  for (const tab of AGENT_TASK_TABS) {
    if (TAB_STATUSES[tab].includes(status)) return tab
  }
  return 'ended'
}

// ---- 进行中判定与轮询控制 ----

/** 排队 / 运行中即「进行中」：列表与详情的轮询都以此为开关 */
export function isTaskActive(status: AgentTaskStatus): boolean {
  return status === 'queued' || status === 'running'
}

export function hasActiveTask(tasks: readonly { status: AgentTaskStatus }[]): boolean {
  return tasks.some((task) => isTaskActive(task.status))
}

/** 页面上有进行中的任务且页面可见才轮询；隐藏或全部到终态即停 */
export function shouldPoll(options: { hasActive: boolean; visible: boolean }): boolean {
  return options.hasActive && options.visible
}

// ---- 徽标与状态文案 ----

type BadgeVariant = 'neutral' | 'primary' | 'success' | 'warning' | 'danger'

const STATUS_VARIANT: Record<AgentTaskStatus, BadgeVariant> = {
  queued: 'neutral',
  running: 'primary',
  paused: 'warning',
  completed: 'success',
  failed: 'danger',
  cancelled: 'neutral',
  timeout: 'warning',
}

export function statusBadgeVariant(status: AgentTaskStatus): BadgeVariant {
  return STATUS_VARIANT[status]
}

export function statusText(status: AgentTaskStatus, t: Translate): string {
  return t(`agentTasks.status.${status}`)
}

// ---- 步骤：排序与进度 ----

/** 按步骤序号升序（契约本就升序，本地再排一道兜底乱序响应；稳定排序） */
export function sortSteps(steps: readonly AgentTaskStepItem[]): AgentTaskStepItem[] {
  return [...steps].sort((a, b) => a.index - b.index)
}

/** 已完成的步骤数（只有 done 计入；failed / skipped 不算完成） */
export function doneStepCount(steps: readonly AgentTaskStepItem[]): number {
  return steps.filter((step) => step.status === 'done').length
}

/** 卡片的步骤进度：无步骤时返回 null（显示「准备中」） */
export function stepProgressOf(
  steps: readonly AgentTaskStepItem[],
): { done: number; total: number } | null {
  if (steps.length === 0) return null
  return { done: doneStepCount(steps), total: steps.length }
}

export function stepStatusText(status: AgentTaskStepStatus, t: Translate): string {
  return t(`agentTasks.stepStatus.${status}`)
}

// ---- 时长与费用 ----

/**
 * 毫秒 → 人话时长：< 1 分钟按秒、< 1 小时按分、其余「X 小时 Y 分钟」。
 * 无法折算（null / 负数 / 非数）返回 null，调用方决定不显示还是给占位。
 */
export function formatDurationText(ms: number | null | undefined, t: Translate): string | null {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return null
  const totalSeconds = Math.floor(ms / 1000)
  if (totalSeconds < 60) return t('agentTasks.duration.seconds', { n: totalSeconds })
  const minutes = Math.floor(totalSeconds / 60)
  if (minutes < 60) return t('agentTasks.duration.minutes', { n: minutes })
  return t('agentTasks.duration.hoursMinutes', { h: Math.floor(minutes / 60), m: minutes % 60 })
}

/** 已用时长：优先后端折算的 duration_ms；进行中的任务按开始时间现算 */
export function elapsedMsOf(task: AgentTaskItem, now: number): number | null {
  if (task.durationMs != null) return task.durationMs
  if (!task.startedAt) return null
  const started = new Date(task.startedAt).getTime()
  if (!Number.isFinite(started)) return null
  return Math.max(0, now - started)
}

export function elapsedTextOf(task: AgentTaskItem, now: number, t: Translate): string | null {
  return formatDurationText(elapsedMsOf(task, now), t)
}

/**
 * 费用（单位「分」的整数）→「元」文本。只做字符串折算不做浮点运算，
 * 最多两位小数并去掉尾零：1050 → 10.5、1000 → 10、5 → 0.05。
 */
export function formatCostCents(cents: number): string {
  const sign = cents < 0 ? '-' : ''
  const abs = Math.abs(Math.trunc(cents))
  const whole = Math.floor(abs / 100)
  const frac = String(abs % 100).padStart(2, '0').replace(/0+$/, '')
  return frac ? `${sign}${whole}.${frac}` : `${sign}${whole}`
}

// ---- 干预按钮的可用性 ----

/** 可暂停 = 排队中（立即暂停）或运行中（「请求暂停」，执行侧在轮间收口） */
export function canPauseTask(status: AgentTaskStatus): boolean {
  return status === 'queued' || status === 'running'
}

/**
 * 已请求暂停：运行中的任务点了暂停后，后端先置标记、执行侧在轮间收口成
 * paused——这期间任务仍显示运行中，按钮不可再点，提示「将在本轮结束后暂停」。
 */
export function isPauseRequested(task: Pick<AgentTaskItem, 'status' | 'pauseReason'>): boolean {
  return task.status === 'running' && task.pauseReason === 'user'
}

/** 可恢复 = 已暂停 */
export function canResumeTask(status: AgentTaskStatus): boolean {
  return status === 'paused'
}

/** 可取消 = 排队中或运行中；终态任务不允许任何干预 */
export function canCancelTask(status: AgentTaskStatus): boolean {
  return status === 'queued' || status === 'running'
}

/**
 * 终态 = completed / failed / cancelled / timeout：允许删除（paused 能恢复
 * 续跑，不算终态）。列表与详情的「删除」入口以此为开关。
 */
export function isTaskTerminal(status: AgentTaskStatus): boolean {
  return (
    status === 'completed' || status === 'failed' || status === 'cancelled' || status === 'timeout'
  )
}

/** paused(confirm)：等敏感操作确认，界面要给「回到发起对话」的入口 */
export function isAwaitingConfirm(task: Pick<AgentTaskItem, 'status' | 'pauseReason'>): boolean {
  return task.status === 'paused' && task.pauseReason === 'confirm'
}

// ---- 新建表单 ----

export const GOAL_MAX_LENGTH = 4000
export const CONTEXT_MAX_LENGTH = 4000
export const TIME_LIMIT_DEFAULT = 90
export const TIME_LIMIT_MIN = 1
export const TIME_LIMIT_MAX = 480

export interface AgentTaskFormState {
  goal: string
  context: string
  agentId: string
  /** 输入框里的原始字符串；空串表示用服务端缺省 90 */
  timeLimit: string
  /** 费用上限，输入框里的原始字符串（单位「元」）；空串表示不设费用上限 */
  costLimit: string
}

export function emptyAgentTaskForm(): AgentTaskFormState {
  return { goal: '', context: '', agentId: '', timeLimit: String(TIME_LIMIT_DEFAULT), costLimit: '' }
}

/** 新建表单校验：返回文案键；null 表示通过 */
export function validateAgentTaskForm(form: AgentTaskFormState): string | null {
  if (!form.goal.trim()) return 'agentTasks.field.goalRequired'
  if (!form.agentId) return 'agentTasks.field.agentRequired'
  // 时限留空 = 交给服务端缺省 90；给了值就必须是 1–480 的整数
  if (form.timeLimit.trim() !== '') {
    const limit = Number(form.timeLimit)
    if (!Number.isInteger(limit) || limit < TIME_LIMIT_MIN || limit > TIME_LIMIT_MAX) {
      return 'agentTasks.field.timeLimitInvalid'
    }
  }
  // 费用上限留空 = 不设；给了值就必须能折成非负整数「分」
  if (form.costLimit.trim() !== '' && parseYuanToCents(form.costLimit) === null) {
    return 'agentTasks.field.costLimitInvalid'
  }
  return null
}

/**
 * 「元」字符串 → 整数「分」。空串（含全空白）返回 0 表示不设上限；非法
 * （负数、非数字、超过两位小数、超上限）返回 null，由调用方出校验文案。
 * 只做字符串折算不做浮点运算：'10.5' → 1050、'10' → 1000、'0.05' → 5。
 */
export function parseYuanToCents(input: string): number | null {
  const text = input.trim()
  if (text === '') return 0
  if (!/^\d+(\.\d{1,2})?$/.test(text)) return null
  const [wholeRaw, fracRaw = ''] = text.split('.')
  const whole = Number(wholeRaw)
  const frac = Number((fracRaw + '00').slice(0, 2))
  const cents = whole * 100 + frac
  if (!Number.isSafeInteger(cents) || cents > COST_LIMIT_INPUT_MAX_CENTS) return null
  return cents
}

/** 费用上限输入的折算上限：10000 元（100 万分），防手滑输入超长数值 */
export const COST_LIMIT_INPUT_MAX_CENTS = 1_000_000
/** 费用上限输入框的 max 属性（单位元；number 输入的 maxlength 无效） */
export const COST_LIMIT_INPUT_MAX_YUAN = COST_LIMIT_INPUT_MAX_CENTS / 100

/**
 * 表单 → 创建请求体。context 去空白、为空就不带；时限与缺省相同时也带上
 * （显式等于显式，后端缺省口径变化不受影响）；非整数时限在校验层已拦，
 * 这里兜底转不成整数时按缺省处理。费用上限（元）折成「分」携带，不设不带字段。
 */
export function buildCreateBody(form: AgentTaskFormState): {
  agentId: string
  goal: string
  context?: string
  timeLimitMinutes?: number
  costLimit?: number
} {
  const context = form.context.trim()
  const parsedLimit = Number(form.timeLimit)
  const timeLimitMinutes = Number.isInteger(parsedLimit) ? parsedLimit : TIME_LIMIT_DEFAULT
  const costLimitCents = parseYuanToCents(form.costLimit)
  return {
    agentId: form.agentId,
    goal: form.goal.trim(),
    ...(context ? { context } : {}),
    timeLimitMinutes,
    ...(costLimitCents !== null && costLimitCents > 0 ? { costLimit: costLimitCents } : {}),
  }
}

// ---- 恢复表单（放宽上限只在 paused(limit) 时出现） ----

export const RESUME_MAX_ROUNDS_MIN = 1
export const RESUME_MAX_ROUNDS_MAX = 100

/** 放宽轮数上限的建议增量：预填值要能直接通过「大于已用轮数」的校验 */
export const RESUME_MAX_ROUNDS_SUGGESTION_STEP = 5

/**
 * 恢复对话框预填的轮数上限建议值：min(100, max(当前上限, 已用轮数) + 5)。
 * 当前上限缺失（服务端按配置兜底）按已用轮数起算。撞上限暂停的任务
 * （已用轮数 == 旧上限）如果原样预填旧上限，用户不改就必然触发
 * 「必须大于已用轮数」的校验——预填值必须一打开就能直接提交。
 */
export function suggestResumeMaxRounds(maxRounds: number | null, roundsUsed: number): number {
  const base = Math.max(maxRounds ?? 0, roundsUsed)
  const suggested = base + RESUME_MAX_ROUNDS_SUGGESTION_STEP
  return Math.min(RESUME_MAX_ROUNDS_MAX, Math.max(RESUME_MAX_ROUNDS_MIN, suggested))
}

export interface AgentTaskResumeFormState {
  guidance: string
  /** 放宽后的轮数上限，输入框原始字符串；空串表示沿用任务原约束 */
  maxRounds: string
  /** 放宽后的费用上限，输入框原始字符串（单位「元」）；空串表示沿用任务原约束 */
  costLimit: string
}

export function emptyResumeForm(): AgentTaskResumeFormState {
  return { guidance: '', maxRounds: '', costLimit: '' }
}

/**
 * 恢复表单校验（上限输入只在 paused(limit) 展示，但校验不区分来源——
 * 传进来的字段一律查）。roundsUsed 是任务已用轮数：放宽后的轮数上限必须
 * 大于它，否则任务会立刻再次撞上限。返回文案键；null 表示通过。
 */
export function validateResumeForm(
  form: AgentTaskResumeFormState,
  roundsUsed = 0,
): string | null {
  if (form.maxRounds.trim() !== '') {
    const rounds = Number(form.maxRounds)
    if (
      !Number.isInteger(rounds) ||
      rounds < RESUME_MAX_ROUNDS_MIN ||
      rounds > RESUME_MAX_ROUNDS_MAX
    ) {
      return 'agentTasks.detail.resumeMaxRoundsInvalid'
    }
    if (rounds <= roundsUsed) {
      return 'agentTasks.detail.resumeMaxRoundsBelowUsed'
    }
  }
  if (form.costLimit.trim() !== '' && parseYuanToCents(form.costLimit) === null) {
    return 'agentTasks.detail.resumeCostLimitInvalid'
  }
  return null
}

/**
 * 恢复表单 → 恢复请求入参：留空的字段不带（服务端沿用任务原约束），
 * 费用上限「元」折「分」。填 0 也发送（cost_limit: 0 = 服务端口径的
 * 不限制）——「留空沿用原约束」与「显式放开上限」是两回事，不能静默
 * 丢弃用户明确填的 0。guidance 去空白、为空不带。
 */
export function buildResumeInput(form: AgentTaskResumeFormState): {
  guidance?: string
  maxRounds?: number
  costLimit?: number
} {
  const guidance = form.guidance.trim()
  const rounds = Number(form.maxRounds)
  const costLimitFilled = form.costLimit.trim() !== ''
  const costLimitCents = parseYuanToCents(form.costLimit)
  return {
    ...(guidance ? { guidance } : {}),
    ...(form.maxRounds.trim() !== '' && Number.isInteger(rounds) ? { maxRounds: rounds } : {}),
    ...(costLimitFilled && costLimitCents !== null ? { costLimit: costLimitCents } : {}),
  }
}

// ---- 可派发的智能体 ----

export interface DispatchableAgent {
  id: string
  name: string
  isBuiltin?: boolean
  allowSubagent?: boolean
}

/** 只列本人自建且允许派发的智能体（内置智能体后端按 422/14101 拒绝） */
export function dispatchableAgents<T extends DispatchableAgent>(agents: readonly T[]): T[] {
  return agents.filter((agent) => !agent.isBuiltin && agent.allowSubagent === true)
}
