import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import AccountDataSettingsView from '@/views/settings/AccountDataSettingsView.vue'

/* 模拟高危操作接口与存储接口 */
vi.mock('@/api/account', () => ({
  apiExportAccountData: vi.fn(),
  apiClearConversations: vi.fn(),
  apiDeleteAccount: vi.fn(),
  apiGetStorageSummary: vi.fn(),
  apiClearStorage: vi.fn(),
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), info: vi.fn(), error: vi.fn(), warning: vi.fn() },
}))

import {
  apiClearConversations,
  apiClearStorage,
  apiDeleteAccount,
  apiExportAccountData,
  apiGetStorageSummary,
  type StorageSummary,
} from '@/api/account'
import { toast } from 'vue-sonner'

/** 存储概览的缺省桩数据：总额 500MB、已用 50MB、四类别小计 */
function storageStub(): StorageSummary {
  return {
    limitBytes: 500 * 1024 * 1024,
    usedBytes: 50 * 1024 * 1024,
    categories: {
      conversation: { bytes: 40 * 1024 * 1024, count: 8 },
      voice: { bytes: 5 * 1024 * 1024, count: 2 },
      knowledge_base: { bytes: 4 * 1024 * 1024, count: 1 },
      avatar: { bytes: 1024 * 1024, count: 1 },
    },
  }
}

