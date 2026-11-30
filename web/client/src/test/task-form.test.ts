import { describe, expect, it } from 'vitest'
import {
  datetimeLocalToIso,
  emptyTaskForm,
  formToTaskInput,
  isoToDatetimeLocal,
  repeatRuleToForm,
  taskInputToForm,
  taskItemToForm,
  taskInputToUpdatePatch,
  validateTaskForm,
  type TaskFormState,
} from '@/components/todos/taskForm'

/** 待办表单纯逻辑：datetime-local ↔ ISO 换算、回填、校验与入参组装 */

function form(over: Partial<TaskFormState> = {}): TaskFormState {
  return { ...emptyTaskForm(), ...over }
}

describe('datetime-local 换算', () => {
  it('datetimeLocalToIso：本地墙上时间 → UTC ISO；空串/非法 → null', () => {
    // 本地时区下 2026-12-01T08:00 的 UTC 时刻是唯一确定的
    const iso = datetimeLocalToIso('2026-12-01T08:00')
    expect(iso).toBe(new Date(2026, 11, 1, 8, 0).toISOString())
    expect(datetimeLocalToIso('')).toBeNull()
    expect(datetimeLocalToIso('not-a-date')).toBeNull()
  })

  it('isoToDatetimeLocal：ISO → 本地墙上时间；空/非法 → 空串', () => {
    const local = isoToDatetimeLocal('2026-12-01T00:00:00Z')
    const d = new Date('2026-12-01T00:00:00Z')
    const pad = (n: number) => String(n).padStart(2, '0')
    expect(local).toBe(
      `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`,
    )
    expect(isoToDatetimeLocal(null)).toBe('')
    expect(isoToDatetimeLocal('bad')).toBe('')
  })

  it('来回换算稳定（datetime-local 只有分钟精度）', () => {
    const iso = '2026-06-15T03:30:00Z'
    const roundTrip = datetimeLocalToIso(isoToDatetimeLocal(iso))
    expect(new Date(roundTrip ?? '').getTime()).toBe(new Date(iso).getTime())
  })
})

describe('回填', () => {
  it('repeatRuleToForm：until 优先；只有 count 时按次数；空规则全空', () => {
    expect(repeatRuleToForm({ freq: 'daily', interval: 2, until: '2027-01-01T00:00:00Z' })).toEqual({
      repeatFreq: 'daily',
      repeatInterval: '2',
      repeatEndMode: 'until',
      repeatUntil: isoToDatetimeLocal('2027-01-01T00:00:00Z'),
      repeatCount: '1',
    })
    expect(repeatRuleToForm({ freq: 'weekly', interval: 1, count: 5 }).repeatEndMode).toBe('count')
    expect(repeatRuleToForm({ freq: 'monthly', interval: 1 }).repeatEndMode).toBe('none')
    expect(repeatRuleToForm(null).repeatFreq).toBe('')
  })

  it('taskItemToForm：任务字段进表单；空备注按空处理', () => {
    const state = taskItemToForm({
      title: '交报告',
      notes: '',
      dueAt: '2026-12-01T07:00:00Z',
      remindAt: '2026-12-01T01:00:00Z',
      repeatRule: null,
    })
    expect(state.title).toBe('交报告')
    expect(state.notes).toBe('')
    expect(state.dueAt).not.toBe('')
    expect(state.remindAt).not.toBe('')
    expect(state.repeatFreq).toBe('')
  })

  it('taskInputToForm：一句话解析结果（title 可能为 null）回填不抛错', () => {
    const state = taskInputToForm({ title: null, remindAt: '2026-12-01T01:00:00Z' })
    expect(state.title).toBe('')
    expect(state.remindAt).not.toBe('')
  })

  it('taskInputToForm：解析缺标题时用原句预填标题并截断到 200；有标题不覆盖', () => {
    expect(taskInputToForm({ title: null }, '明天提醒我喝水').title).toBe('明天提醒我喝水')
    expect(taskInputToForm({ title: '  ' }, '备选原句').title).toBe('备选原句')
    expect(taskInputToForm({ title: null }, 'x'.repeat(250)).title).toHaveLength(200)
    expect(taskInputToForm({ title: '真标题' }, '原句').title).toBe('真标题')
  })
})

