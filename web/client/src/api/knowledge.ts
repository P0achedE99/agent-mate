/**
 * 知识库接口（knowledge-bases 组，M2A）。
 *
 * 传输对象转成驼峰客户端模型；分块配置、文档、分块与检索命中的形状
 * 一律以 server/api/openapi.yaml 为准（类型取自生成的 schema.d.ts）。
 * 写操作在共享库对非所有者按 404 处理；删除被挂载的知识库返回 409，
 * data.agent_count 给出挂载它的智能体数。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { Paged } from './auth'

export type KnowledgeBaseVisibility = components['schemas']['KnowledgeBaseVisibility']
export type KnowledgeDocumentStatus = components['schemas']['KnowledgeDocumentStatus']
export type KnowledgeDocumentStage = components['schemas']['KnowledgeDocumentStage']
export type KnowledgeDocumentKind = components['schemas']['KnowledgeDocumentKind']
export type ChunkingStrategy = components['schemas']['ChunkingConfig']['strategy']

type KbDto = components['schemas']['KnowledgeBase']
type EmbeddingDto = components['schemas']['KnowledgeBaseEmbedding']
type ChunkingDto = components['schemas']['ChunkingConfig']
type DocDto = components['schemas']['KnowledgeDocument']
type ChunkDto = components['schemas']['KnowledgeChunk']
type ChunkDetailDto = components['schemas']['KnowledgeChunkDetail']
type HitDto = components['schemas']['KnowledgeSearchHit']

export interface StatusCounts {
  pending: number
  processing: number
  ready: number
  failed: number
}

export interface ChunkingConfig {
  strategy: ChunkingStrategy
  /** 目标块大小（字符），200–4000 */
  chunkSize: number
  /** 相邻分块重叠字符数，0–2000 且必须小于 chunkSize */
  overlap: number
  /** 分隔符，仅 separator 策略使用 */
  separator: string
}

export interface KnowledgeBaseEmbedding {
  providerId: string
  model: string
  dims?: number
}

export interface KnowledgeBase {
  id: string
  name: string
  description: string
  visibility: KnowledgeBaseVisibility
  embedding: KnowledgeBaseEmbedding
  chunking: ChunkingConfig
  rerank: boolean
  isOwner: boolean
  documentCount: number
  chunkCount: number
  documentStatusCounts: StatusCounts
  createdAt: string
  updatedAt: string
}

export interface KnowledgeDocument {
  id: string
  knowledgeBaseId: string
  title: string
  sourceType: 'upload' | 'url'
  sourceUrl: string | null
  fileId: string | null
  filename: string
  contentType: string
  sizeBytes: number
  kind: KnowledgeDocumentKind
  status: KnowledgeDocumentStatus
  /** 处理阶段；未开始或已结束为 null */
  stage: KnowledgeDocumentStage | null
  /** 0–100 */
  progress: number
  errorCode: string | null
  errorMessage: string | null
  ocrApplied: boolean
  pageCount: number
  chunkCount: number
  tokenCount: number
  charCount: number
  attempts: number
  createdAt: string
  updatedAt: string
}

export interface KnowledgeChunk {
  id: string
  knowledgeBaseId: string
  documentId: string
  /** 块序号，从 0 起 */
  chunkIndex: number
  content: string
  page: number | null
  section: string | null
  tokenCount: number
}

export interface KnowledgeChunkDetail extends KnowledgeChunk {
  /** 上一分块正文（截到 600 字）；本块是第一个分块时为 null */
  contextBefore: string | null
  /** 下一分块正文（截到 600 字）；本块是最后一个分块时为 null */
  contextAfter: string | null
}

export interface KnowledgeSearchHit {
  chunkId: string
  documentId: string
  documentTitle: string
  knowledgeBaseId: string
  knowledgeBaseName: string
  content: string
  page: number | null
  section: string | null
  /** 综合得分（0–1） */
  score: number
  vectorScore: number | null
  rerankScore: number | null
}

function mapChunking(dto: ChunkingDto): ChunkingConfig {
  return {
    strategy: dto.strategy ?? 'fixed',
    chunkSize: dto.chunk_size ?? 800,
    overlap: dto.overlap ?? 120,
    separator: dto.separator ?? '\n\n',
  }
}