function mountView() {
  const router = createRouter({
    history: createWebHistory(),
    routes: [
      { path: '/login', name: 'login', component: { template: '<div />' } },
      { path: '/c/:conversationId', name: 'conversation', component: { template: '<div />' } },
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
  const wrapper = mount(AccountDataSettingsView, {
    global: { plugins: [createPinia(), i18n, router] },
    attachTo: document.body,
  })
  return { wrapper, router }
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiExportAccountData).mockReset()
  vi.mocked(apiClearConversations).mockReset()
  vi.mocked(apiDeleteAccount).mockReset()
  vi.mocked(apiGetStorageSummary).mockReset()
  vi.mocked(apiClearStorage).mockReset()
  // toast 的调用记录也逐用例清零：断言「未调用」不能被上一用例的提示污染
  vi.mocked(toast.success).mockReset()
  vi.mocked(toast.info).mockReset()
  vi.mocked(toast.error).mockReset()
  vi.mocked(toast.warning).mockReset()
  // 组件挂载即拉取存储概览：默认给一份桩数据
  vi.mocked(apiGetStorageSummary).mockResolvedValue(storageStub())
})
afterEach(() => {
  document.body.innerHTML = ''
})

/** 对话框内容经 portal 挂在 body 上：统一从 document 里找 */
function bodyForm(): HTMLFormElement {
  const el = document.querySelector<HTMLFormElement>('[data-testid="password-dialog"]')
  if (!el) throw new Error('密码对话框未渲染')
  return el
}

async function inputPassword(value: string) {
  const input = bodyForm().querySelector<HTMLInputElement>('input')
  if (!input) throw new Error('密码输入框未渲染')
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

/** 经原生 submit 事件提交表单 */
async function submitForm() {
  bodyForm().dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  await flushPromises()
}

describe('账号与数据页', () => {
  it('渲染四张卡片', () => {
    const { wrapper } = mountView()
    for (const id of ['card-storage', 'card-export', 'card-clear', 'card-delete']) {
      expect(wrapper.find(`[data-testid="${id}"]`).exists()).toBe(true)
    }
    wrapper.unmount()
  })

  it('存储卡片：进度条与四类别小计（已用 / 上限）', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    expect(apiGetStorageSummary).toHaveBeenCalledTimes(1)
    // 整数额度不带 .0（界面验收：500 MB 而不是 500.0 MB）
    expect(wrapper.find('[data-testid="storage-usage"]').text()).toContain('50 MB / 500 MB')
    // 进度条宽度 = 10%（50/500）
    const bar = wrapper.find('[data-testid="storage-progress"]')
    expect(bar.attributes('style')).toContain('10%')
    for (const key of ['conversation', 'voice', 'knowledge_base', 'avatar']) {
      expect(wrapper.find(`[data-testid="storage-${key}"]`).exists()).toBe(true)
    }
    wrapper.unmount()
  })

  it('用量极小时进度条仍有最小可见刻度（界面验收）', async () => {
    vi.mocked(apiGetStorageSummary).mockResolvedValue({
      limitBytes: 500 * 1024 * 1024,
      // 100 KB / 500 MB ≈ 0.02%：四舍五入后为 0，不能让进度条看起来完全没用
      usedBytes: 100 * 1024,
      categories: {
        conversation: { bytes: 100 * 1024, count: 1 },
        voice: { bytes: 0, count: 0 },
        knowledge_base: { bytes: 0, count: 0 },
        avatar: { bytes: 0, count: 0 },
      },
    })
    const { wrapper } = mountView()
    await flushPromises()
    expect(wrapper.find('[data-testid="storage-usage"]').text()).toContain('100 KB / 500 MB')
    const bar = wrapper.find('[data-testid="storage-progress"]')
    expect(bar.attributes('style')).toContain('2%')
    // 无障碍口径仍报真实百分比（0）：aria-valuenow 在 progressbar 容器上
    expect(wrapper.find('[role="progressbar"]').attributes('aria-valuenow')).toBe('0')
    wrapper.unmount()
  })

  it('一键清除：密码确认后循环清到 remaining=0，提示释放量并刷新概览', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    // 第一批清完还有剩余，第二批清完：验证循环与累计
    vi.mocked(apiClearStorage)
      .mockResolvedValueOnce({ releasedBytes: 30 * 1024 * 1024, releasedCount: 5, remaining: 2 })
      .mockResolvedValueOnce({ releasedBytes: 15 * 1024 * 1024, releasedCount: 2, remaining: 0 })
    await wrapper.find('[data-testid="btn-storage-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    await submitForm()
    expect(apiClearStorage).toHaveBeenCalledTimes(2)
    // mock 不走默认参数：断言首参（密码请求体）即可，类别由实现侧默认补齐
    expect(vi.mocked(apiClearStorage).mock.calls[0][0]).toEqual({ password: 'pw' })
    expect(toast.success).toHaveBeenCalledWith('已释放 45.0 MB（7 件文件）')
    // 成功后刷新概览
    await flushPromises()
    expect(apiGetStorageSummary).toHaveBeenCalledTimes(2)
    expect(document.querySelector('[data-testid="password-dialog"]')).toBeNull()
    wrapper.unmount()
  })

  it('一键清除传入知识库 / 头像类别被服务端 422 拒绝（就地展示后端文案）', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    // 客户端恒发可清除类别；这里模拟服务端拒绝（防御性文案透传检查）
    vi.mocked(apiClearStorage).mockRejectedValue(
      new (class extends Error {
        code = '15206'
      })('该存储类别不允许清除，只能清除对话文件与语音；知识库文件请到知识库里删除，头像请在设置中更换'),
    )
    await wrapper.find('[data-testid="btn-storage-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    await submitForm()
    const err = document.querySelector('[data-testid="dialog-error"]')
    expect(err?.textContent).toContain('知识库')
    // 失败路径也刷新概览：部分批次可能已经清掉
    await flushPromises()
    expect(apiGetStorageSummary).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('一键清除整轮零进展时跳出循环并如实提示仍有剩余', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    // 对象删除持续失败：releasedCount 为 0、remaining 不归零
    vi.mocked(apiClearStorage).mockResolvedValue({
      releasedBytes: 0,
      releasedCount: 0,
      remaining: 5,
    })
    await wrapper.find('[data-testid="btn-storage-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    await submitForm()
    // 零进展不再空转 10 轮：只打一次接口
    expect(apiClearStorage).toHaveBeenCalledTimes(1)
    expect(toast.warning).toHaveBeenCalledWith('已清除 0 件，仍有 5 件未清除，请稍后重试')
    expect(toast.success).not.toHaveBeenCalled()
    // 概览仍刷新
    await flushPromises()
    expect(apiGetStorageSummary).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('一键清除 10 轮后仍有剩余时提示「已清除 N 件，仍有 M 件未清除」', async () => {
    const { wrapper } = mountView()
    await flushPromises()
    // 每轮都清掉一些但 remaining 不归零：打满 10 轮后如实提示，不谎报已释放
    vi.mocked(apiClearStorage).mockResolvedValue({
      releasedBytes: 1024,
      releasedCount: 3,
      remaining: 2,
    })
    await wrapper.find('[data-testid="btn-storage-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    await submitForm()
    expect(apiClearStorage).toHaveBeenCalledTimes(10)
    expect(toast.warning).toHaveBeenCalledWith('已清除 30 件，仍有 2 件未清除，请稍后重试')
    expect(toast.success).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('导出：提交请求体是当前密码，成功后提示并关闭', async () => {
    const { wrapper } = mountView()
    vi.mocked(apiExportAccountData).mockImplementation(async (input) => {
      expect(input.password).toBe('pw-123')
    })
    await wrapper.find('[data-testid="btn-export"]').trigger('click')
    await flushPromises()
    await inputPassword('pw-123')
    // 密码框默认是 password 类型（P3-O）
    expect(bodyForm().querySelector('input')?.getAttribute('type')).toBe('password')
    // 显示切换：切换后输入类型变为 text
    const toggle = bodyForm().querySelector<HTMLButtonElement>('button[type="button"]')
    toggle?.click()
    await flushPromises()
    expect(bodyForm().querySelector('input')?.getAttribute('type')).toBe('text')
    await submitForm()
    expect(apiExportAccountData).toHaveBeenCalledTimes(1)
    // 成功提示已发（下载由 api 层触发 blob 保存，见 api-account.test.ts）
    expect(toast.success).toHaveBeenCalled()
    wrapper.unmount()
  })

  it('密码错误就地提示「密码不正确」且可直接重试', async () => {
    const { wrapper } = mountView()
    vi.mocked(apiClearConversations).mockRejectedValueOnce(new Error('密码不正确'))
    await wrapper.find('[data-testid="btn-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('wrong')
    await submitForm()
    const err = document.querySelector('[data-testid="dialog-error"]')
    expect(err?.textContent).toContain('密码不正确')
    // 错误文字用错误色（界面验收：只红输入框边框不够醒目）
    expect(err?.classList.contains('text-danger')).toBe(true)
    // 对话框仍开着，可直接重试
    expect(document.querySelector('[data-testid="password-dialog"]')).not.toBeNull()
    // 重试成功后错误消失
    vi.mocked(apiClearConversations).mockResolvedValue({ deleted_conversations: 3 })
    await inputPassword('right')
    await submitForm()
    expect(document.querySelector('[data-testid="dialog-error"]')).toBeNull()
    wrapper.unmount()
  })

  it('清空成功后提示并跳回主对话', async () => {
    const { wrapper, router } = mountView()
    const push = vi.spyOn(router, 'push').mockResolvedValue(undefined as never)
    vi.mocked(apiClearConversations).mockResolvedValue({ deleted_conversations: 5 })
    await wrapper.find('[data-testid="btn-clear"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    await submitForm()
    expect(apiClearConversations).toHaveBeenCalledWith({ password: 'pw' })
    // 成功后对话框一定关闭（P2-2）；重新打开时输入框是空的（提交开始即清空）
    expect(document.querySelector('[data-testid="password-dialog"]')).toBeNull()
    await wrapper.find('[data-testid="btn-clear"]').trigger('click')
    await flushPromises()
    expect(bodyForm().querySelector('input')?.value).toBe('')
    expect(push).toHaveBeenCalledWith({ name: 'conversation', params: { conversationId: 'main' } })
    wrapper.unmount()
  })

  it('注销需要勾选「不可恢复」才能提交', async () => {
    const { wrapper } = mountView()
    vi.mocked(apiDeleteAccount).mockResolvedValue({ deleted: true, message: 'ok' })
    // 整页跳转在 jsdom 里不可导航：stub 后断言被调用（P3-O：注销整页回登录页）
    const assign = vi.fn()
    const original = window.location
    Object.defineProperty(window, 'location', { value: { ...original, assign }, configurable: true })
    try {
      await wrapper.find('[data-testid="btn-delete"]').trigger('click')
      await flushPromises()
      await inputPassword('pw')
      const confirm = document.querySelector<HTMLButtonElement>('[data-testid="btn-confirm"]')
      // 未勾选：提交按钮禁用
      expect(confirm?.disabled).toBe(true)
      const checkbox = document.querySelector<HTMLInputElement>('[data-testid="chk-no-restore"]')
      checkbox?.click()
      await flushPromises()
      expect(confirm?.disabled).toBe(false)
      await submitForm()
      expect(apiDeleteAccount).toHaveBeenCalledWith({ password: 'pw' })
      expect(assign).toHaveBeenCalledWith(expect.stringContaining('/login'))
    } finally {
      Object.defineProperty(window, 'location', { value: original, configurable: true })
    }
    wrapper.unmount()
  })

  it('请求期间提交按钮禁用（防重复提交）', async () => {
    const { wrapper } = mountView()
    let resolve!: () => void
    vi.mocked(apiExportAccountData).mockReturnValue(
      new Promise((r) => {
        resolve = r as () => void
      }),
    )
    await wrapper.find('[data-testid="btn-export"]').trigger('click')
    await flushPromises()
    await inputPassword('pw')
    submitForm()
    await flushPromises()
    expect(
      document.querySelector<HTMLButtonElement>('[data-testid="btn-confirm"]')?.disabled,
    ).toBe(true)
    resolve()
    await flushPromises()
    wrapper.unmount()
  })
})
