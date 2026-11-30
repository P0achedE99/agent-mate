import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import { setMediaQueryResult } from './setup'
import {
  handleShortcutEvent,
  formatCombo,
  isMacPlatform,
  type ShortcutActions,
} from '@/lib/shortcuts'
import { useUiStore } from '@/stores/ui'
import ConversationSidebar from '@/components/conversations/ConversationSidebar.vue'

/**
 * 全局快捷键（W4）：键位判定是纯逻辑（lib/shortcuts）直接驱动；
 * 跨组件落点用组件级测试补（侧栏搜索框聚焦信号、窄屏抽屉）。
 * Ctrl/Cmd+K 已改绑命令面板，面板自身的行为见 command-palette.test.ts。
 */

function makeActions(over: Partial<ShortcutActions> = {}) {
  return {
    isAuthenticated: () => true,
    isGenerating: () => false,
    isNavDrawerOpen: () => false,
    newChat: vi.fn(),
    openCommandPalette: vi.fn(),
    openAgentSwitcher: vi.fn(),
    stopGeneration: vi.fn(),
    openShortcutsHelp: vi.fn(),
    ...over,
  } satisfies ShortcutActions
}

function keyEvent(
  key: string,
  init: {
    ctrl?: boolean
    meta?: boolean
    shift?: boolean
    composing?: boolean
    code229?: boolean
    repeat?: boolean
  } = {},
): KeyboardEvent {
  const event = new KeyboardEvent('keydown', {
    key,
    ctrlKey: init.ctrl ?? false,
    metaKey: init.meta ?? false,
    shiftKey: init.shift ?? false,
    cancelable: true,
    bubbles: true,
  })
  // isComposing / keyCode / repeat 无法走构造器，手动补
  if (init.composing) Object.defineProperty(event, 'isComposing', { value: true })
  if (init.code229) Object.defineProperty(event, 'keyCode', { value: 229 })
  if (init.repeat) Object.defineProperty(event, 'repeat', { value: true })
  return event
}

/** 预置 defaultPrevented（别的处理器已消费过该事件） */
function preventedEvent(key: string, init = {}): KeyboardEvent {
  const event = keyEvent(key, init)
  Object.defineProperty(event, 'defaultPrevented', { value: true })
  return event
}

beforeEach(() => {
  setActivePinia(createPinia())
})

