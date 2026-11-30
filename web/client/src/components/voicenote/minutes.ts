/**
 * 会议纪要的纯逻辑（便于测试）：可编辑草稿与纪要对象互转、保存体构造、
 * 待办事项的勾选集合与建待办请求体。
 * 契约口径：PUT 是整份提交（整体替换）；待办事项的 id / todo_id 原样回传，
 * id 缺省时由服务端生成；topics / decisions 整组替换。
 */
import type { VoiceNoteMinutes, VoiceNoteMinutesActionItem } from '@/api/voiceNotes'

/** 可编辑形态的事项 */
export interface MinutesItemDraft {
  /** 服务端生成的 UUID；手工新增的条目在保存前为空（服务端补） */
  id: string
  title: string
  owner: string
  /** ISO-8601 或空串 */
  dueDate: string
  /** 已建成的待办任务 ID；原样回传 */
  todoId: string | null
}

/** 可编辑形态的纪要 */
export interface MinutesDraft {
  title: string
  summary: string
  /** 多行文本：一行一条 */
  topicsText: string
  decisionsText: string
  items: MinutesItemDraft[]
}

/** 多行文本 → 条目数组（去空白行，不 trim 条目内部） */
export function splitLines(text: string): string[] {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
}

/** 条目数组 → 多行文本（编辑用） */
export function joinLines(lines: string[]): string {
  return lines.join('\n')
}

/** 纪要对象 → 可编辑草稿（due_date 转 input 用的本地形态） */
export function minutesToDraft(minutes: VoiceNoteMinutes): MinutesDraft {
  return {
    title: minutes.title,
    summary: minutes.summary,
    topicsText: joinLines(minutes.topics),
    decisionsText: joinLines(minutes.decisions),
    items: minutes.action_items.map((item) => ({
      id: item.id,
      title: item.title,
      owner: item.owner ?? '',
      dueDate: toDateTimeInputValue(item.due_date),
      todoId: item.todo_id ?? null,
    })),
  }
}

/** ISO-8601 → datetime-local 的值（YYYY-MM-DDTHH:mm，本地时区）；解析失败为空串 */
export function toDateTimeInputValue(iso: string | null | undefined): string {
  if (!iso) return ''
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`
}

/** datetime-local 的值 → ISO-8601（带时区）；空串原样返回 */
export function fromDateTimeInputValue(value: string): string | null {
  if (!value) return null
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return null
  return date.toISOString()
}

/** 事项草稿 → 契约条目（id / todo_id 原样回传；id 为空时不带，服务端补） */
function toActionItem(item: MinutesItemDraft): VoiceNoteMinutesActionItem | null {
  const title = item.title.trim()
  if (!title) return null
  const dueDate = item.dueDate ? fromDateTimeInputValue(item.dueDate) : null
  return {
    id: item.id,
    title,
    ...(item.owner.trim() ? { owner: item.owner.trim() } : { owner: null }),
    due_date: dueDate,
    ...(item.todoId ? { todo_id: item.todoId } : { todo_id: null }),
  }
}

/**
 * 构造 PUT 保存体（整份提交）。标题必填（1–200 字）；摘要 ≤4000 字可空；
 * topics / decisions 一行一条、整组替换；事项标题为空的条目被丢弃
 * （后端会因空标题拒绝整份提交）。校验不过返回 null，调用方给本地提示。
 */
export function buildMinutesUpdateBody(
  draft: MinutesDraft,
): {
  title: string
  summary?: string
  topics?: string[]
  decisions?: string[]
  action_items?: VoiceNoteMinutesActionItem[]
} | null {
  const title = draft.title.trim()
  if (!title || title.length > 200) return null
  const topics = splitLines(draft.topicsText)
  const decisions = splitLines(draft.decisionsText)
  const actionItems: VoiceNoteMinutesActionItem[] = []
  for (const item of draft.items) {
    const mapped = toActionItem(item)
    if (!mapped) return null
    actionItems.push(mapped)
  }
  return {
    title,
    summary: draft.summary.trim(),
    topics,
    decisions,
    action_items: actionItems,
  }
}

/**
 * 建待办的请求体：勾选了就按勾选来（只勾还没建成待办的才有意义）；没勾选
 * = 全部未建的事项（契约：item_ids 省略或空数组 = 全部未建）。调用方也可以
 * 只允许勾选未建条目，这里不限制。
 */
export function buildMinutesTodosBody(
  items: VoiceNoteMinutesActionItem[],
  selected: Set<string>,
): string[] | undefined {
  const ids = items.filter((item) => selected.has(item.id)).map((item) => item.id)
  // 没勾选 → 省略请求体（= 全部未建）
  return ids.length > 0 ? ids : undefined
}

/** 建待办结果的汇总：成功条数与失败明细 */
export function summarizeTodosResults(
  results: { item_id: string; ok: boolean; todo_id?: string | null; reason?: string | null }[],
): { okCount: number; failures: { itemId: string; reason: string }[] } {
  let okCount = 0
  const failures: { itemId: string; reason: string }[] = []
  for (const r of results) {
    if (r.ok) okCount += 1
    else failures.push({ itemId: r.item_id, reason: r.reason ?? '' })
  }
  return { okCount, failures }
}
