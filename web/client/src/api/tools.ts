/**
 * 自定义工具接口（tools 组，F8）。
 *
 * 传输对象转成驼峰客户端模型；形状以 server/api/openapi.yaml 为准
 * （类型取自生成的 schema.d.ts）。api_key 只写不读：读取返回 has_api_key
 * 与脱敏掩码。删除被智能体启用时返回 409，data.agent_count 给出数量，
 * cascade=true 先取消引用再删。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'

export type ToolMethod = components['schemas']['ToolDefinition']['method']
export type ToolAuthType = components['schemas']['ToolAuthSpec']['type']
export type ToolBodyType = components['schemas']['ToolBodySpec']['type']
export type ToolParamType = components['schemas']['ToolParameter']['type']
export type ToolParamIn = components['schemas']['ToolParameter']['in']

type ToolDto = components['schemas']['Tool']
type ToolDefinitionDto = components['schemas']['ToolDefinition']
type CandidateDto = components['schemas']['ToolCandidate']
type TestResultDto = components['schemas']['ToolTestResult']

/** 请求头 / 查询参数键值对；value 可含 {{参数名}} 模板 */
export interface ToolKVPair {
  name: string
  value: string
}

export interface ToolParameter {
  name: string
  type: ToolParamType
  required: boolean
  description: string
  in: ToolParamIn
  /** 可选默认值，类型须与参数类型吻合 */
  default?: string | number | boolean
}

export interface ToolBodySpec {
  type: ToolBodyType
  template: string
}

export interface ToolAuthSpec {
  type: ToolAuthType
  /** type=header 时的请求头名 */
  headerName?: string
  /** type=query 时的查询参数名 */
  queryName?: string
}

export interface ToolDefinition {
  baseUrl: string
  method: ToolMethod
  path: string
  headers: ToolKVPair[]
  query: ToolKVPair[]
  body: ToolBodySpec
  auth: ToolAuthSpec
  parameters: ToolParameter[]
  timeoutMs: number
}

export interface Tool {
  id: string
  name: string
  displayName: string
  description: string
  kind: 'http'
  definition: ToolDefinition
  /** 是否已配置密钥（明文不回传） */
  hasApiKey: boolean
  /** 脱敏掩码（如 aB****xZ），未配置为 null */
  apiKeyMasked: string | null
  /** 敏感工具：对话里执行前需要用户确认 */
  sensitive: boolean
  createdAt: string
  updatedAt: string
}

/** OpenAPI 导入候选（只解析不落库，挑选后逐个创建） */
export interface ToolCandidate {
  name: string
  displayName: string
  description: string
  definition: ToolDefinition
}

export interface ToolTestResult {
  /** 收到 2xx 且读取完整才为 true；网络失败与上游错误都在这里反映 */
  success: boolean
  /** 目标接口状态码；未建立连接为 null */
  statusCode: number | null
  durationMs: number
  contentType: string | null
  /** 响应正文预览（最多 2000 字符） */
  bodyPreview: string
  errorMessage: string | null
}

export interface ToolInput {
  name: string
  displayName: string
  description?: string
  definition: ToolDefinition
  /** 只写：服务端加密存储，读取只返回掩码 */
  apiKey?: string
  sensitive?: boolean
}

export interface ToolPatch {
  name?: string
  displayName?: string
  description?: string
  definition?: ToolDefinition
  /** 提供时替换密钥；不传保持不变 */
  apiKey?: string
  sensitive?: boolean
}

export type ToolTestInput = Record<string, unknown>

function mapDefinition(dto: ToolDefinitionDto): ToolDefinition {
  return {
    baseUrl: dto.base_url,
    method: dto.method,
    path: dto.path ?? '',
    headers: (dto.headers ?? []).map((kv) => ({ name: kv.name, value: kv.value })),
    query: (dto.query ?? []).map((kv) => ({ name: kv.name, value: kv.value })),
    body: { type: dto.body.type, template: dto.body.template },
    auth: {
      type: dto.auth.type,
      headerName: dto.auth.header_name,
      queryName: dto.auth.query_name,
    },
    parameters: (dto.parameters ?? []).map((p) => ({
      name: p.name,
      type: p.type,
      required: p.required,
      description: p.description,
      in: p.in,
      default: p.default,
    })),
    timeoutMs: dto.timeout_ms,
  }
}

