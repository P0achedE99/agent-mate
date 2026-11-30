/**
 * 主题色（W2）：预设主色表。
 *
 * 颜色值在本文件与 `src/assets/main.css` 的 `[data-accent='…']` 覆盖块里各写一份
 * （CSS 无法从 TS 导入），对比度测试 `accent-contrast.test.ts` 以本文件为准逐项
 * 校验所有主色在亮、暗两套主题下的对比度。
 *
 * 规则：主色按钮上的白字 ≥ 4.5:1；主色作为界面文字/图标时对亮、暗两套背景与
 * 面板 ≥ 3:1；link 同理。设计令牌包里已有的值不改——靛蓝为默认，暗色下补一个
 * 覆盖块把 primary-soft 略微压深以满足 3:1（视觉上与原值无差别）。
 */

export type AccentKey = 'indigo' | 'violet' | 'emerald' | 'amber' | 'rose' | 'cyan'

export interface AccentColors {
  primary: string
  hover: string
  soft: string
  link: string
  gradientFrom: string
}

export interface AccentDefinition {
  key: AccentKey
  /** 亮色主题下的一组值；indigo 即设计令牌的现值 */
  light: AccentColors
  /** 暗色主题下的覆盖（主色保持饱和，保证主色按钮白字达标） */
  dark: AccentColors
}

/** 供外观设置的色板展示用（亮色主色） */
export const ACCENT_SWATCH: Record<AccentKey, string> = {
  indigo: '#3D5EF5',
  violet: '#6D28D9',
  emerald: '#0C7D55',
  amber: '#9A4207',
  rose: '#C21E5C',
  cyan: '#0E7490',
}

export const ACCENTS: AccentDefinition[] = [
  {
    key: 'indigo',
    light: {
      primary: '#3D5EF5',
      hover: '#3352DB',
      soft: '#EBEFFE',
      link: '#2F4FD8',
      gradientFrom: '#3D5EF5',
    },
    dark: {
      primary: '#3D5EF5',
      hover: '#3352DB',
      soft: '#182044',
      link: '#9DB0FF',
      gradientFrom: '#3D5EF5',
    },
  },
  {
    key: 'violet',
    light: {
      primary: '#6D28D9',
      hover: '#5B21B6',
      soft: '#EDE9FE',
      link: '#6D28D9',
      gradientFrom: '#6D28D9',
    },
    dark: {
      primary: '#8447F2',
      hover: '#8B5CF6',
      soft: '#1D1631',
      link: '#C4B5FD',
      gradientFrom: '#8447F2',
    },
  },
  {
    key: 'emerald',
    light: {
      primary: '#0C7D55',
      hover: '#0A6F4B',
      soft: '#DFF3EA',
      link: '#0C7D55',
      gradientFrom: '#0C7D55',
    },
    dark: {
      primary: '#0D855C',
      hover: '#10B981',
      soft: '#0D2620',
      link: '#6EE7B7',
      gradientFrom: '#0D855C',
    },
  },
  {
    key: 'amber',
    light: {
      primary: '#9A4207',
      hover: '#853A06',
      soft: '#FAEEDF',
      link: '#9A4207',
      gradientFrom: '#9A4207',
    },
    dark: {
      primary: '#B45309',
      hover: '#D97706',
      soft: '#261C0C',
      link: '#F5B94E',
      gradientFrom: '#B45309',
    },
  },
  {
    key: 'rose',
    light: {
      primary: '#C21E5C',
      hover: '#A81B4F',
      soft: '#FBE4EC',
      link: '#C21E5C',
      gradientFrom: '#C21E5C',
    },
    dark: {
      primary: '#CF356B',
      hover: '#E1447E',
      soft: '#2B1220',
      link: '#F9A8C4',
      gradientFrom: '#CF356B',
    },
  },
  {
    key: 'cyan',
    light: {
      primary: '#0E7490',
      hover: '#0B6178',
      soft: '#DFF3F8',
      link: '#0E7490',
      gradientFrom: '#0E7490',
    },
    dark: {
      primary: '#0F7E99',
      hover: '#1590AC',
      soft: '#0C242B',
      link: '#7DDDEE',
      gradientFrom: '#0F7E99',
    },
  },
]
