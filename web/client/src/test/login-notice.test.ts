import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'

import LoginView from '@/views/LoginView.vue'

/* 模拟公告接口：登录页加载时拉一次 /system/notice，非空显示、失败静默 */
vi.mock('@/api/system', () => ({ apiGetSystemNotice: vi.fn() }))

import { apiGetSystemNotice } from '@/api/system'

async function mountLogin() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/login', name: 'login', component: LoginView },
      { path: '/:pathMatch(.*)*', name: 'fallback', component: { template: '<div />' } },
    ],
  })
  await router.push('/login')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  return mount(LoginView, {
    global: { plugins: [createPinia(), i18n, router] },
    attachTo: document.body,
  })
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiGetSystemNotice).mockResolvedValue('')
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.clearAllMocks()
})

describe('登录页公告', () => {
  it('非空公告显示在表单上方', async () => {
    vi.mocked(apiGetSystemNotice).mockResolvedValue('系统将于周日晚间升级')
    const wrapper = await mountLogin()
    await flushPromises()

    const notice = wrapper.find('[data-testid="login-notice"]')
    expect(notice.exists()).toBe(true)
    expect(notice.text()).toContain('系统将于周日晚间升级')
    // 公告在登录表单之前
    expect(notice.element.nextSibling).toBe(wrapper.find('form').element)
    expect(apiGetSystemNotice).toHaveBeenCalledTimes(1)
  })

  it('空公告不渲染公告区', async () => {
    const wrapper = await mountLogin()
    await flushPromises()

    expect(wrapper.find('[data-testid="login-notice"]').exists()).toBe(false)
    expect(wrapper.find('form').exists()).toBe(true)
  })

  it('公告按纯文本渲染：含标签与事件属性的文本原样显示，不产生真实元素', async () => {
    // 载荷带真实可触发的注入向量（onerror 事件属性），插值必须把它转义成纯文本
    vi.mocked(apiGetSystemNotice).mockResolvedValue('<b>重要</b><img src=x onerror=alert(1)>')
    const wrapper = await mountLogin()
    await flushPromises()

    const notice = wrapper.find('[data-testid="login-notice"]')
    expect(notice.text()).toBe('<b>重要</b><img src=x onerror=alert(1)>')
    expect(notice.element.innerHTML).toContain('&lt;img')
    expect(notice.find('b').exists()).toBe(false)
    expect(notice.find('img').exists()).toBe(false)
  })

  it('接口失败静默：不渲染公告，也不影响登录表单', async () => {
    vi.mocked(apiGetSystemNotice).mockRejectedValue(new Error('网络中断'))
    const wrapper = await mountLogin()
    await flushPromises()

    expect(wrapper.find('[data-testid="login-notice"]').exists()).toBe(false)
    expect(wrapper.find('form').exists()).toBe(true)
    // 表单可正常填写
    const email = wrapper.find('#email')
    expect(email.exists()).toBe(true)
  })
})