describe('validateTaskForm', () => {
  it('空标题 → errorTitleRequired；超长 → errorTitleTooLong', () => {
    expect(validateTaskForm(form())).toBe('todos.errorTitleRequired')
    expect(validateTaskForm(form({ title: 'x'.repeat(201) }))).toBe('todos.errorTitleTooLong')
  })

  it('备注超 2000 → errorNotesTooLong', () => {
    expect(validateTaskForm(form({ title: 't', notes: 'n'.repeat(2001) }))).toBe(
      'todos.errorNotesTooLong',
    )
  })

  it('提醒为空 + 重复规则 → errorRepeatNeedsRemind（前端先拦，后端同口径会拒）', () => {
    expect(
      validateTaskForm(form({ title: 't', repeatFreq: 'daily', remindAt: '' })),
    ).toBe('todos.errorRepeatNeedsRemind')
    expect(
      validateTaskForm(form({ title: 't', repeatFreq: 'daily', remindAt: '2026-12-01T08:00' })),
    ).toBeNull()
  })

  it('截止早于提醒 → errorRemindAfterDue（新建前置拦；后端只在编辑时拒，创建后再改就晚了）', () => {
    expect(
      validateTaskForm(form({ title: 't', dueAt: '2026-12-01T08:00', remindAt: '2026-12-02T08:00' })),
    ).toBe('todos.errorRemindAfterDue')
    // 提醒不晚于截止：放行
    expect(
      validateTaskForm(form({ title: 't', dueAt: '2026-12-02T08:00', remindAt: '2026-12-01T08:00' })),
    ).toBeNull()
    expect(
      validateTaskForm(form({ title: 't', dueAt: '2026-12-01T08:00', remindAt: '2026-12-01T08:00' })),
    ).toBeNull()
    // 只填其一时不校验先后（创建时后端会把空提醒落到截止时间）
    expect(validateTaskForm(form({ title: 't', remindAt: '2026-12-01T08:00' }))).toBeNull()
    expect(validateTaskForm(form({ title: 't', dueAt: '2026-12-01T08:00' }))).toBeNull()
  })

  it('间隔 1–12；结束方式 until 缺时间 / count 超 365 都拦下', () => {
    const base = { title: 't', repeatFreq: 'daily' as const, remindAt: '2026-12-01T08:00' }
    expect(validateTaskForm(form({ ...base, repeatInterval: '0' }))).toBe('todos.errorIntervalRange')
    expect(validateTaskForm(form({ ...base, repeatInterval: '13' }))).toBe('todos.errorIntervalRange')
    expect(validateTaskForm(form({ ...base, repeatInterval: '1.5' }))).toBe(
      'todos.errorIntervalRange',
    )
    expect(
      validateTaskForm(form({ ...base, repeatEndMode: 'until', repeatUntil: '' })),
    ).toBe('todos.errorRepeatUntilRequired')
    expect(
      validateTaskForm(form({ ...base, repeatEndMode: 'count', repeatCount: '0' })),
    ).toBe('todos.errorCountRange')
    expect(
      validateTaskForm(form({ ...base, repeatEndMode: 'count', repeatCount: '366' })),
    ).toBe('todos.errorCountRange')
    expect(validateTaskForm(form({ ...base, repeatEndMode: 'count', repeatCount: '365' }))).toBeNull()
  })
})

describe('formToTaskInput / taskInputToUpdatePatch', () => {
  it('组装创建入参：时间转 ISO、无重复时显式 null、trim 标题', () => {
    const input = formToTaskInput(
      form({
        title: ' 交报告 ',
        notes: ' 说明 ',
        dueAt: '2026-12-01T08:00',
        remindAt: '2026-12-01T08:00',
        repeatFreq: 'daily',
        repeatInterval: '2',
        repeatEndMode: 'count',
        repeatCount: '5',
      }),
    )
    expect(input.title).toBe('交报告')
    expect(input.notes).toBe('说明')
    expect(input.dueAt).toBe(new Date(2026, 11, 1, 8, 0).toISOString())
    expect(input.repeatRule).toEqual({
      freq: 'daily',
      interval: 2,
      count: 5,
    })
  })

  it('没选重复规则时 repeatRule 为 null；结束方式 none 不带 until/count', () => {
    const input = formToTaskInput(form({ title: 't', repeatFreq: '' }))
    expect(input.repeatRule).toBeNull()
    const rule = formToTaskInput(form({ title: 't', repeatFreq: 'daily', remindAt: 'x' })) // remindAt 非法 → null，但校验在前
    expect(rule.repeatRule).toEqual({ freq: 'daily', interval: 1 })
  })

  it('taskInputToUpdatePatch：只带相对原任务变化的字段；显式 null 表示清除', () => {
    const original = {
      title: '交报告',
      notes: '说明',
      dueAt: '2026-12-01T07:00:00Z',
      remindAt: '2026-12-01T01:00:00Z',
      repeatRule: { freq: 'daily' as const, interval: 2 },
    }
    const unchangedInput = {
      title: '交报告',
      notes: '说明',
      dueAt: '2026-12-01T07:00:00Z',
      remindAt: '2026-12-01T01:00:00Z',
      repeatRule: { freq: 'daily' as const, interval: 2 },
    }
    // 全部未变 → 空 patch（调用方跳过请求，空 patch 后端会 422）
    expect(taskInputToUpdatePatch(unchangedInput, original)).toEqual({})
    // 原值带秒且表单未改动：时间字段不回传（回填按分钟截断，发了会把秒截成 0）
    expect(
      taskInputToUpdatePatch(
        {
          title: '交报告',
          notes: '说明',
          dueAt: '2026-12-01T07:00:00.456Z',
          remindAt: '2026-12-01T01:00:45Z',
          repeatRule: { freq: 'daily', interval: 2, until: '2027-01-01T00:00:30Z' },
        },
        {
          ...original,
          dueAt: '2026-12-01T07:00:45.678Z',
          remindAt: '2026-12-01T01:00:45Z',
          repeatRule: { freq: 'daily', interval: 2, until: '2027-01-01T00:00:30.500Z' },
        },
      ),
    ).toEqual({})
    // 清空备注与重复规则：显式 null
    expect(
      taskInputToUpdatePatch(
        { title: '交报告', notes: '', dueAt: null, remindAt: null, repeatRule: null },
        original,
      ),
    ).toEqual({ notes: null, dueAt: null, remindAt: null, repeatRule: null })
    // 只改标题，其余未动
    expect(taskInputToUpdatePatch({ ...unchangedInput, title: '新标题' }, original)).toEqual({
      title: '新标题',
    })
  })
})
