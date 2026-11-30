import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import { toast } from 'vue-sonner'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import ChatSettingsView from '@/views/settings/ChatSettingsView.vue'

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function mountView() {
  return mount(ChatSettingsView, {
    global: { plugins: [createPinia(), i18n] },
  })
}

beforeEach(() => {
  document.body.innerHTML = ''
})

describe('对话偏好设置页 · 回复语气', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.on('GET', '/auth/preferences', () => envelope({ tone: 'auto', tone_custom: '' }))
    stub.on('PUT', '/auth/preferences', () => envelope({ tone: 'auto', tone_custom: '' }))
  })

  afterEach(() => {
    stub.restore()
    vi.clearAllMocks()
  })

  it('进入页面用 GET /auth/preferences 回填当前语气', async () => {
    stub.on('GET', '/auth/preferences', () => envelope({ tone: 'gentle', tone_custom: '' }))
    const wrapper = mountView()
    await flushPromises()

    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/auth/preferences', method: 'GET' })
    expect(wrapper.find('[data-testid="tone-option-gentle"]').attributes('aria-checked')).toBe(
      'true',
    )
    // 其它选项未选中
    expect(wrapper.find('[data-testid="tone-option-warm"]').attributes('aria-checked')).toBe(
      'false',
    )
  })

  it('展示全部七个语气选项与生效范围说明', async () => {
    const wrapper = mountView()
    await flushPromises()

    for (const value of ['auto', 'warm', 'professional', 'concise', 'playful', 'gentle', 'custom']) {
      expect(wrapper.find(`[data-testid="tone-option-${value}"]`).exists()).toBe(true)
    }
    expect(wrapper.text()).toContain('按我消息里的状态自动调整语气')
    expect(wrapper.text()).toContain('对所有对话生效（包括主对话）')
    expect(wrapper.text()).toContain('以智能体为准')
  })

  it('点选切换语气，选「自定义」时出现描述输入框，其余取值下不出现', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="tone-custom-input"]').exists()).toBe(false)
    await wrapper.find('[data-testid="tone-option-custom"]').trigger('click')
    expect(wrapper.find('[data-testid="tone-custom-input"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="tone-option-custom"]').attributes('aria-checked')).toBe(
      'true',
    )

    await wrapper.find('[data-testid="tone-option-concise"]').trigger('click')
    expect(wrapper.find('[data-testid="tone-custom-input"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="tone-option-concise"]').attributes('aria-checked')).toBe(
      'true',
    )
  })

  it('自定义描述去空白后为空时阻止保存并就地提示', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('[data-testid="tone-option-custom"]').trigger('click')
    await wrapper.find('[data-testid="tone-custom-input"]').setValue('   ')
    await wrapper.find('[data-testid="tone-save"]').trigger('click')
    await flushPromises()

    expect(stub.calls.some((c) => c.method === 'PUT')).toBe(false)
    expect(wrapper.text()).toContain('选择自定义语气时，请填写语气描述')
  })

  it('保存成功：PUT 请求体 snake_case（含全部键），toast 提示并按服务端归一结果回填', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('[data-testid="tone-option-custom"]').trigger('click')
    await wrapper.find('[data-testid="tone-custom-input"]').setValue('  像耐心的向导  ')
    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'custom', tone_custom: '像耐心的向导', debug_mode: false }),
    )
    await wrapper.find('[data-testid="tone-save"]').trigger('click')
    await flushPromises()

    expect(stub.calls.some((c) => c.method === 'PUT' && c.url === '/api/v1/auth/preferences')).toBe(
      true,
    )
    const put = stub.calls.find((c) => c.method === 'PUT')
    // 整体提交契约：缺省的键会被服务端重置，语气保存也要带上 debug_mode
    expect(put?.body).toEqual({ tone: 'custom', tone_custom: '像耐心的向导', debug_mode: false })
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith('对话偏好已保存')
    // 回填服务端归一后的描述（去掉了首尾空白）
    expect(
      (wrapper.find('[data-testid="tone-custom-input"]').element as HTMLTextAreaElement).value,
    ).toBe('像耐心的向导')
  })

  it('保存失败就地展示原因，不弹成功提示，可直接重试', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('[data-testid="tone-option-warm"]').trigger('click')
    stub.on('PUT', '/auth/preferences', () =>
      jsonResponse(errorEnvelope(10006, '操作太频繁，请稍后再试'), 429),
    )
    await wrapper.find('[data-testid="tone-save"]').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('操作太频繁，请稍后再试')
    expect(vi.mocked(toast.success)).not.toHaveBeenCalled()

    // 重试成功后错误消失
    stub.on('PUT', '/auth/preferences', () => envelope({ tone: 'warm', tone_custom: '' }))
    await wrapper.find('[data-testid="tone-save"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith('对话偏好已保存')
    expect(wrapper.text()).not.toContain('操作太频繁，请稍后再试')
  })

  it('读取偏好失败给出错误与重试，重试成功后回填', async () => {
    stub.on('GET', '/auth/preferences', () => jsonResponse(errorEnvelope(500, '服务暂时不可用'), 500))
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('服务暂时不可用')
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'playful', tone_custom: '', debug_mode: false }),
    )
    const retry = wrapper.findAll('button').find((b) => b.text() === '重试')
    await retry!.trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="tone-option-playful"]').attributes('aria-checked')).toBe(
      'true',
    )
    expect(wrapper.text()).not.toContain('服务暂时不可用')
  })
})

