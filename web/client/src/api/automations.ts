/**
 * 自动化接口（automation 组，H1–H4）。
 *
 * 传输对象转成驼峰客户端模型；触发令牌明文只在创建（或改为 webhook 触发器）
 * 的响应里出现一次（AutomationMutationResponse.webhook_token），之后只能
 * 轮换。webhook 动作的 secret 只写不读：读取只返回是否已设置（secret_set）
 * 与掩码（secret_masked），修改时省略表示保留原密钥。运行记录的
 * action_results 是执行方回填的不透明 JSON，按契约形状宽松映射（形状不对
 * 的条目丢弃，不让一条脏数据打断列表渲染）。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'

type AutomationDto = components['schemas']['Automation']
type AutomationRunDto = components['schemas']['AutomationRun']
type AutomationActionDto = components['schemas']['AutomationAction']

export type AutomationTriggerType = components['schemas']['AutomationTriggerType']
export type AutomationActionType = components['schemas']['AutomationActionType']
export type AutomationRunStatus = components['schemas']['AutomationRunStatus']
export type AutomationRunTriggerType = components['schemas']['AutomationRunTriggerType']

/** 触发器（读取）；schedule 带 cron，once 带 run_at，webhook 无额外字段 */
export interface AutomationTrigger {
  type: AutomationTriggerType
  cron: string | null
  /** 只对 once 触发器出现：唯一一次运行的时间；到点触发后 next_run_at 清空并停用 */
  runAt: string | null
}

/** 动作（读取）；webhook 动作的 secret 只回是否已设置与掩码 */
export interface AutomationAction {
  type: AutomationActionType
  titleTemplate: string | null
  url: string | null
  /** 只对 webhook 出现：是否已设置密钥 */
  secretSet?: boolean
  /** 只对 webhook 出现：密钥掩码（如 ab****yz），仅展示用 */
  secretMasked?: string | null
}

export interface AutomationItem {
  id: string
  name: string
  description: string
  enabled: boolean
  agentId: string
  prompt: string
  trigger: AutomationTrigger
  actions: AutomationAction[]
  /** 是否已配置入站触发令牌（webhook 触发器）；明文只在创建/轮换响应出现一次 */
  webhookTokenSet: boolean
  /** 是否把每次运行的结果送回 conversation_id 指向的会话 */
  deliverToConversation: boolean
  /** 结果送回的会话 ID；只在对话里创建时由服务端记录，不经接口修改 */
  conversationId: string | null
  /** 下次定时运行时间；webhook 触发器为 null，once 触发器跑完一次后清空 */
  nextRunAt: string | null
  /** 最近一次运行开始时间；从未运行为 null */
  lastRunAt: string | null
  createdAt: string
  updatedAt: string
}

/** 触发器输入；schedule 必须带 cron，once 必须带 run_at（晚于当前且 ≤ 365 天），webhook 都不接受 */
export type AutomationTriggerInput =
  | { type: 'schedule'; cron: string }
  | { type: 'once'; runAt: string }
  | { type: 'webhook' }

/** 动作输入；secret 省略表示保留原密钥（修改时），明文绝不出现在读取里 */
export interface AutomationActionInput {
  type: AutomationActionType
  titleTemplate?: string | null
  url?: string | null
  secret?: string
}

export interface AutomationCreateInput {
  name: string
  description?: string
  enabled?: boolean
  agentId: string
  prompt: string
  trigger: AutomationTriggerInput
  actions?: AutomationActionInput[]
}

/** 至少提供一个字段（enabled 不在这里，走 toggle） */
export interface AutomationUpdateInput {
  name?: string
  description?: string
  /** 是否把运行结果送回 conversation_id 指向的会话；conversation_id 本身不可改 */
  deliverToConversation?: boolean
  agentId?: string
  prompt?: string
  trigger?: AutomationTriggerInput
  actions?: AutomationActionInput[]
}

/** 创建/修改的返回：automation 里可能带一次性 webhook_token */
export interface AutomationMutationResult {
  automation: AutomationItem
  /** 触发令牌明文；仅本次操作新生成令牌时出现，服务端只存哈希 */
  webhookToken: string | null
}

/** 动作执行结果（执行方回填，形状宽松映射） */
export interface AutomationActionResult {
  type: string
  ok: boolean
  error: string | null
  statusCode: number | null
}

