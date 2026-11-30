/**
 * 附件预签名地址：带缓存与过期前自动换新。
 *
 * 预签名地址有有效期（契约默认 1 小时），临期 5 分钟内再取会重新签发，
 * 避免图片静默 403。同一文件并发的多次请求共享同一次签名调用。
 */
import { apiCreateFileUrl } from '@/api/files'

interface CachedUrl {
  url: string
  /** 本地时钟下的过期时刻 */
  expiresAt: number
  inflight?: Promise<string>
}

const RENEW_AHEAD_MS = 5 * 60 * 1000
const DEFAULT_TTL_SECONDS = 3600

const cache = new Map<string, CachedUrl>()

async function sign(fileId: string): Promise<CachedUrl> {
  const url = await apiCreateFileUrl(fileId, DEFAULT_TTL_SECONDS)
  const entry: CachedUrl = { url, expiresAt: Date.now() + DEFAULT_TTL_SECONDS * 1000 }
  cache.set(fileId, entry)
  return entry
}

/** 取附件的可直接访问地址；临期自动换新；失败不留缓存（P2-8，可重试） */
export async function getAttachmentUrl(fileId: string): Promise<string> {
  const cached = cache.get(fileId)
  if (cached && cached.expiresAt - RENEW_AHEAD_MS > Date.now()) return cached.url
  if (cached?.inflight) return cached.inflight
  const inflight = sign(fileId)
    .then((entry) => entry.url)
    .catch((error) => {
      // 签名失败：清掉占位，下次调用重新签名
      cache.delete(fileId)
      throw error
    })
  if (cached) cached.inflight = inflight
  else cache.set(fileId, { url: '', expiresAt: 0, inflight })
  return inflight
}

/** 测试与登出时清空缓存 */
export function resetAttachmentUrlCache() {
  cache.clear()
}