describe('快捷键判定（W4）', () => {
  type ActionKey = 'newChat' | 'openCommandPalette' | 'openAgentSwitcher' | 'openShortcutsHelp'
  it.each<[string, string, { ctrl?: boolean; meta?: boolean; shift?: boolean }, ActionKey]>([
    ['Ctrl+K 打开命令面板', 'k', { ctrl: true }, 'openCommandPalette'],
    ['Cmd+K 打开命令面板（macOS 语义）', 'k', { meta: true }, 'openCommandPalette'],
    ['Ctrl+Shift+O 新建对话', 'o', { ctrl: true, shift: true }, 'newChat'],
    ['Cmd+Shift+O 新建对话', 'o', { meta: true, shift: true }, 'newChat'],
    ['Ctrl+Shift+A 切换智能体', 'a', { ctrl: true, shift: true }, 'openAgentSwitcher'],
    ['? 打开快捷键面板', '?', { shift: true }, 'openShortcutsHelp'],
  ])('%s', (_name, key, init, action) => {
    const actions = makeActions()
    const handled = handleShortcutEvent(keyEvent(key, init), actions)
    expect(handled).toBe(true)
    expect(actions[action]).toHaveBeenCalledTimes(1)
    expect(actions.newChat).toHaveBeenCalledTimes(action === 'newChat' ? 1 : 0)
  })

  it('生成中按 Esc 停止生成，并阻止默认行为', () => {
    const actions = makeActions({ isGenerating: () => true })
    const event = keyEvent('Escape')
    expect(handleShortcutEvent(event, actions)).toBe(true)
    expect(actions.stopGeneration).toHaveBeenCalledTimes(1)
    expect(event.defaultPrevented).toBe(true)
  })

  it('没有在生成时 Esc 不动作', () => {
    const actions = makeActions()
    expect(handleShortcutEvent(keyEvent('Escape'), actions)).toBe(false)
    expect(actions.stopGeneration).not.toHaveBeenCalled()
  })

  it('输入法组合输入期间（isComposing / keyCode 229）一律不触发', () => {
    const actions = makeActions()
    expect(handleShortcutEvent(keyEvent('k', { ctrl: true, composing: true }), actions)).toBe(false)
    expect(
      handleShortcutEvent(keyEvent('o', { ctrl: true, shift: true, code229: true }), actions),
    ).toBe(false)
    expect(handleShortcutEvent(keyEvent('?', { composing: true }), actions)).toBe(false)
    for (const action of ['openCommandPalette', 'newChat', 'openShortcutsHelp'] as const) {
      expect(actions[action]).not.toHaveBeenCalled()
    }
  })

  it('弹层打开时 Esc 不停止生成（交给弹层自己处理）', () => {
    const overlay = document.createElement('div')
    overlay.setAttribute('role', 'dialog')
    document.body.appendChild(overlay)
    try {
      const actions = makeActions({ isGenerating: () => true })
      expect(handleShortcutEvent(keyEvent('Escape'), actions)).toBe(false)
      expect(actions.stopGeneration).not.toHaveBeenCalled()
    } finally {
      overlay.remove()
    }
  })

  it('焦点在输入框/文本域时：不带修饰键的不触发，带 Ctrl/Cmd 的照常触发', () => {
    const textarea = document.createElement('textarea')
    document.body.appendChild(textarea)
    // 与布局壳一致：keydown 挂在 window 上，事件从输入框冒泡上来
    const actions = makeActions({ isGenerating: () => true })
    const listener = (event: KeyboardEvent) => handleShortcutEvent(event, actions)
    window.addEventListener('keydown', listener)
    try {
      textarea.dispatchEvent(keyEvent('?'))
      expect(actions.openShortcutsHelp).not.toHaveBeenCalled()

      textarea.dispatchEvent(keyEvent('Escape'))
      expect(actions.stopGeneration).not.toHaveBeenCalled()

      textarea.dispatchEvent(keyEvent('k', { ctrl: true }))
      expect(actions.openCommandPalette).toHaveBeenCalledTimes(1)
    } finally {
      window.removeEventListener('keydown', listener)
      textarea.remove()
    }
  })

  it('未登录（登录页/改密页不在布局壳内）不生效', () => {
    const actions = makeActions({ isAuthenticated: () => false })
    expect(handleShortcutEvent(keyEvent('k', { ctrl: true }), actions)).toBe(false)
    expect(handleShortcutEvent(keyEvent('o', { ctrl: true, shift: true }), actions)).toBe(false)
    expect(handleShortcutEvent(keyEvent('Escape'), actions)).toBe(false)
    expect(handleShortcutEvent(keyEvent('?'), actions)).toBe(false)
    for (const action of [
      'newChat',
      'openCommandPalette',
      'openAgentSwitcher',
      'stopGeneration',
      'openShortcutsHelp',
    ] as const) {
      expect(actions[action]).not.toHaveBeenCalled()
    }
  })

  it('浏览器保留的组合键不占用：Ctrl+W 不拦截也不触发动作', () => {
    const actions = makeActions()
    const event = keyEvent('w', { ctrl: true })
    expect(handleShortcutEvent(event, actions)).toBe(false)
    expect(event.defaultPrevented).toBe(false)
    expect(actions.newChat).not.toHaveBeenCalled()
  })

  it('修饰键不符不误触：Shift+O / 无修饰 K 不触发', () => {
    const actions = makeActions()
    expect(handleShortcutEvent(keyEvent('o', { shift: true }), actions)).toBe(false)
    expect(handleShortcutEvent(keyEvent('k'), actions)).toBe(false)
    expect(actions.newChat).not.toHaveBeenCalled()
    expect(actions.openCommandPalette).not.toHaveBeenCalled()
  })

  it('已被其他处理器处理过（defaultPrevented）的事件不再响应（P1 回归护栏）', () => {
    const actions = makeActions({ isGenerating: () => true })
    // 抽屉的 Esc 处理先 preventDefault：全局处理器直接让位
    expect(handleShortcutEvent(preventedEvent('Escape'), actions)).toBe(false)
    expect(actions.stopGeneration).not.toHaveBeenCalled()
    expect(handleShortcutEvent(preventedEvent('k', { ctrl: true }), actions)).toBe(false)
    expect(actions.openCommandPalette).not.toHaveBeenCalled()
  })

  it('按住不放的自动重复（event.repeat）不触发', () => {
    const actions = makeActions({ isGenerating: () => true })
    expect(handleShortcutEvent(keyEvent('Escape', { repeat: true }), actions)).toBe(false)
    expect(actions.stopGeneration).not.toHaveBeenCalled()
    expect(handleShortcutEvent(keyEvent('k', { ctrl: true, repeat: true }), actions)).toBe(false)
    expect(actions.openCommandPalette).not.toHaveBeenCalled()
  })

  it('说明面板（弹层）打开时不响应其他快捷键（Esc 也交给面板自己关）', () => {
    const overlay = document.createElement('div')
    overlay.setAttribute('role', 'dialog')
    document.body.appendChild(overlay)
    try {
      const actions = makeActions({ isGenerating: () => true })
      expect(handleShortcutEvent(keyEvent('k', { ctrl: true }), actions)).toBe(false)
      expect(handleShortcutEvent(keyEvent('o', { ctrl: true, shift: true }), actions)).toBe(false)
      expect(handleShortcutEvent(keyEvent('?'), actions)).toBe(false)
      expect(handleShortcutEvent(keyEvent('Escape'), actions)).toBe(false)
      for (const action of [
        'openCommandPalette',
        'newChat',
        'openShortcutsHelp',
        'stopGeneration',
      ] as const) {
        expect(actions[action]).not.toHaveBeenCalled()
      }
    } finally {
      overlay.remove()
    }
  })
})

