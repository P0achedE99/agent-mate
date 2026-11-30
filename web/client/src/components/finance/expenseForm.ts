/**
 * 记账表单的纯逻辑（无 Vue 依赖，便于测试）。
 *
 * 金额口径与后端一致：库里是整数「分」，界面输入输出是「元」的十进制文本
 * （最多两位小数）。换算全程走字符串/整数运算，不经浮点（0.1 + 0.2 这类
 * 误差在源头就不会出现）。时间字段是 datetime-local 的本地墙上时间，提交前
 * 转成带时区 ISO-8601；月份按浏览器本地时区筛选——后端统计口径是 UTC+8，
 * 边界日可能差一两条，这是两端约定的已知口径（不在前端擅自换算时区）。
 */
import {
  categoriesOf,
  type ExpenseCreateInput,
  type ExpenseDirection,
  type ExpenseItem,
  type ExpenseUpdateInput,
} from '@/api/finance'

/** 契约上限：单笔金额 100 亿分（= 1 亿元） */
export const MAX_AMOUNT_MINOR = 10_000_000_000

/**
 * 元的十进制文本 → 分。只接受「整数部分 + 至多两位小数」的纯数字串；
 * 金额为 0 或超出契约上限返回 null（负号、逗号、算式等一律不收）。
 */
export function yuanTextToMinor(text: string): number | null {
  const match = /^(\d{1,12})(?:\.(\d{1,2}))?$/.exec(text.trim())
  if (!match) return null
  const minor = BigInt(match[1]) * 100n + BigInt((match[2] ?? '').padEnd(2, '0') || '0')
  if (minor === 0n || minor > BigInt(MAX_AMOUNT_MINOR)) return null
  return Number(minor)
}

/** 分 → 元的十进制文本（固定两位小数）；金额恒为正，不考虑负数 */
export function minorToYuanText(minor: number): string {
  const whole = Math.trunc(minor / 100)
  const frac = minor - whole * 100
  return `${whole}.${String(frac).padStart(2, '0')}`
}

const pad = (n: number) => String(n).padStart(2, '0')

/** datetime-local 值（本地墙上时间）→ 带时区 ISO 字符串；空串/非法返回 null */
export function datetimeLocalToIso(value: string): string | null {
  if (!value) return null
  const time = new Date(value).getTime()
  return Number.isFinite(time) ? new Date(time).toISOString() : null
}

/** 带时区 ISO → datetime-local 值（本地墙上时间）；空/非法返回空串 */
export function isoToDatetimeLocal(iso: string | null | undefined): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (!Number.isFinite(d.getTime())) return ''
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function nowDatetimeLocal(): string {
  return isoToDatetimeLocal(new Date().toISOString())
}

