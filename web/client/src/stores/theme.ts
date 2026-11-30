import { defineStore } from 'pinia'
import type { AccentKey } from '@/lib/theme/accents'
import { ACCENTS } from '@/lib/theme/accents'

export type ThemeMode = 'light' | 'dark' | 'system'
export type ResolvedTheme = 'light' | 'dark'
export type DensityMode = 'comfortable' | 'compact'

/** localStorage 键。index.html 内联脚本读同一个键，改动必须两处同步 */
export const THEME_KEY = 'am.theme'

const MEDIA_QUERY = '(prefers-color-scheme: dark)'
const ACCENT_KEY = 'am.accent'
const DENSITY_KEY = 'am.density'

/** matchMedia 句柄放模块级而非 store state，避免被序列化，也便于测试注入 */
let media: MediaQueryList | null = null
let mediaHandler: ((e: MediaQueryListEvent) => void) | null = null

function readStoredMode(): ThemeMode {
  try {
    const stored = localStorage.getItem(THEME_KEY)
    return stored === 'light' || stored === 'dark' ? stored : 'system'
  } catch {
    return 'system'
  }
}

export const useThemeStore = defineStore('theme', {
  state: () => ({
    mode: 'system' as ThemeMode,
    resolved: 'light' as ResolvedTheme,
    /** 主题色（W2）：默认靛蓝即设计令牌现值 */
    accent: 'indigo' as AccentKey,
    /** 紧凑模式（W2）：只收紧间距/圆角/字号档位，不改布局与信息 */
    density: 'comfortable' as DensityMode,
  }),
  getters: {
    isDark: (state) => state.resolved === 'dark',
  },
  actions: {
    /** 应用启动时调用；真正的防闪靠 index.html 内联脚本，这里负责后续动态跟随 */
    init() {
      this.mode = readStoredMode()
      this.accent = readStoredAccent()
      this.density = readStoredDensity()
      this.watchSystem()
      this.apply()
    },
    /** 注册系统主题监听；独立出来便于测试注入假的 matchMedia */
    watchSystem() {
      this.cleanup()
      media = window.matchMedia(MEDIA_QUERY)
      mediaHandler = () => {
        if (this.mode === 'system') this.apply()
      }
      media.addEventListener('change', mediaHandler)
    },
    cleanup() {
      if (media && mediaHandler) media.removeEventListener('change', mediaHandler)
      media = null
      mediaHandler = null
    },
    setMode(mode: ThemeMode) {
      this.mode = mode
      this.apply()
    },
    /** 把当前模式落盘并同步根元素类名与主题色/紧凑模式属性 */
    apply() {
      const dark = this.mode === 'system' ? (media?.matches ?? false) : this.mode === 'dark'
      this.resolved = dark ? 'dark' : 'light'
      const root = document.documentElement
      root.classList.toggle('dark', dark)
      root.style.colorScheme = dark ? 'dark' : 'light'
      // 主题色与紧凑模式：data 属性驱动 main.css 里的覆盖块（不改设计令牌包的值）
      root.dataset.accent = this.accent
      root.dataset.density = this.density
      try {
        localStorage.setItem(THEME_KEY, this.mode)
      } catch {
        /* 隐私模式下写不进去就算了 */
      }
    },
    setAccent(accent: AccentKey) {
      if (!ACCENTS.some((a) => a.key === accent)) return
      this.accent = accent
      this.apply()
      try {
        localStorage.setItem(ACCENT_KEY, accent)
      } catch {
        /* 忽略写失败 */
      }
    },
    setDensity(density: DensityMode) {
      this.density = density
      this.apply()
      try {
        localStorage.setItem(DENSITY_KEY, density)
      } catch {
        /* 忽略写失败 */
      }
    },
  },
})

/** 测试与主题切换器共用的顺序：亮 → 暗 → 跟随系统 */
export const THEME_MODES: ThemeMode[] = ['light', 'dark', 'system']

function readStoredAccent(): AccentKey {
  try {
    const stored = localStorage.getItem(ACCENT_KEY)
    return ACCENTS.some((a) => a.key === stored) ? (stored as AccentKey) : 'indigo'
  } catch {
    return 'indigo'
  }
}

function readStoredDensity(): DensityMode {
  try {
    const stored = localStorage.getItem(DENSITY_KEY)
    return stored === 'compact' ? 'compact' : 'comfortable'
  } catch {
    return 'comfortable'
  }
}
