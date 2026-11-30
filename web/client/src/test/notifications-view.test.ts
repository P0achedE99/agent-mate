import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import NotificationsView from '@/views/NotificationsView.vue'
import { useNotificationsStore } from '@/stores/notifications'
import { useSyncStore } from '@/stores/sync'
import type { SyncStreamEvent } from '@/api/sync'

/**
 * 通知中心（N7）：三态、未读标记、点击已读并跳转、全部已读、删除、清空已读、
 * SSE notification.received 实时插入列表并联动角标。全部走 fetch 桩。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

function notificationDto(over: Record<string, unknown> = {}) {
  return {
    id: 'n-1',
    type: 'reminder_due',
    title: '提醒：交季度报告',
    body: '到点了',
    data: { task_id: 't-1', missed: false },
    read_at: null,
    created_at: '2026-11-28T00:00:00Z',
    ...over,
  }
}

function stubNotificationsDefault() {
  stub.on('GET', '/notifications', (call) => {
    const url = new URL(call.url, 'http://localhost')
    if (url.searchParams.get('page') === '2') {
      return envelope({
        list: [notificationDto({ id: 'n-page2', read_at: '2026-11-28T05:00:00Z', type: 'budget_alert', data: null })],
        total: 3,
        page: 2,
        page_size: 2,
        unread_count: 1,
      })
    }
    return envelope({
      list: [
        notificationDto(),
        notificationDto({
          id: 'n-missed',
          title: '提醒：给花草浇水（补发）',
          data: { task_id: 't-2', missed: true },
        }),
      ],
      total: 3,
      page: 1,
      page_size: 2,
      unread_count: 2,
    })
  })
}

async function mountNotifications() {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/notifications', name: 'notifications', component: NotificationsView },
      { path: '/todos', name: 'todos', component: { template: '<div class="todos-stub" />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div class="conv-stub" />' } },
    ],
  })
  // 先把导航落定再挂载：键盘用例断言「不跳转」时需要确定的初始路由
  await router.push('/notifications')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(NotificationsView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

function bodyButton(testid: string): HTMLButtonElement | null {
  return document.querySelector(`[data-testid="${testid}"]`)
}

function emitReceived(dto: unknown) {
  const event = {
    event: 'notification.received',
    data: { notification: dto },
  } as unknown as SyncStreamEvent
  useSyncStore().handleEvent(event)
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubNotificationsDefault()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  document.body.innerHTML = ''
})

describe('通知中心（N7）', () => {
  it('列表渲染：未读标记、类型徽标与「提醒已错过」；角标与列表口径一致', async () => {
    const view = await mountNotifications()
    expect(view.find('[data-testid="notifications-loading"]').exists()).toBe(false)
    expect(view.text()).toContain('提醒：交季度报告')
    expect(view.text()).toContain('提醒：给花草浇水（补发）')
    // 未读圆点只给未读
    expect(view.find('[data-testid="notification-unread-dot-n-1"]').classes()).toContain('bg-primary')
    // 错过补发的提醒有醒目标记
    expect(view.find('[data-testid="notification-missed-n-missed"]').exists()).toBe(true)
    // 角标口径：服务端 unread_count=2
    expect(useNotificationsStore().unreadCount).toBe(2)
  })

  it('三态：失败重试与空态主操作', async () => {
    // 重挂载时让列表接口 500：落到错误态
    stub.on('GET', '/notifications', () =>
      new Response(JSON.stringify({ code: 50000, message: '服务开小差了', data: null }), {
        status: 500,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    wrapper?.unmount()
    const view = await mountNotifications()
    expect(view.find('[data-testid="notifications-error"]').exists()).toBe(true)
    expect(view.text()).toContain('服务开小差了')

    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20, unread_count: 0 }),
    )
    await view.find('[data-testid="notifications-retry"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="notifications-empty"]').exists()).toBe(true)
    // 空态引导 + 主操作去待办页
    await view.find('[data-testid="notifications-empty-todos"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/todos')
  })

  it('点击未读：PATCH 已读 → 角标减一 → 跳到目标（task_id → /todos）', async () => {
    const view = await mountNotifications()
    stub.on('PATCH', '/notifications/n-1/read', () =>
      envelope(notificationDto({ read_at: '2026-11-28T10:00:00Z' })),
    )
    await view.find('[data-testid="notification-card-n-1"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH' && c.url.includes('/n-1/read'))).toBe(true)
    expect(useNotificationsStore().unreadCount).toBe(1)
    expect(router.currentRoute.value.path).toBe('/todos')
    // 已读后圆点熄灭
    expect(view.find('[data-testid="notification-unread-dot-n-1"]').classes()).not.toContain(
      'bg-primary',
    )
  })

  it('带会话的通知跳到会话；点击已读项不再发已读请求', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({
        list: [notificationDto({ id: 'n-conv', data: { conversation_id: 'c-9' }, read_at: '2026-11-28T01:00:00Z' })],
        total: 1,
        page: 1,
        page_size: 20,
        unread_count: 0,
      }),
    )
    const view = await mountNotifications()
    await view.find('[data-testid="notification-card-n-conv"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(router.currentRoute.value.path).toBe('/c/c-9')
  })

  it('全部已读：POST read-all，列表与角标同步归零', async () => {
    const view = await mountNotifications()
    stub.on('POST', '/notifications/read-all', () => new Response(null, { status: 204 }))
    stub.calls.length = 0
    await view.find('[data-testid="notifications-mark-all"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.endsWith('/notifications/read-all'))).toBe(true)
    expect(useNotificationsStore().unreadCount).toBe(0)
    expect(view.find('[data-testid="notification-unread-dot-n-1"]').classes()).not.toContain(
      'bg-primary',
    )
  })

  it('单条删除：DELETE 后移出列表，删除未读联动角标', async () => {
    const view = await mountNotifications()
    stub.on('DELETE', '/notifications/n-1', () => new Response(null, { status: 204 }))
    stub.calls.length = 0
    await view.find('[data-testid="notification-delete-n-1"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'DELETE' && c.url.includes('/n-1'))).toBe(true)
    expect(view.find('[data-testid="notification-item-n-1"]').exists()).toBe(false)
    // 删的是未读：角标 2 → 1
    expect(useNotificationsStore().unreadCount).toBe(1)
  })

  it('清空已读：二次确认后 POST clear（缺省只清已读）并重拉列表', async () => {
    // 「清空已读」入口只对有已读通知的列表出现
    stub.on('GET', '/notifications', () =>
      envelope({
        list: [
          notificationDto(),
          notificationDto({ id: 'n-read', type: 'budget_alert', data: null, read_at: '2026-11-28T01:00:00Z' }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
        unread_count: 1,
      }),
    )
    wrapper?.unmount()
    const view = await mountNotifications()
    stub.calls.length = 0
    await view.find('[data-testid="notifications-clear-open"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('清空已读通知？')
    expect(stub.calls.some((c) => c.url.includes('/clear'))).toBe(false)
    stub.on('POST', '/notifications/clear', (call) => {
      // 缺省请求体不携带 read_only=false（未读是待办信号，后端会拒）
      expect(call.body).toBeUndefined()
      return new Response(null, { status: 204 })
    })
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20, unread_count: 1 }),
    )
    await bodyButton('notifications-clear-confirm-button')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.includes('/clear'))).toBe(true)
    // 清空后重拉到空列表（未读角标保持服务端口径）
    expect(view.find('[data-testid="notifications-empty"]').exists()).toBe(true)
    expect(useNotificationsStore().unreadCount).toBe(1)
  })

  it('加载更多：追加下一页', async () => {
    const view = await mountNotifications()
    expect(view.find('[data-testid="notifications-load-more"]').exists()).toBe(true)
    await view.find('[data-testid="notifications-load-more"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="notification-item-n-page2"]').exists()).toBe(true)
    expect(view.text()).toContain('共 3 条')
  })

  it('连续删除超过一页后「加载更多」一次补回被顶进来的通知（修复前会永久丢失）', async () => {
    // 50 条通知，删除后动态分页：page_size=20，共 3 页
    const deleted = new Set<string>()
    const allIds = () =>
      Array.from({ length: 50 }, (_, i) => `n-${String(i + 1).padStart(2, '0')}`).filter(
        (id) => !deleted.has(id),
      )
    stub.on('GET', '/notifications', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const page = Number(url.searchParams.get('page') ?? '1')
      const list = allIds().slice((page - 1) * 20, page * 20)
      return envelope({
        list: list.map((id) => notificationDto({ id })),
        total: allIds().length,
        page,
        page_size: 20,
        unread_count: 0,
      })
    })
    for (let i = 1; i <= 50; i += 1) {
      const id = `n-${String(i).padStart(2, '0')}`
      stub.on('DELETE', `/notifications/${id}`, () => {
        deleted.add(id)
        return new Response(null, { status: 204 })
      })
    }
    const view = await mountNotifications()
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(20)
    await view.find('[data-testid="notifications-load-more"]').trigger('click')
    await flushPromises()
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(40)

    // 连删 25 条（n-01..n-25）：本地剩 n-26..n-40，服务端窗口前移 25 条
    for (let i = 1; i <= 25; i += 1) {
      const id = `n-${String(i).padStart(2, '0')}`
      await view.find(`[data-testid="notification-delete-${id}"]`).trigger('click')
      await flushPromises()
    }
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(15)

    await view.find('[data-testid="notifications-load-more"]').trigger('click')
    await flushPromises()
    // 位移 25 超过一页：从 page − floor(25/20) 起重取到当前页，一次补齐
    // （修复前按 page+1 请求第 3 页空页，n-46..n-50 永远不在列表里）
    expect(view.find('[data-testid="notification-item-n-45"]').exists()).toBe(true)
    expect(view.find('[data-testid="notification-item-n-50"]').exists()).toBe(true)
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(25)
    // 全部补齐：「加载更多」消失
    expect(view.find('[data-testid="notifications-load-more"]').exists()).toBe(false)
  })

  it('SSE notification.received：插到列表顶部并联动角标；重复事件去重', async () => {
    const view = await mountNotifications()
    // 首屏列表 2 条；收到推送后插到顶部
    emitReceived(
      notificationDto({ id: 'n-live', title: '提醒：马上开会', data: { task_id: 't-3' } }),
    )
    await flushPromises()
    const listItems = view.findAll('[data-testid^="notification-item-"]').map((node) => node.attributes('data-testid'))
    expect(listItems).toHaveLength(3)
    expect(listItems[0]).toBe('notification-item-n-live')
    expect(useNotificationsStore().unreadCount).toBe(3)
    // 同一条事件再推一次（服务端补发重复）不重复插入、不重复计数
    emitReceived(notificationDto({ id: 'n-live', title: '提醒：马上开会' }))
    await flushPromises()
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(3)
    expect(useNotificationsStore().unreadCount).toBe(3)
  })

  it('角标校准竞态：load 在途经 SSE 累加的未读不被旧响应覆盖（修复前会失败）', async () => {
    // 首屏请求挂起：响应里的 unread_count 是请求发出时刻的旧口径
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () =>
        resolve(envelope({ list: [notificationDto()], total: 1, page: 1, page_size: 20, unread_count: 2 }))
    })
    stub.on('GET', '/notifications', () => gated)
    const view = await mountNotifications()
    // 在途期间 SSE 推来一条未读：角标 0 → 1
    emitReceived(notificationDto({ id: 'n-live', title: '提醒：马上开会' }))
    expect(useNotificationsStore().unreadCount).toBe(1)
    // 响应晚到：校准要保留在途的 +1（2 + 1 = 3），不得直接覆盖成 2
    release()
    await flushPromises()
    expect(useNotificationsStore().unreadCount).toBe(3)
    // 列表本身照常应用：响应 1 条 + SSE 1 条
    expect(view.findAll('[data-testid^="notification-item-"]')).toHaveLength(2)
  })

  it('加载更多与清空已读竞态：晚到的旧响应不得把清掉的通知追加回来（修复前会失败）', async () => {
    // 首屏含一条已读：「清空已读」入口才出现
    let releaseA: () => void = () => {}
    const page2A = new Promise<unknown>((resolve) => {
      releaseA = () =>
        resolve(
          envelope({
            list: [notificationDto({ id: 'n-stale', read_at: '2026-11-28T05:00:00Z', type: 'budget_alert', data: null })],
            total: 3,
            page: 2,
            page_size: 2,
            unread_count: 1,
          }),
        )
    })
    stub.on('GET', '/notifications', (call) => {
      const page = new URL(call.url, 'http://localhost').searchParams.get('page')
      if (page === '2') return page2A
      return envelope({
        list: [
          notificationDto({ id: 'n-r1', read_at: '2026-11-28T01:00:00Z', type: 'budget_alert', data: null }),
          notificationDto(),
        ],
        total: 3,
        page: 1,
        page_size: 2,
        unread_count: 1,
      })
    })
    const view = await mountNotifications()
    // A：第 2 页在途；随后清空已读，B（重拉）先返回空列表
    await view.find('[data-testid="notifications-load-more"]').trigger('click')
    stub.on('POST', '/notifications/clear', () => new Response(null, { status: 204 }))
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20, unread_count: 1 }),
    )
    await view.find('[data-testid="notifications-clear-open"]').trigger('click')
    await flushPromises()
    await bodyButton('notifications-clear-confirm-button')!.click()
    await flushPromises()
    expect(view.find('[data-testid="notifications-empty"]').exists()).toBe(true)
    // A 晚到：不得把已清掉的通知追加回来、不得复活空态前的总数
    releaseA()
    await flushPromises()
    expect(view.find('[data-testid="notifications-empty"]').exists()).toBe(true)
    expect(view.text()).not.toContain('提醒：交季度报告')
  })

  it('键盘操作：Enter / Space 打开未读通知并标记已读', async () => {
    const view = await mountNotifications()
    stub.on('PATCH', '/notifications/n-1/read', () =>
      envelope(notificationDto({ read_at: '2026-11-28T10:00:00Z' })),
    )
    stub.calls.length = 0
    // Enter：打开 + 已读 + 跳到目标
    const card = view.find('[data-testid="notification-card-n-1"]')
    card.element.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH' && c.url.includes('/n-1/read'))).toBe(true)
    expect(router.currentRoute.value.path).toBe('/todos')

    // Space：同样打开另一条未读（n-missed），且默认行为被拦截（不滚动页面）
    await router.push('/notifications')
    await flushPromises()
    stub.on('PATCH', '/notifications/n-missed/read', () =>
      envelope(notificationDto({ id: 'n-missed', read_at: '2026-11-28T10:00:00Z' })),
    )
    const spaceEvent = new KeyboardEvent('keydown', { key: ' ', bubbles: true, cancelable: true })
    view.find('[data-testid="notification-card-n-missed"]').element.dispatchEvent(spaceEvent)
    await flushPromises()
    expect(spaceEvent.defaultPrevented).toBe(true)
    expect(stub.calls.some((c) => c.method === 'PATCH' && c.url.includes('/n-missed/read'))).toBe(true)
    expect(router.currentRoute.value.path).toBe('/todos')
  })

  it('键盘操作：删除按钮上的 Enter 只删除，不同时触发卡片的打开/已读', async () => {
    const view = await mountNotifications()
    stub.on('DELETE', '/notifications/n-1', () => new Response(null, { status: 204 }))
    stub.calls.length = 0
    const deleteButton = view.find('[data-testid="notification-delete-n-1"]')
    deleteButton.element.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    // 只发 DELETE：卡片的「已读」PATCH 与跳转都没有发生
    expect(stub.calls.some((c) => c.method === 'DELETE' && c.url.includes('/n-1'))).toBe(true)
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(router.currentRoute.value.path).toBe('/notifications')
    expect(view.find('[data-testid="notification-item-n-1"]').exists()).toBe(false)
  })
})
