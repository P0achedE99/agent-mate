/**
 * 技能包接口（skill 组）。
 *
 * 技能包是用户用 Markdown 写成的一份说明，挂到自建智能体上：对话问题命中
 * 触发词时本轮直接注入正文，否则模型经隐式工具 skill_read 按名称读取。
 * 创建时 description / triggers 省略时由服务端用对话模型生成一次，失败回退
 * 并标 metadata_generated=false（客户端据此提示用户补全）。每用户最多 200
 * 个（422/15101）；单智能体挂载上限 20 个（422/15102）；挂载已停用的技能包
 * 按 422/15103 拒绝。资源与智能体归属对不上用通用 404。
 */
import { apiDelete, apiGet, apiPost, apiPut } from './client'
import type { components } from './schema'
import type { Paged } from './auth'

type SkillDto = components['schemas']['Skill']

export interface SkillItem {
  id: string
  /** 名称 1-60 字；对话运行时按它读取正文 */
  name: string
  /** 一句话描述 ≤200 字；进入对话索引行 */
  description: string
  /** Markdown 正文，1-20000 字 */
  content: string
  /** 触发词数组（最多 20 个、每个 ≤30 字） */
  triggers: string[]
  enabled: boolean
  /** false 表示创建时元数据走了回退，建议用户补全 */
  metadataGenerated: boolean
  createdAt: string
  updatedAt: string
}

export interface SkillListQuery {
  /** 按名称与描述模糊匹配（后端上限 100 字） */
  q?: string
  page?: number
  pageSize?: number
}

export interface SkillCreateInput {
  name: string
  content: string
  description?: string
  triggers?: string[]
}

/** 修改入参（整份更新）：name/content 必填，其余省略保持原值 */
export interface SkillUpdateInput {
  name: string
  content: string
  description?: string
  triggers?: string[]
  enabled?: boolean
}

/** 智能体的挂载清单（整体替换语义；顺序即挂载顺序） */
export interface AgentSkillMount {
  skillIds: string[]
}

function mapSkill(dto: SkillDto): SkillItem {
  return {
    id: dto.id,
    name: dto.name,
    description: dto.description,
    content: dto.content,
    triggers: [...(dto.triggers ?? [])],
    enabled: dto.enabled,
    metadataGenerated: dto.metadata_generated,
    createdAt: dto.created_at,
    updatedAt: dto.updated_at,
  }
}

function buildSkillListQuery(query: SkillListQuery): string {
  const params = new URLSearchParams()
  if (query.q) params.set('q', query.q.slice(0, 100))
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

export async function apiListSkills(query: SkillListQuery = {}): Promise<Paged<SkillItem>> {
  const data = await apiGet<{
    list: SkillDto[]
    total: number
    page: number
    page_size: number
  }>(`/skills${buildSkillListQuery(query)}`)
  return {
    list: data.list.map(mapSkill),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export async function apiGetSkill(skillId: string): Promise<SkillItem> {
  return mapSkill(await apiGet<SkillDto>(`/skills/${skillId}`))
}

export async function apiCreateSkill(input: SkillCreateInput): Promise<SkillItem> {
  const dto = await apiPost<SkillDto>('/skills', {
    name: input.name,
    content: input.content,
    ...(input.description !== undefined ? { description: input.description } : {}),
    ...(input.triggers !== undefined ? { triggers: input.triggers } : {}),
  })
  return mapSkill(dto)
}

export async function apiUpdateSkill(skillId: string, input: SkillUpdateInput): Promise<SkillItem> {
  const dto = await apiPut<SkillDto>(`/skills/${skillId}`, {
    name: input.name,
    content: input.content,
    ...(input.description !== undefined ? { description: input.description } : {}),
    ...(input.triggers !== undefined ? { triggers: input.triggers } : {}),
    ...(input.enabled !== undefined ? { enabled: input.enabled } : {}),
  })
  return mapSkill(dto)
}

export async function apiDeleteSkill(skillId: string): Promise<void> {
  await apiDelete(`/skills/${skillId}`)
}

/** 查看智能体当前挂载的技能包 ID 清单（按挂载顺序） */
export async function apiGetAgentSkills(agentId: string): Promise<string[]> {
  const data = await apiGet<{ skill_ids: string[] }>(`/agents/${agentId}/skills`)
  return [...(data.skill_ids ?? [])]
}

/** 整体替换智能体的挂载清单，返回替换后的清单（按挂载顺序） */
export async function apiPutAgentSkills(agentId: string, skillIds: string[]): Promise<string[]> {
  const data = await apiPut<{ skill_ids: string[] }>(`/agents/${agentId}/skills`, {
    skill_ids: skillIds,
  })
  return [...(data.skill_ids ?? [])]
}

/** 单个智能体的挂载上限（与后端一致） */
export const SKILL_MOUNT_MAX = 20
/** 每个技能包的触发词个数上限（与后端一致） */
export const SKILL_TRIGGER_MAX_COUNT = 20
/** 单个触发词的字数上限（与后端一致） */
export const SKILL_TRIGGER_MAX_LENGTH = 30
