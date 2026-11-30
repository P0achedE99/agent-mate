import { afterEach, describe, expect, it } from 'vitest'
import { contrastRatio } from '@/lib/contrast'
import { ACCENTS } from '@/lib/theme/accents'

/**
 * 主题色对比度（W2）：所有预设主色在亮、暗两套主题下逐项校验。
 * - 主色按钮上的白字（正文类）：≥ 4.5:1
 * - 主色作为界面文字/图标，对页面背景与面板（含次级面板）：≥ 3:1
 * - 主色对 primary-soft 背景（导航激活态等）：≥ 3:1
 * - link 对面板：≥ 3:1
 * 色值的唯一来源是 lib/theme/accents.ts（main.css 的覆盖块与之保持一致）。
 */

const LIGHT = { bg: '#F7F7F8', panel: '#FFFFFF', panel2: '#F2F3F5' }
const DARK = { bg: '#0B0D12', panel: '#14171F', panel2: '#1C2029' }
const WHITE = '#FFFFFF'

describe('主题色对比度（亮色）', () => {
  for (const accent of ACCENTS) {
    it(`${accent.key}：亮色主题满足全部对比度要求`, () => {
      const { primary, soft, link } = accent.light
      // 主色按钮上的白字（正文类）
      expect(contrastRatio(primary, WHITE)).toBeGreaterThanOrEqual(4.5)
      // 主色作为界面文字/图标
      expect(contrastRatio(primary, LIGHT.bg)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(primary, LIGHT.panel)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(primary, LIGHT.panel2)).toBeGreaterThanOrEqual(3)
      // 主色对 primary-soft（导航激活等）
      expect(contrastRatio(primary, soft)).toBeGreaterThanOrEqual(3)
      // link 对面板
      expect(contrastRatio(link, LIGHT.panel)).toBeGreaterThanOrEqual(3)
    })
  }
})

describe('主题色对比度（暗色）', () => {
  for (const accent of ACCENTS) {
    it(`${accent.key}：暗色主题满足全部对比度要求`, () => {
      const { primary, soft, link } = accent.dark
      expect(contrastRatio(primary, WHITE)).toBeGreaterThanOrEqual(4.5)
      expect(contrastRatio(primary, DARK.bg)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(primary, DARK.panel)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(primary, DARK.panel2)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(primary, soft)).toBeGreaterThanOrEqual(3)
      expect(contrastRatio(link, DARK.panel)).toBeGreaterThanOrEqual(3)
    })
  }
})

afterEach(() => {
  /* 无共享状态 */
})
