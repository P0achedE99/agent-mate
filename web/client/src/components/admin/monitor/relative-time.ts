/**
 * 运行监控页的相对时间格式化。与 CommandPalette 的同名函数同构，但最细粒度到
 * 秒——Worker 心跳与失败记录都以「x 秒前」展示，命令面板的版本最小只有分钟。
 * 文案用回调注入（与 CommandPalette 相同的做法），便于测试与多语言。
 */
export interface RelativeTimeLabels {
  justNow: string
  secondsAgo: (n: number) => string
  minutesAgo: (n: number) => string
  hoursAgo: (n: number) => string
  daysAgo: (n: number) => string
}

/**
 * 相对时间：10 秒内算「刚刚」，1 小时内按秒/分钟、24 小时内按小时、30 天内
 * 按天，更早显示日期。时间缺失或非法时返回空串。
 */
export function formatRelativeTime(
  iso: string | null | undefined,
  nowMs: number,
  labels: RelativeTimeLabels,
): string {
  if (!iso) return ''
  const time = new Date(iso).getTime()
  if (!Number.isFinite(time)) return ''
  const diff = Math.max(0, nowMs - time)
  const second = 1_000
  const minute = 60_000
  const hour = 3_600_000
  const day = 86_400_000
  if (diff < 10 * second) return labels.justNow
  if (diff < minute) return labels.secondsAgo(Math.floor(diff / second))
  if (diff < hour) return labels.minutesAgo(Math.floor(diff / minute))
  if (diff < day) return labels.hoursAgo(Math.floor(diff / hour))
  if (diff < 30 * day) return labels.daysAgo(Math.floor(diff / day))
  return new Date(time).toLocaleDateString()
}
