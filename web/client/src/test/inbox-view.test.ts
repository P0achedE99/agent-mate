import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import InboxView, { automationStatusBadge, KIND_ICONS, RESOLUTION_BADGES } from '@/views/InboxView.vue'
import { useInboxStore } from '@/stores/inbox'
import { useSyncStore } from '@/stores/sync'
import type { SyncStreamEvent } from '@/api/sync'

/**
 * 收件箱页（M4）挂载级冒烟：页签计数、状态筛选、提醒项完成/推迟、归档与移回、
 * 全部已读、归档已处理项、点击跳转（会话优先，其次按分类）、业务码提示、
 * SSE 到达刷新摘要与待处理列表、自动化运行状态徽标。全部走 fetch 桩。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import { toast } from 'vue-sonner'

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

function itemDto(over: Record<string, unknown> = {}) {
  return {
    id: 'r-1',
    type: 'reminder_due',
    kind: 'reminder',
    state: 'open',
    resolution: null,
    title: '提醒：交季度报告',
    body: '到点了',
    data: { task_id: 't-1' },
    read_at: null,
    resolved_at: null,
    archived_at: null,
    created_at: '2026-11-28T00:00:00Z',
    actions: ['complete', 'snooze'],
    ...over,
  }
}

function stubSummary(over: Record<string, unknown> = {}) {
  stub.on('GET', '/inbox/summary', () =>
    envelope({
      unread: 2,
      open_total: 3,
      open_confirms: 1,
      open_reminders: 2,
      by_kind: { reminder: 2, confirm: 1 },
      ...over,
    }),
  )
}

/** 默认桩：待处理两条（提醒未读 + 自动化已读）+ 会话通知一条 */
function stubDefault() {
  stubSummary()
  stub.on('GET', '/inbox', () =>
    envelope({
      list: [
        itemDto(),
        itemDto({
          id: 'a-1',
          type: 'automation_finished',
          kind: 'automation',
          title: '抓取行情 运行成功',
          body: '已生成简报',
          data: { automation_id: 'am-1', run_id: 'run-1', status: 'success' },
          read_at: '2026-11-28T01:00:00Z',
          actions: [],
        }),
      ],
      total: 2,
      page: 1,
      page_size: 20,
      unread_count: 2,
    }),
  )
}

async function mountView(path = '/inbox'): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/inbox', name: 'inbox', component: InboxView },
      { path: '/todos', name: 'todos', component: { template: '<div class="todos-stub" />' } },
      { path: '/automations', name: 'automations', component: { template: '<div class="auto-stub" />' } },
      { path: '/c/:id', name: 'conversation', component: { template: '<div class="conv-stub" />' } },
    ],
  })
  await router.push(path)
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(InboxView, {
    attachTo: document.body,
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
}

function bodyButton(testid: string): HTMLButtonElement | null {
  return document.querySelector(`[data-testid="${testid}"]`)
}

async function clickBody(testid: string): Promise<void> {
  const button = bodyButton(testid)
  if (!button) throw new Error(`找不到按钮 ${testid}`)
  button.click()
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubDefault()
  vi.mocked(toast.success).mockClear()
  vi.mocked(toast.error).mockClear()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  document.body.innerHTML = ''
})

