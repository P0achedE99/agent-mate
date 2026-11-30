/** 受信 URL 判定（P2-12）：引用链接等来自外部的内容只放行 http/https */
export function isSafeHttpUrl(url: string): boolean {
  try {
    const parsed = new URL(url)
    return parsed.protocol === 'http:' || parsed.protocol === 'https:'
  } catch {
    return false
  }
}
