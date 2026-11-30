import { describe, expect, it } from 'vitest'
import {
  MAX_AMOUNT_MINOR,
  addMonths,
  categoryIsValid,
  datetimeLocalToIso,
  emptyExpenseForm,
  errorFieldOf,
  expenseItemToForm,
  formToCreateInput,
  formToUpdatePatch,
  isoToDatetimeLocal,
  minorToYuanText,
  monthKeyOf,
  monthRange,
  parseInputToForm,
  switchDirection,
  validateExpenseForm,
  yuanTextToMinor,
} from '@/components/finance/expenseForm'
import type { ExpenseItem } from '@/api/finance'

/** 记账表单纯逻辑：金额「元 ↔ 分」十进制换算、月份工具、校验与入参产出 */

function expenseItem(over: Partial<ExpenseItem> = {}): ExpenseItem {
  return {
    id: 'e-1',
    amountMinor: 3550,
    currency: 'CNY',
    direction: 'expense',
    category: 'food',
    occurredAt: '2026-11-27T12:30:00Z',
    note: '午饭',
    source: 'manual',
    createdAt: '2026-11-27T12:31:00Z',
    updatedAt: '2026-11-27T12:31:00Z',
    ...over,
  }
}

describe('金额换算：元的十进制文本 → 分', () => {
  it('常规金额：35.5 → 3550，"35.50" → 3550，35 → 3500', () => {
    expect(yuanTextToMinor('35.5')).toBe(3550)
    expect(yuanTextToMinor('35.50')).toBe(3550)
    expect(yuanTextToMinor('35')).toBe(3500)
    expect(yuanTextToMinor(' 35.5 ')).toBe(3550)
  })

  it('0.1 这类二进制浮点无法精确表示的金额不产生误差', () => {
    // 不经浮点：0.1 元 → 10 分、0.2 元 → 20 分，永远不出 10.000000000000002
    expect(yuanTextToMinor('0.1')).toBe(10)
    expect(yuanTextToMinor('0.2')).toBe(20)
    expect(yuanTextToMinor('0.3')).toBe(30)
    expect(minorToYuanText(yuanTextToMinor('0.1')! + yuanTextToMinor('0.2')!)).toBe('0.30')
  })

  it('非法输入返回 null：负数、算式、三位小数、逗号、空串、0', () => {
    expect(yuanTextToMinor('0.1 + 0.2')).toBeNull()
    expect(yuanTextToMinor('-5')).toBeNull()
    expect(yuanTextToMinor('35.555')).toBeNull()
    expect(yuanTextToMinor('1,000')).toBeNull()
    expect(yuanTextToMinor('')).toBeNull()
    expect(yuanTextToMinor('0')).toBeNull()
    expect(yuanTextToMinor('0.00')).toBeNull()
  })

  it('超出契约上限（100 亿分）返回 null，边界值可收', () => {
    expect(yuanTextToMinor('100000000')).toBe(MAX_AMOUNT_MINOR)
    expect(yuanTextToMinor('100000000.01')).toBeNull()
    expect(yuanTextToMinor('100000001')).toBeNull()
  })
})

describe('金额换算：分 → 元的十进制文本', () => {
  it('固定两位小数；整数千分位不进位', () => {
    expect(minorToYuanText(3550)).toBe('35.50')
    expect(minorToYuanText(3500)).toBe('35.00')
    expect(minorToYuanText(1)).toBe('0.01')
    expect(minorToYuanText(100)).toBe('1.00')
    expect(minorToYuanText(MAX_AMOUNT_MINOR)).toBe('100000000.00')
  })
})

describe('月份工具（本地时区）', () => {
  it('monthKeyOf 按本地时区取 YYYY-MM', () => {
    // 用本地时间构造日期，断言与时区无关
    expect(monthKeyOf(new Date(2026, 10, 28))).toBe('2026-11')
    expect(monthKeyOf(new Date(2027, 0, 1))).toBe('2027-01')
  })

  it('addMonths 跨年进退位', () => {
    expect(addMonths('2026-11', 2)).toBe('2027-01')
    expect(addMonths('2027-01', -1)).toBe('2026-12')
    expect(addMonths('2026-12', 1)).toBe('2027-01')
    expect(addMonths('2026-11', 0)).toBe('2026-11')
  })

  it('monthRange 覆盖整月：from ≤ 月内任一时刻 ≤ to，跨月时刻在外', () => {
    const { from, to } = monthRange('2026-11')
    const fromTime = new Date(from).getTime()
    const toTime = new Date(to).getTime()
    expect(fromTime).toBeLessThanOrEqual(new Date(2026, 10, 15, 12).getTime())
    expect(toTime).toBeGreaterThanOrEqual(new Date(2026, 10, 30, 23, 59, 59, 999).getTime())
    expect(fromTime).toBeGreaterThan(new Date(2026, 9, 31, 23, 59, 59, 999).getTime())
    expect(toTime).toBeLessThan(new Date(2026, 11, 1).getTime())
  })
})