export interface AutomationRunRecord {
  id: string
  automationId: string
  status: AutomationRunStatus
  triggerType: AutomationRunTriggerType
  /** 开始执行时间；排队中为 null */
  startedAt: string | null
  finishedAt: string | null
  /** 耗时毫秒；未结束为 null */
  durationMs: number | null
  /** 运行输出（截到 64 KiB）；未运行为 null */
  output: string | null
  /** 失败的中文原因；成功为 null */
  errorMessage: string | null
  /** token 用量（不透明 JSON）；未回填为 null */
  usage: unknown
  /** 运行产生的会话 ID；无会话为 null */
  conversationId: string | null
  actionResults: AutomationActionResult[] | null
  createdAt: string
}

/** 自然语言起草的草稿（不落库）；cron / run_at 解析不出为 null，webhook 动作不带 url/secret */
export interface AutomationDraft {
  name: string
  trigger: { type: AutomationTriggerType; cron: string | null; runAt: string | null }
  prompt: string
  actions: { type: AutomationActionType; titleTemplate: string | null }[]
}

/** SSE 事件 automation.completed 的数据（驼峰化；summary 失败时为 null） */
export interface AutomationCompletedEvent {
  automationId: string
  runId: string
  status: 'done' | 'failed'
  summary: string | null
}

function mapAction(dto: AutomationActionDto): AutomationAction {
  return {
    type: dto.type,
    titleTemplate: dto.title_template ?? null,
    url: dto.url ?? null,
    ...(dto.type === 'webhook'
      ? { secretSet: dto.secret_set ?? false, secretMasked: dto.secret_masked ?? null }
      : {}),
  }
}