describe('提示文案按平台显示', () => {
  const originalPlatform = window.navigator.platform

  function setPlatform(value: string) {
    Object.defineProperty(window.navigator, 'platform', { value, configurable: true })
  }

  afterEach(() => {
    Object.defineProperty(window.navigator, 'platform', {
      value: originalPlatform,
      configurable: true,
    })
  })

  it('macOS 显示 Cmd/Shift，Windows/Linux 显示 Ctrl/Shift', () => {
    setPlatform('MacIntel')
    expect(isMacPlatform()).toBe(true)
    expect(formatCombo({ key: 'o', mod: true, shift: true })).toEqual(['⌘ Cmd', '⇧ Shift', 'O'])
    expect(formatCombo({ key: 'k', mod: true })).toEqual(['⌘ Cmd', 'K'])

    setPlatform('Win32')
    expect(isMacPlatform()).toBe(false)
    expect(formatCombo({ key: 'o', mod: true, shift: true })).toEqual(['Ctrl', 'Shift', 'O'])
  })
})

describe('快捷键的组件落点', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
  })

  afterEach(() => {
    stub.restore()
  })

  it('ui store：窄屏下聚焦搜索先打开会话抽屉，宽屏不动抽屉', () => {
    const ui = useUiStore()

    setMediaQueryResult('(max-width: 767px)', true)
    ui.focusConversationSearch()
    expect(ui.sidebarMobileOpen).toBe(true)
    expect(ui.searchFocusTick).toBe(1)

    ui.closeMobileSidebar()
    setMediaQueryResult('(max-width: 767px)', false)
    ui.focusConversationSearch()
    expect(ui.sidebarMobileOpen).toBe(false)
    expect(ui.searchFocusTick).toBe(2)
  })

  it('ui store 的聚焦信号让会话侧栏聚焦搜索框（Ctrl/Cmd+K 已改绑命令面板，信号保留给侧栏入口）', async () => {
    setMediaQueryResult('(max-width: 767px)', false)
    setMediaQueryResult('(min-width: 768px) and (max-width: 1279px)', false)
    stub.on('GET', '/conversations', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
    stub.on('GET', '/folders', () => envelope({ list: [] }))

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
    })
    // 组件与测试用同一个 pinia 实例：信号才能从 store 到组件
    const pinia = createPinia()
    setActivePinia(pinia)
    const wrapper = mount(ConversationSidebar, {
      // 聚焦走 document 级查找，组件必须真的挂进文档
      attachTo: document.body,
      global: { plugins: [pinia, i18n, router] },
      props: { variant: 'rail' },
    })
    await flushPromises()

    const input = wrapper.find('[data-testid="conversation-search"]')
    expect(input.exists()).toBe(true)

    const ui = useUiStore()
    ui.focusConversationSearch()
    await flushPromises()
    // jsdom 不做布局，offsetParent 恒为 null，走「最后一个输入框」兜底
    expect(document.activeElement).toBe(input.element)
    wrapper.unmount()
  })
})
