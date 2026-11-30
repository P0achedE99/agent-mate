/**
 * 管理员用户管理（邀请制，网页部分）。
 *
 * 契约扩展：等 openapi.yaml 收录后改用生成类型（现阶段手写形状）。
 * 全部接口仅 admin 角色可用；其他人得到 403 / 业务码 11111「需要管理员权限」。
 */
import { apiGet, apiPatch, apiPost } from './client'

export type AdminRole = 'user' | 'admin'
export type AdminStatus = 'active' | 'disabled'

export interface AdminUser {
  id: string
  email: string
  nickname: string
  role: AdminRole
  status: AdminStatus
  mustChangePassword: boolean
  createdAt: string
  lastLoginAt: string | null
}

interface AdminUserDto {
  id: string
  email: string
  nickname: string
  role: AdminRole
  status: AdminStatus
  must_change_password?: boolean
  created_at: string
  last_login_at?: string | null
}

export interface AdminUserListQuery {
  page?: number
  pageSize?: number
  search?: string
  role?: AdminRole
  status?: AdminStatus
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

function mapAdminUser(dto: AdminUserDto): AdminUser {
  return {
    id: dto.id,
    email: dto.email,
    nickname: dto.nickname,
    role: dto.role,
    status: dto.status,
    mustChangePassword: dto.must_change_password ?? false,
    createdAt: dto.created_at,
    lastLoginAt: dto.last_login_at ?? null,
  }
}

/** 用户列表（分页 + 搜索 + 角色/状态过滤） */
export async function apiListAdminUsers(query: AdminUserListQuery = {}): Promise<Paged<AdminUser>> {
  const params = new URLSearchParams()
  if (query.page !== undefined) params.set('page', String(query.page))
  if (query.pageSize !== undefined) params.set('page_size', String(query.pageSize))
  if (query.search) params.set('search', query.search)
  if (query.role) params.set('role', query.role)
  if (query.status) params.set('status', query.status)
  const qs = params.toString()
  const data = await apiGet<{
    list: AdminUserDto[]
    total: number
    page: number
    page_size: number
  }>(`/admin/users${qs ? `?${qs}` : ''}`)
  return {
    list: data.list.map(mapAdminUser),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

export interface CreateAdminUserInput {
  email: string
  nickname?: string
  role?: AdminRole
}

export interface CreatedAdminUser {
  user: AdminUser
  /** 系统生成的随机初始密码：只显示这一次 */
  initialPassword: string
}

/** 新建用户；邮箱已存在返回 409 */
export async function apiCreateAdminUser(input: CreateAdminUserInput): Promise<CreatedAdminUser> {
  const body: Record<string, unknown> = { email: input.email }
  if (input.nickname !== undefined) body.nickname = input.nickname
  if (input.role !== undefined) body.role = input.role
  const data = await apiPost<{ user: AdminUserDto; initial_password: string }>('/admin/users', body)
  return { user: mapAdminUser(data.user), initialPassword: data.initial_password }
}

/** 重置密码：生成新的初始密码，该用户所有设备被下线 */
export async function apiResetAdminUserPassword(
  userId: string,
): Promise<{ initialPassword: string }> {
  const data = await apiPost<{ initial_password: string }>(`/admin/users/${userId}/password/reset`)
  return { initialPassword: data.initial_password }
}

export interface UpdateAdminUserInput {
  nickname?: string
  role?: AdminRole
  status?: AdminStatus
}

/** 修改昵称/角色/状态；不能修改自己的角色或状态（422）；停用会下线该用户所有设备 */
export async function apiUpdateAdminUser(
  userId: string,
  patch: UpdateAdminUserInput,
): Promise<AdminUser> {
  const body: Record<string, unknown> = {}
  if (patch.nickname !== undefined) body.nickname = patch.nickname
  if (patch.role !== undefined) body.role = patch.role
  if (patch.status !== undefined) body.status = patch.status
  const data = await apiPatch<AdminUserDto>(`/admin/users/${userId}`, body)
  return mapAdminUser(data)
}
