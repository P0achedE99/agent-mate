/**
 * 智能体接口（agents 组）。
 *
 * 内置智能体（is_builtin）不可修改、不可删除，可克隆；其 model_config 的
 * provider_id 为空字符串，表示使用当前用户的默认对话渠道。
 */
import { ApiError, apiDelete, apiGet, apiPatch, apiPost, apiRequest } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'
import { i18n } from '@/locales'
import { sanitizeDownloadName } from '@/lib/filename'
import { downloadBlob } from '@/lib/download'

/** api 层的错误信息要可直接展示：统一走 locales 取当前语言文案 */
function t(key: string): string {
  return i18n.global.t(key)
}

type AgentDto = components['schemas']['Agent']
type AgentModelConfigDto = components['schemas']['AgentModelConfig']
type AgentExportDocumentDto = components['schemas']['AgentExportDocument']
export type MemoryScope = components['schemas']['MemoryScope']
export type AgentReplyTone = components['schemas']['ReplyTone']

export interface AgentModelConfig {
  /** 渠道 ID；内置智能体为空字符串 */
  providerId: string
  modelId: string
  temperature: number
  topP: number
  maxOutputTokens: number
}

export interface Agent {
  id: string
  name: string
  description: string
  avatarFileId: string | null
  /** 预签名临时展示地址（约 10 分钟有效），重新拉取列表/详情即刷新 */
  avatarUrl: string | null
  /**
   * 主题色（#rrggbb 小写、可空），跟随头像由服务端自动提取，只读：
   * 设置/更换头像时重新提取，清除头像或提取失败时为 null；内置智能体为固定值
   */
  themeColor: string | null
  /** 系统提示词里声明的变量名（只读，服务端解析） */
  variables: string[]
  systemPrompt: string
  modelConfig: AgentModelConfig
  greeting: string
  suggestedQuestions: string[]
  enabledTools: string[]
  /** 挂载的知识库 ID 列表（最多 20 个，整体替换语义） */
  knowledgeBaseIds: string[]
  /** 该智能体的会话是否召回与抽取记忆 */
  memoryEnabled: boolean
  /** 记忆范围：global 全局池（内置智能体恒为 global）/ isolated 独立池 */
  memoryScope: MemoryScope
  /**
   * 回复语气设置（三态，优先于用户偏好）：null 跟随用户偏好；
   * auto 自适应；其余固定语气见 ReplyTone；内置智能体恒为 null
   */
  tone: AgentReplyTone | null
  /** tone 为 custom 时的自定义语气描述；其余语气恒为空串 */
  toneCustom: string
  /** 是否允许把任务派给子 agent（本期只保存配置） */
  allowSubagent: boolean
  isBuiltin: boolean
  createdAt: string
  updatedAt: string
}

export interface AgentInput {
  name: string
  description?: string
  avatarFileId?: string
  systemPrompt?: string
  modelConfig?: AgentModelConfig
  greeting?: string
  suggestedQuestions?: string[]
  enabledTools?: string[]
  knowledgeBaseIds?: string[]
  memoryEnabled?: boolean
  memoryScope?: MemoryScope
  /** 回复语气：null 跟随用户偏好（契约把不传与 null 同义） */
  tone?: AgentReplyTone | null
  toneCustom?: string
  allowSubagent?: boolean
}

export interface AgentPatch {
  name?: string
  description?: string
  avatarFileId?: string | null
  systemPrompt?: string
  modelConfig?: AgentModelConfig
  greeting?: string
  suggestedQuestions?: string[]
  enabledTools?: string[]
  knowledgeBaseIds?: string[]
  memoryEnabled?: boolean
  memoryScope?: MemoryScope
  /** 回复语气：null 改回跟随用户偏好；不传 = 不修改 */
  tone?: AgentReplyTone | null
  toneCustom?: string
  allowSubagent?: boolean
}

function mapModelConfig(dto: AgentModelConfigDto): AgentModelConfig {
  return {
    providerId: dto.provider_id,
    modelId: dto.model_id,
    temperature: dto.temperature ?? 0.7,
    topP: dto.top_p ?? 1,
    maxOutputTokens: dto.max_output_tokens ?? 4096,
  }
}

