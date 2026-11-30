import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import AgentFamiliarityCard from '@/components/agents/AgentFamiliarityCard.vue'
import AgentEditView from '@/views/AgentEditView.vue'
import { apiGetAgentFamiliarity } from '@/api/agents'

/**
 * 熟悉度：接口客户端映射、卡片的正常 / 加载 / 失败重试 / 空态渲染、
 * 编辑页「已保存显示卡片、新建不显示」的接入行为。
 */

let stub: FetchStub

/** 契约里的 AgentFamiliarity（snake_case DTO） */
function familiarityDto(overrides: Record<string, unknown> = {}) {
  return {
    score: 82,
    level: 'close',
    metrics: {
      memories_own: 8,
      memories_shared: 3,
      profile_ready: true,
      conversations: 12,
      messages: 345,
      first_chatted_at: '2026-01-01T00:00:00Z',
      last_active_at: '2026-11-29T00:00:00Z',
    },
    tips: ['enable_memory'],
    ...overrides,
  }
}

function agentDto(overrides: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '我的助手',
    description: '什么都聊一点',
    avatar_file_id: null,
    system_prompt: '你是助手',
    model_config: {
      provider_id: '',
      model_id: 'glm-4-plus',
      temperature: 0.7,
      top_p: 1,
      max_output_tokens: 4096,
    },
    greeting: '你好！',
    suggested_questions: [],
    enabled_tools: [],
    knowledge_base_ids: [],
    memory_enabled: true,
    memory_scope: 'isolated',
    allow_subagent: false,
    is_builtin: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

async function mountCard(props: {
  agentId: string
  memoryEnabled: boolean
  memoryScope: 'global' | 'isolated'
}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/memory', name: 'memory', component: { template: '<div />' } },
      { path: '/', name: 'home', component: { template: '<div />' } },
    ],
  })
  const wrapper = mount(AgentFamiliarityCard, {
    props: props as never,
    global: { plugins: [i18n, router] },
  })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
})

afterEach(() => {
  stub.restore()
})

// ---- 接口客户端 ----

describe('熟悉度接口客户端', () => {
  it('GET /agents/{id}/familiarity，DTO 映射成驼峰视图模型', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () => envelope(familiarityDto()))
    const data = await apiGetAgentFamiliarity('a-1')
    expect(stub.calls[0]!.url).toBe('/api/v1/agents/a-1/familiarity')
    expect(data).toEqual({
      score: 82,
      level: 'close',
      metrics: {
        memoriesOwn: 8,
        memoriesShared: 3,
        profileReady: true,
        conversations: 12,
        messages: 345,
        firstChattedAt: '2026-01-01T00:00:00Z',
        lastActiveAt: '2026-11-29T00:00:00Z',
      },
      tips: ['enable_memory'],
    })
  })

  it('后端错误抛 ApiError（message 可直接展示）', async () => {
    stub.on('GET', '/agents/a-x/familiarity', () =>
      jsonResponse(errorEnvelope(40400, '智能体不存在'), 404),
    )
    await expect(apiGetAgentFamiliarity('a-x')).rejects.toMatchObject({
      status: 404,
      message: '智能体不存在',
    })
  })
})

// ---- 卡片组件 ----

