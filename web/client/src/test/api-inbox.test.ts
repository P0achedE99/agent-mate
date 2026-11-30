import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import {
  apiActOnInboxItem,
  apiArchiveAllInbox,
  apiArchiveInboxItem,
  apiGetInboxSummary,
  apiListInbox,
  apiMarkAllInboxRead,
  apiMarkInboxRead,
  apiRestoreInboxItem,
  buildArchiveAllBody,
  inboxItemTarget,
  inboxTabs,
  type InboxItem,
} from '@/api/inbox'

/**
 * 收件箱接口封装（inbox 组）：纯逻辑（跳转目标解析、页签计数映射、批量归档
 * 请求体构造）直接断言；接口包装走 fetch 桩核对路径、查询串与请求体形状。
 */

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

function itemDto(over: Record<string, unknown> = {}) {
  return {
    id: 'i-1',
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

describe('收件箱纯逻辑', () => {
  it('inboxItemTarget：data.conversation_id 优先跳会话，其次按 kind 落页，其余不跳', () => {
    const base = { data: null } as unknown as InboxItem
    expect(
      inboxItemTarget({ ...base, kind: 'reminder', data: { conversation_id: 'c-9' } }),
    ).toBe('/c/c-9')
    expect(
      inboxItemTarget({ ...base, kind: 'notice', data: { conversation_id: 'c-9' } }),
    ).toBe('/c/c-9')
    expect(inboxItemTarget({ ...base, kind: 'reminder' })).toBe('/todos')
    expect(inboxItemTarget({ ...base, kind: 'automation' })).toBe('/automations')
    expect(inboxItemTarget({ ...base, kind: 'feed' })).toBeNull()
    expect(inboxItemTarget({ ...base, kind: 'notice' })).toBeNull()
    // conversation_id 形状不对（脏数据）时按没有处理
    expect(inboxItemTarget({ ...base, kind: 'reminder', data: { conversation_id: 42 } })).toBe(
      '/todos',
    )
  })

  it('inboxTabs：by_kind 缺的分类补 0，「全部」是各分类之和（含 notice）', () => {
    const tabs = inboxTabs({ byKind: { reminder: 2, notice: 1 } })
    expect(tabs.map((tab) => tab.kind)).toEqual([
      'all',
      'reminder',
      'confirm',
      'automation',
      'feed',
    ])
    expect(tabs.map((tab) => tab.count)).toEqual([3, 2, 0, 0, 0])
  })

  it('buildArchiveAllBody：只携带给出的筛选，整体省略时是空对象（不限筛选）', () => {
    expect(buildArchiveAllBody({})).toEqual({})
    expect(buildArchiveAllBody({ kind: 'reminder', state: 'resolved' })).toEqual({
      kind: 'reminder',
      state: 'resolved',
    })
    expect(buildArchiveAllBody({ type: 'reminder_due' })).toEqual({ type: 'reminder_due' })
    // 显式 null 与省略同义（契约里 null 表示不限）
    expect(buildArchiveAllBody({ kind: null })).toEqual({ kind: null })
  })
})

describe('收件箱接口封装', () => {
  it('列表：kind/state/page/page_size 进查询串，DTO 驼峰化', async () => {
    stub.on('GET', '/inbox', () =>
      envelope({
        list: [itemDto()],
        total: 1,
        page: 1,
        page_size: 20,
        unread_count: 2,
      }),
    )
    const result = await apiListInbox({ kind: 'reminder', state: 'open', page: 1, pageSize: 20 })
    const url = new URL(stub.calls[0]!.url, 'http://localhost')
    expect(url.pathname).toBe('/api/v1/inbox')
    expect(url.searchParams.get('kind')).toBe('reminder')
    expect(url.searchParams.get('state')).toBe('open')
    expect(url.searchParams.get('page')).toBe('1')
    expect(url.searchParams.get('page_size')).toBe('20')
    expect(result.list[0]).toMatchObject({
      id: 'i-1',
      kind: 'reminder',
      state: 'open',
      resolution: null,
      readAt: null,
      actions: ['complete', 'snooze'],
      data: { task_id: 't-1' },
    })
  })

  it('摘要：snake_case 映射成驼峰', async () => {
    stub.on('GET', '/inbox/summary', () =>
      envelope({
        unread: 1,
        open_total: 3,
        open_confirms: 1,
        open_reminders: 2,
        by_kind: { reminder: 2, confirm: 1 },
      }),
    )
    const summary = await apiGetInboxSummary()
    expect(summary).toEqual({
      unread: 1,
      openTotal: 3,
      openConfirms: 1,
      openReminders: 2,
      byKind: { reminder: 2, confirm: 1 },
    })
  })

  it('动作：act 请求体是 {action, snooze_minutes}，推迟缺省 60 分钟由调用方给', async () => {
    stub.on('POST', '/inbox/i-1/act', () => envelope(itemDto({ state: 'resolved', resolution: 'done', actions: [] })))
    const updated = await apiActOnInboxItem('i-1', { action: 'complete' })
    expect(stub.calls[0]!.method).toBe('POST')
    expect(stub.calls[0]!.url).toContain('/inbox/i-1/act')
    expect(stub.calls[0]!.body).toEqual({ action: 'complete' })
    expect(updated.resolution).toBe('done')
    expect(updated.actions).toEqual([])
  })

  it('已读 / 归档 / 移回：POST 到对应路径并返回更新后的条目', async () => {
    stub.on('POST', '/inbox/i-1/read', () => envelope(itemDto({ read_at: '2026-11-28T01:00:00Z' })))
    stub.on('POST', '/inbox/i-1/archive', () => envelope(itemDto({ state: 'archived' })))
    stub.on('POST', '/inbox/i-1/restore', () => envelope(itemDto({ state: 'open' })))
    stub.on('POST', '/inbox/read-all', () => envelope(null))

    const read = await apiMarkInboxRead('i-1')
    expect(read.readAt).toBe('2026-11-28T01:00:00Z')
    expect((await apiArchiveInboxItem('i-1')).state).toBe('archived')
    expect((await apiRestoreInboxItem('i-1')).state).toBe('open')
    await apiMarkAllInboxRead()
    expect(stub.calls.map((call) => call.url.split('/api/v1')[1])).toEqual([
      '/inbox/i-1/read',
      '/inbox/i-1/archive',
      '/inbox/i-1/restore',
      '/inbox/read-all',
    ])
  })

  it('批量归档：无筛选时请求体是空对象，返回归档条数', async () => {
    stub.on('POST', '/inbox/archive-all', () => envelope({ archived_count: 4 }))
    const count = await apiArchiveAllInbox()
    expect(stub.calls[0]!.body).toEqual({})
    expect(count).toBe(4)
  })
})
