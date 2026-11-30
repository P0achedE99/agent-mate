/**
 * 当前用户与资料接口（users 组）。
 */
import { apiGet, apiPatch, apiPut } from './client'
import type { components } from './schema'
import { mapUser, type UserProfile } from './auth'

type UserDto = components['schemas']['User']

export interface UpdateProfileInput {
  /** 新昵称（1 到 32 字符） */
  nickname?: string
  /** 头像文件 ID（avatar 用途上传后获得）；null 表示清除头像 */
  avatarFileId?: string | null
}

/** 获取当前登录用户 */
export async function apiGetCurrentUser(): Promise<UserProfile> {
  const data = await apiGet<UserDto>('/users/me')
  return mapUser(data)
}

/** 修改昵称或头像；至少提供一项 */
export async function apiUpdateProfile(input: UpdateProfileInput): Promise<UserProfile> {
  const body: Record<string, unknown> = {}
  if (input.nickname !== undefined) body.nickname = input.nickname
  if (input.avatarFileId !== undefined) body.avatar_file_id = input.avatarFileId
  const data = await apiPatch<UserDto>('/users/me', body)
  return mapUser(data)
}

/** 修改密码；成功后其他设备的刷新令牌被吊销 */
export async function apiChangePassword(oldPassword: string, newPassword: string): Promise<void> {
  await apiPut('/users/me/password', {
    current_password: oldPassword,
    new_password: newPassword,
  })
}