describe('datetime-local ↔ ISO（本地墙上时间）', () => {
  it('来回转换保持同一时刻与本地墙上值', () => {
    const iso = datetimeLocalToIso('2026-11-27T20:30')
    expect(iso).not.toBeNull()
    expect(isoToDatetimeLocal(iso)).toBe('2026-11-27T20:30')
  })

  it('空串与非法值', () => {
    expect(datetimeLocalToIso('')).toBeNull()
    expect(isoToDatetimeLocal(null)).toBe('')
    expect(isoToDatetimeLocal('not-a-date')).toBe('')
  })
})

describe('分类与方向联动', () => {
  it('分类必须属于方向清单', () => {
    expect(categoryIsValid('expense', 'food')).toBe(true)
    expect(categoryIsValid('expense', 'salary')).toBe(false)
    expect(categoryIsValid('income', 'salary')).toBe(true)
    expect(categoryIsValid('income', 'food')).toBe(false)
    expect(categoryIsValid('expense', null)).toBe(false)
  })

  it('切方向后不匹配的分类落回 other，匹配的保留', () => {
    const form = emptyExpenseForm()
    form.category = 'food'
    switchDirection(form, 'income')
    // food 不在收入清单里：落回 other
    expect(form.category).toBe('other')
    // other 两边都合法：切回支出应原样保留（修复前这三段断言是先赋值再断言的恒真式）
    switchDirection(form, 'expense')
    expect(form.category).toBe('other')
    // 同方向切换：合法分类不被重置
    form.category = 'food'
    switchDirection(form, 'expense')
    expect(form.category).toBe('food')
  })
})