describe('对话偏好设置页 · 调试模式', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: false }),
    )
    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: false }),
    )
  })

  afterEach(() => {
    stub.restore()
    vi.clearAllMocks()
  })

  it('渲染「调试模式」卡片：开关 + 说明文字，反映当前偏好值', async () => {
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: true }),
    )
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="debug-switch"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('true')
    // 说明文字（与语气卡片并列在回复语气下方）
    expect(wrapper.find('[data-testid="debug-label"]').text()).toBe('调试模式')
    expect(wrapper.find('[data-testid="debug-hint"]').text()).toContain('运行轨迹')
    expect(wrapper.find('[data-testid="debug-hint"]').text()).toContain('仅自己可见')

    // 关闭状态下开关未勾选（beforeEach 桩的 debug_mode: false）
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: false }),
    )
    const closed = mountView()
    await flushPromises()
    expect(closed.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('false')
  })

  it('切换调试模式并保存：PUT 提交全部键，成功后按服务端归一结果回填', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('false')
    await wrapper.find('[data-testid="debug-switch"]').trigger('click')
    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('true')

    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: true }),
    )
    await wrapper.find('[data-testid="debug-save"]').trigger('click')
    await flushPromises()

    // 整体提交契约：三个键都在，且保存语气不会重置调试开关、反之亦然
    const put = stub.calls.find((c) => c.method === 'PUT')
    expect(put?.body).toEqual({ tone: 'auto', tone_custom: '', debug_mode: true })
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith('对话偏好已保存')
    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('true')

    // 语气保存同样带全量键：调试模式保持已保存的开启值不被重置
    vi.mocked(toast.success).mockClear()
    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'warm', tone_custom: '', debug_mode: true }),
    )
    await wrapper.find('[data-testid="tone-option-warm"]').trigger('click')
    await wrapper.find('[data-testid="tone-save"]').trigger('click')
    await flushPromises()
    const tonePut = stub.calls.filter((c) => c.method === 'PUT').at(-1)
    expect(tonePut?.body).toEqual({ tone: 'warm', tone_custom: '', debug_mode: true })
    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('true')
  })

  it('调试模式保存失败就地提示，不弹成功提示', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('[data-testid="debug-switch"]').trigger('click')
    stub.on('PUT', '/auth/preferences', () =>
      jsonResponse(errorEnvelope(10006, '操作太频繁，请稍后再试'), 429),
    )
    await wrapper.find('[data-testid="debug-save"]').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('操作太频繁，请稍后再试')
    expect(vi.mocked(toast.success)).not.toHaveBeenCalled()
    // 开关保持用户选择，可直接重试
    expect(wrapper.find('[data-testid="debug-switch"]').attributes('aria-checked')).toBe('true')
  })
})
