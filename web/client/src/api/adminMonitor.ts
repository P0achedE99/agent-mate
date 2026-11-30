/**
 * 管理员运行监控接口（GET /admin/monitor）。
 *
 * 返回一次全量快照：服务健康、Worker 心跳、队列积压、进行中的对话生成、
 * 最近失败五个分区互相独立，分区级失败体现在各自的 status 与 error 字段。
 * 快照是纯展示数据：字段保持契约原样（snake_case）透传给页面，不做映射——
 * 页面只读不写，后端已保证 error/message 不含连接地址与口令。
 * 仅 admin 角色可用；其他人得到 403/11111「需要管理员权限」。
 */
import { apiGet } from './client'
import type { components } from './schema'

export type AdminMonitorSnapshot = components['schemas']['AdminMonitorSnapshot']
export type AdminMonitorServices = components['schemas']['AdminMonitorServices']
export type AdminMonitorService = components['schemas']['AdminMonitorService']
export type AdminMonitorWorker = components['schemas']['AdminMonitorWorker']
export type AdminMonitorWorkerInstance = components['schemas']['AdminMonitorWorkerInstance']
export type AdminMonitorQueues = components['schemas']['AdminMonitorQueues']
export type AdminMonitorQueue = components['schemas']['AdminMonitorQueue']
export type AdminMonitorGenerations = components['schemas']['AdminMonitorGenerations']
export type AdminMonitorFailures = components['schemas']['AdminMonitorFailures']
export type AdminMonitorFailure = components['schemas']['AdminMonitorFailure']

/** 拉取一次运行监控快照（data 已由客户端统一解包） */
export async function apiGetAdminMonitor(): Promise<AdminMonitorSnapshot> {
  return apiGet<AdminMonitorSnapshot>('/admin/monitor')
}
