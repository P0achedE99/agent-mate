/**
 * 用量统计接口（usage 组，J1）。
 *
 * 契约：GET /usage/summary，按日期区间（start_date / end_date，含端点）取总量
 * 与「按渠道」「按业务类型」「按天」「按模型」四个分组；按天分桶固定按 UTC+8
 * 日历日。费用是十进制字符串（单位：元），原样透传不做浮点换算，展示层才格式化。
 */
import { apiGet } from './client'
import type { components } from './schema'

type UsageSummaryDto = components['schemas']['UsageSummary']
type UsageBusinessType = components['schemas']['UsageBusinessType']

export type { UsageBusinessType }

/** 按业务类型的用量明细；语音类业务不计 token 时 tokens 为 null */
export interface UsageBusinessTypeEntry {
  businessType: UsageBusinessType
  calls: number
  tokens: number | null
  cost: string
}

/** 按服务渠道的用量明细；渠道只承载不计 token 的业务时 tokens 为 null */
export interface UsageProviderEntry {
  providerId: string
  providerName: string
  calls: number
  tokens: number | null
  cost: string
}

/** 按日的用量（UTC+8 日历日分桶）；区间内没有用量的日子也返回并补零 */
export interface UsageDayEntry {
  date: string
  calls: number
  tokens: number | null
  cost: string
}

/** 按模型的用量明细；model 为空串表示该组用量没有模型（语音识别、搜索等） */
export interface UsageModelEntry {
  model: string
  businessType: UsageBusinessType
  calls: number
  tokens: number | null
  cost: string
}

export interface UsageSummary {
  startDate: string
  endDate: string
  totalInputTokens: number
  totalOutputTokens: number
  /** 费用总计（元，十进制字符串） */
  totalCost: string
  /** 已计费的调用次数（对账回填与调用方自报） */
  billedCalls: number
  /** 还没有实际金额的调用次数；渠道不支持对账时不会减少 */
  unbilledCalls: number
  byBusinessType: UsageBusinessTypeEntry[]
  byProvider: UsageProviderEntry[]
  byDay: UsageDayEntry[]
  byModel: UsageModelEntry[]
}

export interface UsageSummaryQuery {
  /** 起始日期（含），YYYY-MM-DD；缺省为本月 1 日 */
  startDate?: string
  /** 结束日期（含），YYYY-MM-DD；缺省为今天 */
  endDate?: string
}

function mapSummary(dto: UsageSummaryDto): UsageSummary {
  return {
    startDate: dto.start_date,
    endDate: dto.end_date,
    totalInputTokens: dto.total_input_tokens,
    totalOutputTokens: dto.total_output_tokens,
    totalCost: dto.total_cost,
    billedCalls: dto.billed_calls ?? 0,
    unbilledCalls: dto.unbilled_calls ?? 0,
    byBusinessType: (dto.by_business_type ?? []).map((entry) => ({
      businessType: entry.business_type,
      calls: entry.calls,
      tokens: entry.tokens ?? null,
      cost: entry.cost,
    })),
    byProvider: (dto.by_provider ?? []).map((entry) => ({
      providerId: entry.provider_id,
      providerName: entry.provider_name,
      calls: entry.calls,
      tokens: entry.tokens ?? null,
      cost: entry.cost,
    })),
    byDay: (dto.by_day ?? []).map((entry) => ({
      date: entry.date,
      calls: entry.calls,
      tokens: entry.tokens ?? null,
      cost: entry.cost,
    })),
    byModel: (dto.by_model ?? []).map((entry) => ({
      model: entry.model,
      businessType: entry.business_type,
      calls: entry.calls,
      tokens: entry.tokens ?? null,
      cost: entry.cost,
    })),
  }
}

/** 当前用户的用量汇总 */
export async function apiGetUsageSummary(query: UsageSummaryQuery = {}): Promise<UsageSummary> {
  const params = new URLSearchParams()
  if (query.startDate) params.set('start_date', query.startDate)
  if (query.endDate) params.set('end_date', query.endDate)
  const qs = params.toString()
  return mapSummary(await apiGet<UsageSummaryDto>(`/usage/summary${qs ? `?${qs}` : ''}`))
}

// ---- 使用画像（GET /usage/profile） ----

/** 使用画像的合计 */
export interface UsageProfileTotals {
  /** 用户发出的消息数 */
  userMessages: number
  /** 助手回复的消息数（含系统插入的主动消息） */
  assistantMessages: number
  /** 涉及的会话数（去重；归档会话照常计入） */
  conversations: number
  /** 主动消息数（系统插入的提醒 / 自动化 / 任务汇报等） */
  proactiveMessages: number
  /** 工具调用次数 */
  toolCalls: number
}

/** 热力图的一天；区间内没有消息的日子也返回并补零 */
export interface UsageProfileDay {
  date: string
  count: number
}

/** 一个小时桶（0-23 点，UTC+8）的消息数 */
export interface UsageProfileHour {
  hour: number
  count: number
}

