import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { envelope, installFetchStub, type FetchStub } from './helpers'

import AgentForm from '@/components/agents/AgentForm.vue'
import { mapAgent, type Agent } from '@/api/agents'

/**
 * 智能体表单的「语气」：跟随用户偏好（null）/ 固定语气 / 自定义描述的
 * 联动、提交载荷与编辑回填。
 */

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function agentDto(overrides: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '写作助手',
    description: '',
    avatar_file_id: null,
    avatar_url: null,
    theme_color: null,
    variables: [],
    system_prompt: '你是写作助手',
    model_config: {
      provider_id: 'p-1',
      model_id: 'glm-4',
      temperature: 0.7,
      top_p: 1,
      max_output_tokens: 4096,
    },
    greeting: '',
    suggested_questions: [],
    enabled_tools: [],
    knowledge_base_ids: [],
    memory_enabled: true,
    memory_scope: 'global',
    tone: null,
    tone_custom: '',
    allow_subagent: false,
    is_builtin: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

/** 把 DTO 转成客户端模型（AgentForm 接收的是驼峰 Agent） */
function agentModel(overrides: Record<string, unknown> = {}): Agent {
  return mapAgent(agentDto(overrides) as Parameters<typeof mapAgent>[0])
}

/** fetch 桩记录的 body 是 unknown：统一收窄成对象再断言 */
function bodyOf(call: { body?: unknown } | undefined): Record<string, unknown> {
  return (call?.body ?? {}) as Record<string, unknown>
}

async function mountForm(stub: FetchStub, props: { agent: Agent | null; chatProviders: never[] }) {
  const wrapper = mount(AgentForm, {
    props,
    global: { plugins: [createPinia(), i18n] },
  })
  await flushPromises()
  void stub
  return wrapper
}

/** 表单 Select 顺序固定：渠道、模型、记忆范围、语气（无渠道时前两个禁用但仍渲染） */
function toneSelect(wrapper: ReturnType<typeof mount>) {
  const selects = wrapper.findAllComponents({ name: 'Select' })
  expect(selects.length).toBeGreaterThanOrEqual(4)
  return selects[3]!
}

beforeEach(() => {
  document.body.innerHTML = ''
})

describe('智能体表单：语气（tone）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.on('POST', '/agents', () => envelope(agentDto()))
    stub.on('PATCH', '/agents/a-1', () => envelope(agentDto()))
  })

  afterEach(() => {
    stub.restore()
  })

  it('新建默认「跟随我的设置」：提交 tone=null、tone_custom 为空串', async () => {
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })
    expect(wrapper.find('[data-testid="agent-tone"]').text()).toContain(
      '跟随「对话偏好」里的回复语气',
    )
    expect(wrapper.find('[data-testid="agent-tone-custom"]').exists()).toBe(false)

    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(bodyOf(call).tone).toBeNull()
    expect(bodyOf(call).tone_custom).toBe('')
  })

  it('选择固定语气：提示随取值变化，提交对应枚举值', async () => {
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    await toneSelect(wrapper).vm.$emit('update:modelValue', 'warm')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-tone"]').text()).toContain('温暖亲切的语气')

    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(bodyOf(call).tone).toBe('warm')
    // 非 custom 语气：tone_custom 传空串
    expect(bodyOf(call).tone_custom).toBe('')
  })

  it('选「自定义」出现描述输入框；为空拦截提交，填写后随载荷提交（trim）', async () => {
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    await toneSelect(wrapper).vm.$emit('update:modelValue', 'custom')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-tone-custom"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="agent-tone"]').text()).toContain('按下方描述的语气')

    // 描述去空白后为空：前端拦截，不发请求
    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'POST')).toBe(false)
    expect(wrapper.text()).toContain('选择自定义语气时，请填写语气描述')

    await wrapper.find('#agent-tone-custom').setValue('  像耐心的登山向导  ')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(bodyOf(call).tone).toBe('custom')
    expect(bodyOf(call).tone_custom).toBe('像耐心的登山向导')
  })

  it('编辑回填：tone=custom 回显描述并随 PATCH 提交；tone=null 回显「跟随」并提交 null', async () => {
    const wrapper = await mountForm(stub, {
      agent: agentModel({ tone: 'custom', tone_custom: '向导语气' }),
      chatProviders: [],
    })
    expect(wrapper.find('[data-testid="agent-tone-custom"]').exists()).toBe(true)
    expect((wrapper.find('#agent-tone-custom').element as HTMLInputElement).value).toBe('向导语气')

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const patch = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(bodyOf(patch).tone).toBe('custom')
    expect(bodyOf(patch).tone_custom).toBe('向导语气')
    wrapper.unmount()

    // tone 为空 / null 都回显「跟随我的设置」
    const follow = await mountForm(stub, { agent: agentModel({ tone: null }), chatProviders: [] })
    expect(follow.find('[data-testid="agent-tone"]').text()).toContain('跟随「对话偏好」里的回复语气')
    expect(follow.find('[data-testid="agent-tone-custom"]').exists()).toBe(false)

    await follow.find('form').trigger('submit')
    await flushPromises()
    const patch2 = stub.calls
      .filter((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
      .at(-1)
    expect(bodyOf(patch2).tone).toBeNull()
    expect(bodyOf(patch2).tone_custom).toBe('')
  })

  it('编辑改成其它语气：提交新枚举值并把 tone_custom 清成空串', async () => {
    const wrapper = await mountForm(stub, {
      agent: agentModel({ tone: 'custom', tone_custom: '向导语气' }),
      chatProviders: [],
    })
    await toneSelect(wrapper).vm.$emit('update:modelValue', 'gentle')
    await flushPromises()
    // 输入框随取值切换消失
    expect(wrapper.find('[data-testid="agent-tone-custom"]').exists()).toBe(false)

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const patch = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(bodyOf(patch).tone).toBe('gentle')
    expect(bodyOf(patch).tone_custom).toBe('')
  })

  it('内置智能体：语气下拉禁用并展示跟随说明', async () => {
    const wrapper = await mountForm(stub, {
      agent: agentModel({ is_builtin: true }),
      chatProviders: [],
    })
    expect(toneSelect(wrapper).props('disabled')).toBe(true)
    expect(wrapper.find('[data-testid="agent-tone"]').text()).toContain(
      '内置智能体跟随你在「对话偏好」里设置的回复语气',
    )
    expect(wrapper.find('[data-testid="agent-tone-custom"]').exists()).toBe(false)
  })
})
