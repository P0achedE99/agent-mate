/**
 * 熟悉度展示的纯函数层（等级 / 建议 → 文案键、说明句拼法、进度环几何）。
 *
 * 后端只给枚举 key（level、tips），文案与可操作入口都由前端翻译；说明句按
 * metrics 拼「人话」，各种数据为 0 时措辞要通顺。函数一律注入 t（同
 * toolRefs / stats profile 的做法），保持可单测。
 */
import type {
  AgentFamiliarityLevel,
  AgentFamiliarityMetrics,
  AgentFamiliarityTip,
} from '@/api/agents'

/** 最小翻译器口径：vue-i18n 的 t 兼容此签名 */
export type Translator = (key: string, params?: Record<string, unknown>) => string

/** 等级 → 文案键：初识 / 认识 / 了解 / 熟悉 / 默契 */
export const FAMILIARITY_LEVEL_KEYS: Record<AgentFamiliarityLevel, string> = {
  stranger: 'agents.familiarity.level.stranger',
  acquainted: 'agents.familiarity.level.acquainted',
  familiar_with: 'agents.familiarity.level.familiar_with',
  close: 'agents.familiarity.level.close',
  kindred: 'agents.familiarity.level.kindred',
}

export function familiarityLevelKey(level: AgentFamiliarityLevel): string {
  return FAMILIARITY_LEVEL_KEYS[level]
}

/** 建议 key → 文案键：可操作的句子，而不是干巴巴的枚举名 */
export const FAMILIARITY_TIP_KEYS: Record<AgentFamiliarityTip, string> = {
  enable_memory: 'agents.familiarity.tip.enable_memory',
  chat_more: 'agents.familiarity.tip.chat_more',
  build_profile: 'agents.familiarity.tip.build_profile',
}

export function familiarityTipKey(tip: AgentFamiliarityTip): string {
  return FAMILIARITY_TIP_KEYS[tip]
}

/**
 * 建议能链就链：完善用户画像的入口在记忆页；开启记忆的开关就在同页表单里
 * （编辑页卡片就在表单上方），多聊也只能靠用户自己去聊，这两条只展示。
 */
export function familiarityTipLink(tip: AgentFamiliarityTip): string | null {
  return tip === 'build_profile' ? '/memory' : null
}

/**
 * 进度环颜色按等级由浅到深：全部走主题主色令牌 + color-mix（同统计页热力图
 * 做法），跟随主题色与亮暗模式，不用 JS 读令牌。
 */
const LEVEL_RING_PERCENT: Record<AgentFamiliarityLevel, number> = {
  stranger: 30,
  acquainted: 50,
  familiar_with: 70,
  close: 85,
  kindred: 100,
}

export function familiarityRingColor(level: AgentFamiliarityLevel): string {
  return `color-mix(in srgb, var(--am-primary) ${LEVEL_RING_PERCENT[level]}%, transparent)`
}

/** 进度环几何：SVG viewBox 72、半径 30，弧长按分数占比展开 */
export const RING_RADIUS = 30
export const RING_CIRCUMFERENCE = 2 * Math.PI * RING_RADIUS

/** 防御性夹取：契约保证 0–100，坏值也不画出圈外 */
export function familiarityRingDasharray(score: number): string {
  const clamped = Math.max(0, Math.min(100, score))
  return `${(clamped / 100) * RING_CIRCUMFERENCE} ${RING_CIRCUMFERENCE}`
}

/**
 * 一句人话的说明。从未聊过（无会话也无消息）直接给引导句；聊过的按
 * 「聊了多少 → 记得多少事 → 有画像」拼起来。记忆条数取与该智能体相关的
 * 口径（独立池取 memories_own、全局范围取 memories_shared），由调用方按
 * memoryScope 选好传进来；智能体没开记忆时不提记忆。
 */
export function familiaritySummaryParts(
  metrics: AgentFamiliarityMetrics,
  opts: { memoryEnabled: boolean; memoryCount: number },
  t: Translator,
): string[] {
  if (metrics.conversations === 0 && metrics.messages === 0) {
    return [t('agents.familiarity.summaryNone')]
  }
  const parts: string[] = [
    t('agents.familiarity.summaryChat', {
      conversations: metrics.conversations,
      messages: metrics.messages,
    }),
  ]
  if (opts.memoryEnabled && opts.memoryCount > 0) {
    parts.push(t('agents.familiarity.summaryMemory', { count: opts.memoryCount }))
  }
  if (metrics.profileReady) {
    parts.push(t('agents.familiarity.summaryProfile'))
  }
  return parts
}

/** 拼成完整一句：分隔符也是文案（中文逗号 / 英文逗号加空格） */
export function familiaritySummary(
  metrics: AgentFamiliarityMetrics,
  opts: { memoryEnabled: boolean; memoryCount: number },
  t: Translator,
): string {
  return familiaritySummaryParts(metrics, opts, t).join(t('agents.familiarity.summaryJoin'))
}