function mapTool(dto: ToolDto): Tool {
  return {
    id: dto.id,
    name: dto.name,
    displayName: dto.display_name,
    description: dto.description ?? '',
    kind: dto.kind,
    definition: mapDefinition(dto.definition),
    hasApiKey: dto.has_api_key,
    apiKeyMasked: dto.api_key_masked ?? null,
    sensitive: dto.sensitive,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export function mapCandidate(dto: CandidateDto): ToolCandidate {
  return {
    name: dto.name,
    displayName: dto.display_name,
    description: dto.description ?? '',
    definition: mapDefinition(dto.definition),
  }
}

function definitionToDto(def: ToolDefinition): ToolDefinitionDto {
  return {
    base_url: def.baseUrl,
    method: def.method,
    path: def.path,
    headers: def.headers.map((kv) => ({ name: kv.name, value: kv.value })),
    query: def.query.map((kv) => ({ name: kv.name, value: kv.value })),
    body: { type: def.body.type, template: def.body.template },
    auth: {
      type: def.auth.type,
      ...(def.auth.headerName !== undefined ? { header_name: def.auth.headerName } : {}),
      ...(def.auth.queryName !== undefined ? { query_name: def.auth.queryName } : {}),
    },
    parameters: def.parameters.map((p) => ({
      name: p.name,
      type: p.type,
      required: p.required,
      description: p.description,
      in: p.in,
      ...(p.default !== undefined ? { default: p.default } : {}),
    })),
    timeout_ms: def.timeoutMs,
  }
}

export async function apiListTools(query: PageQuery = {}): Promise<Paged<Tool>> {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: ToolDto[]; total: number; page: number; page_size: number }>(
    `/tools${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapTool),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetTool(id: string): Promise<Tool> {
  return mapTool(await apiGet<ToolDto>(`/tools/${id}`))
}

export async function apiCreateTool(input: ToolInput): Promise<Tool> {
  const body: Record<string, unknown> = {
    name: input.name,
    display_name: input.displayName,
    kind: 'http',
    definition: definitionToDto(input.definition),
    sensitive: input.sensitive ?? false,
  }
  if (input.description !== undefined) body.description = input.description
  if (input.apiKey) body.api_key = input.apiKey
  return mapTool(await apiPost<ToolDto>('/tools', body))
}

export async function apiUpdateTool(id: string, patch: ToolPatch): Promise<Tool> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.displayName !== undefined) body.display_name = patch.displayName
  if (patch.description !== undefined) body.description = patch.description
  if (patch.definition !== undefined) body.definition = definitionToDto(patch.definition)
  if (patch.apiKey) body.api_key = patch.apiKey
  if (patch.sensitive !== undefined) body.sensitive = patch.sensitive
  return mapTool(await apiPatch<ToolDto>(`/tools/${id}`, body))
}

/** 删除工具；被智能体启用时 409（data.agent_count），cascade=true 级联取消引用 */
export async function apiDeleteTool(id: string, cascade = false): Promise<void> {
  await apiDelete(`/tools/${id}${cascade ? '?cascade=true' : ''}`)
}

/** 试调：真实执行一次调用；网络失败与上游错误不进状态码，看 success 与 error_message */
export async function apiTestTool(id: string, args: ToolTestInput): Promise<ToolTestResult> {
  const dto = await apiPost<TestResultDto>(`/tools/${id}/test`, { arguments: args })
  return {
    success: dto.success,
    statusCode: dto.status_code ?? null,
    durationMs: dto.duration_ms,
    contentType: dto.content_type ?? null,
    bodyPreview: dto.body_preview,
    errorMessage: dto.error_message ?? null,
  }
}

/**
 * 解析 OpenAPI 3.x 文档（JSON 或 YAML），返回可创建的工具草稿。
 * 只解析不落库；挑选后用 apiCreateTool 逐个创建。
 *
 * 后端限制的是整个请求体 1 MiB（超出返回 413/10008，不是 422）：请求体是
 * JSON 转义后的文本，引号 / 反斜杠 / 换行都会翻倍，按原文文件大小预检会漏掉
 * 一部分。调用方用 importRequestBodyBytes 按实际请求体字节先行拦截。
 */
export const IMPORT_BODY_MAX_BYTES = 1024 * 1024

/** 导入请求的实际字节数：document 序列化成 {"document": "..."} 后的 UTF-8 长度 */
export function importRequestBodyBytes(document: string): number {
  return new TextEncoder().encode(JSON.stringify({ document })).length
}

export async function apiImportToolsFromOpenAPI(document: string): Promise<ToolCandidate[]> {
  const data = await apiPost<{ candidates: CandidateDto[] }>('/tools/import-openapi', { document })
  return data.candidates.map(mapCandidate)
}
