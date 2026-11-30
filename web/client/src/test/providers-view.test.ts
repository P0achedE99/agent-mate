import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import type { Component } from 'vue'
import zhCN from '@/locales/zh-CN'
import ProvidersSettingsView from '@/views/settings/ProvidersSettingsView.vue'
import ProviderFormDialog from '@/components/providers/ProviderFormDialog.vue'
import ProviderTestDialog from '@/components/providers/ProviderTestDialog.vue'
import { Select } from '@/components/ui'
import type { Provider } from '@/api/providers'

/* 模拟服务渠道接口，断言页面动作触发了正确的调用 */
vi.mock('@/api/providers', () => ({
  apiListProviders: vi.fn(),
  apiCreateProvider: vi.fn(),
  apiUpdateProvider: vi.fn(),
  apiDeleteProvider: vi.fn(),
  apiTestProvider: vi.fn(),
}))
vi.mock('@/api/usage', () => ({ apiGetUsageBillingStatus: vi.fn() }))

import {
  apiCreateProvider,
  apiDeleteProvider,
  apiListProviders,
  apiTestProvider,
  apiUpdateProvider,
} from '@/api/providers'
import { apiGetUsageBillingStatus } from '@/api/usage'
import { ApiError } from '@/api/client'
import type { UserProfile } from '@/api/auth'
import { useAuthStore } from '@/stores/auth'

/** 渠道页一定在登录态下使用；11208 的会话标记绑定用户 ID，测试里挂同一个用户 */
const TEST_USER: UserProfile = {
  id: 'u-1',
  email: 'u@example.com',
  nickname: '普通用户',
  avatarFileId: null,
  role: 'user',
  status: 'active',
  mustChangePassword: false,
  createdAt: '2026-01-01T00:00:00Z',
}

const PROVIDER: Provider = {
  id: 'p-1',
  name: '我的智谱渠道',
  type: 'openai_compatible',
  baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
  apiKeyMasked: 'aB****xZ',
  capabilities: ['chat', 'embedding'],
  models: [{ modelId: 'glm-4-plus', displayName: '智谱清言', capabilities: ['chat'] }],
  speechVoice: null,
  isDefault: false,
  status: 'enabled',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

/** 具备语音合成能力的渠道：卡片展示默认音色、表单出现「默认音色」下拉 */
const TTS_PROVIDER: Provider = {
  ...PROVIDER,
  id: 'p-tts',
  name: '语音渠道',
  capabilities: ['chat', 'tts'],
  models: [],
  speechVoice: 'tide',
}

function mountView<T extends Component>(component: T, props?: Record<string, unknown>) {
  const router = createRouter({
    history: createWebHistory(),
    routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
  })
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const pinia = createPinia()
  setActivePinia(pinia)
  useAuthStore(pinia).setUser(TEST_USER)
  return mount(component, {
    props: props as never,
    global: { plugins: [pinia, i18n, router] },
  })
}

/** 对话框内容经 Teleport 挂到 body，从 document 侧查找控件 */
function bodyEl<T extends Element>(selector: string): T | null {
  return document.body.querySelector<T>(selector)
}

function bodyButton(text: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (b) => b.textContent?.trim() === text,
  )
}

