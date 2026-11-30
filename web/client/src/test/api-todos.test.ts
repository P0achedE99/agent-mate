import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import {
  apiCompleteTask,
  apiCreateTask,
  apiDeleteTask,
  apiListTasks,
  apiParseTask,
  apiReopenTask,
  apiSnoozeTask,
  apiUpdateTask,
} from '@/api/todos'

/** 待办接口封装（H5）：路径、查询串、请求体与驼峰映射 */

let stub: FetchStub

function taskDto(over: Record<string, unknown> = {}) {
  return {
    id: 't-1',
    title: '交季度报告',
    notes: '给老板那份',
    due_at: '2026-12-01T07:00:00Z',
    remind_at: '2026-12-01T01:00:00Z',
    repeat_rule: null,
    status: 'pending',
    delivery_status: 'scheduled',
    delivered_count: 0,
    last_delivered_at: null,
    source: 'manual',
    completed_at: null,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-02T00:00:00Z',
    ...over,
  }
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('待办接口封装', () => {
  it('列表：映射驼峰字段与分页；重复规则保留 interval/until/count', async () => {
    stub.on('GET', '/tasks', () =>
      envelope({
        list: [
          taskDto({
            repeat_rule: { freq: 'weekly', interval: 2, count: 5 },
            source: 'agent',
            status: 'done',
            completed_at: '2026-11-03T00:00:00Z',
            remind_at: null,
            due_at: null,
            delivery_status: 'none',
          }),
        ],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    const result = await apiListTasks()
    expect(result.total).toBe(1)
    const item = result.list[0]
    expect(item.dueAt).toBeNull()
    expect(item.remindAt).toBeNull()
    expect(item.repeatRule).toEqual({ freq: 'weekly', interval: 2, count: 5 })
    expect(item.deliveryStatus).toBe('none')
    expect(item.source).toBe('agent')
    expect(item.completedAt).toBe('2026-11-03T00:00:00Z')
  })

  it('列表：status/q/from/to/分页进查询串', async () => {
    stub.on('GET', '/tasks', () => envelope({ list: [], total: 0, page: 2, page_size: 20 }))
    await apiListTasks({
      status: 'all',
      q: '报告',
      from: '2026-12-01T00:00:00Z',
      to: '2026-12-31T00:00:00Z',
      page: 2,
      pageSize: 20,
    })
    const url = stub.calls[0].url
    expect(url).toContain('/tasks?')
    expect(url).toContain('status=all')
    expect(url).toContain(encodeURIComponent('报告'))
    expect(url).toContain('from=2026-12-01T00%3A00%3A00Z')
    expect(url).toContain('to=2026-12-31T00%3A00%3A00Z')
    expect(url).toContain('page=2')
    expect(url).toContain('page_size=20')
  })

  it('创建：驼峰入参转 snake_case，可选字段省略时不出现', async () => {
    stub.on('POST', '/tasks', (call) =>
      envelope(taskDto(call.body as Record<string, unknown>)),
    )
    const created = await apiCreateTask({
      title: '交季度报告',
      dueAt: '2026-12-01T07:00:00Z',
      remindAt: null,
      repeatRule: null,
    })
    expect(created.title).toBe('交季度报告')
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body.title).toBe('交季度报告')
    expect(body.due_at).toBe('2026-12-01T07:00:00Z')
    // 显式 null 必须保留（= 不提醒），不能丢
    expect(body.remind_at).toBeNull()
    expect(body.repeat_rule).toBeNull()
    expect(body).not.toHaveProperty('notes')
  })

  it('创建：重复规则带上 freq/interval/until/count', async () => {
    stub.on('POST', '/tasks', () => envelope(taskDto()))
    await apiCreateTask({
      title: '吃药',
      remindAt: '2026-12-01T01:00:00Z',
      repeatRule: { freq: 'daily', interval: 2, until: '2027-01-01T00:00:00Z' },
    })
    const body = stub.calls[0].body as Record<string, unknown>
    expect(body.repeat_rule).toEqual({
      freq: 'daily',
      interval: 2,
      until: '2027-01-01T00:00:00Z',
    })
  })

  it('修改：只提交提供的字段（显式 null 表示清除）', async () => {
    stub.on('PATCH', '/tasks/t-1', () => envelope(taskDto({ remind_at: null })))
    const updated = await apiUpdateTask('t-1', { remindAt: null })
    expect(updated.remindAt).toBeNull()
    const body = stub.calls[0].body as Record<string, unknown>
    expect(JSON.stringify(body)).toBe(JSON.stringify({ remind_at: null }))
  })

  it('完成 / 重开 / 延后：动词端点与请求体', async () => {
    stub.on('POST', '/tasks/t-1/complete', () => envelope(taskDto({ status: 'done' })))
    const done = await apiCompleteTask('t-1')
    expect(done.status).toBe('done')

    stub.on('POST', '/tasks/t-1/reopen', () => envelope(taskDto()))
    const reopened = await apiReopenTask('t-1')
    expect(reopened.status).toBe('pending')

    stub.on('POST', '/tasks/t-1/snooze', () => envelope(taskDto()))
    const snoozed = await apiSnoozeTask('t-1', 60)
    expect(snoozed.id).toBe('t-1')
    const body = stub.calls.at(-1)?.body as Record<string, unknown>
    expect(body).toEqual({ minutes: 60 })
  })

  it('删除：DELETE 请求到任务路径', async () => {
    // 204 无响应体：信封解析不该碰空 body
    stub.on('DELETE', '/tasks/t-1', () => new Response(null, { status: 204 }))
    await apiDeleteTask('t-1')
    expect(stub.calls[0].method).toBe('DELETE')
    expect(stub.calls[0].url.endsWith('/tasks/t-1')).toBe(true)
  })

  it('一句话解析：请求体带 text，响应映射成驼峰（缺字段为 null/不出现）', async () => {
    stub.on('POST', '/tasks/parse', () =>
      envelope({
        title: '交报告',
        due_at: '2026-12-01T07:00:00Z',
        remind_at: '2026-12-01T07:00:00Z',
      }),
    )
    const parsed = await apiParseTask('明天下午三点提醒我交报告')
    expect(stub.calls[0].body).toEqual({ text: '明天下午三点提醒我交报告' })
    expect(parsed.title).toBe('交报告')
    expect(parsed.dueAt).toBe('2026-12-01T07:00:00Z')
    expect(parsed.remindAt).toBe('2026-12-01T07:00:00Z')
    expect(parsed).not.toHaveProperty('notes')
    expect(parsed).not.toHaveProperty('repeatRule')
  })

  it('一句话解析：解析不出时间时字段为 null', async () => {
    stub.on('POST', '/tasks/parse', () => envelope({ title: '随便一件事' }))
    const parsed = await apiParseTask('随便一件事')
    expect(parsed.title).toBe('随便一件事')
    expect(parsed.dueAt).toBeUndefined()
    expect(parsed.remindAt).toBeUndefined()
  })
})