/** 一周分布的一天：1=周一 … 7=周日 */
export interface UsageProfileWeekday {
  weekday: number
  count: number
}

/** 常用智能体榜单的一行（按消息数降序） */
export interface UsageProfileAgent {
  id: string
  name: string
  isBuiltin: boolean
  messages: number
  conversations: number
}

export interface UsageProfile {
  range: { startDate: string; endDate: string }
  totals: UsageProfileTotals
  heatmap: UsageProfileDay[]
  byHour: UsageProfileHour[]
  byWeekday: UsageProfileWeekday[]
  topAgents: UsageProfileAgent[]
  /** 当前连续活跃天数（截止今天或昨天）与区间内最长连续活跃天数 */
  streak: { current: number; longest: number }
  /** 区间内消息最多的一天；区间内没有任何消息时为 null */
  busiestDay: { date: string; count: number } | null
}

/** 使用画像的时间跨度：只接受 7 / 30 / 90，缺省 30 */
export type UsageProfileDays = 7 | 30 | 90

/** 当前用户的使用画像 */
export async function apiGetUsageProfile(days: UsageProfileDays = 30): Promise<UsageProfile> {
  const dto = await apiGet<components['schemas']['UsageProfile']>(`/usage/profile?days=${days}`)
  return {
    range: { startDate: dto.range.start_date, endDate: dto.range.end_date },
    totals: {
      userMessages: dto.totals.user_messages,
      assistantMessages: dto.totals.assistant_messages,
      conversations: dto.totals.conversations,
      proactiveMessages: dto.totals.proactive_messages,
      toolCalls: dto.totals.tool_calls,
    },
    heatmap: (dto.heatmap ?? []).map((entry) => ({ date: entry.date, count: entry.count })),
    byHour: (dto.by_hour ?? []).map((entry) => ({ hour: entry.hour, count: entry.count })),
    byWeekday: (dto.by_weekday ?? []).map((entry) => ({ weekday: entry.weekday, count: entry.count })),
    topAgents: (dto.top_agents ?? []).map((entry) => ({
      id: entry.id,
      name: entry.name,
      isBuiltin: entry.is_builtin,
      messages: entry.messages,
      conversations: entry.conversations,
    })),
    streak: { current: dto.streak.current, longest: dto.streak.longest },
    busiestDay: dto.busiest_day ? { date: dto.busiest_day.date, count: dto.busiest_day.count } : null,
  }
}

// ---- 会话费用摘要 + 渠道对账状态（usage-billing 组） ----

/** 一个会话的费用汇总：本地用量实时聚合，对账金额由中转站回填 */
export interface ConversationUsageSummary {
  inputTokens: number
  outputTokens: number
  /** 费用合计（元，十进制字符串）；还没有任何一条对上实际金额时为 null（不要按 0 展示） */
  cost: string | null
  /** 已计费的调用次数（含对账回填与调用方自报） */
  billedCalls: number
  /** 还没有对上实际金额的调用次数；渠道不支持对账时不会减少 */
  unbilledCalls: number
}

/** 会话的费用汇总（实时聚合本地用量）；费用为十进制字符串原样透传 */
export async function apiGetConversationUsageSummary(
  conversationId: string,
): Promise<ConversationUsageSummary> {
  const dto = await apiGet<components['schemas']['ConversationUsageSummary']>(
    `/usage/conversations/${encodeURIComponent(conversationId)}/summary`,
  )
  return {
    inputTokens: dto.input_tokens,
    outputTokens: dto.output_tokens,
    cost: dto.cost ?? null,
    billedCalls: dto.billed_calls,
    unbilledCalls: dto.unbilled_calls,
  }
}

/** 一个服务渠道的对账状态（中转站消耗日志探测结果） */
export interface UsageBillingProviderStatus {
  providerId: string
  providerName: string
  /** null = 还没探测过（该渠道最近没有用量）；false = 渠道不支持；true = 支持 */
  supported: boolean | null
  /** 对账金额的币种（如 CNY）；未探测或不支持时为 null */
  currency: string | null
  /** 最近一次成功对账时间；从未对账为 null */
  lastSyncedAt: string | null
  /** 最近 24 小时内还没有对上实际金额的调用次数 */
  pendingCalls: number
}

/** 当前用户的渠道对账状态清单（全部渠道各一条，按渠道创建时间倒序） */
export async function apiGetUsageBillingStatus(): Promise<UsageBillingProviderStatus[]> {
  const dto = await apiGet<components['schemas']['UsageBillingStatusData']>('/usage/billing/status')
  return (dto.providers ?? []).map((entry) => ({
    providerId: entry.provider_id,
    providerName: entry.provider_name,
    supported: entry.supported ?? null,
    currency: entry.currency ?? null,
    lastSyncedAt: entry.last_synced_at ?? null,
    pendingCalls: entry.pending_calls,
  }))
}
