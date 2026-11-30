import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import type { Component } from 'vue'
import zhCN from '@/locales/zh-CN'
import AgentsView from '@/views/AgentsView.vue'
import AgentForm from '@/components/agents/AgentForm.vue'
import type { Agent, AgentFamiliarityLevel } from '@/api/agents'
import type { Provider } from '@/api/providers'

/* 模拟智能体与服务渠道接口 */
vi.mock('@/api/agents', () => ({
  apiListAgents: vi.fn(),
  apiGetAgent: vi.fn(),
  apiCreateAgent: vi.fn(),
  apiUpdateAgent: vi.fn(),
  apiDeleteAgent: vi.fn(),
  apiCloneAgent: vi.fn(),
  // 熟悉度（列表卡片徽标各自独立拉取）
  apiGetAgentFamiliarity: vi.fn(),
}))
vi.mock('@/api/providers', () => ({
  apiListProviders: vi.fn(),
}))
vi.mock('@/api/files', () => ({
  apiUploadFile: vi.fn(),
}))
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(async () => ({
    file: new File(['x'], 'avatar.jpg', { type: 'image/jpeg' }),
  })),
  MAX_AVATAR_BYTES: 2 * 1024 * 1024,
}))

import { ApiError } from '@/api/client'
import {
  apiCloneAgent,
  apiCreateAgent,
  apiDeleteAgent,
  apiGetAgentFamiliarity,
  apiListAgents,
  apiUpdateAgent,
} from '@/api/agents'
import { apiListProviders } from '@/api/providers'
import { apiUploadFile } from '@/api/files'

