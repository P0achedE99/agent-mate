/**
 * MCP 服务器接口（mcp-servers 组，F9）。
 *
 * 传输对象转成驼峰客户端模型；形状以 server/api/openapi.yaml 为准
 * （类型取自生成的 schema.d.ts）。auth_header 只写不读：读取返回
 * has_auth_header 与脱敏掩码。发现接口失败不进状态码——200 里带
 * status=error 与 last_error；SSRF 拒绝（422/13602）与并发超限
 * （429/13603）才是 HTTP 错误。删除被智能体引用时 409/13604 带
 * data.agent_count，cascade=true 级联取消引用。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'

export type McpTransport = components['schemas']['McpTransport']
export type McpServerStatus = components['schemas']['McpServerStatus']

type McpServerDto = components['schemas']['McpServer']
type McpToolDto = components['schemas']['McpServerTool']

export interface McpServerTool {
  /** 服务器内唯一的工具名，即引用 mcp:<服务器ID>:<工具名> 里的工具名 */
  name: string
  /** 服务器未提供时为 null */
  description: string | null
  /** 工具入参 JSON Schema（原样透传，不校验内容） */
  inputSchema: Record<string, unknown>
}

export interface McpServer {
  id: string
  name: string
  description: string
  transport: McpTransport
  url: string
  /** 是否配置了 Authorization 头（明文不回传） */
  hasAuthHeader: boolean
  /** 脱敏掩码（如 Bearer ey****9x），未配置为 null */
  authHeaderMasked: string | null
  /** 敏感：对话里执行该服务器的工具前需要用户确认 */
  sensitive: boolean
  /** 最近一次成功发现到的工具列表（可能为空） */
  tools: McpServerTool[]
  status: McpServerStatus
  /** 最近一次发现失败的中文原因；status=error 时有值 */
  lastError: string | null
  /** 最近一次成功发现的时间；从未成功为 null */
  discoveredAt: string | null
  createdAt: string
  updatedAt: string
}

export interface McpServerInput {
  name: string
  description?: string
  transport: McpTransport
  url: string
  /** 完整的 Authorization 头值（如 Bearer <token>），只写 */
  authHeader?: string
  sensitive?: boolean
}

export interface McpServerPatch {
  name?: string
  description?: string
  transport?: McpTransport
  url?: string
  /** 提供时替换鉴权头；不传保持不变 */
  authHeader?: string
  sensitive?: boolean
}

function mapServer(dto: McpServerDto): McpServer {
  return {
    id: dto.id,
    name: dto.name,
    description: dto.description ?? '',
    transport: dto.transport,
    url: dto.url,
    hasAuthHeader: dto.has_auth_header,
    authHeaderMasked: dto.auth_header_masked ?? null,
    sensitive: dto.sensitive,
    tools: (dto.tools ?? []).map(
      (t: McpToolDto): McpServerTool => ({
        name: t.name,
        description: t.description ?? null,
        inputSchema: { ...(t.input_schema ?? {}) },
      }),
    ),
    status: dto.status,
    lastError: dto.last_error ?? null,
    discoveredAt: dto.discovered_at ?? null,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

export async function apiListMcpServers(query: PageQuery = {}): Promise<Paged<McpServer>> {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: McpServerDto[]; total: number; page: number; page_size: number }>(
    `/mcp-servers${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapServer),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetMcpServer(id: string): Promise<McpServer> {
  return mapServer(await apiGet<McpServerDto>(`/mcp-servers/${id}`))
}

export async function apiCreateMcpServer(input: McpServerInput): Promise<McpServer> {
  const body: Record<string, unknown> = {
    name: input.name,
    transport: input.transport,
    url: input.url,
    sensitive: input.sensitive ?? false,
  }
  if (input.description !== undefined) body.description = input.description
  if (input.authHeader) body.auth_header = input.authHeader
  return mapServer(await apiPost<McpServerDto>('/mcp-servers', body))
}

export async function apiUpdateMcpServer(id: string, patch: McpServerPatch): Promise<McpServer> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.description !== undefined) body.description = patch.description
  if (patch.transport !== undefined) body.transport = patch.transport
  if (patch.url !== undefined) body.url = patch.url
  if (patch.authHeader) body.auth_header = patch.authHeader
  if (patch.sensitive !== undefined) body.sensitive = patch.sensitive
  return mapServer(await apiPatch<McpServerDto>(`/mcp-servers/${id}`, body))
}

/** 删除服务器；被智能体引用时 409/13604（data.agent_count），cascade=true 级联取消引用 */
export async function apiDeleteMcpServer(id: string, cascade = false): Promise<void> {
  await apiDelete(`/mcp-servers/${id}${cascade ? '?cascade=true' : ''}`)
}

/**
 * 连接服务器并刷新工具列表。返回刷新后的服务器；`status=error` 表示本次
 * 连接失败（原因在 lastError，HTTP 仍是 200）。422/13602 是 SSRF 拒绝、
 * 429/13603 是并发超限，这两类以 ApiError 抛出。
 */
export async function apiDiscoverMcpServer(id: string): Promise<McpServer> {
  return mapServer(await apiPost<McpServerDto>(`/mcp-servers/${id}/discover`))
}
