/**
 * 统计图表的取色（J1）：颜色全部来自设计令牌，不写死。
 * 主色 = 当前主题色（--am-primary，随主题色与亮暗主题切换），切片用
 * 同一主色的不透明度阶梯区分（符合规划书 5.1「克制的色彩」）。
 * 令牌变化不触发本模块刷新——调用方用 theme store 的响应式字段包一层 computed。
 */
import { ACCENTS } from '@/lib/theme/accents'
import { useThemeStore } from '@/stores/theme'

// 下限 0.06 在暗色主题下对比度过低（P3）：整体压台阶梯、抬高下限，
// 第 10 个切片仍与主色可区分，暗色下也不再糊成一片
const ALPHA_STEPS = [1, 0.85, 0.72, 0.6, 0.49, 0.4, 0.32, 0.25, 0.18, 0.12]

/** 面板底色的兜底值（设计令牌包 tokens.json 里亮/暗两套 panel 值） */
const PANEL_FALLBACK = { light: '#FFFFFF', dark: '#14171F' } as const

function readToken(name: string): string {
  if (typeof window === 'undefined') return ''
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim()
}

/**
 * 令牌读不到时的兜底也跟随当前主题：主色取 ACCENTS（主题色唯一事实来源，
 * 与 accent-contrast 测试同源）里当前主题色在当前亮暗模式下的值，面板色按
 * 亮暗取 tokens.json 的对应值。之前写死亮色值（#3D5EF5/#ffffff），暗色主题下
 * 令牌一缺失就会露出亮色切片与刺眼的白色分隔框。
 */
function fallbackColors(): { primary: string; panel: string } {
  const theme = useThemeStore()
  const accent = ACCENTS.find((item) => item.key === theme.accent) ?? ACCENTS[0]!
  return { primary: accent[theme.resolved].primary, panel: PANEL_FALLBACK[theme.resolved] }
}

function withAlpha(hex: string, alpha: number): string {
  const match = /^#?([0-9a-f]{6})$/i.exec(hex)
  if (!match) return hex
  const value = parseInt(match[1]!, 16)
  const r = (value >> 16) & 0xff
  const g = (value >> 8) & 0xff
  const b = value & 0xff
  return `rgba(${r}, ${g}, ${b}, ${alpha})`
}

/** 第 index 个切片的颜色（超过阶梯数时循环取色） */
export function sliceColor(index: number): string {
  const primary = readToken('--am-primary') || fallbackColors().primary
  const alpha = ALPHA_STEPS[index % ALPHA_STEPS.length]!
  return withAlpha(primary, alpha)
}

/** 环形图切片与面板底色之间的分隔色（跟随亮暗主题） */
export function chartBorderColor(): string {
  return readToken('--am-panel') || fallbackColors().panel
}
