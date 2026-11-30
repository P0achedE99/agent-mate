/**
 * 时间展示的共享格式化（待办页与通知中心等列表页共用）。
 * 格式一律交给运行环境的 locale 决定，不硬编码；非法或缺失输入返回空串。
 */

/** ISO 时间 → 本地展示字符串（空值/非法返回空串） */
export function formatDateTime(iso: string | null | undefined): string {
  if (!iso) return ''
  const time = new Date(iso).getTime()
  return Number.isFinite(time) ? new Date(time).toLocaleString() : ''
}
