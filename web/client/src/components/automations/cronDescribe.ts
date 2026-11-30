/**
 * cron（5 段）的解析、人话翻译与「下次运行」预览（纯逻辑，无 Vue 依赖）。
 *
 * 服务端按 UTC+8 解释 cron（最短间隔 1 分钟，4 年内无触发点按 422/13802
 * 拒绝）；前端的人话翻译与「下次运行」预览保持同一口径：先换算到 UTC+8
 * 墙上时间做字段匹配，再换回绝对时间交给本地时区展示。这里只做提示性
 * 校验，最终以后端 13802 返回的中文说明为准。
 */

/** 人话翻译的描述符：key 进 locales，weekdays 由组件按语言渲染 */
export interface CronDescriptor {
  key: string
  args: Record<string, string | number>
  /** 参与人话的星期序号（0=周日；weekly / weeklyMulti 用） */
  weekdays?: number[]
}

const UTC8_OFFSET_MS = 8 * 60 * 60 * 1000

interface FieldSpec {
  min: number
  max: number
  /** 周字段 0-7 且 7 归一到 0 */
  isDow: boolean
}

const FIELDS: FieldSpec[] = [
  { min: 0, max: 59, isDow: false },
  { min: 0, max: 23, isDow: false },
  { min: 1, max: 31, isDow: false },
  { min: 1, max: 12, isDow: false },
  { min: 0, max: 7, isDow: true },
]

/** 单个字段 → 匹配值集合；不合法（越界/非数字/空项）返回 null */
function parseField(field: string, spec: FieldSpec): Set<number> | null {
  const values = new Set<number>()
  for (const term of field.split(',')) {
    if (!term) return null
    let body = term
    let step = 1
    let hasStep = false
    const slash = term.indexOf('/')
    if (slash !== -1) {
      body = term.slice(0, slash)
      hasStep = true
      const stepPart = term.slice(slash + 1)
      if (!/^\d+$/.test(stepPart) || Number(stepPart) < 1) return null
      step = Number(stepPart)
    }
    let lo: number
    let hi: number
    let isRange = false
    if (body === '*') {
      lo = spec.min
      hi = spec.max
    } else if (/^\d+$/.test(body)) {
      lo = hi = Number(body)
    } else {
      const match = /^(\d+)-(\d+)$/.exec(body)
      if (!match) return null
      lo = Number(match[1])
      hi = Number(match[2])
      isRange = true
    }
    if (lo < spec.min || hi > spec.max || lo > hi) return null
    // 单值带步进与后端同义：展开成 a-上限/n（15/5 → 15,20,…,55），而不是单值 15
    if (hasStep && body !== '*' && !isRange) hi = spec.max
    for (let v = lo; v <= hi; v += step) values.add(spec.isDow && v === 7 ? 0 : v)
  }
  return values.size > 0 ? values : null
}

export interface ParsedCron {
  minutes: Set<number>
  hours: Set<number>
  /** null 表示字段是 *（不限定）；日与周同时受限时按 cron 语义「命中其一即可」 */
  daysOfMonth: Set<number> | null
  months: Set<number> | null
  daysOfWeek: Set<number> | null
}

/**
 * 解析 5 段 cron；支持星号、星号加步进、单值、单值带步进（a/n 展开成
 * a-上限/n，与后端一致）、区间及逗号组合，不支持英文缩写。
 */
export function parseCron(expr: string): ParsedCron | null {
  const parts = expr.trim().split(/\s+/)
  if (parts.length !== 5) return null
  const domRaw = parts[2] ?? ''
  const monRaw = parts[3] ?? ''
  const dowRaw = parts[4] ?? ''
  const minute = parseField(parts[0] ?? '', FIELDS[0]!)
  const hour = parseField(parts[1] ?? '', FIELDS[1]!)
  const dom = parseField(domRaw, FIELDS[2]!)
  const mon = parseField(monRaw, FIELDS[3]!)
  const dow = parseField(dowRaw, FIELDS[4]!)
  if (!minute || !hour || !dom || !mon || !dow) return null
  return {
    minutes: minute,
    hours: hour,
    daysOfMonth: domRaw === '*' ? null : dom,
    months: monRaw === '*' ? null : mon,
    daysOfWeek: dowRaw === '*' ? null : dow,
  }
}

interface WallDate {
  year: number
  month: number
  day: number
}

/** 绝对时间 → UTC+8 墙上时间的日期部分 */
function wallDate(instant: Date): WallDate {
  const shifted = new Date(instant.getTime() + UTC8_OFFSET_MS)
  return {
    year: shifted.getUTCFullYear(),
    month: shifted.getUTCMonth() + 1,
    day: shifted.getUTCDate(),
  }
}

function addWallDays(base: WallDate, days: number): WallDate {
  const shifted = new Date(Date.UTC(base.year, base.month - 1, base.day + days))
  return {
    year: shifted.getUTCFullYear(),
    month: shifted.getUTCMonth() + 1,
    day: shifted.getUTCDate(),
  }
}

function dayOfWeek(w: WallDate): number {
  return new Date(Date.UTC(w.year, w.month - 1, w.day)).getUTCDay()
}

/** UTC+8 墙上时间的某个时刻 → 绝对时间 */
function wallInstant(w: WallDate, hour: number, minute: number): Date {
  return new Date(Date.UTC(w.year, w.month - 1, w.day, hour, minute) - UTC8_OFFSET_MS)
}

