import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import HomeView from '@/views/HomeView.vue'
import { useConversationsStore } from '@/stores/conversations'
import type { Agent } from '@/api/agents'

/** 首页选智能体新建会话（C2）：带变量的智能体先填写变量表单再开始 */

vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiCreateConversation: vi.fn(),
}))

import { apiListAgents } from '@/api/agents'
import { apiCreateConversation } from '@/api/conversations'

const PLAIN: Agent = {
  id: 'a-plain',
  name: '通用助手',
  description: '什么都能聊',
  avatarFileId: null,
  avatarUrl: null,
  themeColor: null,
  variables: [],
  systemPrompt: '你是通用助手',
  modelConfig: { providerId: '', modelId: '', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
  greeting: '',
  suggestedQuestions: [],
  enabledTools: [],
  knowledgeBaseIds: [],
  memoryEnabled: true,
  memoryScope: 'global',
  tone: null,
  toneCustom: '',
  allowSubagent: false,
  isBuiltin: true,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const WITH_VARS: Agent = {
  ...PLAIN,
  id: 'a-vars',
  name: '旅行规划师',
  variables: ['城市', '天数'],
  systemPrompt: '规划{{城市}}{{天数}}的行程',
}

const CONVERSATION = {
  id: 'c-new',
  agentId: 'a-vars',
  agent: { id: 'a-vars', name: '旅行规划师', avatarFileId: null, avatarUrl: null },
  title: '新对话',
  pinned: false,
  archived: false,
  folderId: null,
  variables: {},
  lastMessageAt: null,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

async function mountHome() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: HomeView },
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
    messages: { 'zh-CN': zhCN },
  })
  const wrapper = mount(HomeView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListAgents).mockResolvedValue({
    list: [PLAIN, WITH_VARS],
    total: 2,
    page: 1,
    pageSize: 100,
  })
  vi.mocked(apiCreateConversation).mockResolvedValue(CONVERSATION as never)
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('首页：带变量的智能体新建会话（C2）', () => {
  it('无变量的智能体直接创建会话', async () => {
    const wrapper = await mountHome()
    const store = useConversationsStore()
    await wrapper.find('[data-testid="start-agent-a-plain"]').trigger('click')
    await flushPromises()

    expect(apiCreateConversation).toHaveBeenCalledWith({
      agentId: 'a-plain',
      title: undefined,
      variables: undefined,
    })
    expect(wrapper.find('[data-testid="variable-submit"]').exists()).toBe(false)
    void store
  })

  /** 对话框 Teleport 到 body：从 document 侧取控件 */
  function dialogButton() {
    return [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'variable-submit',
    )
  }

  function dialogInput(name: string) {
    const input = document.body.querySelector<HTMLInputElement>(
      `[data-testid="variable-input-${name}"]`,
    )
    if (!input) throw new Error(`找不到变量输入框：${name}`)
    return input
  }

  async function setDialogValue(name: string, value: string) {
    const input = dialogInput(name)
    input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
  }

  it('带变量的智能体先弹变量表单：每个变量一项，提交时带上填好的值', async () => {
    const wrapper = await mountHome()
    await wrapper.find('[data-testid="start-agent-a-vars"]').trigger('click')
    await flushPromises()

    expect(dialogButton()).toBeTruthy()
    expect(document.body.textContent).toContain('城市')
    expect(document.body.textContent).toContain('天数')

    await setDialogValue('城市', '东京')
    await setDialogValue('天数', '5')
    await dialogButton()!.click()
    await flushPromises()

    expect(apiCreateConversation).toHaveBeenCalledWith({
      agentId: 'a-vars',
      title: undefined,
      variables: { 城市: '东京', 天数: '5' },
    })
    expect(document.body.querySelector('[data-testid="variable-submit"]')).toBeNull()
  })

  it('留空也能提交（按空值处理），并有提示文案', async () => {
    const wrapper = await mountHome()
    await wrapper.find('[data-testid="start-agent-a-vars"]').trigger('click')
    await flushPromises()

    expect(document.body.textContent).toContain('留空的变量按空值处理')
    await dialogButton()!.click()
    await flushPromises()

    expect(apiCreateConversation).toHaveBeenCalledWith({
      agentId: 'a-vars',
      title: undefined,
      variables: { 城市: '', 天数: '' },
    })
    void wrapper
  })
})

describe('首页加载态', () => {
  it('智能体列表未返回时渲染转圈指示（Spinner 已随 UI 组件正确解析）', async () => {
    // 请求永不返回：页面停在加载态，转圈应已出现在 DOM 里
    vi.mocked(apiListAgents).mockReturnValue(new Promise(() => {}))
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/', name: 'home', component: HomeView }],
    })
    await router.push('/')
    await router.isReady()
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': zhCN },
    })
    const wrapper = mount(HomeView, { global: { plugins: [createPinia(), i18n, router] } })
    try {
      // Spinner 的根元素是 animate-spin 的 svg
      const spinner = wrapper.find('svg.animate-spin')
      expect(spinner.exists()).toBe(true)
      expect(wrapper.text()).toContain('加载中')
    } finally {
      wrapper.unmount()
    }
  })
})
