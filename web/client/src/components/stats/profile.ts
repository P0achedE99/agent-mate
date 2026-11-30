/**
 * 使用画像的展示换算（纯函数，便于表驱动测试）：热力图的周排列与颜色
 * 分档、时段 / 星期条形图的数据形状、时段图刻度抽稀与热力图格子尺寸。
 * 日期一律 YYYY-MM-DD（UTC+8 日历日，与后端分桶一致）；星期从日期推出
 * （2026-03-09 是周一），不做时区换算。
 */
import type { UsageProfileDay, UsageProfileHour, UsageProfileWeekday } from '@/api/usage'

/** 热力图的一格：日期、消息数与 0-4 的颜色档位（0 表示无消息） */
export interface HeatmapCell {
  date: string
  count: number
  level: number
}

/** 热力图的一列（一周，周一起始；首尾列可用 null 补齐对齐星期行） */
export type HeatmapColumn = Array<HeatmapCell | null>

/** 档位上限：格子颜色分 5 档（0 无消息 + 4 档深浅） */
export const HEATMAP_LEVELS = 5

function parseISODate(iso: string): Date {
  const [y, m, d] = iso.split('-').map(Number) as [number, number, number]
  return new Date(Date.UTC(y, m - 1, d))
}

/** ISO 日期的星期序（0=周一 … 6=周日）；输入只认 YYYY-MM-DD */
export function weekdayIndex(iso: string): number {
  const day = parseISODate(iso).getUTCDay() // JS：0=周日
  return (day + 6) % 7
}

/**
 * 颜色档位（0-4）：按当天消息数相对区间最大值的占比分 4 档深浅，
 * 0 条为第 0 档（空格子）。maxOf 为 0（区间无任何消息）时全部第 0 档。
 */
export function levelOf(count: number, maxOf: number): number {
  if (count <= 0 || maxOf <= 0) return 0
  const level = Math.ceil((count / maxOf) * (HEATMAP_LEVELS - 1))
  return Math.min(HEATMAP_LEVELS - 1, Math.max(1, level))
}

/**
 * 把补零后的按日序列排成「按周排列」的列（GitHub 贡献图同款）：第一列从
 * 区间第一天的星期开始（之前的行用 null 补齐），往后每 7 天一列，最后一列
 * 不足 7 天同样用 null 补齐。30 天排 5 列、90 天排 13 列，横向滚动。
 */
export function heatmapColumns(days: UsageProfileDay[]): HeatmapColumn[] {
  if (days.length === 0) return []
  const maxOf = days.reduce((max, day) => Math.max(max, day.count), 0)
  const lead = weekdayIndex(days[0]!.date)
  const columns: HeatmapColumn[] = []
  let current: HeatmapColumn = new Array<HeatmapCell | null>(lead).fill(null)
  for (const day of days) {
    current.push({ date: day.date, count: day.count, level: levelOf(day.count, maxOf) })
    if (current.length === 7) {
      columns.push(current)
      current = []
    }
  }
  if (current.length > 0) {
    while (current.length < 7) current.push(null)
    columns.push(current)
  }
  return columns
}

/** 热力图的无障碍文字摘要：活跃天数与最活跃一天的描述素材 */
export function heatmapSummary(days: UsageProfileDay[]): { activeDays: number; total: number } {
  const activeDays = days.filter((day) => day.count > 0).length
  const total = days.reduce((sum, day) => sum + day.count, 0)
  return { activeDays, total }
}

/** 条形图的一根：标签、数值与相对最大值的 0-100 高度百分比 */
export interface BarItem {
  label: string
  count: number
  percent: number
}

/** 时段条形图的一根：BarItem 加上小时（0-23），供横轴刻度抽稀判断 */
export interface HourBarItem extends BarItem {
  hour: number
}