/**
 * cron 在 `after` 之后的下一个触发点（按 UTC+8 解释）；解析失败或 4 年内
 * 没有触发点返回 null（与后端「可预见的将来没有任何触发时间」同口径）。
 */
export function nextCronRun(expr: string, after: Date = new Date()): Date | null {
  const cron = parseCron(expr)
  if (!cron) return null
  // 从下一分钟开始找（cron 最短间隔 1 分钟，秒级不参与）
  const start = new Date(Math.floor(after.getTime() / 60000) * 60000 + 60000)
  const startWall = wallDate(start)
  const startHour = new Date(start.getTime() + UTC8_OFFSET_MS).getUTCHours()
  const startMinute = new Date(start.getTime() + UTC8_OFFSET_MS).getUTCMinutes()
  const hours = [...cron.hours].sort((a, b) => a - b)
  const minutes = [...cron.minutes].sort((a, b) => a - b)
  // 与后端一致：在可预见的将来（4 年，含闰年）找第一个触发点
  for (let d = 0; d < 1461; d += 1) {
    const day = addWallDays(startWall, d)
    if (cron.months && !cron.months.has(day.month)) continue
    const dow = dayOfWeek(day)
    let dayMatch: boolean
    if (cron.daysOfMonth && cron.daysOfWeek) {
      dayMatch = cron.daysOfMonth.has(day.day) || cron.daysOfWeek.has(dow)
    } else if (cron.daysOfMonth) {
      dayMatch = cron.daysOfMonth.has(day.day)
    } else if (cron.daysOfWeek) {
      dayMatch = cron.daysOfWeek.has(dow)
    } else {
      dayMatch = true
    }
    if (!dayMatch) continue
    for (const h of hours) {
      // 当天（d=0）只从起始时刻之后找
      if (d === 0 && h < startHour) continue
      for (const m of minutes) {
        if (d === 0 && h === startHour && m < startMinute) continue
        return wallInstant(day, h, m)
      }
    }
  }
  return null
}

/**
 * 人话翻译；翻译不出来（复杂组合）返回 null，由调用方展示原始表达式。
 * 只覆盖常用形状：每 n 分钟 / 每 n 小时 / 每天 / 工作日 / 每周某几 / 每月某日 的固定时刻。
 */
export function describeCron(expr: string): CronDescriptor | null {
  const parts = expr.trim().split(/\s+/)
  if (parts.length !== 5) return null
  const [minRaw = '', hourRaw = '', domRaw = '', monRaw = '', dowRaw = ''] = parts
  const cron = parseCron(expr)
  if (!cron) return null
  const restUnrestricted = domRaw === '*' && monRaw === '*' && dowRaw === '*'
  // 步进从字段下限（0）开始时展开结果正好是「每 n 个一刻」，与 a/n 的展开
  // 语义一致；从其他值起步（如 5/10）不是均匀刻度，不做人话翻译
  const minuteStep = /^(?:\*|0)\/(\d+)$/.exec(minRaw)
  const hourStep = /^(?:\*|0)\/(\d+)$/.exec(hourRaw)
  // 全星号 = 每分钟
  if (minRaw === '*' && hourRaw === '*' && restUnrestricted) {
    return { key: 'automations.cron.everyMinute', args: {} }
  }
  if (minuteStep && hourRaw === '*' && restUnrestricted) {
    const n = Number(minuteStep[1])
    return n === 1
      ? { key: 'automations.cron.everyMinute', args: {} }
      : { key: 'automations.cron.everyMinutes', args: { n } }
  }
  // 每小时 = 分钟为 0、小时字段是 * 或 */n（* 即步进 1）
  const hourStepN = hourStep ? Number(hourStep[1]) : hourRaw === '*' ? 1 : null
  if (hourStepN !== null && minRaw === '0' && restUnrestricted) {
    return hourStepN === 1
      ? { key: 'automations.cron.everyHour', args: {} }
      : { key: 'automations.cron.everyHours', args: { n: hourStepN } }
  }
  // 固定时刻类：分钟与小时各取单值，月不限定
  if (cron.minutes.size !== 1 || cron.hours.size !== 1 || cron.months) return null
  const hour = [...cron.hours][0] ?? 0
  const minute = [...cron.minutes][0] ?? 0
  const time = `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`
  if (!cron.daysOfMonth && !cron.daysOfWeek) {
    return { key: 'automations.cron.daily', args: { time } }
  }
  if (!cron.daysOfMonth && cron.daysOfWeek) {
    const days = [...cron.daysOfWeek].sort((a, b) => a - b)
    if (days.length === 5 && days.every((d, i) => d === i + 1)) {
      return { key: 'automations.cron.weekdays', args: { time } }
    }
    if (days.length === 1) {
      return { key: 'automations.cron.weekly', args: { time }, weekdays: days }
    }
    return { key: 'automations.cron.weeklyMulti', args: { time }, weekdays: days }
  }
  if (!cron.daysOfWeek && cron.daysOfMonth && cron.daysOfMonth.size === 1) {
    return { key: 'automations.cron.monthly', args: { time, day: [...cron.daysOfMonth][0] ?? 1 } }
  }
  return null
}

/** 提示性校验：'invalid' 语法不合法；'never' 合法但 4 年内不会触发；null 通过 */
export function validateCron(expr: string): 'invalid' | 'never' | null {
  if (!parseCron(expr)) return 'invalid'
  return nextCronRun(expr, new Date()) === null ? 'never' : null
}
