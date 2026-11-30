import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { envelope, installFetchStub } from './helpers'
import LoginView from '@/views/LoginView.vue'
import { safeInternalRedirect } from '@/lib/redirect'

/** 登录/注册页的挂载壳：i18n + 路由 + pinia */
function mountView(component: typeof LoginView) {
  const router = createRouter({
    history: createWebHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/login', name: 'login', component: { template: '<div />' } },
      { path: '/register', name: 'register', component: { template: '<div />' } },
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
  const pinia = createPinia()
  const wrapper = mount(component, {
    global: { plugins: [pinia, i18n, router] },
  })
  return { wrapper, router, pinia }
}

async function submitForm(wrapper: ReturnType<typeof mount>) {
  await wrapper.find('form').trigger('submit')
  await wrapper.vm.$nextTick()
}

describe('登录页校验', () => {
  it('邮箱格式不正确与密码过短分别给出提示，不发请求', async () => {
    const { wrapper } = mountView(LoginView)

    await wrapper.find('input#email').setValue('not-an-email')
    await wrapper.find('input[type="password"]').setValue('short')
    await submitForm(wrapper)

    const text = wrapper.text()
    expect(text).toContain('邮箱格式不正确')
    expect(text).toContain('密码至少 8 位')
  })

  it('填写合法后回车提交即触发登录（submit 事件路径）', async () => {
    const { wrapper } = mountView(LoginView)
    await wrapper.find('input#email').setValue('user@example.com')
    await wrapper.find('input[type="password"]').setValue('password-8')
    await submitForm(wrapper)
    // 提交进入了登录流程（按钮进入 loading），错误提示不出现
    expect(wrapper.text()).not.toContain('邮箱格式不正确')
    expect(wrapper.find('button[type="submit"]').attributes('aria-busy')).toBe('true')
  })
})

describe('redirect 的站内校验（P3）', () => {
  it('safeInternalRedirect：只接受以单个 / 开头的站内路径', () => {
    expect(safeInternalRedirect('/c/abc')).toBe('/c/abc')
    expect(safeInternalRedirect('/stats?x=1')).toBe('/stats?x=1')
    // 协议相对地址（//evil.com）、反斜杠变体（\evil.example 会当同源路径落 404）与外链回首页
    expect(safeInternalRedirect('//evil.com')).toBe('/')
    expect(safeInternalRedirect('/\\evil.example')).toBe('/')
    expect(safeInternalRedirect('https://evil.com')).toBe('/')
    expect(safeInternalRedirect('javascript:alert(1)')).toBe('/')
    expect(safeInternalRedirect('')).toBe('/')
    // 回跳循环路径归一为首页；带 query / hash 也按路径部分比较
    expect(safeInternalRedirect('/login')).toBe('/')
    expect(safeInternalRedirect('/login?x')).toBe('/')
    expect(safeInternalRedirect('/first-password')).toBe('/')
    expect(safeInternalRedirect('/first-password?x=1#top')).toBe('/')
  })

  it('safeInternalRedirect：含制表符、换行、回车或空格的输入一律回首页', () => {
    // 浏览器解析地址前会先删掉制表符、换行与回车，/\t/evil.example 等价于 //evil.example
    expect(safeInternalRedirect('/\t/evil.example')).toBe('/')
    expect(safeInternalRedirect('/\n/evil.example')).toBe('/')
    expect(safeInternalRedirect('/\r/evil.example')).toBe('/')
    expect(safeInternalRedirect('/ok\t?x=1')).toBe('/')
    expect(safeInternalRedirect('/c/a b')).toBe('/')
    expect(safeInternalRedirect('/c/\u0000abc')).toBe('/')
    expect(safeInternalRedirect('/c/\u007fabc')).toBe('/')
  })

  it('登录成功后只跳站内路径：redirect=//evil.com 被归一为 /', async () => {
    const stub = installFetchStub()
    localStorage.clear()
    try {
      stub.on('POST', '/auth/login', () =>
        envelope({
          token: {
            access_token: 'access-1',
            refresh_token: null,
            token_type: 'Bearer',
            access_token_expires_in: 7200,
            refresh_token_expires_in: 2592000,
          },
          user: {
            id: 'u-1',
            email: 'user@example.com',
            nickname: '小明',
            avatar_file_id: null,
            role: 'user',
            status: 'active',
            created_at: '2026-01-01T00:00:00Z',
          },
        }),
      )
      const { wrapper, router } = mountView(LoginView)
      const replaceSpy = vi.spyOn(router, 'replace')
      await router.push({ path: '/login', query: { redirect: '//evil.com' } })
      await flushPromises()

      await wrapper.find('input#email').setValue('user@example.com')
      await wrapper.find('input[type="password"]').setValue('password-8')
      await submitForm(wrapper)
      await flushPromises()

      expect(replaceSpy).toHaveBeenCalledWith('/')
      expect(replaceSpy).not.toHaveBeenCalledWith('//evil.com')
    } finally {
      stub.restore()
    }
  })
})
