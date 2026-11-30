/**
 * 文件接口（files 组）：上传头像等图片、换取临时访问地址、取文件内容。
 *
 * 上传走 multipart/form-data，Content-Type 由浏览器自动带 boundary，
 * 因此不能手动设置该请求头。
 */
import { apiPost, apiRequest } from './client'
import { parseDownloadFilename } from '@/lib/download'
import type { components } from './schema'

export type FilePurpose = components['schemas']['FilePurpose']

type FileMetaDto = components['schemas']['File']

export interface FileMeta {
  id: string
  fileName: string
  mimeType: string
  sizeBytes: number
  purpose: FilePurpose
  createdAt: string
  /** 预计过期时刻（上传/生成 + 7 天，ISO date-time）；无有效期为 null */
  expiresAt: string | null
  /** 是否已过期并被清理（服务器文件已删除，不能再访问） */
  expired: boolean
}

export async function apiUploadFile(file: File, purpose: FilePurpose): Promise<FileMeta> {
  const form = new FormData()
  form.append('file', file)
  form.append('purpose', purpose)
  const { data } = await apiRequest<FileMetaDto>('/files', { method: 'POST', body: form })
  return {
    id: data.id,
    fileName: data.file_name,
    mimeType: data.mime_type,
    sizeBytes: data.size_bytes,
    purpose: data.purpose,
    createdAt: data.created_at,
    // 有效期（对话里的图片、视频、语音与文档附件只保留 7 天）：契约上长期
    // 保留的用途（头像、知识库引用的文档）为 null；旧快照缺字段时按
    // 「无有效期、未过期」处理
    expiresAt: data.expires_at ?? null,
    expired: data.expired ?? false,
  }
}

/** 换取 MinIO 预签名临时地址；expiresInSeconds 缺省 1 小时 */
export async function apiCreateFileUrl(fileId: string, expiresInSeconds?: number): Promise<string> {
  const data = await apiPost<{ url: string }>(
    `/files/${fileId}/url`,
    expiresInSeconds ? { expires_in: expiresInSeconds } : undefined,
  )
  return data.url
}

/** 取文件内容（下载）的返回：Blob 与保存用的文件名 */
export interface DownloadedFileContent {
  blob: Blob
  filename: string
}

/**
 * 经鉴权接口取文件内容用于下载：GET /files/{id}/content?disposition=attachment。
 *
 * 全站先例（导出 Word）走 rawResponse 模式，复用统一客户端的 401 续期与
 * X-Request-ID，响应体是文件本身。响应体整体读进内存（Blob）：契约口径
 * 对话图片单张 ≤ 10 MB、视频 ≤ 200 MB，一次一份可以接受（在途记账见
 * lib/media-download，同一时刻只允许一份）。文件名从 Content-Disposition
 * 解析（lib/download 的 parseDownloadFilename，与导出 Word 共用），头里
 * 没有时用调用方给的兜底名（附件的文件名，再没有就传「图片-日期」式
 * 兜底名）。过期文件服务端 410/11309，统一抛 ApiError（message 为后端
 * 中文说明，调用方可直接展示）。
 */
export async function apiDownloadFileContent(
  fileId: string,
  fallbackName = '',
): Promise<DownloadedFileContent> {
  const { data: response } = await apiRequest<Response>(
    `/files/${encodeURIComponent(fileId)}/content?disposition=attachment`,
    { rawResponse: true },
  )
  const blob = await response.blob()
  const filename = parseDownloadFilename(
    response.headers.get('Content-Disposition') ?? '',
    fallbackName,
  )
  return { blob, filename }
}