describe('表单校验与入参产出', () => {
  it('校验口径：金额必填、合法、非零、两位小数；备注 ≤ 500', () => {
    expect(validateExpenseForm(emptyExpenseForm())).toBe('finance.errorAmountRequired')
    const bad = emptyExpenseForm()
    bad.amount = '0.1 + 0.2'
    expect(validateExpenseForm(bad)).toBe('finance.errorAmountInvalid')
    bad.amount = '0'
    expect(validateExpenseForm(bad)).toBe('finance.errorAmountInvalid')
    bad.amount = '100000001'
    expect(validateExpenseForm(bad)).toBe('finance.errorAmountTooLarge')
    bad.amount = '35.5'
    bad.note = 'x'.repeat(501)
    expect(validateExpenseForm(bad)).toBe('finance.errorNoteTooLong')
    bad.note = ''
    expect(validateExpenseForm(bad)).toBeNull()
  })

  it('整数部分 13 位及以上按「超上限」提示，而不是「格式错误」', () => {
    const over = emptyExpenseForm()
    over.amount = '9999999999999'
    expect(validateExpenseForm(over)).toBe('finance.errorAmountTooLarge')
    // 边界值仍合法：1 亿元整
    const edge = emptyExpenseForm()
    edge.amount = '100000000.00'
    expect(validateExpenseForm(edge)).toBeNull()
  })

  it('errorFieldOf：金额类错误标金额、分类不匹配标分类、备注超长标备注，其余落空', () => {
    expect(errorFieldOf('finance.errorAmountRequired')).toBe('amount')
    expect(errorFieldOf('finance.errorAmountInvalid')).toBe('amount')
    expect(errorFieldOf('finance.errorAmountTooLarge')).toBe('amount')
    expect(errorFieldOf('finance.errorCategoryInvalid')).toBe('category')
    expect(errorFieldOf('finance.errorNoteTooLong')).toBe('note')
    expect(errorFieldOf('finance.createdToast')).toBeNull()
  })

  it('校验拦截方向与分类不匹配的组合', () => {
    const form = emptyExpenseForm()
    form.amount = '10'
    form.direction = 'income'
    form.category = 'food'
    expect(validateExpenseForm(form)).toBe('finance.errorCategoryInvalid')
  })

  it('formToCreateInput：金额换算成分，空时间/备注按省略提交', () => {
    const form = emptyExpenseForm()
    form.amount = '35.5'
    form.category = 'food'
    form.occurredAt = ''
    form.note = '  '
    const input = formToCreateInput(form)
    expect(input.amountMinor).toBe(3550)
    expect(input.direction).toBe('expense')
    expect(input.category).toBe('food')
    expect(input).not.toHaveProperty('occurredAt')
    expect(input).not.toHaveProperty('note')
  })

  it('formToUpdatePatch：只带相对原流水有变化的字段；无变化时为空', () => {
    const original = expenseItem()
    const form = expenseItemToForm(original)
    expect(formToUpdatePatch(form, original)).toEqual({})

    form.amount = '42.00'
    form.note = '改了备注'
    const patch = formToUpdatePatch(form, original)
    expect(patch).toEqual({ amountMinor: 4200, note: '改了备注' })
    expect(patch).not.toHaveProperty('direction')
    expect(patch).not.toHaveProperty('category')
    expect(patch).not.toHaveProperty('occurredAt')
  })

  it('formToUpdatePatch：时间变化转 ISO 后提交；零秒时刻往返不误报变化', () => {
    const original = expenseItem({ occurredAt: '2026-11-27T12:30:00Z' })
    const form = expenseItemToForm(original)
    // datetime-local 只有分钟精度：零秒的时刻往返后一致，不算变化
    expect(formToUpdatePatch(form, original)).toEqual({})

    form.occurredAt = isoToDatetimeLocal('2026-11-28T08:00:00Z')
    expect(formToUpdatePatch(form, original).occurredAt).toBe('2026-11-28T08:00:00.000Z')
  })

  it('formToUpdatePatch：原值带秒/微秒时未改动时间不发 occurred_at（修复前时刻比较会误报并截秒）', () => {
    const original = expenseItem({ occurredAt: '2026-11-27T12:30:45.123456Z' })
    const form = expenseItemToForm(original)
    // 回填丢掉秒：表单未改动 → 空 patch（视图层据此直接关闭对话框不发请求）
    expect(formToUpdatePatch(form, original)).toEqual({})
    // 只改金额：patch 里没有 occurred_at，秒不会被截成 :00
    form.amount = '42.00'
    expect(formToUpdatePatch(form, original)).toEqual({ amountMinor: 4200 })
    // 真改了分钟：提交新 ISO，秒按字段精度为 0
    form.occurredAt = isoToDatetimeLocal('2026-11-27T13:35:00Z')
    expect(formToUpdatePatch(form, original)).toEqual({
      amountMinor: 4200,
      occurredAt: '2026-11-27T13:35:00.000Z',
    })
  })

  it('formToUpdatePatch：备注按 trim 后比较与提交（与新建口径一致）', () => {
    const original = expenseItem({ note: '午饭' })
    const form = expenseItemToForm(original)
    // 只补了首尾空格不算变化
    form.note = ' 午饭 '
    expect(formToUpdatePatch(form, original)).toEqual({})
    // 实际修改提交 trim 后的值
    form.note = ' 便餐 '
    expect(formToUpdatePatch(form, original)).toEqual({ note: '便餐' })
  })
})

describe('解析结果与流水回填', () => {
  it('parseInputToForm：金额转元文本，方向分类按清单校正，缺时间用现在', () => {
    const form = parseInputToForm({
      amountMinor: 2350,
      direction: 'expense',
      category: 'transport',
      occurredAt: '2026-11-28T10:00:00Z',
      note: '打车',
    })
    expect(form.amount).toBe('23.50')
    expect(form.direction).toBe('expense')
    expect(form.category).toBe('transport')
    expect(form.occurredAt).toBe(isoToDatetimeLocal('2026-11-28T10:00:00Z'))
    expect(form.note).toBe('打车')

    // 收入方向给了支出分类：落回 other，不把非法组合带进提交
    const income = parseInputToForm({ amountMinor: 100, direction: 'income', category: 'food' })
    expect(income.category).toBe('other')
    // 方向缺省按支出；时间缺省给当前本地时间（datetime-local 值可再转回 ISO）
    const minimal = parseInputToForm({ amountMinor: 100 })
    expect(minimal.direction).toBe('expense')
    expect(datetimeLocalToIso(minimal.occurredAt)).not.toBeNull()
  })

  it('expenseItemToForm：金额转元文本，时间转本地值', () => {
    const form = expenseItemToForm(expenseItem())
    expect(form.amount).toBe('35.50')
    expect(form.category).toBe('food')
    expect(form.occurredAt).toBe(isoToDatetimeLocal('2026-11-27T12:30:00Z'))
    expect(form.note).toBe('午饭')
  })
})
