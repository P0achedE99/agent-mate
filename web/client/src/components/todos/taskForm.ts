/**
 * 待办新建/编辑表单的纯逻辑（无 Vue 依赖，便于测试）。
 *
 * datetime-local 控件的值是"本地墙上时间"，提交前要转成带时区的 ISO-8601；
 * 回填时反向转换。重复规则的约束与契约一致：freq 必选、interval 1-12、
 * until 与 count 至多给一个、count 1-365；且只在设了提醒时间时才有意义
 * （后端对「提醒为空 + 重复规则」会拒绝，前端先拦）。
 */
import type {
  RepeatFreq,
  RepeatRule,
  TaskCreateInput,
  TaskItem,
  TaskUpdateInput,
} from '@/api/todos'

export type RepeatEndMode = 'none' | 'until' | 'count'

/** 表单的完整状态：时间字段存 datetime-local 值（本地），重复规则拆成控件友好的字段 */
export interface TaskFormState {
  title: string
  notes: string
  dueAt: string
  remindAt: string
  /** 空串表示不重复 */
  repeatFreq: RepeatFreq | ''
  repeatInterval: string
  repeatEndMode: RepeatEndMode
  repeatUntil: string
  repeatCount: string
}

export function emptyTaskForm(): TaskFormState {
  return {
    title: '',
    notes: '',
    dueAt: '',
    remindAt: '',
    repeatFreq: '',
    repeatInterval: '1',
    repeatEndMode: 'none',
    repeatUntil: '',
    repeatCount: '1',
  }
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

/** 把服务端的重复规则拆回表单字段；until 优先于 count（两者互斥） */
export function repeatRuleToForm(rule: RepeatRule | null): Pick<
  TaskFormState,
  'repeatFreq' | 'repeatInterval' | 'repeatEndMode' | 'repeatUntil' | 'repeatCount'
> {
  if (!rule) {
    return { repeatFreq: '', repeatInterval: '1', repeatEndMode: 'none', repeatUntil: '', repeatCount: '1' }
  }
  if (rule.until) {
    return {
      repeatFreq: rule.freq,
      repeatInterval: String(rule.interval ?? 1),
      repeatEndMode: 'until',
      repeatUntil: isoToDatetimeLocal(rule.until),
      repeatCount: '1',
    }
  }
  return {
    repeatFreq: rule.freq,
    repeatInterval: String(rule.interval ?? 1),
    repeatEndMode: rule.count != null ? 'count' : 'none',
    repeatUntil: '',
    repeatCount: rule.count != null ? String(rule.count) : '1',
  }
}

/** 从创建入参（含一句话解析结果）回填表单；解析缺标题时可用原句兜底 */
export function taskInputToForm(
  input: {
    title: string | null
    notes?: string
    dueAt?: string | null
    remindAt?: string | null
    repeatRule?: RepeatRule | null
  },
  /** 解析结果缺标题时预填的原句，超长截到契约上限 200 */
  fallbackTitle?: string,
): TaskFormState {
  const form = emptyTaskForm()
  const title = input.title?.trim() ? input.title : (fallbackTitle ?? '')
  form.title = title.slice(0, 200)
  if (input.notes) form.notes = input.notes
  form.dueAt = isoToDatetimeLocal(input.dueAt ?? null)
  form.remindAt = isoToDatetimeLocal(input.remindAt ?? null)
  Object.assign(form, repeatRuleToForm(input.repeatRule ?? null))
  return form
}

/** 从已有任务回填（编辑） */
export function taskItemToForm(item: {
  title: string
  notes: string
  dueAt: string | null
  remindAt: string | null
  repeatRule: RepeatRule | null
}): TaskFormState {
  return taskInputToForm({
    title: item.title,
    notes: item.notes || undefined,
    dueAt: item.dueAt,
    remindAt: item.remindAt,
    repeatRule: item.repeatRule,
  })
}

/** 表单校验：返回文案键；null 表示通过。逐项短路，第一条错误即返回 */
export function validateTaskForm(form: TaskFormState): string | null {
  const title = form.title.trim()
  if (!title) return 'todos.errorTitleRequired'
  if (title.length > 200) return 'todos.errorTitleTooLong'
  if (form.notes.length > 2000) return 'todos.errorNotesTooLong'

  // 契约：提醒时间不得晚于截止时间。后端只在编辑时校验，这里新建也前置拦下，
  // 否则「截止早于提醒」的任务创建之后永远无法编辑
  const dueAt = datetimeLocalToIso(form.dueAt)
  const remindAt = datetimeLocalToIso(form.remindAt)
  if (dueAt && remindAt && remindAt > dueAt) return 'todos.errorRemindAfterDue'

  // 契约：重复规则只在设了提醒时间时有意义；提醒为空时带重复规则后端会拒
  if (form.repeatFreq && !datetimeLocalToIso(form.remindAt)) return 'todos.errorRepeatNeedsRemind'
  if (!form.repeatFreq) return null

  const interval = Number(form.repeatInterval)
  if (!Number.isInteger(interval) || interval < 1 || interval > 12) {
    return 'todos.errorIntervalRange'
  }
  if (form.repeatEndMode === 'until' && !datetimeLocalToIso(form.repeatUntil)) {
    return 'todos.errorRepeatUntilRequired'
  }
  if (form.repeatEndMode === 'count') {
    const count = Number(form.repeatCount)
    if (!Number.isInteger(count) || count < 1 || count > 365) return 'todos.errorCountRange'
  }
  return null
}

/** 表单 → 创建入参；校验通过后调用（未填的时间按 null 提交＝显式不设） */
export function formToTaskInput(form: TaskFormState): TaskCreateInput {
  const input: TaskCreateInput = { title: form.title.trim() }
  if (form.notes.trim()) input.notes = form.notes.trim()
  input.dueAt = datetimeLocalToIso(form.dueAt)
  // 提醒时间留空且没选重复规则时显式传 null（= 不提醒），与契约语义一致
  input.remindAt = datetimeLocalToIso(form.remindAt)
  if (form.repeatFreq) {
    const rule: RepeatRule = { freq: form.repeatFreq, interval: Number(form.repeatInterval) }
    if (form.repeatEndMode === 'until') {
      const until = datetimeLocalToIso(form.repeatUntil)
      if (until) rule.until = until
    } else if (form.repeatEndMode === 'count') {
      rule.count = Number(form.repeatCount)
    }
    input.repeatRule = rule
  } else {
    input.repeatRule = null
  }
  return input
}

/**
 * 创建入参 → 修改入参：只带相对原任务有变化的字段（显式 null 表示清除；
 * 编辑接口要求至少提供一个字段，全部未变时返回空对象由调用方跳过请求）。
 * datetime-local 只有分钟精度：时间字段按同一精度与原值比较，原值带秒且
 * 未改动时不误发——发了既多一次无变化请求，还会把秒悄悄截成 0。
 */
export function taskInputToUpdatePatch(
  input: TaskCreateInput,
  original: Pick<TaskItem, 'title' | 'notes' | 'dueAt' | 'remindAt' | 'repeatRule'>,
): TaskUpdateInput {
  const patch: TaskUpdateInput = {}
  if (input.title !== original.title) patch.title = input.title
  // 备注按「trim 后的原文」比较（formToTaskInput 已 trim）；清空一律提交 null
  // （= 清除），不发空串
  const notes = input.notes ?? ''
  if (notes !== original.notes) patch.notes = notes ? notes : null
  if (isoToDatetimeLocal(input.dueAt ?? null) !== isoToDatetimeLocal(original.dueAt)) {
    patch.dueAt = input.dueAt ?? null
  }
  if (isoToDatetimeLocal(input.remindAt ?? null) !== isoToDatetimeLocal(original.remindAt)) {
    patch.remindAt = input.remindAt ?? null
  }
  if (!repeatRuleSame(input.repeatRule ?? null, original.repeatRule)) {
    patch.repeatRule = input.repeatRule ?? null
  }
  return patch
}

/** 重复规则按字段比较；until 与时间字段同口径按分钟精度比（回填会截掉秒） */
function repeatRuleSame(a: RepeatRule | null, b: RepeatRule | null): boolean {
  if (a === null || b === null) return a === b
  return (
    a.freq === b.freq &&
    (a.interval ?? 1) === (b.interval ?? 1) &&
    (a.count ?? null) === (b.count ?? null) &&
    (a.until ? isoToDatetimeLocal(a.until) : '') === (b.until ? isoToDatetimeLocal(b.until) : '')
  )
}