describe('收件箱页（M4）', () => {
  it('页签计数来自 summary：全部是各分类之和，缺的分类补 0；角标写进 store', async () => {
    await mountView()
    expect(wrapper!.find('[data-testid="inbox-tab-count-all"]').text()).toBe('3')
    expect(wrapper!.find('[data-testid="inbox-tab-count-reminder"]').text()).toBe('2')
    expect(wrapper!.find('[data-testid="inbox-tab-count-confirm"]').text()).toBe('1')
    expect(wrapper!.find('[data-testid="inbox-tab-count-automation"]').text()).toBe('0')
    expect(wrapper!.find('[data-testid="inbox-tab-count-feed"]').text()).toBe('0')
    // 摘要同时是侧栏/铃铛角标的数据源
    expect(useInboxStore().summary.unread).toBe(2)
    // 列表渲染：未读条目有未读圆点，自动化条目带运行状态徽标
    expect(wrapper!.find('[data-testid="inbox-unread-dot-r-1"]').classes()).toContain('bg-primary')
    expect(wrapper!.find('[data-testid="inbox-run-status-a-1"]').exists()).toBe(true)
    expect(wrapper!.text()).toContain('运行成功')
  })

  it('状态筛选切换：请求带 state 参数；已归档视图显示「移回」', async () => {
    await mountView()
    stub.on('GET', '/inbox', (call) => {
      const url = new URL(call.url, 'http://localhost')
      if (url.searchParams.get('state') !== 'archived') throw new Error('应带 state=archived')
      return envelope({
        list: [itemDto({ id: 'x-1', state: 'archived', archived_at: '2026-11-28T02:00:00Z', actions: [] })],
        total: 1,
        page: 1,
        page_size: 20,
        unread_count: 0,
      })
    })
    stub.on('POST', '/inbox/x-1/restore', () => envelope(itemDto({ id: 'x-1', state: 'open' })))
    await clickBody('inbox-state-archived')
    expect(wrapper!.find('[data-testid="inbox-item-x-1"]').exists()).toBe(true)
    const restoreCalls = stub.calls.filter((call) => call.url.includes('/inbox/x-1/restore'))
    expect(restoreCalls).toHaveLength(0)
    // 移回
    await clickBody('inbox-restore-x-1')
    expect(stub.calls.some((call) => call.url.includes('/inbox/x-1/restore'))).toBe(true)
    // 移回后条目离开「已归档」筛选
    expect(wrapper!.find('[data-testid="inbox-item-x-1"]').exists()).toBe(false)
  })

  it('提醒项「完成」：POST act complete，条目离开待处理视图，成功提示', async () => {
    await mountView()
    stub.on('POST', '/inbox/r-1/act', () =>
      envelope(itemDto({ state: 'resolved', resolution: 'done', resolved_at: '2026-11-28T03:00:00Z', actions: [] })),
    )
    await clickBody('inbox-complete-r-1')
    const act = stub.calls.find((call) => call.url.includes('/inbox/r-1/act'))
    expect(act).toBeDefined()
    expect(act!.body).toEqual({ action: 'complete' })
    expect(wrapper!.find('[data-testid="inbox-item-r-1"]').exists()).toBe(false)
    expect(toast.success).toHaveBeenCalledWith('已完成')
    // 动作后刷新摘要
    expect(stub.calls.filter((call) => call.url.includes('/inbox/summary')).length).toBeGreaterThan(1)
  })

  it('提醒项「推迟 1 小时」：act snooze 带 snooze_minutes=60', async () => {
    await mountView()
    stub.on('POST', '/inbox/r-1/act', () => envelope(itemDto()))
    await clickBody('inbox-snooze-r-1')
    const act = stub.calls.find((call) => call.url.includes('/inbox/r-1/act'))
    expect(act!.body).toEqual({ action: 'snooze', snooze_minutes: 60 })
    expect(toast.success).toHaveBeenCalledWith('已推迟 1 小时')
  })

  it('业务码提示：动作返回 409/13903 时 toast 展示后端中文说明', async () => {
    await mountView()
    stub.on('POST', '/inbox/r-1/act', () =>
      jsonResponse(errorEnvelope(13903, '该通知已处理，不能重复操作'), 409),
    )
    await clickBody('inbox-complete-r-1')
    expect(toast.error).toHaveBeenCalledWith('该通知已处理，不能重复操作')
  })

  it('待确认项不渲染动作按钮：对话通道未接线（后端 409/13905），前端不给入口', async () => {
    stub.on('GET', '/inbox', () =>
      envelope({
        list: [
          itemDto({
            id: 'cf-1',
            type: 'confirm_required',
            kind: 'confirm',
            title: '工具执行确认',
            actions: ['approve', 'reject'],
          }),
          itemDto(),
        ],
        total: 2,
        page: 1,
        page_size: 20,
        unread_count: 2,
      }),
    )
    await mountView()
    // 待确认项只展示标题与分类徽标，没有 complete/snooze/approve/reject 按钮；
    // 走不到 act 接口，也就不会触发 13905 的「回到对话里重新发起」提示
    expect(wrapper!.find('[data-testid="inbox-item-cf-1"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="inbox-complete-cf-1"]').exists()).toBe(false)
    expect(wrapper!.find('[data-testid="inbox-snooze-cf-1"]').exists()).toBe(false)
    // 对照：提醒项有按钮
    expect(wrapper!.find('[data-testid="inbox-complete-r-1"]').exists()).toBe(true)
  })

  it('单条归档：POST archive；条目离开待处理视图', async () => {
    await mountView()
    stub.on('POST', '/inbox/r-1/archive', () =>
      envelope(itemDto({ state: 'archived', archived_at: '2026-11-28T02:00:00Z', actions: [] })),
    )
    await clickBody('inbox-archive-r-1')
    expect(stub.calls.some((call) => call.url.includes('/inbox/r-1/archive'))).toBe(true)
    expect(wrapper!.find('[data-testid="inbox-item-r-1"]').exists()).toBe(false)
  })

  it('全部已读：POST /inbox/read-all，列表就地置已读', async () => {
    await mountView()
    stub.on('POST', '/inbox/read-all', () => envelope(null))
    await clickBody('inbox-mark-all')
    expect(stub.calls.some((call) => call.url.includes('/inbox/read-all'))).toBe(true)
    expect(wrapper!.find('[data-testid="inbox-unread-dot-r-1"]').classes()).not.toContain(
      'bg-primary',
    )
    expect(toast.success).toHaveBeenCalledWith('全部通知已标记为已读')
  })

  it('归档已处理项：archive-all 请求体是空对象（不传筛选），提示归档条数并重拉列表', async () => {
    await mountView()
    stub.on('POST', '/inbox/archive-all', () => envelope({ archived_count: 5 }))
    await clickBody('inbox-archive-all')
    const archiveAll = stub.calls.find((call) => call.url.includes('/inbox/archive-all'))
    expect(archiveAll!.body).toEqual({})
    expect(toast.success).toHaveBeenCalledWith('已归档 5 条')
    // 重拉列表：/inbox 至少被请求两次（首屏 + 归档后）
    expect(stub.calls.filter((call) => call.url.includes('/inbox?') || /inbox$/.test(call.url)).length).toBeGreaterThanOrEqual(2)
  })

  it('点击条目：带 conversation_id 跳会话（顺带标记已读）；提醒无会话跳待办', async () => {
    stub.on('GET', '/inbox', () =>
      envelope({
        list: [
          itemDto({
            id: 'c-1',
            type: 'subagent_report',
            kind: 'feed',
            title: '子 agent 汇报',
            data: { conversation_id: 'c-9' },
            actions: [],
          }),
        ],
        total: 1,
        page: 1,
        page_size: 20,
        unread_count: 1,
      }),
    )
    await mountView()
    stub.on('POST', '/inbox/c-1/read', () =>
      envelope(itemDto({ id: 'c-1', kind: 'feed', data: { conversation_id: 'c-9' }, actions: [], read_at: '2026-11-28T04:00:00Z' })),
    )
    await wrapper!.find('[data-testid="inbox-card-c-1"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((call) => call.url.includes('/inbox/c-1/read'))).toBe(true)
    expect(router.currentRoute.value.path).toBe('/c/c-9')
  })

  it('点击提醒条目（无会话）：标记已读后跳待办页', async () => {
    await mountView()
    stub.on('POST', '/inbox/r-1/read', () => envelope(itemDto({ read_at: '2026-11-28T04:00:00Z' })))
    await wrapper!.find('[data-testid="inbox-card-r-1"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/todos')
  })

  it('SSE notification.received：刷新摘要；待处理视图重拉列表', async () => {
    await mountView()
    const summaryCallsBefore = stub.calls.filter((call) =>
      call.url.includes('/inbox/summary'),
    ).length
    const event = {
      event: 'notification.received',
      data: {
        notification: {
          id: 'n-new',
          type: 'reminder_due',
          title: '新提醒',
          body: '',
          data: null,
          read_at: null,
          created_at: '2026-11-28T05:00:00Z',
        },
      },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    const summaryCallsAfter = stub.calls.filter((call) => call.url.includes('/inbox/summary'))
    expect(summaryCallsAfter.length).toBeGreaterThan(summaryCallsBefore)
    expect(stub.calls.filter((call) => /\/inbox\?|\/inbox$/.test(call.url)).length).toBe(2)
  })

  it('纯展示映射：kind 图标齐全、处理结论徽标样式、自动化状态徽标', () => {
    expect(KIND_ICONS.reminder).toBeDefined()
    expect(KIND_ICONS.notice).toBeDefined()
    expect(RESOLUTION_BADGES.done).toBe('success')
    expect(RESOLUTION_BADGES.rejected).toBe('danger')
    expect(automationStatusBadge('success')).toMatchObject({ variant: 'success' })
    expect(automationStatusBadge('timeout')).toMatchObject({ variant: 'danger' })
    expect(automationStatusBadge('queued')).toMatchObject({ variant: 'neutral' })
    expect(automationStatusBadge('unknown-status')).toMatchObject({ variant: 'neutral' })
    expect(automationStatusBadge(null)).toBeNull()
    expect(automationStatusBadge(undefined)).toBeNull()
  })
})
