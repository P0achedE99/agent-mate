/**
 * 对话文件（图片 / 视频 / 语音 / 文档附件）的 7 天有效期辅助：到期临近的
 * 提醒判断、过期判定与下载兜底文件名。契约（openapi.yaml）规定对话里的
 * 图片、视频、语音与文档附件 expires_at 为上传/生成时刻 + 7 天；长期保留
 * 的文件（头像、知识库引用的文档）为 null。expired 表示已过期并被清理
 * （服务器文件已删除，不能再访问）。
 *
 * schema.d.ts 由契约重新生成前，DTO 侧先按可选字段防御性读取
 * （api/conversations.ts 的 mapMessage 同款处理），本模块只吃驼峰领域字段。
 */

/** 提醒窗口：距过期不足 48 小时开始提醒 */
export const MEDIA_EXPIRY_WARN_WINDOW_MS = 48 * 60 * 60 * 1000

/** 对外暴露有效期字段的媒体（附件 / 生成图片 / 生成视频 / File 本体） */
export interface MediaExpiry {
  /** 预计过期时刻（ISO date-time）；无有效期（文档附件等）为 null */
  expiresAt: string | null
  /** 是否已过期并被清理 */
  expired: boolean
}

/** 解析过期时刻为毫秒时间戳；缺失或非法（含 null）返回 null */
export function parseExpiryAt(expiresAt: string | null | undefined): number | null {
  if (!expiresAt) return null
  const time = new Date(expiresAt).getTime()
  return Number.isFinite(time) ? time : null
}

/** 服务器侧已清理（expired=true），或 expires_at 时刻已过（字段缺失时的兜底判定） */
export function isMediaExpired(media: MediaExpiry, now = Date.now()): boolean {
  if (media.expired) return true
  const expiry = parseExpiryAt(media.expiresAt)
  return expiry !== null && expiry <= now
}

/** 距过期不足 48 小时且尚未过期：显示「N 天后过期 / 24 小时内过期」小徽标；已过期不出提醒 */
export function isMediaExpiringSoon(media: MediaExpiry, now = Date.now()): boolean {
  if (media.expired) return false
  const expiry = parseExpiryAt(media.expiresAt)
  if (expiry === null || expiry <= now) return false
  return expiry - now < MEDIA_EXPIRY_WARN_WINDOW_MS
}

/**
 * 徽标文案的剩余天数：整天数向下取整（floor）——剩 25 小时按 1
 * （「1 天后过期」），不足 24 小时按 0（「24 小时内过期」，不区分
 * 剩余时间是否跨过日历上的"明天"）。无有效期或已过期返回 null
 * （不出徽标）。
 */
export function daysUntilMediaExpiry(media: MediaExpiry, now = Date.now()): number | null {
  const expiry = parseExpiryAt(media.expiresAt)
  if (expiry === null || expiry <= now) return null
  return Math.max(0, Math.floor((expiry - now) / (24 * 60 * 60 * 1000)))
}

/** 没有文件名时的下载兜底名：调用方给文案前缀（i18n），本函数拼当天日期 */
export function datedFallbackFilename(prefix: string, now: Date = new Date()): string {
  const pad = (value: number): string => String(value).padStart(2, '0')
  return `${prefix}-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}`
}
