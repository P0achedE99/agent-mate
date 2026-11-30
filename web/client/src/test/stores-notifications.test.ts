import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, installFetchStub, type FetchStub } from './helpers'

/**
 * 通知角标 store + sync 通道的 notification.received 分发。
 *
 * 全部用真实的 useSyncStore().handleEvent（不 mock 分发逻辑），验证：
 * - 收到未读通知 → 角标 +1、订阅者收到映射后的通知；
 * - 已读通知推送不虚增角标；
 * - 形状不对的事件被忽略、订阅者抛错不打断后续订阅者与连接层；
 * - sync.stop() 清零角标（换账号不串）。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import { onSyncNotificationReceived, useSyncStore } from '@/stores/sync'
import { useNotificationsStore } from '@/stores/notifications'
import type { SyncStreamEvent } from '@/api/sync'
import type { NotificationItem } from '@/api/notifications'

let stub: FetchStub

function notificationDto(over: Record<string, unknown> = {}) {
  return {
    id: 'n-1',
    type: 'reminder_due',
    title: '提醒：交季度报告',
    body: '',
    data: { task_id: 't-1' },
    read_at: null,
    created_at: '2026-11-28T00:00:00Z',
    ...over,
  }
}

function emit(dto: unknown | null) {
  const event = {
    event: 'notification.received',
    data: dto === null ? undefined : { notification: dto },
  } as unknown as SyncStreamEvent
  useSyncStore().handleEvent(event)
}

/** 直接给事件 data（绕过包装），覆盖形状不对的外层 */
function emitRaw(data: unknown) {
  const event = { event: 'notification.received', data } as unknown as SyncStreamEvent
  useSyncStore().handleEvent(event)
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('通知角标 store', () => {
  it('refresh：从列表接口的 unread_count 校准角标（page_size=1 也要是全量口径）', async () => {
    stub.on('GET', '/notifications', (call) => {
      expect(call.url).toContain('page_size=1')
      return envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 7 })
    })
    const store = useNotificationsStore()
    await store.refresh()
    expect(store.unreadCount).toBe(7)
    expect(store.loaded).toBe(true)
  })

  it('refresh 在途经 SSE 累加的增量不被旧响应覆盖（修复前会失败）', async () => {
    // 响应挂起：unread_count=7 是请求发出时刻的旧口径
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 7 }))
    })
    stub.on('GET', '/notifications', () => gated)
    const store = useNotificationsStore()
    store.unreadCount = 5
    const pending = store.refresh()
    // 在途：来了一条未读（5 → 6）
    store.applyReceived({ id: 'a', readAt: null } as NotificationItem)
    release()
    await pending
    // 修复前：直接覆盖成 7，吃掉在途的 +1；修复后 7 + 1 = 8
    expect(store.unreadCount).toBe(8)
    expect(store.loaded).toBe(true)
  })

  it('校准保留基线以来的净变化：SSE +1 与本地已读 -1 并存时不虚增', async () => {
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 3 }))
    })
    stub.on('GET', '/notifications', () => gated)
    const store = useNotificationsStore()
    store.unreadCount = 3
    const pending = store.refresh()
    store.applyReceived({ id: 'a', readAt: null } as NotificationItem) // 3 → 4
    store.onMarkedRead(true) // 4 → 3
    release()
    await pending
    // 净变化 0：校准后仍是服务端口径 3，不把在途波动叠进去
    expect(store.unreadCount).toBe(3)
  })

  it('ensureLoaded：只补拉一次；重复调用不重复请求', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 3 }),
    )
    const store = useNotificationsStore()
    await store.ensureLoaded()
    await store.ensureLoaded()
    expect(stub.calls).toHaveLength(1)
    expect(store.unreadCount).toBe(3)
  })

  it('applyReceived：未读 +1，已读不计数', () => {
    const store = useNotificationsStore()
    store.applyReceived({ id: 'a', readAt: null } as NotificationItem)
    expect(store.unreadCount).toBe(1)
    store.applyReceived({ id: 'b', readAt: '2026-01-01T00:00:00Z' } as NotificationItem)
    expect(store.unreadCount).toBe(1)
  })

  it('onMarkedRead / onDeleted：未读才递减，不出现负数', () => {
    const store = useNotificationsStore()
    store.unreadCount = 1
    store.onMarkedRead(true)
    expect(store.unreadCount).toBe(0)
    store.onMarkedRead(true) // 已是 0，不得变负
    expect(store.unreadCount).toBe(0)
    store.onMarkedRead(false)
    expect(store.unreadCount).toBe(0)
    store.applyReceived({ id: 'c', readAt: null } as NotificationItem)
    store.onDeleted({ id: 'c', readAt: null } as NotificationItem)
    expect(store.unreadCount).toBe(0)
    store.onDeleted({ id: 'd', readAt: '2026-01-01T00:00:00Z' } as NotificationItem)
    expect(store.unreadCount).toBe(0)
  })

  it('onAllRead / reset', () => {
    const store = useNotificationsStore()
    store.unreadCount = 9
    store.onAllRead()
    expect(store.unreadCount).toBe(0)
    store.unreadCount = 9
    store.loaded = true
    store.reset()
    expect(store.unreadCount).toBe(0)
    expect(store.loaded).toBe(false)
  })

  it('两份快照之间夹的增量只随最新快照采用一次（修复前会重复计入）', async () => {
    // 两份快照都挂起：T（如通知页首屏）先发出，unread_count=10 是它发出时刻
    // 的口径；P（如顶栏补拉）后发出，SSE 那条已计入，unread_count=11
    let releaseT: () => void = () => {}
    let releaseP: () => void = () => {}
    let calls = 0
    stub.on('GET', '/notifications', () => {
      calls += 1
      return new Promise((resolve) => {
        if (calls === 1) {
          releaseT = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 10 }))
        } else {
          releaseP = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 11 }))
        }
      })
    })
    const store = useNotificationsStore()
    const first = store.refresh()
    // T 在途时 SSE +1（0 → 1），之后才发出第二份快照 P
    store.applyReceived({ id: 'a', readAt: null } as NotificationItem)
    expect(store.unreadCount).toBe(1)
    const second = store.refresh()
    // 旧快照 T 先落地：丢弃（它发出时还没有那条 SSE，应用它会把增量重复计入）
    releaseT()
    await first
    expect(store.unreadCount).toBe(1)
    // 最新的 P 后落地：11 已含 SSE 那条，不再叠加
    releaseP()
    await second
    expect(store.unreadCount).toBe(11)
  })

  it('reset() 后旧代次的在途校准落地：被丢弃，不复活旧账号计数（修复前会失败）', async () => {
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 7 }))
    })
    stub.on('GET', '/notifications', () => gated)
    const store = useNotificationsStore()
    const pending = store.refresh()
    // 换账号：清零并作废在途的旧代次快照
    store.reset()
    release()
    await pending.catch(() => {})
    // 修复前：旧账号的 unread_count=7 直接套在新账号上
    expect(store.unreadCount).toBe(0)
  })
})

