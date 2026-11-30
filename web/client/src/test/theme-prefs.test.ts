import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { setMediaQueryResult } from './setup'
import { useThemeStore } from '@/stores/theme'
import TopBar from '@/components/layout/TopBar.vue'

/** 主题偏好持久化（W2）：主题色与紧凑模式落盘并同步到根元素属性；顶栏一键切换 */
beforeEach(() => {
  setActivePinia(createPinia())
  localStorage.clear()
})

afterEach(() => {
  localStorage.clear()
  vi.restoreAllMocks()
})

describe('主题色与紧凑模式（W2）', () => {
  it('切换主题色：落盘并写入根元素 data-accent', async () => {
    const theme = useThemeStore()
    theme.init()
    expect(theme.accent).toBe('indigo')
    expect(document.documentElement.dataset.accent).toBe('indigo')

    theme.setAccent('emerald')
    expect(theme.accent).toBe('emerald')
    expect(document.documentElement.dataset.accent).toBe('emerald')
    expect(localStorage.getItem('am.accent')).toBe('emerald')

    // 非法值不生效
    theme.setAccent('nope' as never)
    expect(theme.accent).toBe('emerald')
  })

  it('紧凑模式：落盘并写入根元素 data-density；再切回舒适档', () => {
    const theme = useThemeStore()
    theme.init()
    expect(theme.density).toBe('comfortable')
    expect(document.documentElement.dataset.density).toBe('comfortable')

    theme.setDensity('compact')
    expect(theme.density).toBe('compact')
    expect(document.documentElement.dataset.density).toBe('compact')
    expect(localStorage.getItem('am.density')).toBe('compact')

    theme.setDensity('comfortable')
    expect(document.documentElement.dataset.density).toBe('comfortable')
    expect(localStorage.getItem('am.density')).toBe('comfortable')
  })

  it('初始化时从 localStorage 恢复主题色与紧凑模式', () => {
    localStorage.setItem('am.accent', 'rose')
    localStorage.setItem('am.density', 'compact')
    const theme = useThemeStore()
    theme.init()
    expect(theme.accent).toBe('rose')
    expect(theme.density).toBe('compact')
    expect(document.documentElement.dataset.accent).toBe('rose')
    expect(document.documentElement.dataset.density).toBe('compact')
  })
})

describe('顶栏主题一键切换', () => {
  function mountTopBar(pinia: ReturnType<typeof createPinia>) {
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': zhCN },
    })
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    return mount(TopBar, { global: { plugins: [pinia, i18n, router] } })
  }

  it('亮色下显示月亮与「切换为深色」，点击后变暗色并换成太阳与「切换为亮色」', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const theme = useThemeStore()
    theme.setMode('light')
    const wrapper = mountTopBar(pinia)
    await flushPromises()

    const button = wrapper
      .findAll('button')
      .find((b) => b.attributes('aria-label') === '切换为深色')
    expect(button).toBeTruthy()

    await button!.trigger('click')
    expect(theme.mode).toBe('dark')
    expect(theme.resolved).toBe('dark')

    const after = wrapper.findAll('button').find((b) => b.attributes('aria-label') === '切换为亮色')
    expect(after).toBeTruthy()
  })

  it('跟随系统模式下按解析结果切换（浅色系统 → 切换为深色）', async () => {
    setMediaQueryResult('(prefers-color-scheme: dark)', false)
    const pinia = createPinia()
    setActivePinia(pinia)
    const theme = useThemeStore()
    theme.init()
    theme.setMode('system')
    const wrapper = mountTopBar(pinia)
    await flushPromises()

    expect(theme.resolved).toBe('light')
    expect(wrapper.findAll('button').some((b) => b.attributes('aria-label') === '切换为深色')).toBe(
      true,
    )
  })
})
