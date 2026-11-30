import { afterEach, beforeEach } from 'vitest'

/**
 * jsdom 的 matchMedia 恒返回不匹配，这里替换为可控桩：
 * setSystemTheme 设定系统当前值，emitSystemThemeChange 模拟系统主题切换；
 * setMediaQueryResult 可为任意查询指定匹配结果（断点测试用）。
 */
type ChangeListener = (event: MediaQueryListEvent) => void

let listeners: ChangeListener[] = []
let systemDark = false
const queryResults = new Map<string, boolean>()

const matchMediaStub = (query: string) => ({
  // 用 getter 实时求值，保证"系统主题变化"能反映到 matches 上
  get matches() {
    if (query === '(prefers-color-scheme: dark)') return systemDark
    return queryResults.get(query) ?? false
  },
  media: query,
  addEventListener: (_type: string, listener: ChangeListener) => {
    listeners.push(listener)
  },
  removeEventListener: (_type: string, listener: ChangeListener) => {
    listeners = listeners.filter((l) => l !== listener)
  },
})

/** 为任意媒体查询指定匹配结果（如侧栏断点） */
export function setMediaQueryResult(query: string, matches: boolean) {
  queryResults.set(query, matches)
}

Object.defineProperty(window, 'matchMedia', {
  writable: true,
  configurable: true,
  value: matchMediaStub,
})

/** jsdom 没有 ResizeObserver，reka-ui 的浮层定位需要它；给个空实现 */
class ResizeObserverStub {
  observe() {}
  unobserve() {}
  disconnect() {}
}
if (typeof window.ResizeObserver === 'undefined') {
  Object.defineProperty(window, 'ResizeObserver', {
    writable: true,
    configurable: true,
    value: ResizeObserverStub,
  })
}

/** 设定"系统"当前的主题（供跟随系统模式读取） */
export function setSystemTheme(dark: boolean) {
  systemDark = dark
}

/** 模拟系统主题发生变化，触发所有监听器 */
export function emitSystemThemeChange(dark: boolean) {
  systemDark = dark
  for (const listener of [...listeners]) {
    listener({ matches: dark } as MediaQueryListEvent)
  }
}

beforeEach(() => {
  listeners = []
  queryResults.clear()
})

afterEach(() => {
  localStorage.clear()
  document.documentElement.className = ''
  document.documentElement.style.colorScheme = ''
})