async function setBodyValue(selector: string, value: string) {
  const el = bodyEl<HTMLInputElement>(selector)
  if (!el) throw new Error(`找不到控件：${selector}`)
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

async function submitBodyForm() {
  const form = bodyEl<HTMLFormElement>('form')
  if (!form) throw new Error('找不到表单')
  form.dispatchEvent(new Event('submit', { cancelable: true }))
  await flushPromises()
}

/** 按能力中文名找能力区里对应的复选框按钮 */
function capabilityCheckbox(label: string): HTMLButtonElement | undefined {
  const fieldset = bodyEl('[data-testid="capabilities-fieldset"]')
  const row = [...(fieldset?.querySelectorAll('label') ?? [])].find((l) =>
    l.textContent?.includes(label),
  )
  return row?.querySelector<HTMLButtonElement>('button') ?? undefined
}

/** 默认音色下拉无法在 jsdom 里可靠地模拟原生下拉交互：直接对 Select 组件发 update */
function pickSpeechVoice(wrapper: ReturnType<typeof mountView>, value: string) {
  const select = wrapper.findAllComponents(Select).find((s) => s.props('ariaLabel') === '默认音色')
  if (!select) throw new Error('找不到默认音色下拉（语音合成能力未勾选？）')
  select.vm.$emit('update:modelValue', value)
}

beforeEach(() => {
  document.body.innerHTML = ''
  sessionStorage.clear()
  vi.mocked(apiListProviders).mockResolvedValue({
    list: [PROVIDER],
    total: 1,
    page: 1,
    pageSize: 20,
  })
  vi.mocked(apiGetUsageBillingStatus).mockResolvedValue([])
})

afterEach(() => {
  sessionStorage.clear()
  vi.clearAllMocks()
})

describe('服务渠道页', () => {
  it('列表以卡片展示名称、类型、能力、掩码与模型数量', async () => {
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('我的智谱渠道')
    expect(text).toContain('OpenAI 兼容')
    expect(text).toContain('对话')
    expect(text).toContain('向量')
    expect(text).toContain('aB****xZ')
    expect(text).toContain('1 个模型')
  })

  it('空状态解释渠道是什么并提供预置厂商按钮', async () => {
    vi.mocked(apiListProviders).mockResolvedValue({
      list: [],
      total: 0,
      page: 1,
      pageSize: 20,
    })
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('还没有服务渠道')
    expect(text).toContain('智谱 GLM')
    expect(text).toContain('DeepSeek 工具')
    expect(text).toContain('硅基流动')
    expect(text).toContain('OpenAI 兼容')
  })

  it('删除要点确认，确认后调用删除接口', async () => {
    vi.mocked(apiDeleteProvider).mockResolvedValue(undefined)
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    // 点卡片上的删除按钮打开确认框
    const cardDelete = wrapper.findAll('button').find((b) => b.text() === '删除')
    await cardDelete!.trigger('click')
    await wrapper.vm.$nextTick()

    // 对话框经 portal 渲染在 body 上
    expect(document.body.textContent).toContain('删除这个渠道？')
    expect(document.body.textContent).toContain('我的智谱渠道')

    const confirm = bodyButton('删除')
    confirm?.click()
    await flushPromises()

    expect(apiDeleteProvider).toHaveBeenCalledWith('p-1')
  })
})

describe('渠道对账状态（usage-billing）', () => {
  it('supported=true 显示「实际消耗 · 已接入」，pending>0 追加「N 次待对账」', async () => {
    vi.mocked(apiGetUsageBillingStatus).mockResolvedValue([
      {
        providerId: 'p-1',
        providerName: '我的智谱渠道',
        supported: true,
        currency: 'CNY',
        lastSyncedAt: '2026-11-28T00:00:00Z',
        pendingCalls: 3,
      },
    ])
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    const status = wrapper.find('[data-testid="provider-billing-p-1"]')
    expect(status.exists()).toBe(true)
    expect(status.text()).toContain('实际消耗 · 已接入')
    expect(wrapper.find('[data-testid="provider-billing-pending-p-1"]').text()).toContain(
      '3 次待对账',
    )
    wrapper.unmount()
  })

  it('supported=false 显示不支持说明；未探测（null）不显示状态', async () => {
    vi.mocked(apiGetUsageBillingStatus).mockResolvedValue([
      {
        providerId: 'p-1',
        providerName: '我的智谱渠道',
        supported: false,
        currency: null,
        lastSyncedAt: null,
        pendingCalls: 0,
      },
    ])
    const unsupported = mountView(ProvidersSettingsView)
    await flushPromises()
    expect(unsupported.find('[data-testid="provider-billing-p-1"]').text()).toContain('不支持')
    expect(
      unsupported.find('[data-testid="provider-billing-pending-p-1"]').exists(),
    ).toBe(false)
    unsupported.unmount()

    vi.mocked(apiGetUsageBillingStatus).mockResolvedValue([
      {
        providerId: 'p-1',
        providerName: '我的智谱渠道',
        supported: null,
        currency: null,
        lastSyncedAt: null,
        pendingCalls: 0,
      },
    ])
    const unprobed = mountView(ProvidersSettingsView)
    await flushPromises()
    expect(unprobed.find('[data-testid="provider-billing-p-1"]').exists()).toBe(false)
    unprobed.unmount()
  })

  it('对账状态接口失败静默：渠道卡片照常展示', async () => {
    vi.mocked(apiGetUsageBillingStatus).mockRejectedValue(new Error('网络中断'))
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    expect(wrapper.find('[data-testid="provider-billing-p-1"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('我的智谱渠道')
    wrapper.unmount()
  })
})

describe('服务渠道表单校验', () => {
  it('名称必填、地址格式校验，不合法时不发请求', async () => {
    mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()

    await submitBodyForm()
    expect(document.body.textContent).toContain('请输入渠道名称')
    expect(document.body.textContent).toContain('请输入接口地址')
    expect(apiCreateProvider).not.toHaveBeenCalled()

    await setBodyValue('#provider-name', '测试渠道')
    await setBodyValue('#provider-base-url', 'not-a-url')
    await submitBodyForm()
    expect(document.body.textContent).toContain('地址需要以 http:// 或 https:// 开头')
    expect(apiCreateProvider).not.toHaveBeenCalled()
  })

  it('合法提交后调用新建接口并带上勾选的能力', async () => {
    vi.mocked(apiCreateProvider).mockResolvedValue(PROVIDER)
    mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()

    await setBodyValue('#provider-name', '测试渠道')
    await setBodyValue('#provider-base-url', 'https://api.example.com/v1')
    // 勾选能力区第一个复选框（对话）
    bodyEl<HTMLButtonElement>('[data-testid="capabilities-fieldset"] button')?.click()
    await flushPromises()
    await submitBodyForm()

    expect(apiCreateProvider).toHaveBeenCalled()
    const input = vi.mocked(apiCreateProvider).mock.calls[0][0]
    expect(input.name).toBe('测试渠道')
    expect(input.baseUrl).toBe('https://api.example.com/v1')
    expect(input.capabilities).toContain('chat')
  })
})

describe('渠道默认音色（speech_voice）', () => {
  it('卡片用小字展示默认音色；未设置的渠道不展示', async () => {
    vi.mocked(apiListProviders).mockResolvedValue({
      list: [PROVIDER, TTS_PROVIDER],
      total: 2,
      page: 1,
      pageSize: 20,
    })
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    const card = wrapper.find('[data-testid="my-provider-p-tts"]')
    expect(card.find('[data-testid="provider-speech-voice-p-tts"]').text()).toBe('默认音色：潮汐')
    expect(wrapper.find('[data-testid="provider-speech-voice-p-1"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('未勾选语音合成时不出现默认音色下拉，勾选后出现且缺省为「不设置」', async () => {
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()
    expect(bodyEl('[data-testid="provider-speech-voice-field"]')).toBeNull()

    capabilityCheckbox('语音合成')?.click()
    await flushPromises()
    const field = bodyEl('[data-testid="provider-speech-voice-field"]')
    expect(field).not.toBeNull()
    expect(field?.textContent).toContain('不设置（用内置默认：星遥）')
    wrapper.unmount()
  })

  it('新建：设置了默认音色随请求提交；不设置不传该字段', async () => {
    vi.mocked(apiCreateProvider).mockResolvedValue(PROVIDER)

    // 设置为潮汐：请求带 speechVoice
    const withVoice = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()
    await setBodyValue('#provider-name', '语音渠道')
    await setBodyValue('#provider-base-url', 'https://api.example.com/v1')
    capabilityCheckbox('语音合成')?.click()
    await flushPromises()
    pickSpeechVoice(withVoice, 'tide')
    await submitBodyForm()
    expect(vi.mocked(apiCreateProvider).mock.calls[0][0].speechVoice).toBe('tide')
    withVoice.unmount()

    // 不设置：输入里不带 speechVoice
    const withoutVoice = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()
    await setBodyValue('#provider-name', '语音渠道')
    await setBodyValue('#provider-base-url', 'https://api.example.com/v1')
    capabilityCheckbox('语音合成')?.click()
    await flushPromises()
    await submitBodyForm()
    expect(vi.mocked(apiCreateProvider).mock.calls[1][0]).not.toHaveProperty('speechVoice')
    withoutVoice.unmount()
  })

  it('编辑：回填现有默认音色，未改动时不提交该字段', async () => {
    vi.mocked(apiUpdateProvider).mockResolvedValue(TTS_PROVIDER)
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: TTS_PROVIDER })
    await flushPromises()

    const field = bodyEl('[data-testid="provider-speech-voice-field"]')
    expect(field?.textContent).toContain('潮汐（男声）')
    await submitBodyForm()

    expect(apiUpdateProvider).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiUpdateProvider).mock.calls[0][1]).not.toHaveProperty('speechVoice')
    wrapper.unmount()
  })

  it('编辑：改成星遥后提交 speech_voice；改回「不设置」提交 null（清除）', async () => {
    vi.mocked(apiUpdateProvider).mockResolvedValue(TTS_PROVIDER)

    // 改为星遥
    const changed = mountView(ProviderFormDialog, { open: true, provider: TTS_PROVIDER })
    await flushPromises()
    pickSpeechVoice(changed, 'stella')
    await submitBodyForm()
    expect(vi.mocked(apiUpdateProvider).mock.calls[0][1].speechVoice).toBe('stella')
    changed.unmount()

    // 改回不设置：显式 null
    const cleared = mountView(ProviderFormDialog, { open: true, provider: TTS_PROVIDER })
    await flushPromises()
    pickSpeechVoice(cleared, 'none')
    await submitBodyForm()
    expect(vi.mocked(apiUpdateProvider).mock.calls[1][1].speechVoice).toBeNull()
    cleared.unmount()
  })

  it('取消勾选语音合成时自动清空默认音色：随请求提交 null 一并清除', async () => {
    vi.mocked(apiUpdateProvider).mockResolvedValue(TTS_PROVIDER)
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: TTS_PROVIDER })
    await flushPromises()

    capabilityCheckbox('语音合成')?.click()
    await flushPromises()
    expect(bodyEl('[data-testid="provider-speech-voice-field"]')).toBeNull()
    await submitBodyForm()

    const patch = vi.mocked(apiUpdateProvider).mock.calls[0][1]
    expect(patch.speechVoice).toBeNull()
    expect(patch.capabilities).not.toContain('tts')
    wrapper.unmount()
  })

  it('保存返回 422 时把服务端说明就地显示在表单里（对话框不关闭）', async () => {
    vi.mocked(apiCreateProvider).mockRejectedValue(
      new ApiError('speech_voice 仅适用于具备语音合成能力的渠道', 422, '11211'),
    )
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()
    await setBodyValue('#provider-name', '语音渠道')
    await setBodyValue('#provider-base-url', 'https://api.example.com/v1')
    capabilityCheckbox('语音合成')?.click()
    await flushPromises()
    pickSpeechVoice(wrapper, 'tide')
    await submitBodyForm()

    expect(document.body.textContent).toContain('speech_voice 仅适用于具备语音合成能力的渠道')
    expect(document.body.querySelector('form')).not.toBeNull()
    wrapper.unmount()
  })
})