export function mapAgent(dto: AgentDto): Agent {
  return {
    id: dto.id,
    name: dto.name,
    description: dto.description ?? '',
    avatarFileId: dto.avatar_file_id ?? null,
    avatarUrl: dto.avatar_url ?? null,
    themeColor: dto.theme_color ?? null,
    variables: [...(dto.variables ?? [])],
    systemPrompt: dto.system_prompt ?? '',
    modelConfig: mapModelConfig(dto.model_config),
    greeting: dto.greeting ?? '',
    suggestedQuestions: [...(dto.suggested_questions ?? [])],
    enabledTools: [...(dto.enabled_tools ?? [])],
    knowledgeBaseIds: [...(dto.knowledge_base_ids ?? [])],
    memoryEnabled: dto.memory_enabled ?? true,
    // 早期导出文件没有 memory_scope：契约缺省 global
    memoryScope: dto.memory_scope ?? 'global',
    tone: dto.tone ?? null,
    toneCustom: dto.tone_custom ?? '',
    allowSubagent: dto.allow_subagent ?? false,
    isBuiltin: dto.is_builtin,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

function modelConfigToDto(config: AgentModelConfig): AgentModelConfigDto {
  return {
    provider_id: config.providerId,
    model_id: config.modelId,
    temperature: config.temperature,
    top_p: config.topP,
    max_output_tokens: config.maxOutputTokens,
  }
}

export async function apiListAgents(query: PageQuery = {}): Promise<Paged<Agent>> {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: AgentDto[]; total: number; page: number; page_size: number }>(
    `/agents${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapAgent),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetAgent(id: string): Promise<Agent> {
  const data = await apiGet<AgentDto>(`/agents/${id}`)
  return mapAgent(data)
}

// ---- 熟悉度（展示智能体有多了解当前用户） ----

type AgentFamiliarityDto = components['schemas']['AgentFamiliarity']

export type AgentFamiliarityLevel = AgentFamiliarityDto['level']
export type AgentFamiliarityTip = AgentFamiliarityDto['tips'][number]

export interface AgentFamiliarityMetrics {
  /** 该智能体独立记忆池的条数；全局范围的智能体恒为 0 */
  memoriesOwn: number
  /** 全局记忆池的总条数 */
  memoriesShared: number
  /** 用户画像是否存在且非空 */
  profileReady: boolean
  conversations: number
  /** 用户与助手两侧都算 */
  messages: number
  firstChattedAt: string | null
  lastActiveAt: string | null
}

export interface AgentFamiliarity {
  /** 0–100 整数 */
  score: number
  level: AgentFamiliarityLevel
  metrics: AgentFamiliarityMetrics
  /** 至多 3 条改进建议的枚举 key，文案由前端翻译 */
  tips: AgentFamiliarityTip[]
}

export function mapAgentFamiliarity(dto: AgentFamiliarityDto): AgentFamiliarity {
  const m = dto.metrics
  return {
    score: dto.score,
    level: dto.level,
    metrics: {
      memoriesOwn: m.memories_own,
      memoriesShared: m.memories_shared,
      profileReady: m.profile_ready,
      conversations: m.conversations,
      messages: m.messages,
      firstChattedAt: m.first_chatted_at ?? null,
      lastActiveAt: m.last_active_at ?? null,
    },
    tips: [...dto.tips],
  }
}

/** 查看智能体对当前用户的熟悉度；内置智能体也可查 */
export async function apiGetAgentFamiliarity(agentId: string): Promise<AgentFamiliarity> {
  const data = await apiGet<AgentFamiliarityDto>(`/agents/${agentId}/familiarity`)
  return mapAgentFamiliarity(data)
}

export async function apiCreateAgent(input: AgentInput): Promise<Agent> {
  const body: Record<string, unknown> = { name: input.name }
  if (input.description !== undefined) body.description = input.description
  if (input.avatarFileId !== undefined) body.avatar_file_id = input.avatarFileId
  if (input.systemPrompt !== undefined) body.system_prompt = input.systemPrompt
  if (input.modelConfig !== undefined) body.model_config = modelConfigToDto(input.modelConfig)
  if (input.greeting !== undefined) body.greeting = input.greeting
  if (input.suggestedQuestions !== undefined) body.suggested_questions = input.suggestedQuestions
  if (input.enabledTools !== undefined) body.enabled_tools = input.enabledTools
  if (input.knowledgeBaseIds !== undefined) body.knowledge_base_ids = input.knowledgeBaseIds
  if (input.memoryEnabled !== undefined) body.memory_enabled = input.memoryEnabled
  if (input.memoryScope !== undefined) body.memory_scope = input.memoryScope
  if (input.tone !== undefined) body.tone = input.tone
  if (input.toneCustom !== undefined) body.tone_custom = input.toneCustom
  if (input.allowSubagent !== undefined) body.allow_subagent = input.allowSubagent
  const data = await apiPost<AgentDto>('/agents', body)
  return mapAgent(data)
}

export async function apiUpdateAgent(id: string, patch: AgentPatch): Promise<Agent> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.description !== undefined) body.description = patch.description
  if (patch.avatarFileId !== undefined) body.avatar_file_id = patch.avatarFileId
  if (patch.systemPrompt !== undefined) body.system_prompt = patch.systemPrompt
  if (patch.modelConfig !== undefined) body.model_config = modelConfigToDto(patch.modelConfig)
  if (patch.greeting !== undefined) body.greeting = patch.greeting
  if (patch.suggestedQuestions !== undefined) body.suggested_questions = patch.suggestedQuestions
  if (patch.enabledTools !== undefined) body.enabled_tools = patch.enabledTools
  if (patch.knowledgeBaseIds !== undefined) body.knowledge_base_ids = patch.knowledgeBaseIds
  if (patch.memoryEnabled !== undefined) body.memory_enabled = patch.memoryEnabled
  if (patch.memoryScope !== undefined) body.memory_scope = patch.memoryScope
  if (patch.tone !== undefined) body.tone = patch.tone
  if (patch.toneCustom !== undefined) body.tone_custom = patch.toneCustom
  if (patch.allowSubagent !== undefined) body.allow_subagent = patch.allowSubagent
  const data = await apiPatch<AgentDto>(`/agents/${id}`, body)
  return mapAgent(data)
}

/** 删除智能体；有会话在用时返回 409（data 带 conversation_count），force=true 连同会话一起删 */
export async function apiDeleteAgent(id: string, force = false): Promise<void> {
  await apiDelete(`/agents/${id}${force ? '?force=true' : ''}`)
}

/** 克隆智能体（含内置）为当前用户私有副本；缺省名「原名称 - 副本」 */
export async function apiCloneAgent(id: string, name?: string): Promise<Agent> {
  const data = await apiPost<AgentDto>(`/agents/${id}/clone`, name ? { name } : undefined)
  return mapAgent(data)
}

// ---- 用 AI 生成头像（智能体形象） ----

/** 生成头像接口的两种结局：已换上（200）或仍在后台生成（202） */
export type AgentAvatarGenerateResult =
  | { kind: 'ready'; agent: Agent }
  | { kind: 'pending'; jobId: string }

/** 生成头像接口 202 响应的 data（契约 AgentAvatarPendingData） */
interface AgentAvatarPendingData {
  job_id: string
  status: 'pending'
}

/**
 * 用 AI 生成头像并换上。同步等待窗口最长约 50 秒：统一客户端对请求没有
 * 设置超时（fetch 一直等到响应），正好适配这个慢接口。
 *
 * - 200：头像已生成并换上，返回更新后的智能体（含新 avatar_url 与 theme_color）；
 * - 202：任务仍在生成（或已生成但还在后台落库），结果由后台经 `agent.updated`
 *   事件（或重新拉取详情）送达，这里只透出 job_id；
 * - 422 prompt 不合法 / 429 限速 / 502 上游失败 / 404 非本人的自建智能体：
 *   统一抛 ApiError（message 可直接展示）。
 */
export async function apiGenerateAgentAvatar(
  agentId: string,
  prompt: string,
): Promise<AgentAvatarGenerateResult> {
  const { data, response } = await apiRequest<AgentDto | AgentAvatarPendingData>(
    `/agents/${agentId}/avatar/generate`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ prompt }),
    },
  )
  if (response.status === 202) {
    const pending = data as AgentAvatarPendingData
    return { kind: 'pending', jobId: pending?.job_id ?? '' }
  }
  return { kind: 'ready', agent: mapAgent(data as AgentDto) }
}

// ---- 导入导出（C6） ----

export const EXPORT_FORMAT = 'agentmate.agent'
/** 导入时前端认可的文档版本（与契约 const: 1 一致） */
export const EXPORT_VERSION = 1

/**
 * 解析 Content-Disposition 里的文件名：优先 RFC 5987 的 `filename*`
 * （非 ASCII 名称按 UTF-8 百分号编码），退回引号内的 `filename`。
 * 都解析不了返回 null，由调用方兜底。
 */
export function parseContentDispositionFilename(header: string | null): string | null {
  if (!header) return null
  const star = /filename\*=(?:UTF-8|utf-8)''([^;]+)/.exec(header)
  if (star) {
    try {
      return decodeURIComponent(star[1].trim())
    } catch {
      /* 编码坏了就退回 filename */
    }
  }
  const plain = /filename="([^"]+)"/.exec(header) ?? /filename=([^;]+)/.exec(header)
  if (plain) {
    // 走到这里说明没有可用的 filename*：filename 是 ASCII 兜底段
    const name = plain[1].trim()
    return name || null
  }
  return null
}

export interface AgentExportFile {
  document: AgentExportDocumentDto
  /** 响应头给出的文件名；解析不了时调用方用 agent-<名称>.json 兜底 */
  filename: string | null
}

/**
 * 导出智能体（含内置）。响应不是统一信封而是导出文档本身，
 * 附件文件名取自 Content-Disposition。
 */
export async function apiExportAgent(id: string): Promise<AgentExportFile> {
  const { data, response } = await apiRequest<AgentExportDocumentDto>(`/agents/${id}/export`, {
    method: 'GET',
    headers: { Accept: 'application/json' },
  })
  return { document: data, filename: parseContentDispositionFilename(response.headers.get('content-disposition')) }
}

/** 从导出文件内容新建自定义智能体；format/version 不匹配返回 422（后端中文说明） */
export async function apiImportAgent(doc: AgentExportDocumentDto): Promise<Agent> {
  const data = await apiPost<AgentDto>('/agents/import', doc)
  return mapAgent(data)
}

/**
 * 浏览器端把导出文档存成 JSON 文件下载。
 * 文件名统一在这里清洗（响应头解析名与调用方兜底名都不可信）；
 * objectURL 生命周期走全站统一的 downloadBlob（延迟释放）。
 */
export function downloadAgentExport(doc: AgentExportDocumentDto, filename: string): void {
  const blob = new Blob([JSON.stringify(doc, null, 2)], { type: 'application/json' })
  downloadBlob(blob, sanitizeDownloadName(filename))
}

/** 读文件全文：用 FileReader 而不是 Blob.text()（后者在部分环境缺失，jsdom 测试环境同样） */
function readFileText(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result ?? ''))
    reader.onerror = () => reject(reader.error ?? new Error('读取文件失败'))
    reader.readAsText(file)
  })
}

/** 请求体上限 1 MB（与 server/internal/app/middleware.go 同值）：读取前先按文件大小拦下 */
export const IMPORT_MAX_BYTES = 1024 * 1024

/**
 * 前置校验导入文件：大小在限、是合法 JSON 且 format/version 匹配。
 * 校验失败抛 ApiError（message 为可直接展示的文案）；通过时返回文档对象。
 */
export async function readAgentExportFile(file: File): Promise<AgentExportDocumentDto> {
  if (file.size > IMPORT_MAX_BYTES) {
    throw new ApiError(t('agents.importTooLarge'), 413, 'import_too_large')
  }
  let text: string
  try {
    text = await readFileText(file)
  } catch {
    // 读取失败（权限/磁盘等）与 JSON 非法是两类问题，说明分开给
    throw new ApiError(t('agents.importReadFailed'), 400, 'import_read_failed')
  }
  let parsed: unknown
  try {
    // 兼容带 BOM 的 UTF-8 导出文件（Windows 常见编辑器会写出 BOM）
    parsed = JSON.parse(text.replace(/^\uFEFF/, ''))
  } catch {
    throw new ApiError(t('agents.importBadJson'), 400, 'import_bad_json')
  }
  const doc = parsed as AgentExportDocumentDto
  if (doc?.format !== EXPORT_FORMAT) {
    throw new ApiError(t('agents.importBadFormat'), 422, 'import_bad_format')
  }
  if (doc?.version !== EXPORT_VERSION) {
    throw new ApiError(t('agents.importBadVersion'), 422, 'import_bad_version')
  }
  return doc
}