function chunkingToDto(config: ChunkingConfig): ChunkingDto {
  return {
    strategy: config.strategy,
    chunk_size: config.chunkSize,
    overlap: config.overlap,
    separator: config.separator,
  }
}

function mapEmbedding(dto: EmbeddingDto): KnowledgeBaseEmbedding {
  return {
    providerId: dto.provider_id,
    model: dto.model,
    ...(dto.dims !== undefined ? { dims: dto.dims } : {}),
  }
}

function mapStatusCounts(dto: components['schemas']['KnowledgeDocumentStatusCounts']): StatusCounts {
  return { pending: dto.pending, processing: dto.processing, ready: dto.ready, failed: dto.failed }
}

export function mapKnowledgeBase(dto: KbDto): KnowledgeBase {
  return {
    id: dto.id,
    name: dto.name,
    description: dto.description,
    visibility: dto.visibility,
    embedding: mapEmbedding(dto.embedding),
    chunking: mapChunking(dto.chunking),
    rerank: dto.rerank,
    isOwner: dto.is_owner,
    documentCount: dto.document_count,
    chunkCount: dto.chunk_count,
    documentStatusCounts: mapStatusCounts(dto.document_status_counts),
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export function mapKnowledgeDocument(dto: DocDto): KnowledgeDocument {
  return {
    id: dto.id,
    knowledgeBaseId: dto.knowledge_base_id,
    title: dto.title,
    sourceType: dto.source_type,
    sourceUrl: dto.source_url ?? null,
    fileId: dto.file_id ?? null,
    filename: dto.filename,
    contentType: dto.content_type,
    sizeBytes: dto.size_bytes,
    kind: dto.kind,
    status: dto.status,
    stage: dto.stage ?? null,
    progress: dto.progress,
    errorCode: dto.error_code ?? null,
    errorMessage: dto.error_message ?? null,
    ocrApplied: dto.ocr_applied,
    pageCount: dto.page_count,
    chunkCount: dto.chunk_count,
    tokenCount: dto.token_count,
    charCount: dto.char_count,
    attempts: dto.attempts,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export function mapKnowledgeChunk(dto: ChunkDto): KnowledgeChunk {
  return {
    id: dto.id,
    knowledgeBaseId: dto.knowledge_base_id,
    documentId: dto.document_id,
    chunkIndex: dto.chunk_index,
    content: dto.content,
    page: dto.page ?? null,
    section: dto.section ?? null,
    tokenCount: dto.token_count,
  }
}

function mapChunkDetail(dto: ChunkDetailDto): KnowledgeChunkDetail {
  return {
    ...mapKnowledgeChunk(dto),
    contextBefore: dto.context_before ?? null,
    contextAfter: dto.context_after ?? null,
  }
}

function mapHit(dto: HitDto): KnowledgeSearchHit {
  return {
    chunkId: dto.chunk_id,
    documentId: dto.document_id,
    documentTitle: dto.document_title,
    knowledgeBaseId: dto.knowledge_base_id,
    knowledgeBaseName: dto.knowledge_base_name,
    content: dto.content,
    page: dto.page ?? null,
    section: dto.section ?? null,
    score: dto.score,
    vectorScore: dto.vector_score ?? null,
    rerankScore: dto.rerank_score ?? null,
  }
}

type PagedDto<T> = { list: T[]; total: number; page: number; page_size: number }

function mapPaged<T, R>(data: PagedDto<T>, map: (dto: T) => R): Paged<R> {
  return { list: data.list.map(map), total: data.total, page: data.page, pageSize: data.page_size }
}

// ---- 知识库 ----

export interface KbListQuery {
  scope?: 'mine' | 'shared' | 'all'
  q?: string
  page?: number
  pageSize?: number
}

export async function apiListKnowledgeBases(query: KbListQuery = {}): Promise<Paged<KnowledgeBase>> {
  const params = new URLSearchParams()
  if (query.scope && query.scope !== 'all') params.set('scope', query.scope)
  if (query.q) params.set('q', query.q)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<PagedDto<KbDto>>(`/knowledge-bases${qs ? `?${qs}` : ''}`)
  return mapPaged(data, mapKnowledgeBase)
}

export async function apiGetKnowledgeBase(kbId: string): Promise<KnowledgeBase> {
  const data = await apiGet<KbDto>(`/knowledge-bases/${kbId}`)
  return mapKnowledgeBase(data)
}

export interface KnowledgeBaseInput {
  name: string
  description?: string
  visibility?: KnowledgeBaseVisibility
  /** 省略表示用默认向量渠道与模型 */
  embedding?: KnowledgeBaseEmbedding
  chunking?: ChunkingConfig
  rerank?: boolean
}

function embeddingToDto(embedding: KnowledgeBaseEmbedding): EmbeddingDto {
  return {
    provider_id: embedding.providerId,
    model: embedding.model,
    ...(embedding.dims !== undefined ? { dims: embedding.dims } : {}),
  }
}

export async function apiCreateKnowledgeBase(input: KnowledgeBaseInput): Promise<KnowledgeBase> {
  const data = await apiPost<KbDto>('/knowledge-bases', {
    name: input.name,
    ...(input.description ? { description: input.description } : {}),
    ...(input.visibility ? { visibility: input.visibility } : {}),
    // 不选向量渠道表示用默认：字段整个省略（后端 resolveEmbedding 支持）
    ...(input.embedding ? { embedding: embeddingToDto(input.embedding) } : {}),
    ...(input.chunking ? { chunking: chunkingToDto(input.chunking) } : {}),
    ...(input.rerank !== undefined ? { rerank: input.rerank } : {}),
  })
  return mapKnowledgeBase(data)
}

export interface KnowledgeBasePatch {
  name?: string
  description?: string
  visibility?: KnowledgeBaseVisibility
  embedding?: KnowledgeBaseEmbedding
  chunking?: ChunkingConfig
  rerank?: boolean
}

export async function apiUpdateKnowledgeBase(
  kbId: string,
  patch: KnowledgeBasePatch,
): Promise<KnowledgeBase> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.description !== undefined) body.description = patch.description
  if (patch.visibility !== undefined) body.visibility = patch.visibility
  if (patch.embedding !== undefined) body.embedding = embeddingToDto(patch.embedding)
  if (patch.chunking !== undefined) body.chunking = chunkingToDto(patch.chunking)
  if (patch.rerank !== undefined) body.rerank = patch.rerank
  const data = await apiPatch<KbDto>(`/knowledge-bases/${kbId}`, body)
  return mapKnowledgeBase(data)
}

/**
 * 删除知识库；仍被智能体挂载且未带 cascade 时抛 409（ApiError.data.agent_count）。
 */
export async function apiDeleteKnowledgeBase(kbId: string, cascade = false): Promise<void> {
  await apiDelete(`/knowledge-bases/${kbId}${cascade ? '?cascade=true' : ''}`)
}

/** 重建全部文档索引（异步）；返回排入队列的文档数 */
export async function apiReindexKnowledgeBase(kbId: string): Promise<number> {
  const data = await apiPost<{ queued: number }>(`/knowledge-bases/${kbId}/reindex`)
  return data.queued
}

// ---- 文档 ----

export interface DocumentListQuery {
  status?: KnowledgeDocumentStatus
  q?: string
  page?: number
  pageSize?: number
}

export async function apiListKnowledgeDocuments(
  kbId: string,
  query: DocumentListQuery = {},
): Promise<Paged<KnowledgeDocument>> {
  const params = new URLSearchParams()
  if (query.status) params.set('status', query.status)
  if (query.q) params.set('q', query.q)
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<PagedDto<DocDto>>(
    `/knowledge-bases/${kbId}/documents${qs ? `?${qs}` : ''}`,
  )
  return mapPaged(data, mapKnowledgeDocument)
}

/** 把已上传（purpose=document）的文件加入知识库；异步处理，返回 pending 文档 */
export async function apiCreateKnowledgeDocument(
  kbId: string,
  input: { fileId: string; title?: string },
): Promise<KnowledgeDocument> {
  const data = await apiPost<DocDto>(`/knowledge-bases/${kbId}/documents`, {
    file_id: input.fileId,
    ...(input.title ? { title: input.title } : {}),
  })
  return mapKnowledgeDocument(data)
}

export async function apiCreateKnowledgeDocumentFromUrl(
  kbId: string,
  input: { url: string; title?: string },
): Promise<KnowledgeDocument> {
  const data = await apiPost<DocDto>(`/knowledge-bases/${kbId}/documents/from-url`, {
    url: input.url,
    ...(input.title ? { title: input.title } : {}),
  })
  return mapKnowledgeDocument(data)
}

export async function apiUpdateKnowledgeDocument(
  kbId: string,
  docId: string,
  title: string,
): Promise<KnowledgeDocument> {
  const data = await apiPatch<DocDto>(`/knowledge-bases/${kbId}/documents/${docId}`, { title })
  return mapKnowledgeDocument(data)
}

export async function apiDeleteKnowledgeDocument(kbId: string, docId: string): Promise<void> {
  await apiDelete(`/knowledge-bases/${kbId}/documents/${docId}`)
}

export async function apiRetryKnowledgeDocument(
  kbId: string,
  docId: string,
): Promise<KnowledgeDocument> {
  const data = await apiPost<DocDto>(`/knowledge-bases/${kbId}/documents/${docId}/retry`)
  return mapKnowledgeDocument(data)
}

export async function apiReindexKnowledgeDocument(
  kbId: string,
  docId: string,
): Promise<KnowledgeDocument> {
  const data = await apiPost<DocDto>(`/knowledge-bases/${kbId}/documents/${docId}/reindex`)
  return mapKnowledgeDocument(data)
}

export async function apiReplaceKnowledgeDocument(
  kbId: string,
  docId: string,
  fileId: string,
): Promise<KnowledgeDocument> {
  const data = await apiPost<DocDto>(`/knowledge-bases/${kbId}/documents/${docId}/replace`, {
    file_id: fileId,
  })
  return mapKnowledgeDocument(data)
}

// ---- 分块 ----

export async function apiListKnowledgeDocumentChunks(
  kbId: string,
  docId: string,
  query: { page?: number; pageSize?: number } = {},
): Promise<Paged<KnowledgeChunk>> {
  const params = new URLSearchParams()
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<PagedDto<ChunkDto>>(
    `/knowledge-bases/${kbId}/documents/${docId}/chunks${qs ? `?${qs}` : ''}`,
  )
  return mapPaged(data, mapKnowledgeChunk)
}

export async function apiGetKnowledgeChunk(
  kbId: string,
  chunkId: string,
): Promise<KnowledgeChunkDetail> {
  const data = await apiGet<ChunkDetailDto>(`/knowledge-bases/${kbId}/chunks/${chunkId}`)
  return mapChunkDetail(data)
}

export interface ChunksPreviewInput {
  /** 与 fileId 二选一 */
  text?: string
  /** 与 text 二选一（purpose=document 上传的文件） */
  fileId?: string
  /** 省略时用知识库当前分块配置 */
  chunking?: ChunkingConfig
}

export async function apiPreviewKnowledgeChunks(
  kbId: string,
  input: ChunksPreviewInput,
): Promise<KnowledgeChunk[]> {
  const body: Record<string, unknown> = {}
  if (input.text !== undefined) body.text = input.text
  if (input.fileId !== undefined) body.file_id = input.fileId
  if (input.chunking !== undefined) body.chunking = chunkingToDto(input.chunking)
  const data = await apiPost<{ chunks: ChunkDto[] }>(`/knowledge-bases/${kbId}/chunks/preview`, body)
  return data.chunks.map(mapKnowledgeChunk)
}

// ---- 检索测试 ----

export interface KnowledgeSearchInput {
  query: string
  /** 1–50，缺省 8 */
  topK?: number
  /** 缺省 true */
  rerank?: boolean
}

export async function apiSearchKnowledgeBase(
  kbId: string,
  input: KnowledgeSearchInput,
): Promise<KnowledgeSearchHit[]> {
  const data = await apiPost<{ hits: HitDto[] }>(`/knowledge-bases/${kbId}/search`, {
    query: input.query,
    ...(input.topK !== undefined ? { top_k: input.topK } : {}),
    ...(input.rerank !== undefined ? { rerank: input.rerank } : {}),
  })
  return data.hits.map(mapHit)
}
