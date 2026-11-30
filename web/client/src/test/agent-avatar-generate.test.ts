import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'

/**
 * 「用 AI 生成头像」：对话框（输入校验 / 调用载荷 / 200 更新 / 202 提示 /
 * 错误就地可重试）与表单入口（只有已保存的自建智能体显示按钮）。
 */

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import { toast } from 'vue-sonner'
import AgentAvatarGenerateDialog from '@/components/agents/AgentAvatarGenerateDialog.vue'
import AgentForm from '@/components/agents/AgentForm.vue'
import type { Agent } from '@/api/agents'

const AGENT_DTO = {
  id: 'a-1',
  name: '我的助手',
  description: '',
  avatar_file_id: 'file-new',
  avatar_url: 'https://cdn.example.com/new-avatar.png',
  theme_color: '#8b5cf6',
  system_prompt: '',
  model_config: {
    provider_id: 'p-1',
    model_id: 'm-1',
    temperature: 0.7,
    top_p: 1,
    max_output_tokens: 4096,
  },
  suggested_questions: [],
  enabled_tools: [],
  variables: [],
  knowledge_base_ids: [],
  memory_enabled: true,
  memory_scope: 'global',
  allow_subagent: false,
  is_builtin: false,
  tone: null,
  tone_custom: '',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-02T00:00:00Z',
}

function savedAgent(over: Partial<Agent> = {}): Agent {
  return {
    id: 'a-1',
    name: '我的助手',
    description: '',
    avatarFileId: null,
    avatarUrl: null,
    themeColor: null,
    variables: [],
    systemPrompt: '',
    modelConfig: { providerId: 'p-1', modelId: 'm-1', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
    greeting: '',
    suggestedQuestions: [],
    enabledTools: [],
    knowledgeBaseIds: [],
    memoryEnabled: true,
    memoryScope: 'global',
    tone: null,
    toneCustom: '',
    allowSubagent: false,
    isBuiltin: false,
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...over,
  }
}

let stub: FetchStub

/**
 * 对话框内容经 reka-ui Portal 挂到 body：统一从 document 查询，
 * 元素事件用原生派发（Vue 监听的是原生事件）。
 */
function mountDialog(props: { open: boolean; agentId: string | null } = { open: true, agentId: 'a-1' }) {
  const wrapper = mount(AgentAvatarGenerateDialog, {
    props,
    global: { plugins: [i18n] },
    attachTo: document.body,
  })
  // Portal 挂到 body 需要一个渲染 tick
  return flushPromises().then(() => wrapper)
}

function q<T extends Element = HTMLElement>(selector: string): T | null {
  return document.body.querySelector<T>(selector)
}

async function setPrompt(value: string) {
  const textarea = q<HTMLTextAreaElement>('[data-testid="agent-avatar-generate-prompt"]')
  expect(textarea).not.toBeNull()
  textarea!.value = value
  textarea!.dispatchEvent(new Event('input'))
  await flushPromises()
}

async function clickSubmit() {
  q<HTMLButtonElement>('[data-testid="agent-avatar-generate-submit"]')!.click()
  await flushPromises()
}

beforeEach(() => {
  document.body.innerHTML = ''
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
  document.body.innerHTML = ''
})

describe('生成头像对话框', () => {
  it('提交时以 { prompt } 调用生成接口（POST /agents/{id}/avatar/generate）', async () => {
    stub.on('POST', '/agents/a-1/avatar/generate', () => jsonResponse(envelope(AGENT_DTO), 200))
    const wrapper = await mountDialog()
    await setPrompt('极简扁平风的狐狸头像')
    await clickSubmit()

    expect(stub.calls).toHaveLength(1)
    expect(stub.calls[0]).toMatchObject({ method: 'POST', url: '/api/v1/agents/a-1/avatar/generate' })
    expect(stub.calls[0].body).toEqual({ prompt: '极简扁平风的狐狸头像' })
    expect(wrapper.emitted('ready')).toHaveLength(1)
    expect(wrapper.emitted('ready')![0][0]).toMatchObject({
      id: 'a-1',
      avatarUrl: 'https://cdn.example.com/new-avatar.png',
      themeColor: '#8b5cf6',
    })
    expect(wrapper.emitted('update:open')?.at(-1)).toEqual([false])
    expect(toast.success).not.toHaveBeenCalled() // 提示由表单给出，对话框只发事件
    wrapper.unmount()
  })

  it('空描述：提交按钮禁用（UI 防线），不发起请求', async () => {
    const wrapper = await mountDialog()
    await clickSubmit()

    expect(stub.calls).toHaveLength(0)
    const submit = q<HTMLButtonElement>('[data-testid="agent-avatar-generate-submit"]')
    expect(submit?.hasAttribute('disabled')).toBe(true)
    expect(wrapper.emitted('ready')).toBeUndefined()
    wrapper.unmount()
  })

  it('200：发出 ready 并关闭对话框', async () => {
    stub.on('POST', '/agents/a-1/avatar/generate', () => jsonResponse(envelope(AGENT_DTO), 200))
    const wrapper = await mountDialog()
    await setPrompt('水彩猫头鹰')
    await clickSubmit()

    expect(wrapper.emitted('ready')).toHaveLength(1)
    expect(wrapper.emitted('pending')).toBeUndefined()
    expect(wrapper.emitted('update:open')?.at(-1)).toEqual([false])
    wrapper.unmount()
  })

  it('202：发出 pending 并关闭（结果由 agent.updated 事件驱动刷新）', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(envelope({ job_id: 'job-9', status: 'pending' }), 202),
    )
    const wrapper = await mountDialog()
    await setPrompt('3D 机器人')
    await clickSubmit()

    expect(wrapper.emitted('pending')).toHaveLength(1)
    expect(wrapper.emitted('ready')).toBeUndefined()
    expect(wrapper.emitted('update:open')?.at(-1)).toEqual([false])
    wrapper.unmount()
  })

  it('429 / 502 等错误：就地展示服务端文案，对话框保持打开可重试', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(errorEnvelope(11429, '生成太频繁了，每小时最多 5 次'), 429),
    )
    const wrapper = await mountDialog()
    await setPrompt('赛博朋克城市')
    await clickSubmit()

    expect(wrapper.emitted('ready')).toBeUndefined()
    expect(wrapper.emitted('pending')).toBeUndefined()
    expect(q('[data-testid="agent-avatar-generate-error"]')!.textContent).toContain(
      '生成太频繁了',
    )
    // 对话框仍打开：没有发出关闭
    expect(wrapper.emitted('update:open')).toBeUndefined()
    // 可重试：再次提交仍会发起请求
    stub.on('POST', '/agents/a-1/avatar/generate', () => jsonResponse(envelope(AGENT_DTO), 200))
    await clickSubmit()
    expect(wrapper.emitted('ready')).toHaveLength(1)
    wrapper.unmount()
  })

  it('请求期间提交按钮进入加载态并显示预期提示', async () => {
    let release!: (value: unknown) => void
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () =>
        new Promise((resolve) => {
          release = resolve
        }),
    )
    const wrapper = await mountDialog()
    await setPrompt('慢慢生成')
    await clickSubmit()

    const busy = q('[data-testid="agent-avatar-generate-busy"]')
    expect(busy).not.toBeNull()
    expect(busy!.textContent).toContain('正在生成')
    release(jsonResponse(envelope(AGENT_DTO), 200))
    await flushPromises()
    expect(wrapper.emitted('ready')).toHaveLength(1)
    wrapper.unmount()
  })
})

