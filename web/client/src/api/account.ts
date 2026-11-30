/**
 * 账号与数据（数据自主权）接口（契约见 openapi.yaml 的 account 组）。
 *
 * 三个操作都是高危动作，统一要求当前登录密码二次确认；导出是文件下载，
 * 走统一请求封装的 rawResponse 模式（复用 401 续期与 X-Request-ID），
 * 不经统一 JSON 响应壳解析。
 */
import { apiGet, apiPost, apiRequest, ApiError } from './client'
import type { components } from './schema'
import { downloadBlob } from '@/lib/download'

type ClearConversationsResult = components['schemas']['AccountClearConversationsResult']
type DeleteAccountResult = components['schemas']['AccountDeleteResult']
type StorageSummaryDto = components['schemas']['AccountStorageSummary']
type StorageClearResultDto = components['schemas']['AccountStorageClearResult']

/** 请求体：当前登录密码（只进内存，绝不落日志或任何表） */
export interface AccountPasswordInput {
  password: string
}

/** 存储类别：conversation 对话文件、voice 语音、knowledge_base 知识库文档、avatar 头像 */
export type StorageCategory = NonNullable<StorageSummaryDto['categories']> extends Record<
  infer K,
  unknown
>
  ? K
  : never

/** 单个存储类别的小计 */
export interface StorageBucket {
  bytes: number
  count: number
}

/** 存储概览：额度、已用与四类别小计 */
export interface StorageSummary {
  limitBytes: number
  usedBytes: number
  categories: Record<StorageCategory, StorageBucket>
}

function mapSummary(dto: StorageSummaryDto): StorageSummary {
  const dtoCategories = dto.categories ?? {}
  return {
    limitBytes: dto.limit_bytes ?? 0,
    usedBytes: dto.used_bytes ?? 0,
    categories: {
      conversation: {
        bytes: dtoCategories.conversation?.bytes ?? 0,
        count: dtoCategories.conversation?.count ?? 0,
      },
      voice: {
        bytes: dtoCategories.voice?.bytes ?? 0,
        count: dtoCategories.voice?.count ?? 0,
      },
      knowledge_base: {
        bytes: dtoCategories.knowledge_base?.bytes ?? 0,
        count: dtoCategories.knowledge_base?.count ?? 0,
      },
      avatar: {
        bytes: dtoCategories.avatar?.bytes ?? 0,
        count: dtoCategories.avatar?.count ?? 0,
      },
    },
  }
}

/** 存储概览（GET /account/storage，只读，不需要密码） */
export async function apiGetStorageSummary(): Promise<StorageSummary> {
  const dto = await apiGet<StorageSummaryDto>('/account/storage')
  return mapSummary(dto)
}

/** 可清除的类别（与后端契约一致）；knowledge_base 与 avatar 不允许清除 */
const CLEARABLE_CATEGORIES = ['conversation', 'voice'] as const

/** 清除结果：本次释放量与尚未清除的剩余件数（> 0 可再次调用，操作幂等） */
export interface StorageClearResult {
  releasedBytes: number
  releasedCount: number
  remaining: number
}

/**
 * 一键清除对话文件与语音（POST /account/storage/clear）。破坏性操作：
 * 需要当前密码二次确认。categories 省略时服务端默认清对话文件与语音；
 * 传 knowledge_base / avatar 会被 422/15206 拒绝。
 */
export async function apiClearStorage(
  input: AccountPasswordInput,
  categories: readonly string[] = CLEARABLE_CATEGORIES,
): Promise<StorageClearResult> {
  const dto = await apiPost<StorageClearResultDto>('/account/storage/clear', {
    password: input.password,
    categories: [...categories],
  })
  return {
    releasedBytes: dto.released_bytes ?? 0,
    releasedCount: dto.released_count ?? 0,
    remaining: dto.remaining ?? 0,
  }
}

/** 导出全部数据：同步生成 JSON 文件并触发浏览器下载 */
export async function apiExportAccountData(input: AccountPasswordInput): Promise<void> {
  // rawResponse：响应体就是导出文档本身，不是统一响应壳
  const { data: response } = await apiRequest<Response>('/account/export', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ password: input.password }),
    rawResponse: true,
  })
  const blob = await response.blob()
  const disposition = response.headers.get('Content-Disposition') ?? ''
  // 服务端给的是 attachment; filename="agentmate-export-<日期>.json"
  const match = /filename="?([^";]+)"?/i.exec(disposition)
  downloadBlob(blob, match?.[1] ?? 'agentmate-export.json')
}

/** 清空全部对话：返回删除的会话数（主对话下次进入自动重建） */
export async function apiClearConversations(
  input: AccountPasswordInput,
): Promise<ClearConversationsResult> {
  return apiPost<ClearConversationsResult>('/account/clear-conversations', {
    password: input.password,
  })
}

/** 注销账号：登录态立即吊销，后台异步清理，不可恢复 */
export async function apiDeleteAccount(input: AccountPasswordInput): Promise<DeleteAccountResult> {
  return apiPost<DeleteAccountResult>('/account/delete', { password: input.password })
}

// ApiError 在上方 import 仅用于类型文档；导出给调用方判断错误类型用
export { ApiError }