const BUILTIN: Agent = {
  id: 'a-builtin',
  name: '通用助手',
  description: '什么都能聊一点',
  avatarFileId: null,
  avatarUrl: null,
  themeColor: null,
  variables: [],
  systemPrompt: '你是通用助手',
  modelConfig: { providerId: '', modelId: '', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
  greeting: '你好！',
  suggestedQuestions: [],
  enabledTools: ['web_search', 'calculator'],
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

const MINE: Agent = { ...BUILTIN, id: 'a-mine', name: '我的助手', isBuiltin: false }

const CHAT_PROVIDER: Provider = {
  id: 'p-1',
  name: '智谱',
  type: 'openai_compatible',
  baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
  apiKeyMasked: 'aB****xZ',
  capabilities: ['chat'],
  models: [{ modelId: 'glm-4-plus', displayName: '智谱清言', capabilities: ['chat'] }],
  isDefault: false,
  status: 'enabled',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function mountView<T extends Component>(component: T, props?: Record<string, unknown>) {
  const router = createRouter({
    history: createWebHistory(),
    routes: [
      { path: '/agents', name: 'agents', component: { template: '<div />' } },
      { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
      {
        path: '/agents/:id',
        name: 'agent-detail',
        component: { template: '<div />' },
      },
      {
        path: '/settings/providers',
        name: 'settings-providers',
        component: { template: '<div />' },
      },
    ],
  })
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  return mount(component, {
    props: props as never,
    global: { plugins: [createPinia(), i18n, router] },
  })
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListAgents).mockResolvedValue({
    list: [BUILTIN, MINE],
    total: 2,
    page: 1,
    pageSize: 100,
  })
  vi.mocked(apiListProviders).mockResolvedValue({
    list: [CHAT_PROVIDER],
    total: 1,
    page: 1,
    pageSize: 100,
  })
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('智能体列表页', () => {
  it('分「内置」与「我的」两区展示', async () => {
    const wrapper = mountView(AgentsView)
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('内置')
    expect(text).toContain('我的')
    expect(text).toContain('通用助手')
    expect(text).toContain('我的助手')
    expect(text).toContain('联网搜索')
    expect(text).toContain('计算器')
  })

  it('克隆内置智能体成功后调用克隆接口', async () => {
    vi.mocked(apiCloneAgent).mockResolvedValue({ ...BUILTIN, id: 'a-copy', isBuiltin: false })
    const wrapper = mountView(AgentsView)
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('克隆'))!
      .trigger('click')
    await flushPromises()

    expect(apiCloneAgent).toHaveBeenCalledWith('a-builtin')
  })

  it('没有对话渠道时克隆失败：展示后端原因并提供去服务渠道的引导', async () => {
    vi.mocked(apiCloneAgent).mockRejectedValue(
      new ApiError('还没有可用的对话渠道，请先在设置里添加对话渠道', 409, '11403'),
    )
    const wrapper = mountView(AgentsView)
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('克隆'))!
      .trigger('click')
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('还没有可用的对话渠道，请先在设置里添加对话渠道')
    expect(text).toContain('去配置服务渠道')
    const link = wrapper.findAll('a').find((a) => a.text() === '去配置服务渠道')
    expect(link?.attributes('href')).toBe('/settings/providers')
  })
})

describe('智能体表单校验', () => {
  it('名称必填；有对话渠道时渠道与模型必选', async () => {
    const wrapper = mountView(AgentForm, { agent: null, chatProviders: [CHAT_PROVIDER] })
    await wrapper.vm.$nextTick()

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('请输入名称')
    expect(text).toContain('请选择服务渠道')
    expect(text).toContain('请选择模型')
  })

  it('没有任何对话渠道时给出醒目引导，不校验渠道与模型', async () => {
    const wrapper = mountView(AgentForm, { agent: null, chatProviders: [] })
    await wrapper.vm.$nextTick()

    const text = wrapper.text()
    expect(text).toContain('还没有可用的对话渠道')
    expect(text).toContain('去配置服务渠道')

    await wrapper.find('input#agent-name').setValue('我的助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    // 名称合法即通过校验，不卡渠道与模型
    expect(wrapper.text()).not.toContain('请选择服务渠道')
  })
})

describe('删除保护（契约第三批预览）', () => {
  it('删除遇 409：弹出「有 N 个会话正在使用」确认框；取消则不删', async () => {
    vi.mocked(apiDeleteAgent).mockRejectedValue(
      new ApiError('有 3 个会话正在使用这个智能体，无法直接删除', 409, '11405', false, {
        conversation_count: 3,
      }),
    )
    const wrapper = mountView(AgentsView)
    await flushPromises()

    // 「我的」区第一张卡片的删除按钮
    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('删除'))!
      .trigger('click')
    await flushPromises()
    // 普通确认框
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '删除')!
      .click()
    await flushPromises()

    // 冲突确认框出现：说明会话数，提供取消与强制删除
    expect(document.body.textContent).toContain('有会话正在使用这个智能体')
    expect(document.body.textContent).toContain('有 3 个会话正在使用')
    const cancel = [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'conflict-cancel',
    )
    await cancel!.click()
    await flushPromises()
    // 取消后没有强制删除调用（此前只有一次 409 的普通删除调用）
    expect(apiDeleteAgent).toHaveBeenCalledTimes(1)
    expect(document.body.textContent).not.toContain('有会话正在使用这个智能体')
  })

  it('冲突确认框选「连同会话一起删除」：带 force=true 重新调用并刷新列表', async () => {
    vi.mocked(apiDeleteAgent)
      .mockRejectedValueOnce(
        new ApiError('有 2 个会话正在使用这个智能体，无法直接删除', 409, '11405', false, {
          conversation_count: 2,
        }),
      )
      .mockResolvedValueOnce(undefined)
    const wrapper = mountView(AgentsView)
    await flushPromises()

    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('删除'))!
      .trigger('click')
    await flushPromises()
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '删除')!
      .click()
    await flushPromises()

    const force = [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'conflict-force',
    )
    await force!.click()
    await flushPromises()

    expect(apiDeleteAgent).toHaveBeenLastCalledWith('a-mine', true)
    expect(wrapper.text()).toContain('我的助手')
  })
})