describe('熟悉度卡片', () => {
  it('正常渲染：分数环、等级名、说明句、三个指标与建议', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () => envelope(familiarityDto()))
    const wrapper = await mountCard({
      agentId: 'a-1',
      memoryEnabled: true,
      memoryScope: 'isolated',
    })

    expect(wrapper.find('[data-testid="familiarity-score"]').text()).toBe('82')
    expect(wrapper.find('[data-testid="familiarity-level"]').text()).toBe('熟悉')
    const summary = wrapper.find('[data-testid="familiarity-summary"]').text()
    expect(summary).toContain('聊了 12 次')
    expect(summary).toContain('记得 8 件关于你的事')
    expect(summary).toContain('用户画像')

    const chat = wrapper.find('[data-testid="familiarity-metric-chat"]').text()
    expect(chat).toContain('交流')
    expect(chat).toContain('12 次会话 · 345 条消息')
    // isolated 范围取独立池：标签是「专属记忆」
    const memory = wrapper.find('[data-testid="familiarity-metric-memory"]').text()
    expect(memory).toContain('专属记忆 8 条')
    expect(memory).not.toContain('通用记忆')
    expect(wrapper.find('[data-testid="familiarity-metric-profile"]').text()).toContain('已整理')

    const tips = wrapper.find('[data-testid="familiarity-tips"]')
    expect(tips.text()).toContain('让它更懂你')
    // enable_memory 的开关就在同页表单里，只展示不链接
    expect(tips.find('a').exists()).toBe(false)
    expect(tips.text()).toContain('开启记忆')
  })

  it('global 范围的智能体：记得的事显示通用记忆（全局池条数）', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () =>
      envelope(familiarityDto({ metrics: { ...familiarityDto().metrics, memories_own: 0 } })),
    )
    const wrapper = await mountCard({ agentId: 'a-1', memoryEnabled: true, memoryScope: 'global' })
    expect(wrapper.find('[data-testid="familiarity-metric-memory"]').text()).toContain(
      '通用记忆 3 条',
    )
  })

  it('完善画像的建议带链接，指向记忆页', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () =>
      envelope(familiarityDto({ tips: ['build_profile'] })),
    )
    const wrapper = await mountCard({ agentId: 'a-1', memoryEnabled: true, memoryScope: 'global' })
    const link = wrapper.find('[data-testid="familiarity-tip-build_profile"]')
    expect(link.element.tagName).toBe('A')
    expect(link.attributes('href')).toBe('/memory')
  })

  it('加载中先出骨架，不渲染分数', async () => {
    let resolve!: (value: unknown) => void
    stub.on('GET', '/agents/a-1/familiarity', () => new Promise((r) => (resolve = r)))
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
    })
    const wrapper = mount(AgentFamiliarityCard, {
      props: { agentId: 'a-1', memoryEnabled: true, memoryScope: 'global' } as never,
      global: { plugins: [i18n, router] },
    })
    await flushPromises()

    expect(wrapper.find('[data-testid="familiarity-score"]').exists()).toBe(false)
    expect(wrapper.findAll('.animate-pulse').length).toBeGreaterThan(0)

    resolve(envelope(familiarityDto()))
    await flushPromises()
    expect(wrapper.find('[data-testid="familiarity-score"]').text()).toBe('82')
  })

  it('失败可重试：先给错误说明与重试按钮，重试成功后恢复展示', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500),
    )
    const wrapper = await mountCard({ agentId: 'a-1', memoryEnabled: true, memoryScope: 'global' })
    expect(wrapper.find('[data-testid="familiarity-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('服务暂时不可用')

    stub.on('GET', '/agents/a-1/familiarity', () => envelope(familiarityDto()))
    await wrapper.find('[data-testid="familiarity-retry"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="familiarity-error"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="familiarity-score"]').text()).toBe('82')
  })

  it('从不对话过的空态：分数 0、等级初识、引导句、没有建议区', async () => {
    stub.on('GET', '/agents/a-1/familiarity', () =>
      envelope(
        familiarityDto({
          score: 0,
          level: 'stranger',
          metrics: {
            memories_own: 0,
            memories_shared: 0,
            profile_ready: false,
            conversations: 0,
            messages: 0,
            first_chatted_at: null,
            last_active_at: null,
          },
          tips: [],
        }),
      ),
    )
    const wrapper = await mountCard({ agentId: 'a-1', memoryEnabled: true, memoryScope: 'global' })

    expect(wrapper.find('[data-testid="familiarity-score"]').text()).toBe('0')
    expect(wrapper.find('[data-testid="familiarity-level"]').text()).toBe('初识')
    expect(wrapper.find('[data-testid="familiarity-summary"]').text()).toBe(
      '我们还没聊过天，聊得越多，我就越了解你。',
    )
    expect(wrapper.find('[data-testid="familiarity-metric-profile"]').text()).toContain('还没有')
    expect(wrapper.find('[data-testid="familiarity-tips"]').exists()).toBe(false)
  })
})

// ---- 编辑页接入 ----

describe('编辑页的熟悉度卡片', () => {
  async function mountEditView(path: string) {
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents', name: 'agents', component: { template: '<div />' } },
        { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
        { path: '/agents/:id', name: 'agent-detail', component: { template: '<div />' } },
        {
          path: '/settings/providers',
          name: 'settings-providers',
          component: { template: '<div />' },
        },
      ],
    })
    await router.push(path)
    await router.isReady()
    const { createPinia } = await import('pinia')
    const wrapper = mount(AgentEditView, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    return wrapper
  }

  function stubAgentFamiliarity() {
    stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
    stub.on('GET', '/agents/a-1', () => envelope(agentDto()))
    stub.on('GET', '/agents/a-1/familiarity', () => envelope(familiarityDto()))
  }

  it('已保存的智能体：表单上方展示熟悉度卡片', async () => {
    stubAgentFamiliarity()
    const wrapper = await mountEditView('/agents/a-1')

    const card = wrapper.find('[data-testid="agent-familiarity"]')
    expect(card.exists()).toBe(true)
    expect(card.text()).toContain('熟悉')
    // 卡片在表单之前（表单上方）
    expect(wrapper.find('form').exists()).toBe(true)
    expect(wrapper.element.innerHTML.indexOf('agent-familiarity')).toBeLessThan(
      wrapper.element.innerHTML.indexOf('<form'),
    )
  })

  it('新建（还没有 ID）：不渲染卡片，也不发熟悉度请求', async () => {
    stubAgentFamiliarity()
    const wrapper = await mountEditView('/agents/new')

    expect(wrapper.find('[data-testid="agent-familiarity"]').exists()).toBe(false)
    expect(
      stub.calls.some((call) => call.url.includes('/familiarity')),
    ).toBe(false)
  })
})
