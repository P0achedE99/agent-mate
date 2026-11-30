/**
 * 全局搜索接口（命令面板用，契约见 openapi.yaml 的 globalSearch）。
 *
 * 服务端统一响应信封由 apiGet 翻译；结果类型按 string 容错接收，
 * 后端扩充新类型时前端不改代码也能渲染（未知类型分组走「其他」）。
 */
import { apiGet } from './client'
import type { components } from './schema'

type SearchResultDto = components['schemas']['SearchResult']
type SearchItemDto = components['schemas']['SearchItem']

export type SearchItemType = components['schemas']['SearchItemType']

export interface SearchItem {
  type: SearchItemType
  id: string
  title: string
  /** 命中片段（纯文本，命中处前后各 60 字）；按标题命中时为 null */
  snippet: string | null
  /** 所属知识库 ID；仅 document 类型有值，其余为 null */
  knowledgeBaseId: string | null
  /** 最近更新时间（ISO date-time） */
  updatedAt: string
}

export interface GlobalSearchInput {
  /** 关键词，去首尾空白后 1–200 字（截断与空白由调用方负责） */
  q: string
  /** 逗号分隔的类型过滤，省略表示全部 */
  types?: SearchItemType[]
  /** 每类条数上限，1–50，服务端默认 20 */
  limit?: number
}

function mapItem(dto: SearchItemDto): SearchItem {
  return {
    type: dto.type,
    id: dto.id,
    title: dto.title,
    snippet: dto.snippet ?? null,
    knowledgeBaseId: dto.knowledge_base_id ?? null,
    updatedAt: dto.updated_at,
  }
}

export async function apiGlobalSearch(input: GlobalSearchInput): Promise<SearchItem[]> {
  const params = new URLSearchParams()
  params.set('q', input.q)
  if (input.types?.length) params.set('types', input.types.join(','))
  if (input.limit !== undefined) params.set('limit', String(input.limit))
  const data = await apiGet<SearchResultDto>(`/search?${params.toString()}`)
  // results 理论上必有；防御性兜底，异常载荷按空结果处理而不是抛错
  return (Array.isArray(data.results) ? data.results : []).map(mapItem)
}
