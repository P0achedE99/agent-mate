/**
 * 口述速记界面共用的展示格式化（纯函数，便于测试）。
 */

/** 毫秒 → mm:ss（满一小时 h:mm:ss）；列表与详情的时长展示共用 */
export function formatDurationMs(ms: number): string {
  const totalSeconds = Math.max(0, Math.round(ms / 1000))
  const seconds = totalSeconds % 60
  const minutes = Math.floor(totalSeconds / 60) % 60
  const hours = Math.floor(totalSeconds / 3600)
  const pad = (n: number) => String(n).padStart(2, '0')
  return hours > 0 ? `${hours}:${pad(minutes)}:${pad(seconds)}` : `${pad(minutes)}:${pad(seconds)}`
}

/** 把全文按段拆成逐段对照的文字（契约：段与段之间用换行拼接） */
export function splitSegmentLines(text: string, segmentCount: number): string[] {
  const lines = text.length ? text.split('\n') : []
  const out: string[] = []
  for (let i = 0; i < segmentCount; i += 1) out.push(lines[i] ?? '')
  return out
}

/** 标签输入（逗号分隔）→ 去重、去空白后的标签数组 */
export function parseTagsInput(raw: string): string[] {
  const seen = new Set<string>()
  for (const piece of raw.split(/[,，]/)) {
    const tag = piece.trim()
    if (tag) seen.add(tag)
  }
  return [...seen]
}
