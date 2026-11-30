/**
 * 会话草稿存取（B7）：没发出去的文字与附件按「用户 + 会话」落 localStorage，
 * 重新进入同一会话时恢复。
 *
 * - 键：`am.draft.<用户ID>.<会话ID>`；
 * - 附件只存已上传成功的元数据（文件 ID 等），恢复走 ChatInput 现有的
 *   restoreDraft 路径直接复用文件 ID，不重复上传；
 * - 单份草稿设大小上限（文字 2 万字）：超限只保留文字并丢弃附件元数据；
 * - 解析失败的旧数据直接清掉；登出时清掉该用户的全部草稿（auth store 调用）；
 * - 其他标签页登出（am.session 被删）时本标签页通过 storage 事件收到信号：
 *   停止写入草稿并清掉全部草稿，避免把已登出用户的内容继续落盘。
 */

export interface DraftAttachment {
  fileId: string
  fileName: string
  mimeType: string | null
  sizeBytes: number | null
}

export interface ConversationDraft {
  text: string
  attachments: DraftAttachment[]
}

const PREFIX = 'am.draft.'
/** 单份草稿的文字上限（字符）；超限只保留文字 */
const MAX_TEXT_LENGTH = 20_000
/** 附件数量上限与文件名长度上限（与输入栏的附件约束保持同量级） */
const MAX_ATTACHMENTS = 9
const MAX_FILE_NAME_LENGTH = 255
/** 会话标记键（api/client.ts 同款）：其他标签页删掉它即为登出信号
 *（刷新令牌已改为 HttpOnly Cookie，前端只留这个非敏感标记） */
const SESSION_KEY = 'am.session'

function storageKey(userId: string, conversationId: string): string {
  return `${PREFIX}${userId}.${conversationId}`
}

/** 内容为空就删键：草稿不存在 == 输入框为空 */
export function saveDraft(userId: string, conversationId: string, draft: ConversationDraft): void {
  // 已收到其他标签页的登出信号：不再往 localStorage 写任何内容
  if (crossTabSignedOut) return
  const attachments = draft.text.length > MAX_TEXT_LENGTH ? [] : draft.attachments
  try {
    if (!draft.text.trim() && attachments.length === 0) {
      localStorage.removeItem(storageKey(userId, conversationId))
      return
    }
    localStorage.setItem(
      storageKey(userId, conversationId),
      JSON.stringify({ text: draft.text, attachments }),
    )
  } catch {
    /* 隐私模式 / 配额不足：草稿存不进去就算了，不影响输入 */
  }
}

/** 读草稿；数据损坏（旧格式、被截断）时清掉并返回 null */
export function loadDraft(userId: string, conversationId: string): ConversationDraft | null {
  let raw: string | null = null
  try {
    raw = localStorage.getItem(storageKey(userId, conversationId))
  } catch {
    return null
  }
  if (!raw) return null
  try {
    const parsed = JSON.parse(raw) as { text?: unknown; attachments?: unknown }
    if (typeof parsed.text !== 'string' || !Array.isArray(parsed.attachments)) {
      throw new Error('draft shape')
    }
    const attachments = parsed.attachments.filter(isValidAttachment).slice(0, MAX_ATTACHMENTS)
    return { text: parsed.text, attachments }
  } catch {
    clearDraft(userId, conversationId)
    return null
  }
}

/** 附件白名单：字段类型与长度都校验，超量截断，防脏数据带进输入框 */
function isValidAttachment(item: unknown): item is DraftAttachment {
  if (typeof item !== 'object' || item === null) return false
  const candidate = item as Partial<DraftAttachment>
  return (
    typeof candidate.fileId === 'string' &&
    candidate.fileId.length > 0 &&
    typeof candidate.fileName === 'string' &&
    candidate.fileName.length > 0 &&
    candidate.fileName.length <= MAX_FILE_NAME_LENGTH &&
    (candidate.mimeType === null || typeof candidate.mimeType === 'string') &&
    (candidate.sizeBytes === null ||
      (typeof candidate.sizeBytes === 'number' && Number.isFinite(candidate.sizeBytes)))
  )
}

export function clearDraft(userId: string, conversationId: string): void {
  try {
    localStorage.removeItem(storageKey(userId, conversationId))
  } catch {
    /* 忽略 */
  }
}

/** 登出 / 被下线时清掉该用户的全部草稿（其他用户的不动） */
export function clearUserDrafts(userId: string): void {
  const prefix = `${PREFIX}${userId}.`
  try {
    const stale: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i)
      if (key && key.startsWith(prefix)) stale.push(key)
    }
    for (const key of stale) localStorage.removeItem(key)
  } catch {
    /* 忽略 */
  }
}

/** 启动确认游客态 / 401 兜底跳转前：不知道用户归属，清掉全部草稿 */
export function clearAllDrafts(): void {
  try {
    const stale: string[] = []
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i)
      if (key && key.startsWith(PREFIX)) stale.push(key)
    }
    for (const key of stale) localStorage.removeItem(key)
  } catch {
    /* 忽略 */
  }
}

// ---- 跨标签页登出信号（P2） ----

/**
 * 收到其他标签页的登出信号后置位：本标签页停止写草稿。
 * 重新登录（写入会话标记）后由 markDraftSessionActive 复位。
 */
let crossTabSignedOut = false

/** 登录态重新建立（会话标记落盘）后解除写入封锁 */
export function markDraftSessionActive(): void {
  crossTabSignedOut = false
}

/**
 * 登录态失效跳转前置位（401 兜底用）：跳转前先封锁写入，
 * 否则卸载 / pagehide 的草稿补写会把刚清掉的输入内容写回 localStorage。
 */
export function blockDraftWrites(): void {
  crossTabSignedOut = true
}

/** 仅供测试断言当前是否处于封锁态 */
export function isDraftWriteBlocked(): boolean {
  return crossTabSignedOut
}

/** storage 守卫只装一次（模块级副作用，测试与运行时共用同一份） */
let guardInstalled = false

export function installCrossTabDraftGuard(): void {
  if (guardInstalled || typeof window === 'undefined') return
  guardInstalled = true
  window.addEventListener('storage', (event) => {
    if (event.key !== SESSION_KEY) return
    if (event.newValue === null) {
      // 其他标签页已登出：本标签页立即停写并清掉落盘的草稿
      crossTabSignedOut = true
      clearAllDrafts()
    } else {
      // 其他标签页登录了：解除封锁（本标签页自己的登录也会经 setTokens 复位）
      crossTabSignedOut = false
    }
  })
}

installCrossTabDraftGuard()
