/**
 * 自主任务接口（agent-task 组，T3）：用户直接下达一个目标 → 建任务入队，
 * Worker 异步执行并回填结果、用量与耗时。执行是异步的：创建返回 201 与
 * queued 任务，状态经列表 / 详情与同步事件 agent_task.progress 获取。
 *
 * - 「进行中」页签对应 queued + running 两个状态，契约的 status 过滤一次只
 *   收一个值，这里并发展开成每个状态一页再按创建时间倒序合并（分页口径：
 *   每个状态各自翻页，total 取两侧之和）。
 * - 暂停 / 恢复的请求体可省略，或带一句 guidance（≤ 2000 字）追加为用户
 *   指示；取消的请求体可省略。运行中任务的暂停只是「请求暂停」标记，执行
 *   侧在轮间收口成 paused，界面据此提示「将在本轮结束后暂停」。恢复（resume）
 *   还可放宽轮数上限（max_rounds）与费用上限（cost_limit，单位「分」），
 *   这两个字段只在恢复时生效；不传就不带字段，交由服务端沿用原约束。
 *
 * 业务码：14100 参数不合法（422）/ 14101 该智能体不允许派发——不存在、
 * 内置智能体或 allow_subagent=false（422）/ 14102 同时「排队 + 运行中」
 * 的任务数已达上限（429，每用户 3 个）/ 14104 当前状态不允许该操作（409）/
 * 14105 已达每日新建上限（429，每用户每天 100 个）。错误信息后端直接给出
 * 可展示的中文，走统一信封由 client 翻译成 ApiError。
 */
import { apiDelete, apiGet, apiPost } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'

type AgentTaskDto = components['schemas']['AgentTask']
type AgentTaskDetailDto = components['schemas']['AgentTaskDetail']
type AgentTaskStepDto = components['schemas']['AgentTaskStep']
type AgentTaskUsageDto = NonNullable<AgentTaskDto['usage']>

export type AgentTaskStatus = AgentTaskDto['status']
export type AgentTaskPauseReason = NonNullable<AgentTaskDto['pause_reason']>
export type AgentTaskStepType = AgentTaskStepDto['type']
export type AgentTaskStepStatus = AgentTaskStepDto['status']
export type AgentTaskReportStatus = AgentTaskDto['report_status']

/** 全部合法状态（同步事件 agent_task.progress 的载荷校验也用它） */
export const AGENT_TASK_STATUSES: readonly AgentTaskStatus[] = [
  'queued',
  'running',
  'paused',
  'completed',
  'failed',
  'cancelled',
  'timeout',
]

export function isAgentTaskStatus(value: unknown): value is AgentTaskStatus {
  return typeof value === 'string' && (AGENT_TASK_STATUSES as readonly string[]).includes(value)
}

const AGENT_TASK_STEP_TYPES: readonly AgentTaskStepType[] = ['think', 'tool', 'message']
const AGENT_TASK_STEP_STATUSES: readonly AgentTaskStepStatus[] = ['running', 'done', 'failed', 'skipped']

export function isAgentTaskStepType(value: unknown): value is AgentTaskStepType {
  return typeof value === 'string' && (AGENT_TASK_STEP_TYPES as readonly string[]).includes(value)
}

export function isAgentTaskStepStatus(value: unknown): value is AgentTaskStepStatus {
  return typeof value === 'string' && (AGENT_TASK_STEP_STATUSES as readonly string[]).includes(value)
}

export interface AgentTaskUsage {
  inputTokens: number
  outputTokens: number
  /** 费用（元，十进制字符串）；无法计费为 null */
  cost: string | null
}

export interface AgentTaskStepItem {
  index: number
  /**
   * 步骤类型；详情 / 步骤接口必带。agent_task.progress 事件的步骤
   * （契约 TaskStep）type 可省略——缺失或非法时为 undefined，消费方
   * 自行给展示兜底，不作为丢弃步骤的理由
   */
  type?: AgentTaskStepType
  title: string
  inputSummary: string | null
  outputSummary: string | null
  status: AgentTaskStepStatus
  durationMs: number | null
  /**
   * 步骤落库时间；详情 / 步骤接口必带。契约 TaskStep 没有该字段，
   * 事件映射后为 undefined（载荷带了就透传），消费方不得依赖
   */
  createdAt?: string
}