describe('sync 通道分发 notification.received', () => {
  it('未读通知：角标 +1，订阅者收到映射后的通知；退订后不再收到', () => {
    const store = useNotificationsStore()
    const received: NotificationItem[] = []
    const unsubscribe = onSyncNotificationReceived((item) => received.push(item))

    emit(notificationDto())
    expect(store.unreadCount).toBe(1)
    expect(received).toHaveLength(1)
    expect(received[0].title).toBe('提醒：交季度报告')
    expect(received[0].readAt).toBeNull()

    unsubscribe()
    emit(notificationDto({ id: 'n-2' }))
    expect(received).toHaveLength(1)
    // 角标不依赖订阅者，照常累计
    expect(store.unreadCount).toBe(2)
  })

  it('已读通知推送：不虚增角标', () => {
    emit(notificationDto({ read_at: '2026-11-28T01:00:00Z' }))
    expect(useNotificationsStore().unreadCount).toBe(0)
  })

  it('形状不对的事件（缺 notification / 非 object）：被忽略，不抛异常', () => {
    expect(() => emitRaw(undefined)).not.toThrow()
    expect(() => emitRaw('不是对象')).not.toThrow()
    expect(() => emitRaw({ notification: null })).not.toThrow()
    expect(() => emitRaw({ notification: 42 })).not.toThrow()
    expect(useNotificationsStore().unreadCount).toBe(0)
  })

  it('订阅者抛错：被隔离，后续订阅者照常收到，handleEvent 不冒泡', () => {
    const errSpy = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const received: string[] = []
    // 订阅表是模块级注册表，会跨用例存活：结束时必须退订会抛错的订阅者，
    // 否则它后面的用例每次 emit 都会在 stderr 上留下报错痕迹
    const unsubscribeThrowing = onSyncNotificationReceived(() => {
      throw new Error('订阅者故障')
    })
    const unsubscribeOk = onSyncNotificationReceived((item) => received.push(item.id))
    try {
      expect(() => emit(notificationDto())).not.toThrow()
      expect(received).toEqual(['n-1'])
      expect(useNotificationsStore().unreadCount).toBe(1)
    } finally {
      unsubscribeThrowing()
      unsubscribeOk()
      errSpy.mockRestore()
    }
  })

  it('sync.stop()：角标清零（换账号不串）', () => {
    const store = useNotificationsStore()
    emit(notificationDto())
    expect(store.unreadCount).toBe(1)
    useSyncStore().stop()
    expect(store.unreadCount).toBe(0)
    expect(store.loaded).toBe(false)
  })
})

