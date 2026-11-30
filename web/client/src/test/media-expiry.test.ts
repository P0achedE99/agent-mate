import { describe, expect, it } from 'vitest'
import {
  datedFallbackFilename,
  daysUntilMediaExpiry,
  isMediaExpired,
  isMediaExpiringSoon,
  parseExpiryAt,
} from '@/lib/media-expiry'

/**
 * 对话媒体（图片 / 视频只保留 7 天）的有效期辅助：提醒窗口、过期判定与
 * 下载兜底名。契约：expires_at 为上传/生成 + 7 天（文档附件为 null），
 * expired 表示服务器已清理；提醒窗口是距过期不足 48 小时。
 */

const HOUR = 60 * 60 * 1000
const DAY = 24 * HOUR
/** 固定「现在」：2026-11-29T12:00:00Z */
const NOW = new Date('2026-11-29T12:00:00Z').getTime()

describe('parseExpiryAt', () => {
  it('ISO 时刻解析为毫秒；null / 空串 / 非法值返回 null', () => {
    expect(parseExpiryAt('2026-12-06T12:00:00Z')).toBe(new Date('2026-12-06T12:00:00Z').getTime())
    expect(parseExpiryAt(null)).toBeNull()
    expect(parseExpiryAt(undefined)).toBeNull()
    expect(parseExpiryAt('')).toBeNull()
    expect(parseExpiryAt('not-a-date')).toBeNull()
  })
})

describe('isMediaExpired', () => {
  it('expired 标记优先：即使 expires_at 还在未来也按已过期', () => {
    expect(
      isMediaExpired({ expiresAt: new Date(NOW + DAY).toISOString(), expired: true }, NOW),
    ).toBe(true)
  })

  it('expires_at 已过（服务器尚未清扫）同样按已过期', () => {
    expect(
      isMediaExpired({ expiresAt: new Date(NOW - 1000).toISOString(), expired: false }, NOW),
    ).toBe(true)
  })

  it('未到期为 false；无有效期（文档附件 / 旧快照缺字段）恒为 false', () => {
    expect(
      isMediaExpired({ expiresAt: new Date(NOW + DAY).toISOString(), expired: false }, NOW),
    ).toBe(false)
    expect(isMediaExpired({ expiresAt: null, expired: false }, NOW)).toBe(false)
    expect(isMediaExpired({ expiresAt: null, expired: true }, NOW)).toBe(true)
  })
})

describe('isMediaExpiringSoon（距过期不足 48 小时）', () => {
  it('窗口内（不足 48h）且未过期：true', () => {
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW + 47 * HOUR).toISOString(), expired: false }, NOW),
    ).toBe(true)
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW + HOUR).toISOString(), expired: false }, NOW),
    ).toBe(true)
  })

  it('正好 48 小时与超出窗口：false（按不足才算）', () => {
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW + 48 * HOUR).toISOString(), expired: false }, NOW),
    ).toBe(false)
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW + 3 * DAY).toISOString(), expired: false }, NOW),
    ).toBe(false)
  })

  it('已过期（含 expired 标记与时刻已过）、无有效期：false', () => {
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW + DAY).toISOString(), expired: true }, NOW),
    ).toBe(false)
    expect(
      isMediaExpiringSoon({ expiresAt: new Date(NOW - HOUR).toISOString(), expired: false }, NOW),
    ).toBe(false)
    expect(isMediaExpiringSoon({ expiresAt: null, expired: false }, NOW)).toBe(false)
  })
})

describe('daysUntilMediaExpiry（徽标「N 天后过期」的天数）', () => {
  it('向下取整：不足 1 天为 0（显示「24 小时内过期」），剩 25 小时为 1', () => {
    expect(
      daysUntilMediaExpiry({ expiresAt: new Date(NOW + 12 * HOUR).toISOString(), expired: false }, NOW),
    ).toBe(0)
    expect(
      daysUntilMediaExpiry({ expiresAt: new Date(NOW + 25 * HOUR).toISOString(), expired: false }, NOW),
    ).toBe(1)
    expect(
      daysUntilMediaExpiry({ expiresAt: new Date(NOW + 47 * HOUR).toISOString(), expired: false }, NOW),
    ).toBe(1)
  })

  it('已过期或无有效期：null（不出徽标）', () => {
    expect(
      daysUntilMediaExpiry({ expiresAt: new Date(NOW - HOUR).toISOString(), expired: false }, NOW),
    ).toBeNull()
    expect(daysUntilMediaExpiry({ expiresAt: null, expired: false }, NOW)).toBeNull()
  })
})

describe('datedFallbackFilename（无文件名时的下载兜底名）', () => {
  it('前缀 + 当天日期，月与日补两位', () => {
    expect(datedFallbackFilename('图片', new Date('2026-11-29T12:00:00Z'))).toBe('图片-20261129')
    expect(datedFallbackFilename('视频', new Date('2026-03-05T08:30:00Z'))).toBe('视频-20260305')
  })
})