export interface AgentTaskItem {
  id: string
  /** 关联会话 ID（完成后向该会话汇报）；直接下达未指定会话时为 null */
  conversationId: string | null
  agentId: string
  goal: string
  context: string | null
  /** 时长上限（分钟）；constraints 未给时为 null（服务端缺省 90） */
  timeLimitMinutes: number | null
  /** 轮数上限；constraints 未给时为 null（服务端按配置兜底） */
  maxRounds: number | null
  /** 费用上限（单位「分」）；constraints 未给时为 null。按已对账的累计费用判定，对账有延迟 */
  costLimit: number | null
  status: AgentTaskStatus
  pauseReason: AgentTaskPauseReason | null
  /** 用户指示（暂停 / 恢复时追加，多条换行分隔）；没有为 null */
  guidance: string | null
  /** 已使用的工具调用轮数（跨多次暂停 / 恢复累计） */
  roundsUsed: number
  /** 已落库的步骤总数（只读；实时步骤经 agent_task.progress 事件与步骤接口获取） */
  stepsTotal: number
  /** 执行耗时毫秒；未结束为 null */
  durationMs: number | null
  usage: AgentTaskUsage | null
  /** 按用量汇总的费用（单位「分」）；无法计费或未回填为 null */
  costAmount: number | null
  /** 执行结果（子 agent 的最终回答）；未完成为 null */
  result: string | null
  /** 失败 / 取消的中文原因；成功为 null */
  errorMessage: string | null
  reportStatus: AgentTaskReportStatus
  /** 派发任务的消息 ID（主 agent 派发时挂载）；用户直接下达为 null */
  dispatchMessageId: string | null
  /** 汇报消息 ID（终态汇报发出后回填）；未汇报为 null */
  reportMessageId: string | null
  startedAt: string | null
  finishedAt: string | null
  createdAt: string
  updatedAt: string
}

export interface AgentTaskDetailItem extends AgentTaskItem {
  /** 全部步骤，按步骤序号升序 */
  steps: AgentTaskStepItem[]
}

export interface AgentTaskListQuery extends PageQuery {
  /** 按状态过滤；省略时不过滤 */
  status?: AgentTaskStatus
  /** 按会话 ID 过滤 */
  conversationId?: string
}

/** 新建入参；timeLimitMinutes 省略时服务端缺省 90（1–480） */
export interface AgentTaskCreateInput {
  agentId: string
  goal: string
  context?: string
  /** 关联会话 ID（可选；提供时任务完成后向该会话汇报） */
  conversationId?: string
  timeLimitMinutes?: number
  /** 费用上限（单位「分」，可选）；按已对账的累计费用判定，对账有延迟 */
  costLimit?: number
}

/** 暂停 / 恢复入参：guidance 追加一句用户指示；max_rounds / cost_limit 仅恢复生效 */
export interface AgentTaskActionInput {
  guidance?: string
  /** 恢复时放宽轮数上限（1–100，覆盖任务约束）；暂停请求携带不生效 */
  maxRounds?: number
  /** 恢复时放宽费用上限（单位「分」，覆盖任务约束）；暂停请求携带不生效 */
  costLimit?: number
}

function mapUsage(dto: AgentTaskUsageDto): AgentTaskUsage {
  return {
    inputTokens: dto.input_tokens ?? 0,
    outputTokens: dto.output_tokens ?? 0,
    cost: dto.cost ?? null,
  }
}

function mapStep(dto: AgentTaskStepDto): AgentTaskStepItem {
  return {
    index: dto.index,
    type: dto.type,
    title: dto.title,
    inputSummary: dto.input_summary ?? null,
    outputSummary: dto.output_summary ?? null,
    status: dto.status,
    durationMs: dto.duration_ms ?? null,
    createdAt: dto.created_at,
  }
}