/** 把时段分布换算成条形图数据；percent 相对区间最大小时值（0 时为 0） */
export function hourBars(
  hours: UsageProfileHour[],
  labelOf: (hour: number) => string,
): HourBarItem[] {
  const maxOf = hours.reduce((max, entry) => Math.max(max, entry.count), 0)
  return hours.map((entry) => ({
    hour: entry.hour,
    label: labelOf(entry.hour),
    count: entry.count,
    percent: maxOf > 0 ? Math.round((entry.count / maxOf) * 100) : 0,
  }))
}

/** 把一周分布换算成条形图数据（weekday: 1=周一 … 7=周日） */
export function weekdayBars(
  weekdays: UsageProfileWeekday[],
  labelOf: (weekday: number) => string,
): BarItem[] {
  const maxOf = weekdays.reduce((max, entry) => Math.max(max, entry.count), 0)
  return weekdays.map((entry) => ({
    label: labelOf(entry.weekday),
    count: entry.count,
    percent: maxOf > 0 ? Math.round((entry.count / maxOf) * 100) : 0,
  }))
}

// ---- 时段条形图的横轴刻度抽稀 ----

/**
 * 时段图的刻度步长：24 根柱子的刻度按容器内容宽抽稀（入参不含两侧
 * 标签溢出用的内边距）。<420px 一档也放不下「N 点」后缀 → 6 小时一档
 * 且只标数字；420–679px 放得下后缀 → 3 小时一档；≥680px 逐小时。
 * 宽度未知（≤0，尚未测量或测试环境）按最保守的 6 小时一档兜底。
 */
export function hourTickStep(widthPx: number): 1 | 3 | 6 {
  if (widthPx <= 0) return 6
  if (widthPx >= 680) return 1
  if (widthPx >= 420) return 3
  return 6
}

/** 给定容器宽度，返回需要显示标签的小时刻度（0-23 的升序子集） */
export function hourTicks(widthPx: number): number[] {
  const step = hourTickStep(widthPx)
  return Array.from({ length: Math.ceil(24 / step) }, (_, i) => i * step)
}

/** 时段图横轴的规格：刻度小时 + 标签形式 */
export interface HourAxisSpec {
  hours: number[]
  /** true = 轴上只标数字，单位「点」只留在每根柱的 aria-label / title 里 */
  bare: boolean
}

/**
 * 时段图横轴规格：刻度小时与是否只标数字。轴行独立于柱列、刻度按
 * 小时/23 比例定位后，标签不再受柱列宽度限制，档位只取决于相邻标签
 * 是否放得下后缀（<420px 一档 4 个刻度也放不下 → 只标数字最稳妥；
 * 任意宽度 4 个纯数字刻度都不会挤）。
 */
export function hourAxis(widthPx: number): HourAxisSpec {
  return { hours: hourTicks(widthPx), bare: widthPx < 420 }
}

// ---- 热力图格子尺寸 ----

/** 格子边长上下限（px）：太小结不了色也点不中，太大整图又放不下 */
export const HEATMAP_CELL_MIN = 20
export const HEATMAP_CELL_MAX = 36
/** 行标（周一 ~ 周日）列的预留宽度：组件里对应 th 的 w-8（两个汉字要放得下、不折行） */
export const HEATMAP_ROW_LABEL = 32
/** 格子间距：组件里对应 border-spacing-1 */
export const HEATMAP_SPACING = 4

/**
 * 热力图格子边长：在容器宽度内按列数均分（扣除行标与格子间距，
 * border-spacing 在表格四周也各留一份，所以按 列数+2 份算），
 * 夹在 [20, 36] px。区间内向下取整，避免合计超出容器宽触发横向滚动；
 * 容器未测量（宽度 ≤0）时取最小边长。
 */
export function heatmapCellSize(containerWidth: number, columnCount: number): number {
  if (columnCount <= 0) return HEATMAP_CELL_MIN
  const available = containerWidth - HEATMAP_ROW_LABEL - HEATMAP_SPACING * (columnCount + 2)
  const per = available / columnCount
  if (per >= HEATMAP_CELL_MAX) return HEATMAP_CELL_MAX
  if (per <= HEATMAP_CELL_MIN) return HEATMAP_CELL_MIN
  return Math.floor(per)
}