describe('连通性测试对话框', () => {
  it('展示成功结果与耗时', async () => {
    vi.mocked(apiTestProvider).mockResolvedValue({
      success: true,
      capability: 'chat',
      modelId: 'glm-4-plus',
      durationMs: 1234,
      errorMessage: null,
      testedAt: '2026-01-01T00:00:00Z',
    })
    mountView(ProviderTestDialog, { open: true, provider: PROVIDER })
    await flushPromises()

    bodyButton('开始测试')?.click()
    await flushPromises()

    expect(apiTestProvider).toHaveBeenCalledWith('p-1', { capability: 'chat' })
    expect(document.body.textContent).toContain('连接成功')
    expect(document.body.textContent).toContain('耗时 1234 ms')
  })

  it('展示失败原因（后端返回的 message）', async () => {
    vi.mocked(apiTestProvider).mockResolvedValue({
      success: false,
      capability: 'chat',
      modelId: 'glm-4-plus',
      durationMs: 5210,
      errorMessage: '上游返回 401，请检查密钥是否有效',
      testedAt: '2026-01-01T00:00:00Z',
    })
    mountView(ProviderTestDialog, { open: true, provider: PROVIDER })
    await flushPromises()

    bodyButton('开始测试')?.click()
    await flushPromises()

    expect(document.body.textContent).toContain('连接失败')
    expect(document.body.textContent).toContain('上游返回 401，请检查密钥是否有效')
  })
})

