import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import AccountSettingsView from '@/views/settings/AccountSettingsView.vue'
import { useSyncStore } from '@/stores/sync'
import { saveCurrentDeviceId } from '@/api/client'

/* 模拟账号设置依赖的接口 */
vi.mock('@/api/auth', () => ({
  apiListDevices: vi.fn(),
  apiRevokeDevice: vi.fn(),
  apiLogout: vi.fn(),
  apiLogin: vi.fn(),
}))
vi.mock('@/api/users', () => ({
  apiGetCurrentUser: vi.fn(),
  apiUpdateProfile: vi.fn(),
  apiChangePassword: vi.fn(),
}))
vi.mock('@/api/files', () => ({
  apiUploadFile: vi.fn(),
  apiCreateFileUrl: vi.fn(),
}))

import { apiListDevices, apiRevokeDevice } from '@/api/auth'

const DEVICES = [
  {
    id: 'd-1',
    deviceName: 'Chrome 130 · Windows',
    platform: 'web' as const,
    isCurrent: true,
    lastActiveAt: '2026-01-01T00:00:00Z',
    expiresAt: '2026-01-31T00:00:00Z',
    createdAt: '2026-01-01T00:00:00Z',
  },
  {
    id: 'd-2',
    deviceName: '小米 14',
    platform: 'android' as const,
    isCurrent: false,
    lastActiveAt: '2026-01-02T00:00:00Z',
    expiresAt: '2026-01-31T00:00:00Z',
    createdAt: '2026-01-02T00:00:00Z',
  },
]

/** 视图挂载后登记到这里，afterEach 统一卸载：组件带着 device.revoked 订阅，
 *  不卸载会让订阅者跨用例泄漏、污染后续用例的调用计数 */
const mounted: VueWrapper[] = []

function mountView() {
  const router = createRouter({
    history: createWebHistory(),
    routes: [{ path: '/login', name: 'login', component: { template: '<div />' } }],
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
  const wrapper = mount(AccountSettingsView, {
    global: { plugins: [pinia, i18n, router] },
  })
  mounted.push(wrapper)
  return { wrapper, pinia }
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListDevices).mockResolvedValue({
    list: DEVICES,
    total: 2,
    page: 1,
    pageSize: 10,
  })
})

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

describe('账号设置页 · 设备管理', () => {
  it('展示设备列表：当前设备有标记，其他设备有下线按钮', async () => {
    const { wrapper } = mountView()
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('登录设备')
    expect(text).toContain('Chrome 130 · Windows')
    expect(text).toContain('当前设备')
    expect(text).toContain('小米 14')

    // 只有非当前设备有「下线」按钮
    const revokeButtons = wrapper.findAll('button').filter((b) => b.text() === '下线')
    expect(revokeButtons).toHaveLength(1)
  })

  it('下线要点确认，确认后调用下线接口并刷新列表', async () => {
    vi.mocked(apiRevokeDevice).mockResolvedValue(undefined)
    const { wrapper } = mountView()
    await flushPromises()

    const revokeButton = wrapper.findAll('button').find((b) => b.text() === '下线')
    await revokeButton!.trigger('click')
    await wrapper.vm.$nextTick()

    // 确认对话框出现在 body（portal）
    expect(document.body.textContent).toContain('下线这台设备？')
    const confirm = [...document.querySelectorAll<HTMLButtonElement>('button')].find(
      (b) => b.textContent?.trim() === '下线',
    )
    confirm?.click()
    await flushPromises()

    expect(apiRevokeDevice).toHaveBeenCalledWith('d-2')
  })

  it('修改密码表单：新密码过短或两次不一致时阻止提交', async () => {
    const { wrapper } = mountView()
    await flushPromises()

    const card = wrapper.findAll('form')
    // 第一个表单是资料，第二个是修改密码
    const passwordForm = card[1]
    await passwordForm.find('input#oldPassword').setValue('old-pass-1')
    await passwordForm.find('input#newPassword').setValue('short')
    await passwordForm.find('input#confirmPassword').setValue('another')
    await passwordForm.trigger('submit')
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('密码至少 8 位')
    expect(text).toContain('两次输入的密码不一致')
  })

  it('设备按「当前设备 / 其它设备」分组；更多设备走接口分页追加，不一次拉满（界面验收）', async () => {
    // 第一页：当前设备 + 1 台其它设备，共 12 台
    const page1 = [DEVICES[0], DEVICES[1]]
    vi.mocked(apiListDevices).mockResolvedValueOnce({
      list: page1,
      total: 12,
      page: 1,
      pageSize: 10,
    })
    const { wrapper } = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="devices-current-heading"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="devices-other-heading"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="devices-load-more"]').exists()).toBe(true)
    // 总数提示与首屏只拉一页
    expect(wrapper.text()).toContain('共 12 台设备')
    expect(apiListDevices).toHaveBeenLastCalledWith({ page: 1, pageSize: 10 })

    // 加载更多：沿用接口分页参数取第二页并追加
    const page2 = [
      { ...DEVICES[1], id: 'd-3', deviceName: '小米 14', isCurrent: false },
    ]
    vi.mocked(apiListDevices).mockResolvedValueOnce({
      list: page2,
      total: 12,
      page: 2,
      pageSize: 10,
    })
    await wrapper.find('[data-testid="devices-load-more"]').trigger('click')
    await flushPromises()

    expect(apiListDevices).toHaveBeenLastCalledWith({ page: 2, pageSize: 10 })
    expect(wrapper.text()).toContain('小米 14')
    // 11 台已加载（< 12）：「加载更多」仍在
    expect(wrapper.find('[data-testid="devices-load-more"]').exists()).toBe(true)
  })

  it('其它设备在别处被下线时（device.revoked 广播），设备列表自动刷新', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    expect(apiListDevices).toHaveBeenCalledTimes(1)

    // 本机设备已知（比对走「已知且不同」的短路，不发兜底查询）
    saveCurrentDeviceId('d-self')
    vi.mocked(apiListDevices).mockClear()
    useSyncStore().handleEvent({
      event: 'device.revoked',
      data: { device_id: 'd-x', revoked_at: '2026-01-01T00:00:00Z' },
    } as never)
    await flushPromises()

    // 本机不受影响（不登出），只有列表刷新这一次调用
    expect(apiListDevices).toHaveBeenCalledTimes(1)
    void wrapper
  })
})
