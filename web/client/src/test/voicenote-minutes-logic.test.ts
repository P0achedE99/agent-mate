import { describe, expect, it } from 'vitest'
import {
  buildMinutesTodosBody,
  buildMinutesUpdateBody,
  fromDateTimeInputValue,
  joinLines,
  minutesToDraft,
  splitLines,
  summarizeTodosResults,
  toDateTimeInputValue,
  type MinutesDraft,
} from '@/components/voicenote/minutes'
import type { VoiceNoteMinutes } from '@/api/voiceNotes'

/* 会议纪要的纯逻辑：纪要 ↔ 可编辑草稿互转、PUT 保存体构造（整份提交、
 * 一行一条、id/todo_id 原样回传、空标题条目拦截）、建待办请求体（勾选 /
 * 全部未建）、建待办结果汇总、datetime-local 与 ISO 互转。 */

function minutesFixture(over: Partial<VoiceNoteMinutes> = {}): VoiceNoteMinutes {
  return {
    note_id: 'note-1',
    title: '周会',
    summary: '讨论了排期',
    topics: ['排期讨论', '风险同步'],
    decisions: ['下周发版'],
    action_items: [
      {
        id: 'item-1',
        title: '写周报',
        owner: '小明',
        due_date: '2026-03-02T10:00:00.000Z',
        todo_id: 'todo-9',
      },
      { id: 'item-2', title: '约评审', owner: null, due_date: null, todo_id: null },
    ],
    source: 'auto',
    usage: null,
    created_at: '2026-03-01T08:00:00Z',
    updated_at: '2026-03-01T08:00:00Z',
    ...over,
  }
}

function draftFixture(over: Partial<MinutesDraft> = {}): MinutesDraft {
  return {
    title: '周会',
    summary: '讨论了排期',
    topicsText: '排期讨论\n风险同步',
    decisionsText: '下周发版',
    items: [{ id: 'item-1', title: '写周报', owner: '小明', dueDate: '', todoId: 'todo-9' }],
    ...over,
  }
}

describe('splitLines / joinLines', () => {
  it('一行一条：去空白行与首尾空白', () => {
    expect(splitLines('a\n b \n\n\nc')).toEqual(['a', 'b', 'c'])
    expect(joinLines(['a', 'b'])).toBe('a\nb')
  })
})

describe('minutesToDraft / buildMinutesUpdateBody（保存体构造）', () => {
  it('纪要转草稿再保存：title/summary/topics/decisions 整组替换，id 与 todo_id 原样回传', () => {
    const draft = minutesToDraft(minutesFixture())
    const body = buildMinutesUpdateBody(draft)!
    expect(body.title).toBe('周会')
    expect(body.summary).toBe('讨论了排期')
    expect(body.topics).toEqual(['排期讨论', '风险同步'])
    expect(body.decisions).toEqual(['下周发版'])
    expect(body.action_items).toHaveLength(2)
    expect(body.action_items?.[0]).toMatchObject({ id: 'item-1', todo_id: 'todo-9' })
    expect(body.action_items?.[1]).toMatchObject({ id: 'item-2', todo_id: null, owner: null })
  })

  it('owner 空白归一为 null；dueDate 经 datetime-local 值转回 ISO', () => {
    const body = buildMinutesUpdateBody(
      draftFixture({
        items: [{ id: 'i', title: 'x', owner: '  ', dueDate: '2026-03-02T18:30', todoId: null }],
      }),
    )!
    expect(body.action_items?.[0]?.owner).toBeNull()
    expect(body.action_items?.[0]?.due_date).toBe(fromDateTimeInputValue('2026-03-02T18:30'))
  })

  it('标题空白或超 200 字：返回 null（本地拦截，不发请求）', () => {
    expect(buildMinutesUpdateBody(draftFixture({ title: '  ' }))).toBeNull()
    expect(buildMinutesUpdateBody(draftFixture({ title: 'x'.repeat(201) }))).toBeNull()
  })

  it('事项标题为空的条目：返回 null（后端会因空标题拒绝整份提交）', () => {
    expect(
      buildMinutesUpdateBody(
        draftFixture({ items: [{ id: 'i', title: ' ', owner: '', dueDate: '', todoId: null }] }),
      ),
    ).toBeNull()
  })
})

describe('buildMinutesTodosBody（建待办请求体）', () => {
  const items = [
    { id: 'a', title: 'x', owner: null, due_date: null, todo_id: 't1' },
    { id: 'b', title: 'y', owner: null, due_date: null, todo_id: null },
    { id: 'c', title: 'z', owner: null, due_date: null, todo_id: null },
  ]

  it('有勾选：只带勾选的 item_ids', () => {
    expect(buildMinutesTodosBody(items, new Set(['b', 'c']))).toEqual(['b', 'c'])
  })
  it('没勾选：返回 undefined（省略请求体 = 全部未建）', () => {
    expect(buildMinutesTodosBody(items, new Set())).toBeUndefined()
  })
})

describe('summarizeTodosResults', () => {
  it('统计成功数并抽出失败明细', () => {
    const { okCount, failures } = summarizeTodosResults([
      { item_id: 'a', ok: true, todo_id: 't' },
      { item_id: 'b', ok: false, todo_id: null, reason: '已经建过待办' },
    ])
    expect(okCount).toBe(1)
    expect(failures).toEqual([{ itemId: 'b', reason: '已经建过待办' }])
  })
})

describe('datetime-local 互转', () => {
  it('ISO ↔ 本地 input 值往返', () => {
    const iso = '2026-03-02T02:30:00.000Z'
    const local = toDateTimeInputValue(iso)
    expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/)
    expect(fromDateTimeInputValue(local)).toBe(new Date(local).toISOString())
  })
  it('空与非法：空串 / null', () => {
    expect(toDateTimeInputValue(null)).toBe('')
    expect(toDateTimeInputValue('not-a-date')).toBe('')
    expect(fromDateTimeInputValue('')).toBeNull()
  })
})
