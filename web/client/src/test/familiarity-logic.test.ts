import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import en from '@/locales/en'
import type { AgentFamiliarityMetrics } from '@/api/agents'
import {
  familiarityLevelKey,
  familiarityRingColor,
  familiarityRingDasharray,
  familiaritySummary,
  familiaritySummaryParts,
  familiarityTipKey,
  familiarityTipLink,
  RING_CIRCUMFERENCE,
} from '@/components/agents/familiarity'

/**
 * 熟悉度纯函数：等级 / 建议枚举 → 文案键，说明句在各种数据下的拼法
 * （全 0、只有会话没有记忆、只有全局记忆、有画像无记忆），进度环几何。
 */

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN, en },
})
const t = i18n.global.t as (key: string, params?: Record<string, unknown>) => string

function metrics(overrides: Partial<AgentFamiliarityMetrics> = {}): AgentFamiliarityMetrics {
  return {
    memoriesOwn: 0,
    memoriesShared: 0,
    profileReady: false,
    conversations: 0,
    messages: 0,
    firstChattedAt: null,
    lastActiveAt: null,
    ...overrides,
  }
}

describe('等级与建议 → 文案键', () => {
  it('五个等级各有文案键，取出来是中文等级名', () => {
    expect(familiarityLevelKey('stranger')).toBe('agents.familiarity.level.stranger')
    expect(familiarityLevelKey('acquainted')).toBe('agents.familiarity.level.acquainted')
    expect(familiarityLevelKey('familiar_with')).toBe('agents.familiarity.level.familiar_with')
    expect(familiarityLevelKey('close')).toBe('agents.familiarity.level.close')
    expect(familiarityLevelKey('kindred')).toBe('agents.familiarity.level.kindred')
    expect(t(familiarityLevelKey('stranger'))).toBe('初识')
    expect(t(familiarityLevelKey('kindred'))).toBe('默契')
  })

  it('三条建议各有文案键，取出来是可操作的句子', () => {
    expect(familiarityTipKey('enable_memory')).toBe('agents.familiarity.tip.enable_memory')
    expect(familiarityTipKey('chat_more')).toBe('agents.familiarity.tip.chat_more')
    expect(familiarityTipKey('build_profile')).toBe('agents.familiarity.tip.build_profile')
    expect(t(familiarityTipKey('enable_memory'))).toContain('开启记忆')
    expect(t(familiarityTipKey('chat_more'))).toContain('聊')
    expect(t(familiarityTipKey('build_profile'))).toContain('用户画像')
  })

  it('只有完善用户画像能给出入口（记忆页）；其余只展示不链接', () => {
    expect(familiarityTipLink('build_profile')).toBe('/memory')
    expect(familiarityTipLink('enable_memory')).toBeNull()
    expect(familiarityTipLink('chat_more')).toBeNull()
  })
})

describe('说明句拼法', () => {
  it('全 0：给引导句，不出现「聊了 0 次」这种别扭措辞', () => {
    const summary = familiaritySummary(
      metrics(),
      { memoryEnabled: true, memoryCount: 0 },
      t,
    )
    expect(summary).toBe('我们还没聊过天，聊得越多，我就越了解你。')
    expect(summary).not.toContain('0 次')
  })

  it('只有会话没有记忆：只说聊了多少，不提记忆与画像', () => {
    const summary = familiaritySummary(
      metrics({ conversations: 12, messages: 45 }),
      { memoryEnabled: true, memoryCount: 0 },
      t,
    )
    expect(summary).toContain('聊了 12 次')
    expect(summary).toContain('45 条消息')
    expect(summary).not.toContain('记得')
    expect(summary).not.toContain('用户画像')
  })

  it('只有全局记忆（全局范围的智能体）：聊过 + 记得 N 件关于你的事', () => {
    const summary = familiaritySummary(
      metrics({ conversations: 3, messages: 20, memoriesShared: 8 }),
      { memoryEnabled: true, memoryCount: 8 },
      t,
    )
    expect(summary).toContain('聊了 3 次')
    expect(summary).toContain('记得 8 件关于你的事')
    expect(summary).not.toContain('用户画像')
  })

  it('有画像无记忆：聊过 + 画像，不提记忆', () => {
    const summary = familiaritySummary(
      metrics({ conversations: 5, messages: 60, profileReady: true }),
      { memoryEnabled: true, memoryCount: 0 },
      t,
    )
    expect(summary).toContain('聊了 5 次')
    expect(summary).toContain('用户画像')
    expect(summary).not.toContain('记得')
  })

  it('智能体没开记忆：即使记忆条数大于 0 也不提记得多少事', () => {
    const parts = familiaritySummaryParts(
      metrics({ conversations: 2, messages: 10 }),
      { memoryEnabled: false, memoryCount: 5 },
      t,
    )
    expect(parts).toHaveLength(1)
    expect(parts[0]).not.toContain('记得')
  })

  it('全都有：按 聊了多少 → 记得多少 → 画像 的顺序拼成一句', () => {
    const parts = familiaritySummaryParts(
      metrics({ conversations: 30, messages: 400, memoriesOwn: 12, profileReady: true }),
      { memoryEnabled: true, memoryCount: 12 },
      t,
    )
    expect(parts).toEqual([
      '我们聊了 30 次、一共 400 条消息',
      '记得 12 件关于你的事',
      '还为你整理了一份用户画像',
    ])
    expect(familiaritySummary(
      metrics({ conversations: 30, messages: 400, memoriesOwn: 12, profileReady: true }),
      { memoryEnabled: true, memoryCount: 12 },
      t,
    )).toBe('我们聊了 30 次、一共 400 条消息，记得 12 件关于你的事，还为你整理了一份用户画像')
  })
})

describe('进度环几何与颜色', () => {
  it('弧长按分数展开：0 分不出弧、满分整圈、超界与负值被夹取', () => {
    expect(familiarityRingDasharray(0)).toBe(`0 ${RING_CIRCUMFERENCE}`)
    expect(familiarityRingDasharray(50)).toBe(`${RING_CIRCUMFERENCE / 2} ${RING_CIRCUMFERENCE}`)
    expect(familiarityRingDasharray(100)).toBe(`${RING_CIRCUMFERENCE} ${RING_CIRCUMFERENCE}`)
    expect(familiarityRingDasharray(120)).toBe(familiarityRingDasharray(100))
    expect(familiarityRingDasharray(-3)).toBe(familiarityRingDasharray(0))
  })

  it('环色按等级由浅到深，全部基于主题主色令牌', () => {
    const levels = ['stranger', 'acquainted', 'familiar_with', 'close', 'kindred'] as const
    const colors = levels.map((level) => familiarityRingColor(level))
    for (const color of colors) {
      expect(color).toContain('var(--am-primary)')
      expect(color).toContain('color-mix')
    }
    // 主色占比逐级不下降（由浅到深）
    const percents = colors.map((color) => Number(/(\d+)%/.exec(color)?.[1]))
    for (let i = 1; i < percents.length; i += 1) {
      expect(percents[i]).toBeGreaterThanOrEqual(percents[i - 1]!)
    }
    expect(percents[0]).toBeLessThan(percents[percents.length - 1]!)
  })
})
