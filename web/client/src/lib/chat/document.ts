/**
 * 会话文档附件的本地预判与展示辅助（文档附件约定）。
 *
 * 与后端契约对齐：单文档上限 20 MB（超限后端 11518）、每条消息最多 3 个
 * 文档（超限 11519）、支持 pdf / docx / xlsx / pptx / txt / md / html / csv
 * （其余类型 11517，旧版 Office .doc/.xls/.ppt 会被拒）。
 * 本地预判先行拦截，不发必败的请求；最终校验仍以后端为准。
 */

export const MAX_DOCUMENT_BYTES = 20 * 1024 * 1024

export const MAX_DOCUMENT_COUNT = 3

/** 与后端一致的文档扩展名白名单（小写、不含点） */
export const DOCUMENT_EXTENSIONS = ['pdf', 'docx', 'xlsx', 'pptx', 'txt', 'md', 'html', 'csv'] as const

/** 文件选择器的 accept 值：按扩展名收口（部分文档的 MIME 各浏览器不一致） */
export const DOCUMENT_ACCEPT = DOCUMENT_EXTENSIONS.map((ext) => `.${ext}`).join(',')

/** 取小写扩展名；无扩展名返回空串 */
export function documentExtensionOf(fileName: string): string {
  const dot = fileName.lastIndexOf('.')
  if (dot <= 0 || dot === fileName.length - 1) return ''
  return fileName.slice(dot + 1).toLowerCase()
}

export function isSupportedDocumentName(fileName: string): boolean {
  return (DOCUMENT_EXTENSIONS as readonly string[]).includes(documentExtensionOf(fileName))
}

export type DocumentFileCheck = 'ok' | 'unsupported' | 'tooLarge'

/** 上传前本地预判：扩展名（11517 口径）→ 大小（11518 口径） */
export function checkDocumentFile(file: { name: string; size: number }): DocumentFileCheck {
  if (!isSupportedDocumentName(file.name)) return 'unsupported'
  if (file.size > MAX_DOCUMENT_BYTES) return 'tooLarge'
  return 'ok'
}

/** 大小的中文展示（与知识库文档表同一量级：B / KB / MB） */
export function formatBytes(bytes: number | null): string {
  if (bytes === null || !Number.isFinite(bytes) || bytes < 0) return ''
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

/**
 * 消息附件是否按图片渲染：仅看 MIME（上传时服务端已定类型）。
 * 其余一律按文档卡片渲染——旧数据缺 MIME 的极端情况宁可显示成文档卡片，
 * 也不该把文档误当图片去取预签名地址渲染 <img>。
 */
export function isImageAttachment(attachment: { mimeType: string | null }): boolean {
  return attachment.mimeType !== null && attachment.mimeType.startsWith('image/')
}

/**
 * 消息附件是否按视频渲染（生视频产物，MIME 为 video/*）：与图片同走
 * 附件网格（原生播放器），不落文档卡片。旧数据缺 MIME 按「不是视频」处理。
 */
export function isVideoAttachment(attachment: { mimeType: string | null }): boolean {
  return attachment.mimeType !== null && attachment.mimeType.startsWith('video/')
}
