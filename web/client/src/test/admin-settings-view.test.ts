import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, type Component } from 'vue'
import zhCN from '@/locales/zh-CN'
import AdminSettingsView from '@/views/AdminSettingsView.vue'
import { ApiError } from '@/api/client'
import type { SystemSettings } from '@/api/system'

/* 模拟系统设置接口，断言回填、保存载荷与就地提示 */
vi.mock('@/api/system', () => ({
  apiGetAdminSettings: vi.fn(),
  apiUpdateAdminSettings: vi.fn(),
}))

import { apiGetAdminSettings, apiUpdateAdminSettings } from '@/api/system'

const SETTINGS: SystemSettings = {
  loginNotice: '系统将于周日晚间升级',
}

function mountView<T extends Component>(component: T) {
  const router = createRouter({
    history: createMemoryHistory(),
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
  return mount(component, {
    global: { plugins: [createPinia(), i18n, router] },
  })
}

/**
 * onBeforeRouteLeave 只有在组件作为当前路由组件渲染时才会触发：
 * 这里用 RouterView 壳把设置页真正挂到路由上再做离开拦截的断言。
 */
async function mountNavigable() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/admin/settings', name: 'admin-settings', component: AdminSettingsView },
      { path: '/other', name: 'other', component: { template: '<div>other</div>' } },
    ],
  })
  await router.push('/admin/settings')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const shell = defineComponent({ template: '<router-view />' })
  const wrapper = mount(shell, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiGetAdminSettings).mockResolvedValue(SETTINGS)
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.restoreAllMocks()
  vi.clearAllMocks()
})

describe('系统设置页', () => {
  it('读取后回填：公告文本进多行框，两个开关按设置置位', async () => {
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    expect(apiGetAdminSettings).toHaveBeenCalledTimes(1)
    const textarea = wrapper.find('[data-testid="setting-login-notice"]')
    expect((textarea.element as HTMLTextAreaElement).value).toBe(SETTINGS.loginNotice)
    expect(textarea.attributes('maxlength')).toBe('500')
    // 字数统计跟随文本长度
    expect(wrapper.text()).toContain(`${SETTINGS.loginNotice.length} / 500`)
  })

  it('保存载荷是当前表单值，成功后就地提示', async () => {
    vi.mocked(apiUpdateAdminSettings).mockResolvedValue(SETTINGS)
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    await wrapper.find('[data-testid="settings-save"]').trigger('click')
    await flushPromises()

    expect(apiUpdateAdminSettings).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiUpdateAdminSettings).mock.calls[0][0]).toEqual({
      loginNotice: SETTINGS.loginNotice,
    })
    expect(wrapper.find('[data-testid="settings-save-success"]').exists()).toBe(true)
  })

  it('公告超过 500 字时禁止保存并就地提示，不发请求', async () => {
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    // 直接对 textarea 置超长值（浏览器 maxlength 会截断，这里模拟绕过 UI 的输入）
    const textarea = wrapper.find('[data-testid="setting-login-notice"]')
    ;(textarea.element as HTMLTextAreaElement).value = 'a'.repeat(501)
    textarea.element.dispatchEvent(new Event('input'))
    await flushPromises()
    await wrapper.find('[data-testid="settings-save"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="setting-notice-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('不能超过 500 字')
    expect(apiUpdateAdminSettings).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="settings-save-success"]').exists()).toBe(false)
  })

  it('保存失败时就地展示服务端文案，不显示成功提示', async () => {
    vi.mocked(apiUpdateAdminSettings).mockRejectedValue(
      new ApiError('设置 login_notice 不能超过 500 字', 422, '15300'),
    )
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    await wrapper.find('[data-testid="settings-save"]').trigger('click')
    await flushPromises()

    const failure = wrapper.find('[data-testid="settings-save-error"]')
    expect(failure.exists()).toBe(true)
    expect(failure.text()).toContain('设置 login_notice 不能超过 500 字')
    expect(wrapper.find('[data-testid="settings-save-success"]').exists()).toBe(false)
  })

  it('读取失败时展示错误，而不是渲染空表单', async () => {
    vi.mocked(apiGetAdminSettings).mockRejectedValue(new ApiError('需要管理员权限', 403, '11111'))
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    expect(wrapper.text()).toContain('需要管理员权限')
    expect(wrapper.find('[data-testid="settings-save"]').exists()).toBe(false)
    // 提供「重试」，修好网络/权限后不用整页刷新
    expect(wrapper.find('[data-testid="settings-retry"]').exists()).toBe(true)
    vi.mocked(apiGetAdminSettings).mockResolvedValue(SETTINGS)
    await wrapper.find('[data-testid="settings-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="settings-save"]').exists()).toBe(true)
  })

  it('改动未保存时显示「有未保存的修改」，保存成功后消失', async () => {
    vi.mocked(apiUpdateAdminSettings).mockResolvedValue(SETTINGS)
    const wrapper = mountView(AdminSettingsView)
    await flushPromises()

    expect(wrapper.find('[data-testid="settings-dirty"]').exists()).toBe(false)
    // 开关已随全局渠道移除：用公告文本制造脏状态
    const textarea = wrapper.find('[data-testid="setting-login-notice"]')
    ;(textarea.element as HTMLTextAreaElement).value = SETTINGS.loginNotice + '!'
    await textarea.trigger('input')
    expect(wrapper.find('[data-testid="settings-dirty"]').exists()).toBe(true)

    await wrapper.find('[data-testid="settings-save"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="settings-dirty"]').exists()).toBe(false)
  })

  it('带着未保存的修改离开页面先确认：拒绝则留在本页，确认才放行', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { wrapper, router } = await mountNavigable()
    await flushPromises()

    const textarea = wrapper.find('[data-testid="setting-login-notice"]')
    ;(textarea.element as HTMLTextAreaElement).value = SETTINGS.loginNotice + '!'
    await textarea.trigger('input')

    await router.push('/other')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    // 用户取消：留在设置页
    expect(router.currentRoute.value.name).toBe('admin-settings')

    confirmSpy.mockReturnValue(true)
    await router.push('/other')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('other')
    wrapper.unmount()
  })

  it('没有改动时离开页面不弹确认', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { wrapper, router } = await mountNavigable()
    await flushPromises()

    await router.push('/other')
    await flushPromises()
    expect(confirmSpy).not.toHaveBeenCalled()
    expect(router.currentRoute.value.name).toBe('other')
    wrapper.unmount()
  })
})