describe('渠道分区与启停、默认', () => {
  const DEFAULT_PROVIDER: Provider = { ...PROVIDER, id: 'p-def', name: '默认渠道', isDefault: true }

  it('我的渠道启停开关发 PATCH status 载荷并就地更新', async () => {
    vi.mocked(apiUpdateProvider).mockResolvedValue({ ...PROVIDER, status: 'disabled' })
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    await wrapper.find('[data-testid="provider-status-p-1"]').trigger('click')
    await flushPromises()

    expect(apiUpdateProvider).toHaveBeenCalledWith('p-1', { status: 'disabled' })
    expect(wrapper.find('[data-testid="my-provider-p-1"]').text()).toContain('已停用')
  })

  it('「设为默认」发 PATCH is_default:true；已是默认的渠道显示徽标且无该按钮', async () => {
    vi.mocked(apiListProviders).mockResolvedValue({
      list: [PROVIDER, DEFAULT_PROVIDER],
      total: 2,
      page: 1,
      pageSize: 20,
    })
    vi.mocked(apiUpdateProvider).mockResolvedValue({ ...PROVIDER, isDefault: true })
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    // 默认渠道显示徽标、不显示「设为默认」按钮
    const defCard = wrapper.find('[data-testid="my-provider-p-def"]')
    expect(defCard.find('[data-testid="provider-default-badge"]').exists()).toBe(true)
    expect(defCard.find('[data-testid="provider-set-default-p-def"]').exists()).toBe(false)

    // 非默认渠道点击后发 is_default:true
    await wrapper.find('[data-testid="provider-set-default-p-1"]').trigger('click')
    await flushPromises()
    expect(apiUpdateProvider).toHaveBeenCalledWith('p-1', { isDefault: true })
    expect(wrapper.find('[data-testid="provider-default-badge"]').exists()).toBe(true)
  })

  it('写操作返回 403/11208：就地展示服务端文案并隐藏「新建」按钮（本次会话）', async () => {
    vi.mocked(apiUpdateProvider).mockRejectedValue(
      new ApiError('管理员已关闭用户自配渠道', 403, '11208'),
    )
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(true)

    await wrapper.find('[data-testid="provider-set-default-p-1"]').trigger('click')
    await flushPromises()

    const blocked = wrapper.find('[data-testid="provider-writes-blocked"]')
    expect(blocked.exists()).toBe(true)
    expect(blocked.text()).toContain('管理员已关闭用户自配渠道')
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(false)
    // 本次会话内重新挂载也不出现新建入口；标记绑定触发时的用户 ID
    wrapper.unmount()
    const remounted = mountView(ProvidersSettingsView)
    await flushPromises()
    expect(remounted.find('[data-testid="provider-create"]').exists()).toBe(false)
    const mark = sessionStorage.getItem('am.provider-writes-blocked')
    expect(mark).toContain('"userId":"u-1"')
    remounted.unmount()
  })

  it('写操作的其它错误（非 11208）不隐藏新建按钮', async () => {
    vi.mocked(apiUpdateProvider).mockRejectedValue(new ApiError('渠道名称已存在', 422, '11201'))
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    await wrapper.find('[data-testid="provider-set-default-p-1"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="provider-writes-blocked"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(true)
  })

  it('删除遇 403/11208 同样隐藏新建入口并展示服务端文案', async () => {
    vi.mocked(apiDeleteProvider).mockRejectedValue(
      new ApiError('管理员已关闭用户自配渠道', 403, '11208'),
    )
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    const cardDelete = wrapper.findAll('button').find((b) => b.text() === '删除')
    await cardDelete!.trigger('click')
    await flushPromises()
    bodyButton('删除')
    document
      .querySelector<HTMLButtonElement>('[data-testid="provider-delete-confirm"]')
      ?.click()
    await flushPromises()

    expect(wrapper.find('[data-testid="provider-writes-blocked"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(false)
  })
})

describe('审查修复：默认切换、启停回滚、重新检查、停用全局禁测、密钥清空', () => {
  it('设为默认后原默认渠道的徽标消失、按钮恢复（不能两块同时显示默认）', async () => {
    const A: Provider = { ...PROVIDER, id: 'p-a', name: '渠道A', isDefault: true }
    const B: Provider = { ...PROVIDER, id: 'p-b', name: '渠道B', isDefault: false }
    // 设默认会清掉原默认的标记而响应只含一条：第一次列表是旧状态，刷新后是新状态
    vi.mocked(apiListProviders)
      .mockResolvedValueOnce({ list: [A, B], total: 2, page: 1, pageSize: 20 })
      .mockResolvedValue({
        list: [
          { ...A, isDefault: false },
          { ...B, isDefault: true },
        ],
        total: 2,
        page: 1,
        pageSize: 20,
      })
    vi.mocked(apiUpdateProvider).mockResolvedValue({ ...B, isDefault: true })
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    // 初始：A 有徽标且无「设为默认」按钮，B 反之
    const aCard = wrapper.find('[data-testid="my-provider-p-a"]')
    expect(aCard.find('[data-testid="provider-default-badge"]').exists()).toBe(true)
    expect(aCard.find('[data-testid="provider-set-default-p-a"]').exists()).toBe(false)
    expect(
      wrapper
        .find('[data-testid="my-provider-p-b"]')
        .find('[data-testid="provider-default-badge"]')
        .exists(),
    ).toBe(false)

    await wrapper.find('[data-testid="provider-set-default-p-b"]').trigger('click')
    await flushPromises()

    expect(apiUpdateProvider).toHaveBeenCalledWith('p-b', { isDefault: true })
    // 刷新后：B 有徽标；A 徽标消失且「设为默认」按钮回来
    expect(
      wrapper
        .find('[data-testid="my-provider-p-b"]')
        .find('[data-testid="provider-default-badge"]')
        .exists(),
    ).toBe(true)
    const aCardAfter = wrapper.find('[data-testid="my-provider-p-a"]')
    expect(aCardAfter.find('[data-testid="provider-default-badge"]').exists()).toBe(false)
    expect(aCardAfter.find('[data-testid="provider-set-default-p-a"]').exists()).toBe(true)
  })

  it('启停失败时保持原状态（成功才改本地，不做预翻转）', async () => {
    vi.mocked(apiUpdateProvider).mockRejectedValue(
      new ApiError('服务暂时不可用（HTTP 503）', 503, 'server_busy'),
    )
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()

    await wrapper.find('[data-testid="provider-status-p-1"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="my-provider-p-1"]').text()).toContain('已启用')
    expect(wrapper.find('[data-testid="my-provider-p-1"]').text()).not.toContain('已停用')
  })

  it('「重新检查」清掉 11208 标记并重新拉列表，管理员放开后新建入口恢复', async () => {
    vi.mocked(apiUpdateProvider).mockRejectedValue(
      new ApiError('管理员已关闭用户自配渠道', 403, '11208'),
    )
    const wrapper = mountView(ProvidersSettingsView)
    await flushPromises()
    await wrapper.find('[data-testid="provider-set-default-p-1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(false)

    await wrapper.find('[data-testid="provider-writes-recheck"]').trigger('click')
    await flushPromises()

    expect(apiListProviders).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="provider-writes-blocked"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="provider-create"]').exists()).toBe(true)
    expect(sessionStorage.getItem('am.provider-writes-blocked')).toBeNull()
  })

  it('保存成功后密钥输入框被清空：重新打开不再携带明文', async () => {
    vi.mocked(apiCreateProvider).mockResolvedValue(PROVIDER)
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()

    await setBodyValue('#provider-name', '测试渠道')
    await setBodyValue('#provider-base-url', 'https://api.example.com/v1')
    bodyEl<HTMLButtonElement>('[data-testid="capabilities-fieldset"] button')?.click()
    await flushPromises()
    await setBodyValue('#provider-api-key', 'unit-test-secret')
    await submitBodyForm()
    await flushPromises()

    expect(apiCreateProvider).toHaveBeenCalledTimes(1)
    // 成功关框后重新打开（同一组件实例）：密钥框必须是空的
    await wrapper.setProps({ open: true })
    await flushPromises()
    expect(bodyEl<HTMLInputElement>('#provider-api-key')?.value).toBe('')
  })

  it('取消关闭对话框后密钥也不留在内存', async () => {
    const wrapper = mountView(ProviderFormDialog, { open: true, provider: null, preset: null })
    await flushPromises()

    await setBodyValue('#provider-api-key', 'unit-test-secret')
    // 模拟点取消：open 变 false（关闭分支清空），再重新打开
    await wrapper.setProps({ open: false })
    await flushPromises()
    await wrapper.setProps({ open: true })
    await flushPromises()

    expect(bodyEl<HTMLInputElement>('#provider-api-key')?.value).toBe('')
  })
})
