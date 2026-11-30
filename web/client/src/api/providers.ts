/**
 * 服务渠道接口（providers 组）。
 *
 * 密钥只在写入时出现（api_key），读取只返回脱敏掩码（api_key_masked）。
 */
import { apiDelete, apiGet, apiPatch, apiPost } from './client'
import type { components } from './schema'
import type { PageQuery, Paged } from './auth'

export type ProviderType = components['schemas']['ProviderType']
export type ProviderCapability = components['schemas']['ProviderCapability']
export type ProviderStatus = components['schemas']['ProviderStatus']

export type ProviderDto = components['schemas']['Provider']
type ProviderModelDto = components['schemas']['ProviderModel']
type ProviderTestResultDto = components['schemas']['ProviderTestResult']

export interface ProviderModel {
  modelId: string
  displayName: string
  capabilities: ProviderCapability[]
}

/** 渠道语音合成的默认音色取值（与 /voice/voices 的音色枚举一致） */
export type ProviderSpeechVoice = NonNullable<ProviderDto['speech_voice']>

export interface Provider {
  id: string
  name: string
  type: ProviderType
  baseUrl: string
  /** 脱敏后的密钥掩码，仅展示 */
  apiKeyMasked: string
  capabilities: ProviderCapability[]
  models: ProviderModel[]
  /**
   * 该渠道语音合成的默认音色；null = 未配置（合成请求未指定音色时服务端回退
   * 内置 stella）。只在渠道具备 tts 能力时有意义。
   */
  speechVoice?: ProviderSpeechVoice | null
  /** 当前用户在该能力下的默认渠道标记 */
  isDefault: boolean
  /** enabled 启用、disabled 停用（停用的渠道不参与解析） */
  status: ProviderStatus
  createdAt: string
  updatedAt: string
}

export interface ProviderInput {
  name: string
  type: ProviderType
  baseUrl: string
  /** 密钥只在新建必填；编辑时留空表示不改 */
  apiKey?: string
  capabilities: ProviderCapability[]
  models: ProviderModel[]
  /** 渠道语音合成的默认音色；不设置则不下发（服务端缺省 null），须具备 tts 能力 */
  speechVoice?: ProviderSpeechVoice
}

export interface ProviderPatch {
  name?: string
  type?: ProviderType
  baseUrl?: string
  /** 提供时替换密钥，缺省保持不变 */
  apiKey?: string
  capabilities?: ProviderCapability[]
  models?: ProviderModel[]
  /** 提供时更新默认音色（null = 清除）；缺省不改。须具备 tts 能力，否则 422/11211 */
  speechVoice?: ProviderSpeechVoice | null
  /** enabled / disabled 启停渠道 */
  status?: ProviderStatus
  /** true 时设为本人该能力下的默认渠道 */
  isDefault?: boolean
}

export interface ProviderTestInput {
  capability: ProviderCapability
  /** 须在该渠道的模型列表中；省略时取第一个具备该能力的模型 */
  modelId?: string
}

export interface ProviderTestResult {
  success: boolean
  capability: ProviderCapability
  modelId: string
  durationMs: number
  errorMessage: string | null
  testedAt: string
}

function mapModel(dto: ProviderModelDto): ProviderModel {
  return {
    modelId: dto.model_id,
    displayName: dto.display_name,
    capabilities: [...dto.capabilities],
  }
}

/** 渠道 DTO → 视图模型 */
export function mapProvider(dto: ProviderDto): Provider {
  return {
    id: dto.id,
    name: dto.name,
    type: dto.type,
    baseUrl: dto.base_url,
    apiKeyMasked: dto.api_key_masked,
    capabilities: [...dto.capabilities],
    models: (dto.models ?? []).map(mapModel),
    speechVoice: dto.speech_voice ?? null,
    isDefault: dto.is_default,
    status: dto.status,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

function modelsToDto(models: ProviderModel[]): ProviderModelDto[] {
  return models.map((m) => ({
    model_id: m.modelId,
    display_name: m.displayName,
    capabilities: [...m.capabilities],
  }))
}

export async function apiListProviders(query: PageQuery = {}): Promise<Paged<Provider>> {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{
    list: ProviderDto[]
    total: number
    page: number
    page_size: number
  }>(`/providers${qs ? `?${qs}` : ''}`)
  return {
    list: data.list.map(mapProvider),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiCreateProvider(input: ProviderInput): Promise<Provider> {
  const data = await apiPost<ProviderDto>('/providers', {
    name: input.name,
    type: input.type,
    base_url: input.baseUrl,
    api_key: input.apiKey,
    capabilities: [...input.capabilities],
    models: modelsToDto(input.models),
    // 不设置则不下发：服务端缺省 null（请求里出现空串会被 422 拒绝）
    ...(input.speechVoice ? { speech_voice: input.speechVoice } : {}),
  })
  return mapProvider(data)
}

export async function apiUpdateProvider(id: string, patch: ProviderPatch): Promise<Provider> {
  const body: Record<string, unknown> = {}
  if (patch.name !== undefined) body.name = patch.name
  if (patch.type !== undefined) body.type = patch.type
  if (patch.baseUrl !== undefined) body.base_url = patch.baseUrl
  if (patch.apiKey) body.api_key = patch.apiKey
  if (patch.capabilities !== undefined) body.capabilities = [...patch.capabilities]
  if (patch.models !== undefined) body.models = modelsToDto(patch.models)
  // 显式 null = 清除默认音色；缺省 = 不改
  if (patch.speechVoice !== undefined) body.speech_voice = patch.speechVoice
  if (patch.status !== undefined) body.status = patch.status
  if (patch.isDefault !== undefined) body.is_default = patch.isDefault
  const data = await apiPatch<ProviderDto>(`/providers/${id}`, body)
  return mapProvider(data)
}

/** 删除渠道；仍被智能体引用时后端返回 409 */
export async function apiDeleteProvider(id: string): Promise<void> {
  await apiDelete(`/providers/${id}`)
}

/** 连通性测试：上游失败不影响 HTTP 状态，结果看 success 与 error_message */
export async function apiTestProvider(
  id: string,
  input: ProviderTestInput,
): Promise<ProviderTestResult> {
  const data = await apiPost<ProviderTestResultDto>(`/providers/${id}/test`, {
    capability: input.capability,
    ...(input.modelId ? { model_id: input.modelId } : {}),
  })
  return {
    success: data.success,
    capability: data.capability,
    modelId: data.model_id,
    durationMs: data.duration_ms,
    errorMessage: data.error_message ?? null,
    testedAt: data.tested_at,
  }
}