function mapAutomation(dto: AutomationDto): AutomationItem {
  return {
    id: dto.id,
    name: dto.name,
    description: dto.description ?? '',
    enabled: dto.enabled,
    agentId: dto.agent_id,
    prompt: dto.prompt,
    trigger: { type: dto.trigger.type, cron: dto.trigger.cron ?? null, runAt: dto.trigger.run_at ?? null },
    actions: (dto.actions ?? []).map(mapAction),
    webhookTokenSet: dto.webhook_token_set,
    deliverToConversation: dto.deliver_to_conversation ?? false,
    conversationId: dto.conversation_id ?? null,
    nextRunAt: dto.next_run_at ?? null,
    lastRunAt: dto.last_run_at ?? null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

/** action_results 是不透明 JSON：只认「带字符串 type」的对象条目，其余丢弃 */
function mapActionResults(raw: unknown): AutomationActionResult[] | null {
  if (!Array.isArray(raw)) return null
  const results: AutomationActionResult[] = []
  for (const entry of raw) {
    if (!entry || typeof entry !== 'object' || typeof (entry as { type?: unknown }).type !== 'string') {
      continue
    }
    const item = entry as Record<string, unknown>
    results.push({
      type: String(item.type),
      ok: item.ok === true,
      error: typeof item.error === 'string' ? item.error : null,
      statusCode: typeof item.status_code === 'number' ? item.status_code : null,
    })
  }
  return results
}

function mapRun(dto: AutomationRunDto): AutomationRunRecord {
  return {
    id: dto.id,
    automationId: dto.automation_id,
    status: dto.status,
    triggerType: dto.trigger_type,
    startedAt: dto.started_at ?? null,
    finishedAt: dto.finished_at ?? null,
    durationMs: dto.duration_ms ?? null,
    output: dto.output ?? null,
    errorMessage: dto.error_message ?? null,
    usage: dto.usage ?? null,
    conversationId: dto.conversation_id ?? null,
    actionResults: mapActionResults(dto.action_results),
    createdAt: dto.created_at,
  }
}

function actionsToDto(actions: AutomationActionInput[] | undefined): unknown {
  if (actions === undefined) return undefined
  return actions.map((action) => ({
    type: action.type,
    ...(action.titleTemplate !== undefined ? { title_template: action.titleTemplate } : {}),
    ...(action.url !== undefined ? { url: action.url } : {}),
    ...(action.secret !== undefined ? { secret: action.secret } : {}),
  }))
}

/** 触发器输入 → 传输对象：once 的 runAt 转成线上的 run_at，其余原样 */
function triggerToDto(trigger: AutomationTriggerInput): unknown {
  if (trigger.type === 'once') return { type: trigger.type, run_at: trigger.runAt }
  return trigger
}

function pageParams(query: PageQuery): string {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function apiListAutomations(query: PageQuery = {}): Promise<Paged<AutomationItem>> {
  const data = await apiGet<{
    list: AutomationDto[]
    total: number
    page: number
    page_size: number
  }>(`/automations${pageParams(query)}`)
  return {
    list: data.list.map(mapAutomation),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetAutomation(id: string): Promise<AutomationItem> {
  return mapAutomation(await apiGet<AutomationDto>(`/automations/${id}`))
}

export async function apiCreateAutomation(input: AutomationCreateInput): Promise<AutomationMutationResult> {
  const body: Record<string, unknown> = {
    name: input.name,
    agent_id: input.agentId,
    prompt: input.prompt,
    trigger: triggerToDto(input.trigger),
  }
  if (input.description !== undefined) body.description = input.description
  if (input.enabled !== undefined) body.enabled = input.enabled
  const actions = actionsToDto(input.actions)
  if (actions !== undefined) body.actions = actions
  const data = await apiPost<AutomationDto & { webhook_token?: string }>('/automations', body)
  return { automation: mapAutomation(data), webhookToken: data.webhook_token ?? null }
}

export async function apiUpdateAutomation(
  id: string,
  patch: AutomationUpdateInput,
): Promise<AutomationMutationResult> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.description !== undefined) body.description = patch.description
  if (patch.deliverToConversation !== undefined) body.deliver_to_conversation = patch.deliverToConversation
  if (patch.agentId !== undefined) body.agent_id = patch.agentId
  if (patch.prompt !== undefined) body.prompt = patch.prompt
  if (patch.trigger !== undefined) body.trigger = triggerToDto(patch.trigger)
  const actions = actionsToDto(patch.actions)
  if (actions !== undefined) body.actions = actions
  const data = await apiPatch<AutomationDto & { webhook_token?: string }>(`/automations/${id}`, body)
  return { automation: mapAutomation(data), webhookToken: data.webhook_token ?? null }
}

/** 删除自动化，同时级联删除全部运行记录（不可恢复），204 无响应体 */
export async function apiDeleteAutomation(id: string): Promise<void> {
  await apiDelete(`/automations/${id}`)
}

/** 启用/停用；重新启用定时自动化时过期的 next_run_at 由服务端重算 */
export async function apiToggleAutomation(id: string, enabled: boolean): Promise<AutomationItem> {
  return mapAutomation(await apiPost<AutomationDto>(`/automations/${id}/toggle`, { enabled }))
}

/** 手动运行：202 返回 queued 运行记录；已有在途运行 409/13805 */
export async function apiRunAutomation(id: string): Promise<AutomationRunRecord> {
  return mapRun(await apiPost<AutomationRunDto>(`/automations/${id}/run`))
}

export async function apiListAutomationRuns(
  id: string,
  query: PageQuery = {},
): Promise<Paged<AutomationRunRecord>> {
  const data = await apiGet<{
    list: AutomationRunDto[]
    total: number
    page: number
    page_size: number
  }>(`/automations/${id}/runs${pageParams(query)}`)
  return {
    list: data.list.map(mapRun),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

/** 轮换 webhook 触发令牌：旧令牌立即失效，新明文只出现这一次 */
export async function apiRotateAutomationWebhookToken(id: string): Promise<string> {
  const data = await apiPost<{ webhook_token: string }>(`/automations/${id}/webhook-token/rotate`)
  return data.webhook_token
}

/** 自然语言起草（不落库）；失败 503/13808 时说明「暂时无法解析」 */
export async function apiParseAutomation(text: string): Promise<AutomationDraft> {
  const data = await apiPost<components['schemas']['AutomationDraft']>('/automations/parse', { text })
  return {
    name: data.name ?? '',
    trigger: {
      type: data.trigger.type,
      cron: data.trigger.cron ?? null,
      runAt: data.trigger.run_at ?? null,
    },
    prompt: data.prompt ?? '',
    actions: (data.actions ?? []).map((action) => ({
      type: action.type,
      titleTemplate: action.title_template ?? null,
    })),
  }
}
