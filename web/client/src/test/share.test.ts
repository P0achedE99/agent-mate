import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createRouter, createWebHistory } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { ApiError } from '@/api/client'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { toast } from 'vue-sonner'

/* 分享接口打桩：对话框行为断言走这层 */
vi.mock('@/api/share', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiGetShare: vi.fn(),
  apiCreateShare: vi.fn(),
  apiRevokeShare: vi.fn(),
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import { apiCreateShare, apiGetShare, apiRevokeShare } from '@/api/share'
import { apiListAgents } from '@/api/agents'
import ShareDialog from '@/components/share/ShareDialog.vue'
import SharedMessageList from '@/components/share/SharedMessageList.vue'
import ShareView from '@/views/ShareView.vue'

function shareInfo(overrides: Record<string, unknown> = {}) {
  return {
    id: 'share-1',
    path: '/share/{token}',
    createdAt: '2026-03-01T08:00:00Z',
    expiresAt: '2026-03-08T08:00:00Z',
    revokedAt: null,
    isActive: true,
    snapshotAt: '2026-03-01T08:00:00Z',
    messageCount: 2,
    ...overrides,
  }
}

function createdShare(token: string, overrides: Record<string, unknown> = {}) {
  return { ...shareInfo(), token, ...overrides }
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

async function mountDialog() {
  const wrapper = mount(ShareDialog, {
    props: { open: true, conversationId: 'c-1' },
    global: { plugins: [createPinia(), i18n] },
  })
  await flushPromises()
  return wrapper
}

function bodyButton(text: string): HTMLButtonElement | undefined {
  return [...document.querySelectorAll<HTMLButtonElement>('button')].find(
    (b) => b.textContent?.trim() === text,
  )
}

function bodyText(): string {
  return document.body.textContent ?? ''
}

async function closeAndReopen(wrapper: ReturnType<typeof mount>) {
  // 对话框每次打开都重新查询状态：created 阶段的链接不应在重开后出现
  await wrapper.setProps({ open: false })
  await flushPromises()
  await wrapper.setProps({ open: true })
  await flushPromises()
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiGetShare).mockReset()
  vi.mocked(apiCreateShare).mockReset()
  vi.mocked(apiRevokeShare).mockReset()
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('分享对话框（B11）', () => {
  it('未分享 → 选永久 → 生成 → 链接只显示这一次 → 重开后看不到链接 → 撤销回到未分享', async () => {
    vi.mocked(apiGetShare)
      .mockResolvedValueOnce(null) // 第一次打开：未分享
      .mockResolvedValueOnce(shareInfo()) // 重新打开：已有有效分享
    vi.mocked(apiCreateShare).mockResolvedValue(
      createdShare('tok-abc', { expiresAt: null, messageCount: 3 }),
    )

    const wrapper = await mountDialog()

    // 未分享：显示有效期表单，默认 7 天
    expect(bodyText()).toContain('链接有效期')
    const radios = document.querySelectorAll<HTMLInputElement>('input[name="share-expiry"]')
    expect(radios).toHaveLength(4)

    // 选「永久」再生成
    radios[3]!.click()
    await flushPromises()
    const generate = bodyButton('生成链接')!
    generate.click()
    await flushPromises()

    expect(apiCreateShare).toHaveBeenCalledWith('c-1', 0)
    // 完整链接 = origin + path 替换 token；只在创建成功的这一次显示
    // （链接在只读输入框里，取 input 的 value 断言）
    const linkInput = document.querySelector<HTMLInputElement>('[data-testid="share-link"]')
    expect(linkInput?.value).toBe('http://localhost:3000/share/tok-abc')
    expect(bodyText()).toContain('链接只显示这一次')
    expect(bodyText()).toContain('永久有效')
    // 创建即固化：提示快照条数与后续消息不可见
    expect(bodyText()).toContain('已固化当下的 3 条消息')
    expect(bodyText()).toContain('不会出现在链接里')

    // 复制成功有提示
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    })
    bodyButton('复制')!.click()
    await flushPromises()
    expect(toast.success).toHaveBeenCalledWith('链接已复制到剪贴板')

    // 关闭重开：查询到已有分享 → 只显示状态，token 不再出现
    await closeAndReopen(wrapper)
    expect(apiGetShare).toHaveBeenCalledTimes(2)
    expect(bodyText()).not.toContain('tok-abc')
    expect(bodyText()).toContain('有效期至')
    expect(bodyText()).toContain('创建时间')

    // 撤销：确认后回到未分享表单
    bodyButton('撤销')!.click()
    await flushPromises()
    expect(bodyText()).toContain('撤销分享？')
    bodyButton('撤销')!.click() // 确认按钮同文案
    await flushPromises()
    expect(apiRevokeShare).toHaveBeenCalledWith('c-1')
    expect(bodyText()).toContain('链接有效期') // 回到创建表单
  })

  it('创建成功页与状态页口径一致（D4）：到期时间带标注、显示固化时刻与条数', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(null)
    vi.mocked(apiCreateShare).mockResolvedValue(
      createdShare('tok-d4', {
        expiresAt: '2026-12-07T05:23:46Z',
        snapshotAt: '2026-11-30T10:00:00Z',
        messageCount: 5,
      }),
    )

    await mountDialog()
    bodyButton('生成链接')!.click()
    await flushPromises()

    // 到期时间不再是无说明的裸时间（D4 的「2026/12/7 13:23:46」）
    expect(bodyText()).toContain('链接到期时间')
    // 固化口径与状态页一致：固化时刻 + 条数（日期格式随环境，只断言行存在）
    expect(bodyText()).toContain('内容固化时刻')
    expect(bodyText()).toContain('已固化消息')
    expect(
      document.querySelector('[data-testid="share-created-snapshot-at"]')?.textContent,
    ).toBeTruthy()
    expect(
      document.querySelector('[data-testid="share-created-message-count"]')?.textContent,
    ).toContain('5 条')
    // 通用说明只在创建表单阶段出现，成功页不再重复
    expect(bodyText()).not.toContain('任何拿到链接的人')
  })

  it('状态页不再重复标题下的通用说明（D4 顺手项）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo())
    await mountDialog()
    expect(bodyText()).not.toContain('任何拿到链接的人')
    // 各阶段的专属提示仍在
    expect(bodyText()).toContain('内容已按分享创建时的快照固化')
  })

  it('已有分享：展示创建时间/有效期/固化时刻/条数，重新生成需确认「按当前内容重新固化」并显示新链接', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo())
    vi.mocked(apiCreateShare).mockResolvedValue(createdShare('tok-new'))

    await mountDialog()

    // 状态展示：创建时间与有效期两行都在（日期格式随环境，只断言字段存在）
    expect(bodyText()).toContain('创建时间')
    expect(bodyText()).toContain('有效期至')
    expect(bodyText()).not.toContain('永久有效') // 该分享有明确的过期时间
    // 快照状态：固化时刻与消息条数（P2-4），并提示重新生成可更新内容
    expect(document.querySelector('[data-testid="share-snapshot-at"]')?.textContent).toBeTruthy()
    expect(document.querySelector('[data-testid="share-message-count"]')?.textContent).toContain('2 条')
    expect(bodyText()).toContain('重新生成链接可更新内容')

    bodyButton('重新生成链接')!.click()
    await flushPromises()
    expect(bodyText()).toContain('重新生成链接？')
    expect(bodyText()).toContain('重新固化')
    expect(bodyText()).toContain('旧链接立即失效')

    bodyButton('重新生成链接')!.click() // 确认
    await flushPromises()
    expect(apiCreateShare).toHaveBeenCalledWith('c-1', 7)
    const linkInput = document.querySelector<HTMLInputElement>('[data-testid="share-link"]')
    expect(linkInput?.value).toBe('http://localhost:3000/share/tok-new')
  })

  it('状态阶段：存量分享尚未固化时给兜底文案、条数为 0（P2-4）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo({ snapshotAt: null, messageCount: 0 }))
    await mountDialog()
    expect(document.querySelector('[data-testid="share-snapshot-at"]')?.textContent).toContain(
      '首次被访问时固化',
    )
    expect(document.querySelector('[data-testid="share-message-count"]')?.textContent).toContain('0 条')
  })

  it('创建失败：把后端的中文说明显示出来，可再次生成', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(null)
    vi.mocked(apiCreateShare).mockRejectedValueOnce(
      new ApiError('分享创建太频繁，请稍后再试', 429, 'x'),
    )

    await mountDialog()
    bodyButton('生成链接')!.click()
    await flushPromises()

    expect(bodyText()).toContain('分享创建太频繁，请稍后再试')
    // 表单还在，可重试
    expect(bodyButton('生成链接')).toBeTruthy()

    // 服务端兜底拒绝（422/14303：分支仍在生成中）的文案同样原样展示
    vi.mocked(apiCreateShare).mockRejectedValueOnce(
      new ApiError('智能体正在回复，请等回复完成后再分享', 422, '14303'),
    )
    bodyButton('生成链接')!.click()
    await flushPromises()
    expect(bodyText()).toContain('智能体正在回复，请等回复完成后再分享')
    expect(bodyButton('生成链接')).toBeTruthy()
  })

  it('查询状态失败：显示原因并可重试', async () => {
    vi.mocked(apiGetShare)
      .mockRejectedValueOnce(new ApiError('网络连接中断，请稍后重试', 0, 'network_error', true))
      .mockResolvedValueOnce(null)

    const wrapper = await mountDialog()
    expect(bodyText()).toContain('网络连接中断，请稍后重试')

    bodyButton('重试')!.click()
    await flushPromises()
    expect(apiGetShare).toHaveBeenCalledTimes(2)
    expect(bodyText()).toContain('链接有效期')
    void wrapper
  })

  it('重新生成失败：错误显示在确认块里，可取消回状态页（P1）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo())
    vi.mocked(apiCreateShare).mockRejectedValueOnce(
      new ApiError('分享创建太频繁，请稍后再试', 429, 'x'),
    )

    await mountDialog()
    bodyButton('重新生成链接')!.click()
    await flushPromises()
    expect(bodyText()).toContain('重新生成链接？')

    document.querySelector<HTMLButtonElement>('[data-testid="share-regenerate-confirm"]')!.click()
    await flushPromises()
    // 失败说明显示在确认块：不再静默
    expect(bodyText()).toContain('分享创建太频繁，请稍后再试')
    expect(document.querySelector('[data-testid="share-regenerate-confirm"]')).toBeTruthy()

    // 取消回到状态页
    bodyButton('取消')!.click()
    await flushPromises()
    expect(bodyText()).toContain('有效期至')
    expect(document.querySelector('[data-testid="share-regenerate-confirm"]')).toBeNull()
  })

  it('撤销失败：错误显示在撤销确认块里（P1）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo())
    vi.mocked(apiRevokeShare).mockRejectedValueOnce(
      new ApiError('网络连接中断，请稍后重试', 0, 'network_error', true),
    )

    await mountDialog()
    bodyButton('撤销')!.click()
    await flushPromises()
    expect(bodyText()).toContain('撤销分享？')

    document.querySelector<HTMLButtonElement>('[data-testid="share-revoke-confirm"]')!.click()
    await flushPromises()
    expect(apiRevokeShare).toHaveBeenCalledTimes(1)
    // 失败说明显示在确认块，撤销按钮仍在、可重试
    expect(bodyText()).toContain('网络连接中断，请稍后重试')
    expect(document.querySelector('[data-testid="share-revoke-confirm"]')).toBeTruthy()
  })

  it('重新生成确认块展示有效期且可改：选永久后按 0 天生成（P2）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo()) // 原分享 7 天
    vi.mocked(apiCreateShare).mockResolvedValue(createdShare('tok-forever', { expiresAt: null }))

    await mountDialog()
    bodyButton('重新生成链接')!.click()
    await flushPromises()

    const radios = document.querySelectorAll<HTMLInputElement>('input[name="share-confirm-expiry"]')
    expect(radios).toHaveLength(4)
    radios[3]!.click() // 永久
    await flushPromises()
    document.querySelector<HTMLButtonElement>('[data-testid="share-regenerate-confirm"]')!.click()
    await flushPromises()

    expect(apiCreateShare).toHaveBeenCalledWith('c-1', 0)
    const linkInput = document.querySelector<HTMLInputElement>('[data-testid="share-link"]')
    expect(linkInput?.value).toBe('http://localhost:3000/share/tok-forever')
  })

  it('原本「永久」的分享进入重新生成确认时默认仍是永久（P2）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo({ expiresAt: null }))
    vi.mocked(apiCreateShare).mockResolvedValue(createdShare('tok-2'))

    await mountDialog()
    bodyButton('重新生成链接')!.click()
    await flushPromises()

    const checked = document.querySelector<HTMLInputElement>(
      'input[name="share-confirm-expiry"]:checked',
    )
    expect(checked?.value).toBe('0')
  })

  it('换会话后上一会话的慢响应不覆盖新状态（请求序号守卫，P2）', async () => {
    let resolveSlow: (info: ReturnType<typeof shareInfo> | null) => void = () => {}
    const slow = new Promise<ReturnType<typeof shareInfo> | null>((resolve) => {
      resolveSlow = resolve
    })
    vi.mocked(apiGetShare)
      .mockImplementationOnce(() => slow) // c-1 的查询挂着不回
      .mockResolvedValueOnce(null) // c-2：未分享

    const wrapper = mount(ShareDialog, {
      props: { open: true, conversationId: 'c-1' },
      global: { plugins: [createPinia(), i18n] },
    })
    await flushPromises()
    expect(document.querySelector('[data-testid="share-loading"]')).toBeTruthy()

    await wrapper.setProps({ conversationId: 'c-2' })
    await flushPromises()
    // c-2 未分享：表单阶段
    expect(bodyText()).toContain('链接有效期')

    // c-1 的慢响应此刻才到：必须被丢弃
    resolveSlow(shareInfo())
    await flushPromises()
    expect(bodyText()).not.toContain('有效期至')
    expect(bodyText()).toContain('链接有效期')
  })

  it('关闭后慢响应到达也不改状态；重开按新会话查询（P2）', async () => {
    let resolveSlow: (info: ReturnType<typeof shareInfo> | null) => void = () => {}
    const slow = new Promise<ReturnType<typeof shareInfo> | null>((resolve) => {
      resolveSlow = resolve
    })
    vi.mocked(apiGetShare)
      .mockImplementationOnce(() => slow)
      .mockResolvedValueOnce(null) // 重开后的 c-2

    const wrapper = mount(ShareDialog, {
      props: { open: true, conversationId: 'c-1' },
      global: { plugins: [createPinia(), i18n] },
    })
    await flushPromises()

    await wrapper.setProps({ open: false })
    await flushPromises()
    resolveSlow(shareInfo())
    await flushPromises()

    await wrapper.setProps({ open: true, conversationId: 'c-2' })
    await flushPromises()
    expect(apiGetShare).toHaveBeenCalledTimes(2)
    // c-2 未分享：表单阶段，慢响应没有把状态拉回「已有分享」
    expect(bodyText()).toContain('链接有效期')
    expect(bodyText()).not.toContain('有效期至')
  })

  it('连续点击生成只发一次请求（P3 测试缺口）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(null)
    let resolveCreate: (share: ReturnType<typeof createdShare>) => void = () => {}
    const pending = new Promise<ReturnType<typeof createdShare>>((resolve) => {
      resolveCreate = resolve
    })
    vi.mocked(apiCreateShare).mockImplementationOnce(() => pending)

    await mountDialog()
    const generate = bodyButton('生成链接')!
    generate.click()
    generate.click()
    generate.click()
    await flushPromises()
    resolveCreate(createdShare('tok-once'))
    await flushPromises()

    expect(apiCreateShare).toHaveBeenCalledTimes(1)
  })

  it('阶段切换后焦点落入新阶段内容（P3 焦点管理）', async () => {
    vi.mocked(apiGetShare).mockResolvedValue(shareInfo())
    await mountDialog()

    // 初始 status 阶段：焦点在阶段容器（tabindex="-1"）内
    expect(document.activeElement?.getAttribute('tabindex')).toBe('-1')
    const statusEl = document.querySelector('[data-testid="share-status"]')
    expect(document.activeElement?.contains(statusEl)).toBe(true)

    bodyButton('重新生成链接')!.click()
    await flushPromises()
    expect(
      document.activeElement?.contains(
        document.querySelector('[data-testid="share-confirm-expiry-option"]'),
      ),
    ).toBe(true)

    // 取消回状态页：焦点再次落回状态容器
    bodyButton('取消')!.click()
    await flushPromises()
    const statusEl2 = document.querySelector('[data-testid="share-status"]')
    expect(document.activeElement?.contains(statusEl2)).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// 公开页 /share/:token：走真实 client（fetch 桩），验证匿名请求与状态分支
// ---------------------------------------------------------------------------

const SHARED_CONVERSATION = {
  title: '季度复盘讨论',
  agent_name: '通用助手',
  created_at: '2026-03-01T08:00:00Z',
  expires_at: '2026-03-08T08:00:00Z',
  snapshot_at: '2026-03-01T08:05:00Z',
  messages: [
    {
      id: 'm-1',
      parent_id: null,
      role: 'user' as const,
      content: '帮我整理一下季度复盘的要点',
      citations: [],
      attachments: [{ type: 'document', name: '复盘数据.xlsx' }],
      created_at: '2026-03-01T08:01:00Z',
    },
    {
      id: 'm-2',
      parent_id: 'm-1',
      role: 'assistant' as const,
      content: '**要点如下**：目标完成度、亮点与不足。',
      citations: [{ title: '复盘方法论', url: 'https://example.com/a', snippet: '复盘四步法' }],
      attachments: [],
      created_at: '2026-03-01T08:02:00Z',
    },
  ],
}

async function mountShareView(stub: FetchStub, token = 'tok-1') {
  const router = createRouter({
    history: createWebHistory(),
    routes: [{ path: '/share/:token', name: 'share', component: ShareView }],
  })
  await router.push(`/share/${token}`)
  await router.isReady()
  const wrapper = mount(ShareView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  void stub
  return wrapper
}

describe('公开分享页（B11）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
  })

  afterEach(() => {
    stub.restore()
  })

  it('正常渲染：标题/智能体/有效期/快照说明/Markdown/引用/附件文件名/页脚，没有思考块与工具轨迹', async () => {
    stub.on('GET', '/shares/tok-1', () => envelope(SHARED_CONVERSATION))
    const wrapper = await mountShareView(stub)

    const text = wrapper.text()
    expect(text).toContain('季度复盘讨论')
    expect(text).toContain('通用助手')
    expect(text).toContain('链接有效期至')
    expect(text).toContain('由 AgentMate 分享的只读对话')
    // 快照说明：带固化时刻的日期（格式随环境，断言稳定文案）
    expect(text).toContain('内容为')
    expect(text).toContain('快照')
    // 用户消息（纯文本立即渲染）与引用卡片
    expect(text).toContain('帮我整理一下季度复盘的要点')
    expect(text).toContain('复盘方法论')
    // 思考过程与工具调用记录不在分享输出里：不渲染对应组件
    expect(wrapper.find('[data-testid="thinking-block"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="tool-trail"]').exists()).toBe(false)
    // 附件只显示文件名，没有访问地址
    expect(text).toContain('复盘数据.xlsx')
    expect(wrapper.html()).not.toContain('presigned')
  })

  it('快照说明兜底：没有 snapshot_at 时显示不带日期的通用说明', async () => {
    const legacy = { ...SHARED_CONVERSATION, snapshot_at: null }
    stub.on('GET', '/shares/tok-1', () => envelope(legacy))
    const wrapper = await mountShareView(stub)
    expect(wrapper.text()).toContain('内容为分享时的快照')
  })

  it('空会话的分享页给空态提示，不只剩标题与说明（D4 顺手项）', async () => {
    const empty = { ...SHARED_CONVERSATION, messages: [] }
    stub.on('GET', '/shares/tok-1', () => envelope(empty))
    const wrapper = await mountShareView(stub)
    expect(wrapper.find('[data-testid="share-page-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('这个会话还没有消息')
    // 空态下不再渲染消息列表
    expect(wrapper.findComponent(SharedMessageList).exists()).toBe(false)
  })

  it('请求不带登录头：持有多设备令牌时也不带出 Authorization', async () => {
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
    stub.on('GET', '/shares/tok-1', () => envelope(SHARED_CONVERSATION))
    await mountShareView(stub)
    expect(stub.calls[0]!.url).toBe('/api/v1/shares/tok-1')
    expect(stub.calls[0]!.headers.Authorization).toBeUndefined()
  })

  it('404：链接不存在时给出明确提示', async () => {
    stub.on('GET', '/shares/tok-1', () =>
      jsonResponse(errorEnvelope(40400, '分享链接不存在'), 404),
    )
    const wrapper = await mountShareView(stub)
    expect(wrapper.find('[data-testid="share-page-not-found"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('分享链接不存在')
  })

  it('410：已过期/已撤销/会话已删除时给出明确提示', async () => {
    stub.on('GET', '/shares/tok-1', () =>
      jsonResponse(errorEnvelope(41000, '分享链接已过期或已被撤销'), 410),
    )
    const wrapper = await mountShareView(stub)
    expect(wrapper.find('[data-testid="share-page-gone"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('分享已失效')
    // 失效说明覆盖会话已删除的情况（与后端 410 口径一致，P2-4）
    expect(wrapper.text()).toContain('会话已被删除')
  })

  it('网络错误可重试：重试后正常渲染', async () => {
    stub.on('GET', '/shares/tok-1', () => envelope(SHARED_CONVERSATION))
    // 先模拟一次网络中断（一次性实现，优先于 fetchMock 的默认实现）
    stub.fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const wrapper = await mountShareView(stub)

    expect(wrapper.find('[data-testid="share-page-error"]').exists()).toBe(true)
    wrapper.find('[data-testid="share-page-retry"]').trigger('click')
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 0))

    expect(wrapper.find('[data-testid="share-page-header"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('季度复盘讨论')
  })

  it('公开接口 401/403：不续期、不触发跳转，按错误展示（P3 测试缺口）', async () => {
    stub.on('GET', '/shares/tok-1', () => jsonResponse(errorEnvelope(40100, '请先登录'), 401))
    const wrapper = await mountShareView(stub)
    expect(wrapper.find('[data-testid="share-page-error"]').exists()).toBe(true)
    // 只发过公开请求本身：没有续期调用，没有触发未授权跳转
    expect(stub.calls.every((c) => c.url.endsWith('/shares/tok-1'))).toBe(true)
    expect(stub.unauthorizedCount).toBe(0)

    // 403（含 11109）同样：匿名访客不被拽去改密
    stub.on('GET', '/shares/tok-1', () =>
      jsonResponse(errorEnvelope(11109, '请先设置新密码后再使用'), 403),
    )
    wrapper.find('[data-testid="share-page-retry"]').trigger('click')
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(stub.unauthorizedCount).toBe(0)
    expect(wrapper.find('[data-testid="share-page-error"]').exists()).toBe(true)
  })

  it('对照：带令牌的业务请求携带 Authorization（证明上一条「不带 Authorization」断言有效）', async () => {
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
    stub.on('GET', '/agents', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
    await apiListAgents({ page: 1, pageSize: 10 })
    expect(stub.calls[0]!.headers.Authorization).toBe('Bearer access-1')
  })
})

// ---------------------------------------------------------------------------
// 路由守卫：公开路由不要求登录
// ---------------------------------------------------------------------------

describe('/share/:token 路由（公开）', () => {
  beforeEach(() => {
    // jsdom 没有 scrollTo 实现：路由的 scrollBehavior 会调用它，静音
    window.scrollTo = vi.fn()
  })

  it('未登录访问 /share/xxx 停留在分享页，不被重定向到登录页', async () => {
    const stub = installFetchStub()
    stub.on('GET', '/shares/tok-route', () => envelope(SHARED_CONVERSATION))
    setActivePinia(createPinia())
    try {
      const { default: realRouter } = await import('@/router/index')
      await realRouter.push('/share/tok-route')
      await realRouter.isReady()
      await flushPromises()
      expect(realRouter.currentRoute.value.name).toBe('share')
      expect(realRouter.currentRoute.value.path).toBe('/share/tok-route')
    } finally {
      stub.restore()
    }
  })

  it('对照：未登录访问受保护路由 /agents 会被送回登录页', async () => {
    const stub = installFetchStub()
    setActivePinia(createPinia())
    try {
      const { default: realRouter } = await import('@/router/index')
      await realRouter.push('/agents')
      await realRouter.isReady()
      await flushPromises()
      expect(realRouter.currentRoute.value.name).toBe('login')
    } finally {
      stub.restore()
    }
  })
})

// ---------------------------------------------------------------------------
// 启动流程与公开页（P2-9）：需改密账号 / 登录态失效都不把公开页访客带走
// ---------------------------------------------------------------------------

describe('公开页上的启动流程（P2-9）', () => {
  beforeEach(() => {
    window.scrollTo = vi.fn()
  })

  function refreshStub(stub: ReturnType<typeof installFetchStub>) {
    stub.on('POST', '/auth/token/refresh', () =>
      envelope({
        access_token: 'access-1',
        refresh_token: null,
        token_type: 'Bearer',
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      }),
    )
  }

  function meEnvelope(overrides: Record<string, unknown> = {}) {
    return envelope({
      id: 'u-1',
      email: 'u@example.com',
      nickname: '小明',
      avatar_file_id: null,
      role: 'user',
      status: 'active',
      created_at: '2026-01-01T00:00:00Z',
      ...overrides,
    })
  }

  it('需改密的已登录账号打开分享页不被带走；对照：进 /agents 被送去改密页', async () => {
    const stub = installFetchStub()
    stub.setTokens({ accessToken: 'access-0', refreshToken: 'refresh-0' })
    // Cookie 化后的会话标记：启动流程据此决定是否尝试恢复登录态
    localStorage.setItem('am.session', '1')
    refreshStub(stub)
    stub.on('GET', '/users/me', () => meEnvelope({ must_change_password: true }))
    stub.on('GET', '/shares/tok-route', () => envelope(SHARED_CONVERSATION))
    setActivePinia(createPinia())
    try {
      const { default: realRouter } = await import('@/router/index')
      const { useAuthStore } = await import('@/stores/auth')
      await realRouter.push('/share/tok-route')
      await realRouter.isReady()
      await flushPromises()

      const auth = useAuthStore()
      expect(realRouter.currentRoute.value.name).toBe('share')
      expect(auth.mustChangePassword).toBe(true)
      expect(auth.status).toBe('authed')

      // 对照：同一账号访问受保护页仍被守卫送回改密页
      await realRouter.push('/agents')
      await flushPromises()
      expect(realRouter.currentRoute.value.name).toBe('first-password')
    } finally {
      stub.restore()
    }
  })

  it('启动取当前用户遇 403：公开页只清登录态、不跳登录；对照：/agents 回登录页', async () => {
    const stub = installFetchStub()
    stub.setTokens({ accessToken: 'access-0', refreshToken: 'refresh-0' })
    // Cookie 化后的会话标记：启动流程据此决定是否尝试恢复登录态
    localStorage.setItem('am.session', '1')
    refreshStub(stub)
    stub.on('GET', '/users/me', () => jsonResponse(errorEnvelope(40300, '账号已被停用'), 403))
    stub.on('GET', '/shares/tok-route', () => envelope(SHARED_CONVERSATION))
    setActivePinia(createPinia())
    try {
      const { default: realRouter } = await import('@/router/index')
      const { useAuthStore } = await import('@/stores/auth')
      await realRouter.push('/share/tok-route')
      await realRouter.isReady()
      await flushPromises()

      const auth = useAuthStore()
      expect(auth.status).toBe('guest')
      expect(stub.getTokens().accessToken).toBeNull()
      expect(realRouter.currentRoute.value.name).toBe('share')

      await realRouter.push('/agents')
      await flushPromises()
      expect(realRouter.currentRoute.value.name).toBe('login')
    } finally {
      stub.restore()
    }
  })

  it('启动取当前用户遇 401（续期后仍 401）：公开页同样只清登录态不跳登录', async () => {
    const stub = installFetchStub()
    stub.setTokens({ accessToken: 'access-0', refreshToken: 'refresh-0' })
    // Cookie 化后的会话标记：启动流程据此决定是否尝试恢复登录态
    localStorage.setItem('am.session', '1')
    refreshStub(stub)
    stub.on('GET', '/users/me', () => jsonResponse(errorEnvelope(40101, '登录状态已过期'), 401))
    stub.on('GET', '/shares/tok-route', () => envelope(SHARED_CONVERSATION))
    setActivePinia(createPinia())
    try {
      const { default: realRouter } = await import('@/router/index')
      const { useAuthStore } = await import('@/stores/auth')
      await realRouter.push('/share/tok-route')
      await realRouter.isReady()
      await flushPromises()

      const auth = useAuthStore()
      expect(auth.status).toBe('guest')
      expect(stub.getTokens().accessToken).toBeNull()
      expect(realRouter.currentRoute.value.name).toBe('share')
    } finally {
      stub.restore()
    }
  })
})
