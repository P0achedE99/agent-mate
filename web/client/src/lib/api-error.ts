/**
 * API 错误 → 用户可读文案（各视图共用，替换各页自己的一份 errorMessage）。
 * ApiError 自带后端给出的说明；其余异常（网络层、编程错误）用调用方给的兜底文案。
 */
import { ApiError } from '@/api/client'

export function apiErrorMessage(e: unknown, fallback: string): string {
  return e instanceof ApiError ? e.message : fallback
}
