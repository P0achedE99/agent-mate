/**
 * 浏览器文件下载的统一入口：Blob → 临时链接 → 触发保存。
 *
 * revokeObjectURL 必须延迟释放（仓库既有结论，原 agents.ts 注释）：立即
 * 释放会让部分浏览器取消还没接管的下载。全站文件下载都走这里，不再各自
 * 手写 objectURL 生命周期。
 */

/** revokeObjectURL 的延迟释放间隔 */
export const DOWNLOAD_REVOKE_DELAY_MS = 1000

/**
 * 解析下载响应的 Content-Disposition 文件名：优先 filename*（RFC 5987，
 * 服务端给中文标题），回退 filename（ASCII 兜底）；都没有时用 fallback
 * （调用方传会话标题 / 附件文件名等拼上扩展名）。导出 Word 与文件内容
 * 下载共用这一份解析。
 */
export function parseDownloadFilename(disposition: string, fallback: string): string {
  const star = /filename\*=(?:UTF-8|utf-8)''([^;]+)/.exec(disposition)
  if (star?.[1]) {
    try {
      return decodeURIComponent(star[1])
    } catch {
      // 百分号编码异常：落到下面的 filename
    }
  }
  const plain = /filename="?([^";]+)"?/.exec(disposition)
  return plain?.[1]?.trim() || fallback
}

/** 把 Blob 触发成浏览器下载；文件名由调用方负责清洗 */
export function downloadBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  window.setTimeout(() => {
    try {
      // 测试环境可能没有（或已替换回）revokeObjectURL：失效即跳过
      if (typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url)
    } catch {
      // 个别实现会拒绝陌生 URL：释放失败无碍已触发的下载
    }
  }, DOWNLOAD_REVOKE_DELAY_MS)
}