export function mapAgentTask(dto: AgentTaskDto): AgentTaskItem {
  return {
    id: dto.id,
    conversationId: dto.conversation_id ?? null,
    agentId: dto.agent_id,
    goal: dto.goal,
    context: dto.context ?? null,
    timeLimitMinutes: dto.constraints?.time_limit_minutes ?? null,
    maxRounds: dto.constraints?.max_rounds ?? null,
    costLimit: dto.constraints?.cost_limit ?? null,
    status: dto.status,
    pauseReason: dto.pause_reason ?? null,
    guidance: dto.guidance ?? null,
    roundsUsed: dto.rounds_used,
    stepsTotal: dto.steps_total ?? 0,
    durationMs: dto.duration_ms ?? null,
    usage: dto.usage ? mapUsage(dto.usage) : null,
    costAmount: dto.cost_amount ?? null,
    result: dto.result ?? null,
    errorMessage: dto.error_message ?? null,
    reportStatus: dto.report_status,
    dispatchMessageId: dto.dispatch_message_id ?? null,
    reportMessageId: dto.report_message_id ?? null,
    startedAt: dto.started_at ?? null,
    finishedAt: dto.finished_at ?? null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export function mapAgentTaskDetail(dto: AgentTaskDetailDto): AgentTaskDetailItem {
  return {
    ...mapAgentTask(dto),
    steps: Array.isArray(dto.steps) ? dto.steps.map(mapStep) : [],
  }
}

function buildListQuery(query: AgentTaskListQuery): string {
  const params = new URLSearchParams()
  if (query.status) params.set('status', query.status)
  if (query.conversationId) params.set('conversation_id', query.conversationId)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function apiListAgentTasks(query: AgentTaskListQuery = {}): Promise<Paged<AgentTaskItem>> {
  const data = await apiGet<{
    list: AgentTaskDto[]
    total: number
    page: number
    page_size: number
  }>(`/agent-tasks${buildListQuery(query)}`)
  return {
    list: (Array.isArray(data.list) ? data.list : []).map(mapAgentTask),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export interface AgentTaskListPage {
  list: AgentTaskItem[]
  /** 两侧状态分页的 total 之和 */
  total: number
  /** 本页请求的页码（两侧状态按同一页码翻页） */
  page: number
}

/**
 * 「进行中」页签（queued + running）专用的多状态列表：每个状态各自取同一
 * 页，按创建时间倒序合并。分页窗口按状态对齐，同一逻辑页两侧的填充进度
 * 可能不同步，total 取和仅供「共 N 个」展示；排序口径与服务端一致
 * （created_at 倒序，同刻按 id 兜底保持稳定）。
 */
export async function apiListAgentTasksByStatuses(
  statuses: AgentTaskStatus[],
  query: PageQuery = {},
): Promise<AgentTaskListPage> {
  const pages = await Promise.all(statuses.map((status) => apiListAgentTasks({ ...query, status })))
  const list = pages
    .flatMap((page) => page.list)
    .sort((a, b) => {
      const at = new Date(a.createdAt).getTime()
      const bt = new Date(b.createdAt).getTime()
      if (at !== bt) return bt - at
      return a.id < b.id ? 1 : a.id > b.id ? -1 : 0
    })
  return { list, total: pages.reduce((sum, page) => sum + page.total, 0), page: query.page ?? 1 }
}

export async function apiGetAgentTask(taskId: string): Promise<AgentTaskDetailItem> {
  return mapAgentTaskDetail(await apiGet<AgentTaskDetailDto>(`/agent-tasks/${taskId}`))
}

/** 任务步骤分页列表（按步骤序号升序）；列表卡片取步骤进度用 */
export async function apiListAgentTaskSteps(
  taskId: string,
  query: PageQuery = {},
): Promise<Paged<AgentTaskStepItem>> {
  const params = new URLSearchParams()
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{
    list: AgentTaskStepDto[]
    total: number
    page: number
    page_size: number
  }>(`/agent-tasks/${taskId}/steps${qs ? `?${qs}` : ''}`)
  return {
    list: (Array.isArray(data.list) ? data.list : []).map(mapStep),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiCreateAgentTask(input: AgentTaskCreateInput): Promise<AgentTaskItem> {
  return mapAgentTask(
    await apiPost<AgentTaskDto>('/agent-tasks', {
      agent_id: input.agentId,
      goal: input.goal,
      ...(input.context !== undefined && input.context !== '' ? { context: input.context } : {}),
      ...(input.conversationId !== undefined ? { conversation_id: input.conversationId } : {}),
      // 约束只在用户明确给值时携带；缺省口径（时限 90 分钟）由服务端兜底
      ...((input.timeLimitMinutes !== undefined || input.costLimit !== undefined
        ? {
            constraints: {
              ...(input.timeLimitMinutes !== undefined
                ? { time_limit_minutes: input.timeLimitMinutes }
                : {}),
              ...(input.costLimit !== undefined ? { cost_limit: input.costLimit } : {}),
            },
          }
        : {}) as Pick<AgentTaskDto, 'constraints'>),
    }),
  )
}

/**
 * 暂停任务。排队中立即暂停；运行中只是「请求暂停」标记，执行侧在轮间
 * 收口成 paused。请求体可省略或带 guidance（max_rounds / cost_limit 带了
 * 也不生效，这里干脆不发）。
 */
export async function apiPauseAgentTask(
  taskId: string,
  input: AgentTaskActionInput = {},
): Promise<AgentTaskItem> {
  const body = input.guidance ? { guidance: input.guidance } : undefined
  return mapAgentTask(await apiPost<AgentTaskDto>(`/agent-tasks/${taskId}/pause`, body))
}

/**
 * 恢复暂停中的任务：guidance 追加一句指示；maxRounds / costLimit（分）
 * 只在恢复时生效——放宽对应约束后从断点续跑，用户没填的字段不发，
 * 服务端沿用任务原约束。
 */
export async function apiResumeAgentTask(
  taskId: string,
  input: AgentTaskActionInput = {},
): Promise<AgentTaskItem> {
  const body = {
    ...(input.guidance ? { guidance: input.guidance } : {}),
    ...(input.maxRounds !== undefined ? { max_rounds: input.maxRounds } : {}),
    ...(input.costLimit !== undefined ? { cost_limit: input.costLimit } : {}),
  }
  return mapAgentTask(
    await apiPost<AgentTaskDto>(`/agent-tasks/${taskId}/resume`, Object.keys(body).length ? body : undefined),
  )
}

/** 取消任务（排队中 / 运行中）；请求体可省略 */
export async function apiCancelAgentTask(taskId: string): Promise<AgentTaskItem> {
  return mapAgentTask(await apiPost<AgentTaskDto>(`/agent-tasks/${taskId}/cancel`))
}

/**
 * 删除一条**终态**任务（completed / failed / cancelled / timeout）及其全部
 * 步骤；204 无响应体。running / queued / paused 一律 409/14104（暂停中的
 * 任务还可能被恢复续跑，请先取消再删除）；不存在或不属于本人 404。
 */
export async function apiDeleteAgentTask(taskId: string): Promise<void> {
  await apiDelete(`/agent-tasks/${taskId}`)
}

/**
 * 同步事件 agent_task.progress 里 steps 的防御性映射（契约 TaskStep 形状，
 * 整页替换渲染用）。单条形状不对（旧后端 / 脏数据）就整条丢弃，不让坏数据
 * 打断渲染；steps 本身缺失或不是数组返回空列表。与契约对齐：type 可省略
 * （缺失或非法透出 undefined，不丢弃条目）；载荷带了 created_at（AgentTaskStep
 * 形状）也透传，不丢字段。
 */
export function mapAgentTaskProgressSteps(value: unknown): AgentTaskStepItem[] {
  if (!Array.isArray(value)) return []
  const out: AgentTaskStepItem[] = []
  for (const raw of value) {
    if (!raw || typeof raw !== 'object') continue
    const step = raw as Record<string, unknown>
    if (typeof step.index !== 'number' || typeof step.title !== 'string') continue
    if (!isAgentTaskStepStatus(step.status)) continue
    out.push({
      index: step.index,
      type: isAgentTaskStepType(step.type) ? step.type : undefined,
      title: step.title,
      inputSummary: typeof step.input_summary === 'string' ? step.input_summary : null,
      outputSummary: typeof step.output_summary === 'string' ? step.output_summary : null,
      status: step.status,
      durationMs: typeof step.duration_ms === 'number' ? step.duration_ms : null,
      createdAt: typeof step.created_at === 'string' ? step.created_at : undefined,
    })
  }
  return out
}
