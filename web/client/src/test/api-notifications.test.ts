import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import {
  apiClearNotifications,
  apiDeleteNotification,
  apiListNotifications,
  apiMarkAllNotificationsRead,
  apiMarkNotificationRead,
  mapNotification,
  notificationTarget,
} from '@/api/notifications'

/** 站内通知接口封装（N7）：路径、查询串、信封映射与跳转目标推导 */

let stub: FetchStub

type NotificationD = import('@/api/schema').components['schemas']['Notification']

/** 生成物把 data 定成 Record<string, never>（索引签名无意义），测试里用宽入参 + 断言收窄 */
function notificationDto(over: Record<string, unknown> = {}): NotificationD {
  return {
    id: 'n-1',
    type: 'reminder_due',
    title: '提醒：交季度报告',
    body: '到点了，别忘了交报告',
    data: { task_id: 't-1', missed: false },
    read_at: null,
    created_at: '2026-11-28T00:00:00Z',
    ...over,
  } as unknown as NotificationD
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('通知接口封装', () => {
  it('列表：映射分页、unread_count 与驼峰字段', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({
        list: [
          notificationDto(),
          notificationDto({ id: 'n-2', read_at: '2026-11-28T01:00:00Z', data: null }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
        unread_count: 5,
      }),
    )
    const result = await apiListNotifications()
    expect(result.total).toBe(2)
    expect(result.unreadCount).toBe(5)
    expect(result.list[0].readAt).toBeNull()
    expect(result.list[0].data).toEqual({ task_id: 't-1', missed: false })
    expect(result.list[1].readAt).toBe('2026-11-28T01:00:00Z')
    expect(result.list[1].data).toBeNull()
  })

  it('列表：unread_only / 分页进查询串；false 不带参数', async () => {
    stub.on('GET', '/notifications', () =>
      envelope({ list: [], total: 0, page: 2, page_size: 20, unread_count: 0 }),
    )
    await apiListNotifications({ unreadOnly: true, page: 2, pageSize: 20 })
    let url = stub.calls[0].url
    expect(url).toContain('unread_only=true')
    expect(url).toContain('page=2')
    expect(url).toContain('page_size=20')

    await apiListNotifications({ unreadOnly: false })
    url = stub.calls[1].url
    expect(url).toBe('/api/v1/notifications')
  })

  it('标记已读：PATCH 到 read 端点，返回已读后的通知', async () => {
    stub.on('PATCH', '/notifications/n-1/read', () =>
      envelope(notificationDto({ read_at: '2026-11-28T02:00:00Z' })),
    )
    const updated = await apiMarkNotificationRead('n-1')
    expect(stub.calls[0].method).toBe('PATCH')
    expect(updated.readAt).toBe('2026-11-28T02:00:00Z')
  })

  it('全部已读 / 清空：POST 到动词端点；清空缺省不带请求体', async () => {
    stub.on('POST', '/notifications/read-all', () => new Response(null, { status: 204 }))
    await apiMarkAllNotificationsRead()
    expect(stub.calls[0].method).toBe('POST')

    stub.on('POST', '/notifications/clear', (call) => {
      expect(call.body).toBeUndefined()
      return new Response(null, { status: 204 })
    })
    await apiClearNotifications()
    expect(stub.calls[1].url.endsWith('/notifications/clear')).toBe(true)

    stub.on('POST', '/notifications/clear', () => new Response(null, { status: 204 }))
    await apiClearNotifications({ before: '2026-01-01T00:00:00Z', readOnly: false })
    expect(stubsLastBody()).toEqual({
      before: '2026-01-01T00:00:00Z',
      read_only: false,
    })
  })

  it('删除：DELETE 到单条路径', async () => {
    // 204 无响应体：信封解析不该碰空 body
    stub.on('DELETE', '/notifications/n-1', () => new Response(null, { status: 204 }))
    await apiDeleteNotification('n-1')
    expect(stub.calls[0].method).toBe('DELETE')
    expect(stub.calls[0].url.endsWith('/notifications/n-1')).toBe(true)
  })

  it('跳转目标：task_id → /todos；conversation_id → 会话；其余 null', () => {
    expect(notificationTarget(mapNotification(notificationDto()))).toBe('/todos')
    expect(
      notificationTarget(mapNotification(notificationDto({ data: { conversation_id: 'c-9' } }))),
    ).toBe('/c/c-9')
    expect(notificationTarget(mapNotification(notificationDto({ data: null })))).toBeNull()
    expect(
      notificationTarget(mapNotification(notificationDto({ type: 'budget_alert', data: {} }))),
    ).toBeNull()
    // 形状不对的 data 不抛错，按无落点处理
    expect(
      notificationTarget(mapNotification(notificationDto({ data: { task_id: 123 } }))),
    ).toBeNull()
  })
})

function stubsLastBody(): unknown {
  return stub.calls.at(-1)?.body
}