describe('表单入口：只有已保存的自建智能体显示「用 AI 生成」', () => {
  function mountForm(agent: Agent | null) {
    return mount(AgentForm, {
      props: { agent, chatProviders: [] as never[] },
      global: { plugins: [i18n] },
    })
  }

  it('新建（agent=null）不显示生成按钮', () => {
    const wrapper = mountForm(null)
    expect(wrapper.find('[data-testid="agent-generate-avatar"]').exists()).toBe(false)
  })

  it('内置智能体不显示生成按钮', () => {
    const wrapper = mountForm(savedAgent({ id: 'a-b', isBuiltin: true }))
    expect(wrapper.find('[data-testid="agent-generate-avatar"]').exists()).toBe(false)
  })

  it('已保存的自建智能体显示按钮，点击打开对话框', async () => {
    const wrapper = mountForm(savedAgent())
    const button = wrapper.find('[data-testid="agent-generate-avatar"]')
    expect(button.exists()).toBe(true)
    await button.trigger('click')
    await flushPromises()
    expect(wrapper.findComponent(AgentAvatarGenerateDialog).props('open')).toBe(true)
    expect(wrapper.findComponent(AgentAvatarGenerateDialog).props('agentId')).toBe('a-1')
  })

  it('200：走完对话框流程后表单头像预览立即更新（新地址 + 新主题色）', async () => {
    const wrapper = mountForm(savedAgent({ avatarUrl: 'https://cdn.example.com/old.png' }))
    await wrapper.find('[data-testid="agent-generate-avatar"]').trigger('click')
    await flushPromises()
    stub.on('POST', '/agents/a-1/avatar/generate', () => jsonResponse(envelope(AGENT_DTO), 200))
    await setPrompt('极简扁平风的狐狸头像')
    await clickSubmit()
    await flushPromises()

    const img = wrapper.find('img[data-testid="agent-avatar-image"]')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/new-avatar.png')
    // 预览描边带新主题色（样式挂在包裹 span 上）
    const avatarStyle = img.element.parentElement?.getAttribute('style') ?? ''
    expect(avatarStyle).toContain('#8b5cf6')
    // 对话框已关闭
    expect(wrapper.findComponent(AgentAvatarGenerateDialog).props('open')).toBe(false)
    expect(toast.success).toHaveBeenCalled()
  })

  it('202 事件到达后给出「生成中会自动换上」提示', async () => {
    const wrapper = mountForm(savedAgent())
    await wrapper.find('[data-testid="agent-generate-avatar"]').trigger('click')
    await flushPromises()
    const dialog = wrapper.findComponent(AgentAvatarGenerateDialog)
    await dialog.vm.$emit('pending')
    await flushPromises()
    expect(toast.info).toHaveBeenCalledWith(expect.stringContaining('生成中'))
  })

  it('暴露 refreshAvatar：就地刷新头像与主题色（agent.updated 驱动）', async () => {
    const wrapper = mountForm(savedAgent({ avatarUrl: 'https://cdn.example.com/old.png' }))
    const exposed = wrapper.vm as unknown as {
      refreshAvatar(agent: Agent): void
    }
    expect(typeof exposed.refreshAvatar).toBe('function')
    exposed.refreshAvatar({
      ...savedAgent(),
      avatarFileId: 'file-fresh',
      avatarUrl: 'https://cdn.example.com/fresh.png',
      themeColor: '#34d399',
    })
    await flushPromises() // 视图按渲染队列更新，等一个 tick 再断言
    const img = wrapper.find('img[data-testid="agent-avatar-image"]')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('https://cdn.example.com/fresh.png')
    expect(img.element.parentElement?.getAttribute('style') ?? '').toContain('#34d399')
  })
})