/** 本地时区的月份键 YYYY-MM */
export function monthKeyOf(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}`
}

export function currentMonthKey(): string {
  return monthKeyOf(new Date())
}

/** 月份键加减 N 个月（跨年进退位）；入参须是本模块产出的 YYYY-MM */
export function addMonths(monthKey: string, delta: number): string {
  const [y, m] = monthKey.split('-').map(Number) as [number, number]
  const total = y * 12 + (m - 1) + delta
  return `${Math.floor(total / 12)}-${pad(((total % 12) + 12) % 12 + 1)}`
}

/**
 * 月份键 → 列表查询的 from/to（带时区 ISO-8601，口径 from ≤ occurred_at ≤ to）。
 * 按浏览器本地时区取整月；与后端 UTC+8 的统计口径在边界日可能差一两条（已知口径）。
 */
export function monthRange(monthKey: string): { from: string; to: string } {
  const [y, m] = monthKey.split('-').map(Number) as [number, number]
  const from = new Date(y, m - 1, 1)
  const to = new Date(y, m, 0, 23, 59, 59, 999)
  return { from: from.toISOString(), to: to.toISOString() }
}

/** 分类是否属于该方向的固定清单（后端会对不匹配的组合返回 422，前端先拦） */
export function categoryIsValid(
  direction: ExpenseDirection,
  category: string | null | undefined,
): boolean {
  return (categoriesOf(direction) as readonly string[]).includes(category ?? '')
}

/** 表单状态：金额存元的文本，时间存 datetime-local 值 */
export interface ExpenseFormState {
  amount: string
  direction: ExpenseDirection
  /** 分类键；只放当前方向清单里的值 */
  category: string
  /** 空串表示不指定（后端按现在） */
  occurredAt: string
  note: string
}

/** 新建空表单：支出/其他分类，发生时间默认现在（本地时区） */
export function emptyExpenseForm(): ExpenseFormState {
  return {
    amount: '',
    direction: 'expense',
    category: 'other',
    occurredAt: nowDatetimeLocal(),
    note: '',
  }
}

/** 切换收支方向；原分类不属于新方向的清单时落回 other */
export function switchDirection(form: ExpenseFormState, direction: ExpenseDirection): void {
  form.direction = direction
  if (!categoryIsValid(direction, form.category)) form.category = 'other'
}

/** 表单字段的局部更新（表单字段组件经 change 事件抛出，父组件落回自己的状态） */
export type ExpenseFormPatch = Partial<Omit<ExpenseFormState, 'direction'>> & {
  direction?: ExpenseDirection
}

/**
 * 把局部更新落回表单状态；带 direction 时按方向切换语义处理（分类不匹配
 * 落回 other）。字段组件不能直接改 props，所以由父组件调这个函数。
 */
export function applyFormPatch(form: ExpenseFormState, patch: ExpenseFormPatch): void {
  if (patch.direction !== undefined && patch.direction !== form.direction) {
    switchDirection(form, patch.direction)
  }
  if (patch.amount !== undefined) form.amount = patch.amount
  if (patch.category !== undefined) form.category = patch.category
  if (patch.occurredAt !== undefined) form.occurredAt = patch.occurredAt
  if (patch.note !== undefined) form.note = patch.note
}

/** 分类在方向切换后是否仍合法；不合法时 UI 要重置（见 switchDirection） */
function safeCategory(direction: ExpenseDirection, category: string | undefined): string {
  return categoryIsValid(direction, category) ? (category as string) : 'other'
}

/** 一句话解析结果（即创建入参）回填表单 */
export function parseInputToForm(input: ExpenseCreateInput): ExpenseFormState {
  const direction: ExpenseDirection = input.direction === 'income' ? 'income' : 'expense'
  return {
    amount: minorToYuanText(input.amountMinor),
    direction,
    category: safeCategory(direction, input.category),
    occurredAt: isoToDatetimeLocal(input.occurredAt) || nowDatetimeLocal(),
    note: input.note ?? '',
  }
}

/** 已有流水回填表单（编辑） */
export function expenseItemToForm(item: ExpenseItem): ExpenseFormState {
  return {
    amount: minorToYuanText(item.amountMinor),
    direction: item.direction,
    category: safeCategory(item.direction, item.category),
    occurredAt: isoToDatetimeLocal(item.occurredAt) || nowDatetimeLocal(),
    note: item.note,
  }
}

/**
 * 表单校验：返回文案键；null 表示通过。逐项短路，第一条错误即返回。
 * 校验口径与契约一致：金额 > 0、不超过单笔上限、至多两位小数；备注 ≤ 500。
 */
export function validateExpenseForm(form: ExpenseFormState): string | null {
  const text = form.amount.trim()
  if (!text) return 'finance.errorAmountRequired'
  // 整数位数不限：位数超限的先过格式关，由下面的上限判定给出「超上限」，
  // 而不是误报成「格式错误」
  const FORMAT = /^\d+(?:\.\d{1,2})?$/
  // 格式不合法（含负号、算式、三位小数）与金额为 0 都按格式错误提示；
  // 格式合法但被拒只剩超出单笔上限一种情况
  if (!FORMAT.test(text) || /^0+(\.0+)?$/.test(text)) return 'finance.errorAmountInvalid'
  if (yuanTextToMinor(text) === null) return 'finance.errorAmountTooLarge'
  if (!categoryIsValid(form.direction, form.category)) return 'finance.errorCategoryInvalid'
  if (form.note.length > 500) return 'finance.errorNoteTooLong'
  return null
}

/** 校验文案键 → 要就地标红的字段；null 表示落到通用错误条（如后端错误） */
export function errorFieldOf(key: string): 'amount' | 'category' | 'note' | null {
  if (key.startsWith('finance.errorAmount')) return 'amount'
  if (key === 'finance.errorCategoryInvalid') return 'category'
  if (key === 'finance.errorNoteTooLong') return 'note'
  return null
}

/** 表单 → 创建入参；校验通过后调用。未填时间/备注按省略提交（后端给默认值） */
export function formToCreateInput(form: ExpenseFormState): ExpenseCreateInput {
  const input: ExpenseCreateInput = {
    amountMinor: yuanTextToMinor(form.amount.trim()) as number,
    direction: form.direction,
    category: form.category,
  }
  const occurredAt = datetimeLocalToIso(form.occurredAt)
  if (occurredAt) input.occurredAt = occurredAt
  const note = form.note.trim()
  if (note) input.note = note
  return input
}

/** 表单 → 修改入参：只带相对原流水有变化的字段（空 patch 后端会 422） */
export function formToUpdatePatch(
  form: ExpenseFormState,
  original: ExpenseItem,
): ExpenseUpdateInput {
  const patch: ExpenseUpdateInput = {}
  const minor = yuanTextToMinor(form.amount.trim())
  if (minor !== null && minor !== original.amountMinor) patch.amountMinor = minor
  if (form.direction !== original.direction) patch.direction = form.direction
  if (form.category !== original.category) patch.category = form.category
  const occurredAt = datetimeLocalToIso(form.occurredAt)
  // datetime-local 只有分钟精度：回填时原值的秒及以下被丢掉。所以拿表单值与
  // isoToDatetimeLocal(original)（同为分钟精度的本地串）比较，而不是比时刻——
  // 原值带秒且表单未改动时两者相同，不发 occurred_at（发了既多一次无变化请求，
  // 还会把秒悄悄截成 0；夏令时的重复小时里时刻比较还会把未改动的时间偏一小时）
  if (occurredAt !== null && form.occurredAt !== isoToDatetimeLocal(original.occurredAt)) {
    patch.occurredAt = occurredAt
  }
  // 与新建口径一致：备注按 trim 后比较与提交，只补了首尾空格不算变化
  const note = form.note.trim()
  if (note !== original.note) patch.note = note
  return patch
}
