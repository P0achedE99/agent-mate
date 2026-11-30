import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'

/**
 * 智能体形象的实时刷新（agent.updated）与主题色落点：
 * - sync 分发：订阅者收到 agent_id，形状不对的事件被忽略，订阅者异常被隔离；
 * - 首页 / 列表页：收到事件后重新拉取该智能体并原位替换（头像、主题色即刷新）；
 * - 编辑页：只认当前编辑的智能体，刷新只动头像相关字段（用户未保存的修改保留）；
 * - 主题色：有主题色的卡片带强调色变量与着色名字，没有时与全局样式完全一致。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import HomeView from '@/views/HomeView.vue'
import AgentsView from '@/views/AgentsView.vue'
import AgentEditView from '@/views/AgentEditView.vue'
import { useSyncStore } from '@/stores/sync'
import type { SyncStreamEvent } from '@/api/sync'

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function agentDto(over: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '通用助手',
    description: '什么都能聊一点',
    avatar_file_id: 'file-1',
    avatar_url: 'https://cdn.example.com/old.png',
    theme_color: '#8b5cf6',
    system_prompt: '你是通用助手',
    model_config: {
      provider_id: 'p-1',
      model_id: 'm-1',
      temperature: 0.7,
      top_p: 1,
      max_output_tokens: 4096,
    },
    greeting: '',
    suggested_questions: [],
    enabled_tools: [],
    variables: [],
    knowledge_base_ids: [],
    memory_enabled: true,
    memory_scope: 'global',
    allow_subagent: false,
    is_builtin: true,
    tone: null,
    tone_custom: '',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...over,
  }
}

function agentUpdatedEvent(agentId: string): SyncStreamEvent {
  return { event: 'agent.updated', data: { agent_id: agentId } } as SyncStreamEvent
}

let stub: FetchStub

beforeEach(() => {
  document.body.innerHTML = ''
  stub = installFetchStub()
  stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
})

afterEach(() => {
  stub.restore()
  document.body.innerHTML = ''
})

describe('sync 分发：agent.updated', () => {
  it('经订阅函数注册后：有效事件送达所有订阅者，坏形状被忽略，异常被隔离', async () => {
    setActivePinia(createPinia())
    const store = useSyncStore()
    const { onSyncAgentUpdated } = await import('@/stores/sync')
    const seen: string[] = []
    const off1 = onSyncAgentUpdated(() => {
      throw new Error('boom')
    })
    const off2 = onSyncAgentUpdated((id) => seen.push(id))
    try {
      store.handleEvent(agentUpdatedEvent('a-9'))
      expect(seen).toEqual(['a-9'])

      // 形状不对（旧后端 / 脏数据）：不派发、不抛异常
      const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {})
      store.handleEvent({ event: 'agent.updated', data: {} } as unknown as SyncStreamEvent)
      store.handleEvent({
        event: 'agent.updated',
        data: { agent_id: 5 },
      } as unknown as SyncStreamEvent)
      store.handleEvent({ event: 'agent.updated', data: null } as unknown as SyncStreamEvent)
      expect(seen).toEqual(['a-9'])
      expect(warnSpy).toHaveBeenCalled()
      warnSpy.mockRestore()
    } finally {
      off1()
      off2()
      // 退订后不再收到
      store.handleEvent(agentUpdatedEvent('a-9'))
      expect(seen).toEqual(['a-9'])
    }
  })
})

describe('首页：主题色与实时刷新', () => {
  async function mountHome(agents: ReturnType<typeof agentDto>[]) {
    stub.on('GET', '/agents', () =>
      envelope({ list: agents, total: agents.length, page: 1, page_size: 100 }),
    )
    const pinia = createPinia()
    setActivePinia(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: HomeView },
        { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      ],
    })
    await router.push('/')
    await router.isReady()
    const wrapper = mount(HomeView, { global: { plugins: [pinia, i18n, router] } })
    await flushPromises()
    return wrapper
  }

  it('有主题色的卡片带强调色变量与着色名字；没有主题色时与全局一致', async () => {
    const wrapper = await mountHome([
      agentDto({ id: 'a-1', theme_color: '#8b5cf6', avatar_url: 'https://cdn/1.png' }),
      agentDto({ id: 'a-2', theme_color: null, avatar_url: null, name: '无色助手' }),
    ])
    const themed = wrapper.find('[data-testid="start-agent-a-1"]')
    expect(themed.attributes('style')).toContain('--am-primary')
    expect(themed.attributes('style')).toContain('#8b5cf6')
    // 无头像不渲染占位，但卡片上的名字照常左对齐显示
    expect(themed.find('img').exists()).toBe(true)
    expect(themed.text()).toContain('通用助手')

    const plain = wrapper.find('[data-testid="start-agent-a-2"]')
    expect(plain.attributes('style')).toBeUndefined()
    expect(plain.find('img').exists()).toBe(false)
    expect(plain.text()).toContain('无色助手')
    wrapper.unmount()
  })

  it('收到 agent.updated 后重新拉取该智能体并原位替换（头像即刷新）', async () => {
    const wrapper = await mountHome([agentDto({ id: 'a-1' })])
    stub.on(
      'GET',
      '/agents/a-1',
      () =>
        envelope(
          agentDto({
            avatar_url: 'https://cdn.example.com/new.png',
            theme_color: '#34d399',
            updated_at: '2026-02-01T00:00:00Z',
          }),
        ),
    )
    const store = useSyncStore()
    store.handleEvent(agentUpdatedEvent('a-1'))
    await flushPromises()

    const calls = stub.calls.filter((c) => c.method === 'GET' && c.url.endsWith('/agents/a-1'))
    expect(calls.length).toBeGreaterThan(0)
    const img = wrapper.find('[data-testid="start-agent-a-1"] img')
    expect(img.attributes('src')).toBe('https://cdn.example.com/new.png')
    wrapper.unmount()
  })

  it('拉取失败（如已删除）时静默：不弹错、不破坏现有列表', async () => {
    const wrapper = await mountHome([agentDto({ id: 'a-1' })])
    stub.on('GET', '/agents/a-ghost', () => jsonResponse(errorEnvelope(40400, '不存在'), 404))
    const store = useSyncStore()
    store.handleEvent(agentUpdatedEvent('a-ghost'))
    await flushPromises()
    expect(wrapper.find('[data-testid="start-agent-a-1"] img').attributes('src')).toBe(
      'https://cdn.example.com/old.png',
    )
    wrapper.unmount()
  })
})

describe('列表页：主题色落点与实时刷新', () => {
  async function mountAgents(agents: ReturnType<typeof agentDto>[]) {
    stub.on('GET', '/agents', () =>
      envelope({ list: agents, total: agents.length, page: 1, page_size: 100 }),
    )
    const pinia = createPinia()
    setActivePinia(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents', name: 'agents', component: AgentsView },
        { path: '/agents/:id', name: 'agent-detail', component: { template: '<div />' } },
        { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
        { path: '/settings/providers', name: 'settings-providers', component: { template: '<div />' } },
      ],
    })
    await router.push('/agents')
    await router.isReady()
    const wrapper = mount(AgentsView, { global: { plugins: [pinia, i18n, router] } })
    await flushPromises()
    return wrapper
  }

  it('卡片名字随主题色着色；无主题色的名字保持全局前景色', async () => {
    const wrapper = await mountAgents([
      agentDto({ id: 'a-1', theme_color: '#8b5cf6' }),
      agentDto({ id: 'a-2', theme_color: null, name: '朴素助手', avatar_url: null }),
    ])
    const headings = wrapper.findAll('h3')
    expect(headings).toHaveLength(2)
    expect(headings[0].classes()).toContain('text-primary')
    expect(headings[0].classes()).not.toContain('text-fg')
    expect(headings[1].classes()).toContain('text-fg')
    // 主题色卡片带强调色变量，朴素卡片没有
    const themedLi = headings[0].element.closest('li')
    expect(themedLi?.querySelector('div[style*="--am-primary"]')).not.toBeNull()
    const plainLi = headings[1].element.closest('li')
    expect(plainLi?.querySelector('div[style*="--am-primary"]')).toBeNull()
    wrapper.unmount()
  })

  it('收到 agent.updated 后原位替换列表项（头像与主题色即刷新）', async () => {
    const wrapper = await mountAgents([agentDto({ id: 'a-1' })])
    stub.on(
      'GET',
      '/agents/a-1',
      () => envelope(agentDto({ avatar_url: 'https://cdn.example.com/new.png', theme_color: '#f59e0b' })),
    )
    const store = useSyncStore()
    store.handleEvent(agentUpdatedEvent('a-1'))
    await flushPromises()

    expect(
      stub.calls.some((c) => c.method === 'GET' && c.url.endsWith('/agents/a-1')),
    ).toBe(true)
    const img = wrapper.find('img[data-testid="agent-avatar-image"]')
    expect(img.attributes('src')).toBe('https://cdn.example.com/new.png')
    wrapper.unmount()
  })
})

describe('编辑页：只认当前智能体，刷新只动头像字段', () => {
  async function mountEdit(agentId: string) {
    const pinia = createPinia()
    setActivePinia(pinia)
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents', name: 'agents', component: { template: '<div />' } },
        { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
        { path: '/agents/:id', name: 'agent-detail', component: AgentEditView },
        { path: '/settings/providers', name: 'settings-providers', component: { template: '<div />' } },
      ],
    })
    await router.push(`/agents/${agentId}`)
    await router.isReady()
    const wrapper = mount(AgentEditView, { global: { plugins: [pinia, i18n, router] } })
    await flushPromises()
    return wrapper
  }

  it('非当前智能体的事件不触发拉取；当前智能体的事件刷新头像且保留未保存的修改', async () => {
    stub.on('GET', '/agents/a-1', () => envelope(agentDto({ id: 'a-1', is_builtin: false })))
    const wrapper = await mountEdit('a-1')

    // 别的智能体的形象变更：本页不发起任何拉取
    const store = useSyncStore()
    store.handleEvent(agentUpdatedEvent('a-other'))
    await flushPromises()
    expect(stub.calls.some((c) => c.url.endsWith('/agents/a-other'))).toBe(false)

    // 用户正在改名（未保存）
    const nameInput = wrapper.find('#agent-name')
    expect(nameInput.exists()).toBe(true)
    await nameInput.setValue('改名进行中')

    // 当前智能体的形象变更：头像就位更新，其它字段不被回显冲掉
    stub.on(
      'GET',
      '/agents/a-1',
      () =>
        envelope(
          agentDto({
            id: 'a-1',
            is_builtin: false,
            avatar_url: 'https://cdn.example.com/fresh.png',
            theme_color: '#34d399',
            name: '通用助手',
          }),
        ),
    )
    store.handleEvent(agentUpdatedEvent('a-1'))
    await flushPromises()

    const img = wrapper.find('img[data-testid="agent-avatar-image"]')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/fresh.png')
    // 描边样式挂在包裹 span 上
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#34d399')
    expect((wrapper.find('#agent-name').element as HTMLInputElement).value).toBe('改名进行中')
    wrapper.unmount()
  })
})
