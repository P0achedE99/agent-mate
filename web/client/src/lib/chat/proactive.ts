/**
 * 主动消息（T1/T6）与主对话的客户端纯逻辑：
 * - 消息来源小标的映射（origin → 文案键后缀，chat 不显示小标）；
 * - message.appended 到达后视图是否推进到新消息（接在正看的路径末尾才跟随，
 *   流式生成中不打断）；
 * - 提醒卡片的动作清单与「推迟到明天」的分钟数计算；
 * - 主对话在列表菜单里要裁剪的保护项；
 * - 主对话说明条的「关闭后不再显示」本地存储。
 *
 * 全部是无副作用的纯函数（存储读写除外），便于单测。
 */
import type { ReminderAction, ReminderCardData } from '@/api/conversations'

// ---- 来源小标（T1/T6） ----

/**
 * 消息来源 → i18n 键后缀（chat.origin.<后缀>）。
 * 普通对话（chat / 旧快照缺省）返回 null，气泡上不显示小标。
 * `task` 是子 agent 任务事件（敏感确认询问与终态汇报，带 task / task_confirm
 * 卡片）；`task_report` 是兼容保留的旧汇报来源，两者都显示「任务汇报」小标。
 */
export function messageOriginKey(origin: string | null | undefined): string | null {
  switch (origin) {
    case 'reminder':
      return 'reminder'
    case 'automation':
      return 'automation'
    case 'task':
    case 'task_report':
      return 'taskReport'
    case 'system':
      return 'system'
    default:
      return null
  }
}

// ---- message.appended 的落点跟随 ----

/**
 * 主动消息到达后是否把视图推进到它：
 * - 会话还没有任何路径（空会话第一条主动消息）：推进；
 * - 没有本机在途生成、且它接在当前路径末尾（父节点 = 当前叶子）：推进；
 * - 其余情形（本机正在流式生成 / 旁观接入中，或用户正看着别的分支）：
 *   只把消息插入消息树、不动视图——不打断生成与跟随朗读，消息经
 *   分支切换器仍可达，刷新后按默认路径展示。
 */
export function shouldFollowProactiveMessage(input: {
  messageId: string
  parentMessageId: string | null
  /** 当前展示路径的叶子 ID；null 表示还没有路径 */
  currentLeafId: string | null
  /** 本机在途生成占用的叶子（本地流式或旁观接入的草稿消息）；无生成为 null */
  streamingLeafId: string | null
}): boolean {
  if (input.currentLeafId === null) return true
  if (input.streamingLeafId !== null) return false
  return input.parentMessageId !== null && input.parentMessageId === input.currentLeafId
}

// ---- 提醒卡片（T1） ----

/** 契约动作的固定显示顺序：完成 → 推迟 1 小时 → 推迟到明天 */
const ALL_ACTIONS: readonly ReminderAction[] = ['complete', 'snooze_1h', 'snooze_tomorrow']

/** 提醒卡片要显示的动作：只显示后端 actions 清单里建议的，按固定顺序排列 */
export function reminderCardActions(
  card: ReminderCardData | null | undefined,
): readonly ReminderAction[] {
  if (!card || card.type !== 'reminder') return []
  const listed = new Set<ReminderAction>(card.actions)
  return ALL_ACTIONS.filter((action) => listed.has(action))
}

/**
 * 「推迟到明天」的分钟数：推迟到「明天同一时刻」（原定时间的次日同一钟点）。
 * 后端 snooze 是相对推后（remind_at + minutes），所以分钟数 = 次日同一钟点 −
 * 原定时间；以卡片上的原定时间为基准（缺失或非法时按当前时间，即整 24 小时）。
 * 结果收敛到 1–1440（跨夏令时的 1425/1455 之类原样提交，契约上限 10080）。
 */
export function minutesUntilTomorrowSameTime(input: {
  now: Date
  /** 原定时间（卡片 due_at 的 ISO 串）；缺失或非法时按 now */
  base?: string | null
}): number {
  const baseValue = input.base ? new Date(input.base).getTime() : Number.NaN
  const base = Number.isFinite(baseValue) ? new Date(baseValue) : input.now
  const tomorrow = new Date(base)
  tomorrow.setDate(tomorrow.getDate() + 1)
  const minutes = Math.round((tomorrow.getTime() - base.getTime()) / 60_000)
  return Math.min(1440, Math.max(1, minutes))
}

// ---- 主对话的列表保护 ----

/** 列表行菜单里的动作种类 */
export type ConversationRowAction = 'rename' | 'pin' | 'moveToFolder' | 'archive' | 'delete'

/**
 * 主对话在菜单里要直接隐藏的动作（后端对它们一律 422/11522）：重命名、
 * 移动文件夹、归档、删除。置顶不在保护之列，保留显示。
 */
export function isMainConversationRestrictedAction(action: ConversationRowAction): boolean {
  return (
    action === 'rename' ||
    action === 'moveToFolder' ||
    action === 'archive' ||
    action === 'delete'
  )
}

// ---- 主对话说明条的本地存储 ----

const MAIN_BANNER_KEY = 'agentmate.mainConversationBannerDismissed'

/** 说明条是否已被用户关闭（关一次永不再显示） */
export function isMainBannerDismissed(): boolean {
  try {
    return localStorage.getItem(MAIN_BANNER_KEY) === '1'
  } catch {
    return false
  }
}

export function dismissMainBanner(): void {
  try {
    localStorage.setItem(MAIN_BANNER_KEY, '1')
  } catch {
    /* 存储不可用（隐私模式等）：本次会话内不再显示即可 */
  }
}
