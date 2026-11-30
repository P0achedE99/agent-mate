import { describe, expect, it } from 'vitest'
import tokens from '../../../packages/design-tokens/tokens.json'
import { contrastRatio } from '../lib/contrast'

/** 验收标准：正文与次要文字 ≥ 4.5:1（WCAG AA），占位与禁用 ≥ 3:1 */
describe('设计令牌文字对比度', () => {
  const color = tokens.color

  it('亮色：正文与次要文字在应用底色和面板上达到 AA（≥4.5）', () => {
    for (const bg of [color.light.bg, color.light.panel]) {
      expect(contrastRatio(color.light.text, bg)).toBeGreaterThanOrEqual(4.5)
      expect(contrastRatio(color.light.textSecondary, bg)).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('暗色：正文与次要文字在应用底色和面板上达到 AA（≥4.5）', () => {
    for (const bg of [color.dark.bg, color.dark.panel]) {
      expect(contrastRatio(color.dark.text, bg)).toBeGreaterThanOrEqual(4.5)
      expect(contrastRatio(color.dark.textSecondary, bg)).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('亮色与暗色：占位与禁用色在面板上不低于 3:1', () => {
    // 占位/禁用文字的实际使用面是面板与输入框，按面板校验
    expect(contrastRatio(color.light.textPlaceholder, color.light.panel)).toBeGreaterThanOrEqual(3)
    expect(contrastRatio(color.dark.textPlaceholder, color.dark.panel)).toBeGreaterThanOrEqual(3)
  })
})
