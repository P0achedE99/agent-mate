/**
 * 认证与设备接口（契约见 server/api/openapi.yaml 的 auth 组）。
 *
 * 登录成功返回访问令牌与用户。网页端（platform=web）的刷新令牌由服务端
 * 经 HttpOnly Cookie（am_refresh）下发与轮换，不进响应体、前端不落盘；
 * 访问令牌的内存存取由调用方（auth store）经 client 的 saveTokens 完成。
 */
import { apiDelete, apiGet, apiPost, apiPut } from './client'
import type { components } from './schema'

type UserDto = components['schemas']['User']
type DeviceDto = components['schemas']['Device']
type TokenPairDto = components['schemas']['TokenPair']

/** 用户信息（驼峰视图模型） */
export interface UserProfile {
  id: string
  email: string
  nickname: string
  avatarFileId: string | null
  role: 'user' | 'admin'
  status: 'active' | 'disabled'
  /** 邀请制：首次登录必须先设置新密码（契约收录前手写，等生成类型） */
  mustChangePassword: boolean
  createdAt: string
}

/** 登录设备 */
export interface DeviceInfo {
  id: string
  deviceName: string
  platform: 'web' | 'android'
  isCurrent: boolean
  lastActiveAt: string | null
  expiresAt: string
  createdAt: string
}

export interface LoginInput {
  email: string
  password: string
  /** 浏览器与系统描述，如「Chrome 130 · Windows」 */
  deviceName: string
  /** Web 端固定为 web */
  platform: 'web'
}

export interface AuthSession {
  user: UserProfile
  token: {
    accessToken: string
  }
}

export interface PageQuery {
  page?: number
  pageSize?: number
}

export interface Paged<T> {
  list: T[]
  total: number
  page: number
  pageSize: number
}

export function mapUser(dto: UserDto): UserProfile {
  return {
    id: dto.id,
    email: dto.email,
    nickname: dto.nickname,
    avatarFileId: dto.avatar_file_id ?? null,
    role: dto.role,
    status: dto.status,
    mustChangePassword: dto.must_change_password ?? false,
    createdAt: dto.created_at,
  }
}

function mapDevice(dto: DeviceDto): DeviceInfo {
  return {
    id: dto.id,
    deviceName: dto.device_name,
    platform: dto.platform,
    isCurrent: dto.is_current,
    lastActiveAt: dto.last_active_at ?? null,
    expiresAt: dto.expires_at,
    createdAt: dto.created_at,
  }
}

export function mapTokenPair(dto: TokenPairDto): AuthSession['token'] {
  // 网页端登录响应的 refresh_token 恒为 null（刷新令牌走 HttpOnly Cookie）
  return { accessToken: dto.access_token }
}

export async function apiLogin(input: LoginInput): Promise<AuthSession> {
  // 登录本身遇到 401 是"密码错误"，不能触发续期重放
  const data = await apiPost<{ token: TokenPairDto; user: UserDto }>(
    '/auth/login',
    {
      email: input.email,
      password: input.password,
      device_name: input.deviceName,
      platform: input.platform,
    },
    { skipAuthRefresh: true },
  )
  return { user: mapUser(data.user), token: mapTokenPair(data.token) }
}

/** 登出并吊销刷新令牌；allDevices 为 true 时吊销全部设备 */
export async function apiLogout(allDevices = false): Promise<void> {
  await apiPost('/auth/logout', allDevices ? { all_devices: true } : undefined)
}

export async function apiListDevices(query: PageQuery = {}): Promise<Paged<DeviceInfo>> {
  const params = new URLSearchParams()
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('page_size', String(query.pageSize))
  const qs = params.toString()
  const data = await apiGet<{ list: DeviceDto[]; total: number; page: number; page_size: number }>(
    `/auth/devices${qs ? `?${qs}` : ''}`,
  )
  return {
    list: data.list.map(mapDevice),
    total: data.total,
    page: data.page,
    pageSize: data.page_size,
  }
}

/** 把某个设备强制下线（吊销其刷新令牌）；不能对当前设备调用 */
export async function apiRevokeDevice(deviceId: string): Promise<void> {
  await apiDelete(`/auth/devices/${deviceId}`)
}

// ---- 个人偏好（对话偏好：回复语气等，键可扩展） ----

type UserPreferencesDto = components['schemas']['UserPreferences']
export type ReplyTone = components['schemas']['ReplyTone']

/** 个人偏好（驼峰视图模型；后续新增偏好键在两边同步扩） */
export interface UserPreferences {
  /** 回复语气：auto 自适应（默认）/ warm / professional / concise / playful / gentle / custom */
  tone: ReplyTone
  /** tone 为 custom 时的自定义语气描述；其余语气恒为空串 */
  toneCustom: string
  /** 调试模式：打开后助手消息的生成过程落库为运行轨迹，可在消息下方查看 */
  debugMode: boolean
}

export function mapPreferences(dto: UserPreferencesDto): UserPreferences {
  return {
    // 契约：tone 未设置过时按默认值 auto 返回；防御性兜底同口径
    tone: dto.tone ?? 'auto',
    toneCustom: dto.tone_custom ?? '',
    // 契约：debug_mode 缺省即 false（旧响应 / 未设置过都按关闭处理）
    debugMode: dto.debug_mode ?? false,
  }
}

export async function apiGetPreferences(): Promise<UserPreferences> {
  const data = await apiGet<UserPreferencesDto>('/auth/preferences')
  return mapPreferences(data)
}

/**
 * 整体设置偏好；服务端会把非 custom 语气的 tone_custom 归一为空串。
 * 契约是整体提交：请求体必须带全部键（tone、tone_custom、debug_mode），
 * 缺省的键会被服务端重置为默认值（debug_mode 缺省即 false）。
 */
export async function apiUpdatePreferences(preferences: UserPreferences): Promise<UserPreferences> {
  const data = await apiPut<UserPreferencesDto>('/auth/preferences', {
    tone: preferences.tone,
    tone_custom: preferences.toneCustom,
    debug_mode: preferences.debugMode,
  })
  return mapPreferences(data)
}
