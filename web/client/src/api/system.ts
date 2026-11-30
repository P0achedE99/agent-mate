/**
 * 系统设置（管理员读写）与公开的系统级接口。
 *
 * PUT 语义：请求体里的键按请求体重写（login_notice 超长返回 422/15300）；
 * 存储里未定义的键原样保留，客户端对未知键按忽略口径解析。
 */
import { apiGet, apiPut } from './client'
import type { components } from './schema'

export interface SystemSettings {
  /** 登录页公告文本（空串表示没有公告；不超过 500 字） */
  loginNotice: string
}

/** 契约里的 SystemSettings 没有标 required：后端漏键时字段可能缺省 */
type SystemSettingsDto = components['schemas']['SystemSettings']

/** 布尔键缺失时按契约默认值兜底——直接透传 undefined 会显示成「关闭」，
 * 再保存就把关掉的键真写没了 */
function mapSettings(dto: SystemSettingsDto): SystemSettings {
  return {
    loginNotice: dto.login_notice ?? '',
  }
}

export async function apiGetAdminSettings(): Promise<SystemSettings> {
  const data = await apiGet<SystemSettingsDto>('/admin/settings')
  return mapSettings(data)
}

export async function apiUpdateAdminSettings(settings: SystemSettings): Promise<SystemSettings> {
  const data = await apiPut<SystemSettingsDto>('/admin/settings', {
    login_notice: settings.loginNotice,
  })
  return mapSettings(data)
}

/** 登录页公告：公开接口，不需要登录，也不携带登录令牌 */
export async function apiGetSystemNotice(): Promise<string> {
  const data = await apiGet<{ login_notice: string }>('/system/notice', { anonymous: true })
  return data.login_notice
}