describe('同步通道重连后的角标对账', () => {
  it('断线重连成功（waiting → open）时主动 refresh 校准一次', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 4 }),
    )
    const sync = useSyncStore()
    // 首次连接（idle → connecting → open）不算重连：不对账（顶栏挂载时已补拉）
    sync.onChannelStateChange('connecting')
    sync.onChannelStateChange('open')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.includes('/notifications'))).toBe(false)
    // 断线后重连成功：服务端会补发离线期间的事件，主动校准一次
    sync.onChannelStateChange('waiting')
    sync.onChannelStateChange('connecting')
    sync.onChannelStateChange('open')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.includes('page_size=1'))).toBe(true)
    expect(useNotificationsStore().unreadCount).toBe(4)
  })

  it('重连对账 + 补发不叠加：补发先到、快照后落地（修复前角标会「快照 + k」）', async () => {
    // 快照挂起：unread_count=3 已包含离线期间的那 2 条
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 3 }))
    })
    stub.on('GET', '/notifications', () => gated)
    const sync = useSyncStore()
    const store = useNotificationsStore()
    // 补发只进列表：角标不涨，但订阅者（通知页插顶）照常收到
    const listed: NotificationItem[] = []
    const unsubscribe = onSyncNotificationReceived((item) => listed.push(item))
    sync.onChannelStateChange('waiting')
    sync.onChannelStateChange('connecting')
    sync.onChannelStateChange('open')
    // 补发先到（created_at 早于重连时刻）：只插列表、不进角标账本
    emit(notificationDto({ id: 'r-1', created_at: '2020-01-01T00:00:00Z' }))
    emit(notificationDto({ id: 'r-2', created_at: '2020-01-01T00:01:00Z' }))
    expect(store.unreadCount).toBe(0)
    expect(listed).toHaveLength(2)
    // 快照后落地：3 已含那 2 条，不得再叠加
    release()
    await flushPromises()
    expect(store.unreadCount).toBe(3)
    unsubscribe()
  })

  it('重连对账 + 补发不叠加：快照先落地、补发后到（修复前角标会「快照 + k」）', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 1, unread_count: 3 }),
    )
    const sync = useSyncStore()
    sync.onChannelStateChange('waiting')
    sync.onChannelStateChange('connecting')
    sync.onChannelStateChange('open')
    await flushPromises()
    expect(useNotificationsStore().unreadCount).toBe(3)
    // 服务端按 Last-Event-ID 补发离线期间的 2 条：已包含在快照里，不再计数
    emit(notificationDto({ id: 'r-1', created_at: '2020-01-01T00:00:00Z' }))
    emit(notificationDto({ id: 'r-2', created_at: '2020-01-01T00:01:00Z' }))
    expect(useNotificationsStore().unreadCount).toBe(3)
    // 重连后的新通知（created_at 晚于重连时刻）照常 +1：屏蔽线没有误伤
    emit(notificationDto({ id: 'r-live', created_at: '2099-01-01T00:00:00Z' }))
    expect(useNotificationsStore().unreadCount).toBe(4)
  })
})
