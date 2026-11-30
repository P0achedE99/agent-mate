import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { THEME_KEY, useThemeStore } from '../stores/theme'
import { emitSystemThemeChange, setSystemTheme } from './setup'

function initStore() {
  const store = useThemeStore()
  store.init()
  return store
}

beforeEach(() => {
  setActivePinia(createPinia())
  setSystemTheme(false)
})

describe('主题初始化', () => {
  it('默认跟随系统：系统为暗色时根元素立即带 dark 类', () => {
    setSystemTheme(true)
    const store = initStore()
    expect(store.mode).toBe('system')
    expect(store.resolved).toBe('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    expect(document.documentElement.style.colorScheme).toBe('dark')
  })

  it('默认跟随系统：系统为亮色时不带 dark 类', () => {
    const store = initStore()
    expect(store.resolved).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('显式模式覆盖系统偏好并落盘', () => {
    setSystemTheme(true)
    const store = initStore()
    store.setMode('light')
    expect(store.resolved).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(localStorage.getItem(THEME_KEY)).toBe('light')
  })

  it('切换模式立即同步根元素类名', () => {
    const store = initStore()
    store.setMode('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    store.setMode('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })

  it('刷新后保持已保存的模式（模拟首屏内联脚本读同一个键）', () => {
    localStorage.setItem(THEME_KEY, 'dark')
    const store = initStore()
    expect(store.mode).toBe('dark')
    expect(store.resolved).toBe('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
  })

  it('localStorage 存了非法值时退回跟随系统', () => {
    localStorage.setItem(THEME_KEY, 'sepia')
    const store = initStore()
    expect(store.mode).toBe('system')
  })

  it('跟随系统时实时响应系统主题变化', () => {
    const store = initStore()
    expect(store.resolved).toBe('light')
    emitSystemThemeChange(true)
    expect(store.resolved).toBe('dark')
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    emitSystemThemeChange(false)
    expect(store.resolved).toBe('light')
  })

  it('显式模式下不跟随系统变化', () => {
    const store = initStore()
    store.setMode('light')
    emitSystemThemeChange(true)
    expect(store.resolved).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
  })
})