describe('提示词变量（C2）与头像（C1）', () => {
  it('系统提示词里的 {{变量名}} 实时解析回显；不合法占位符给出提示', async () => {
    const wrapper = mountView(AgentForm, { agent: null, chatProviders: [] })
    await wrapper.vm.$nextTick()

    await wrapper
      .find('textarea#agent-prompt')
      .setValue('你是{{城市}}的向导，负责{{人名}}的行程。{{a b}}与{{')
    await flushPromises()

    const section = wrapper.find('[data-testid="agent-variables"]')
    expect(section.exists()).toBe(true)
    expect(section.text()).toContain('城市')
    expect(section.text()).toContain('人名')
    expect(section.text()).not.toContain('a b}与')
    expect(section.text()).toContain('有不合法的占位符')
  })

  it('选择头像后以 avatar 用途上传，保存时带 avatar_file_id', async () => {
    vi.mocked(apiUploadFile).mockResolvedValue({
      id: 'file-avatar-1',
      fileName: 'avatar.jpg',
      mimeType: 'image/jpeg',
      sizeBytes: 1024,
      purpose: 'avatar',
      createdAt: '2026-01-01T00:00:00Z',
      expiresAt: null,
      expired: false,
    })
    vi.mocked(apiCreateAgent).mockResolvedValue({ ...MINE, avatarFileId: 'file-avatar-1' })

    const wrapper = mountView(AgentForm, { agent: null, chatProviders: [] })
    await wrapper.vm.$nextTick()
    await wrapper.find('input#agent-name').setValue('带头像的助手')

    const input = wrapper.find('input[type="file"]')
    const fileElement = input.element as HTMLInputElement
    Object.defineProperty(fileElement, 'files', {
      value: [new File(['x'], 'a.png', { type: 'image/png' })],
      configurable: true,
    })
    await input.trigger('change')
    await flushPromises()

    expect(apiUploadFile).toHaveBeenCalledTimes(1)
    const [file, purpose] = vi.mocked(apiUploadFile).mock.calls[0]!
    expect(purpose).toBe('avatar')
    expect(file.name).toBe('avatar.jpg')

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(apiCreateAgent).toHaveBeenCalled()
    expect(vi.mocked(apiCreateAgent).mock.calls[0]![0].avatarFileId).toBe('file-avatar-1')
  })

  it('编辑时清除头像：保存请求显式带 avatar_file_id=null', async () => {
    vi.mocked(apiUpdateAgent).mockResolvedValue({ ...MINE, avatarFileId: null })
    // 无渠道表单不校验渠道与模型，专注头像字段
    const wrapper = mountView(AgentForm, { agent: { ...MINE }, chatProviders: [] })
    await wrapper.vm.$nextTick()

    await wrapper
      .findAll('button')
      .find((b) => b.text().includes('清除头像'))!
      .trigger('click')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    expect(apiUpdateAgent).toHaveBeenCalled()
    expect(vi.mocked(apiUpdateAgent).mock.calls[0]![1].avatarFileId).toBeNull()
  })

  it('工具勾选包含天气（F4）', async () => {
    const wrapper = mountView(AgentForm, { agent: null, chatProviders: [] })
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).toContain('天气')
  })
})

describe('熟悉度徽标（列表卡片）', () => {
  /** apiGetAgentFamiliarity 的驼峰返回值（卡片徽标直接用视图模型） */
  function familiarity(level: AgentFamiliarityLevel, score: number) {
    return {
      score,
      level,
      metrics: {
        memoriesOwn: 0,
        memoriesShared: 0,
        profileReady: false,
        conversations: 0,
        messages: 0,
        firstChattedAt: null,
        lastActiveAt: null,
      },
      tips: [],
    }
  }

  it('加载成功：每张卡片右上角显示等级名与分数', async () => {
    vi.mocked(apiGetAgentFamiliarity).mockResolvedValue(familiarity('close', 82))
    const wrapper = mountView(AgentsView)
    await flushPromises()

    expect(apiGetAgentFamiliarity).toHaveBeenCalledTimes(2) // 内置 + 我的，各自独立拉
    const badges = wrapper.findAll('[data-testid="familiarity-badge-close"]')
    expect(badges).toHaveLength(2)
    for (const badge of badges) {
      expect(badge.text()).toContain('熟悉')
      expect(badge.text()).toContain('82')
    }
  })

  it('加载中不显示徽标，但列表本身照常渲染（不被这一个请求卡住）', async () => {
    vi.mocked(apiGetAgentFamiliarity).mockReturnValue(new Promise(() => {}))
    const wrapper = mountView(AgentsView)
    await flushPromises()

    expect(wrapper.text()).toContain('通用助手')
    expect(wrapper.text()).toContain('我的助手')
    expect(wrapper.find('[data-testid="familiarity-badge-close"]').exists()).toBe(false)
  })

  it('加载失败静默：不显示徽标、不弹错误、列表不受影响', async () => {
    vi.mocked(apiGetAgentFamiliarity).mockRejectedValue(
      new ApiError('智能体不存在', 404, '40400'),
    )
    const wrapper = mountView(AgentsView)
    await flushPromises()

    expect(wrapper.text()).toContain('通用助手')
    expect(wrapper.text()).toContain('我的助手')
    expect(wrapper.find('[data-testid^="familiarity-badge-"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('智能体不存在')
  })
})
