import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

/* 模拟令牌：导出请求必须带当前访问令牌 */
vi.mock('@/api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/client')>()
  return {
    ...actual,
    getAccessToken: () => 'test-access-token',
    apiUrl: (path: string) => `http://test.local/api/v1${path}`,
  }
})

import { apiClearConversations, apiExportAccountData } from '@/api/account'
import { saveTokens } from '@/api/client'

const fetchMock = vi.fn()
const realFetch = globalThis.fetch

beforeEach(() => {
  fetchMock.mockReset()
  saveTokens({ accessToken: 'test-access-token' })
  globalThis.fetch = fetchMock as unknown as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
})

describe('账号与数据 API', () => {
  it('导出：POST 当前密码、带访问令牌，按 Content-Disposition 命名并触发下载', async () => {
    const blob = new Blob(['{}'], { type: 'application/json' })
    const calls: { a: HTMLAnchorElement; name: string | null }[] = []
    const click = HTMLAnchorElement.prototype.click
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      calls.push({ a: this, name: this.download })
    }
    const revoke = URL.revokeObjectURL
    URL.revokeObjectURL = () => {}
    const create = URL.createObjectURL
    URL.createObjectURL = () => 'blob:mock'
    try {
      fetchMock.mockResolvedValue(
        new Response(blob, {
          status: 200,
          headers: {
            'Content-Type': 'application/json',
            'Content-Disposition': 'attachment; filename="agentmate-export-2026-11-29.json"',
          },
        }),
      )
      await apiExportAccountData({ password: 'pw' })
      expect(fetchMock).toHaveBeenCalledTimes(1)
      const [url, init] = fetchMock.mock.calls[0]
      expect(String(url)).toContain('/api/v1/account/export')
      expect(init.method).toBe('POST')
      expect(init.headers.Authorization).toBe('Bearer test-access-token') // 统一封装注入
      expect(init.headers['X-Request-Id']).toBeTruthy() // 统一封装的追踪头
      expect(init.body).toBe(JSON.stringify({ password: 'pw' }))
      expect(calls).toHaveLength(1)
      expect(calls[0].name).toBe('agentmate-export-2026-11-29.json')
    } finally {
      HTMLAnchorElement.prototype.click = click
      URL.revokeObjectURL = revoke
      URL.createObjectURL = create
    }
  })

  it('导出失败：带出统一响应壳里的中文说明（密码不正确）', async () => {
    fetchMock.mockResolvedValue(
      new Response(JSON.stringify({ code: 15200, message: '密码不正确', data: null }), {
        status: 400,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    await expect(apiExportAccountData({ password: 'bad' })).rejects.toThrow('密码不正确')
  })

  it('清空对话：POST 到 clear-conversations 并返回删除数', async () => {
    // apiPost 走同一 fetch（上面已 stub），返回统一壳 data
    fetchMock.mockResolvedValue(
      new Response(
        JSON.stringify({ code: 0, message: 'ok', data: { deleted_conversations: 3 } }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    )
    const result = await apiClearConversations({ password: 'pw' })
    expect(result.deleted_conversations).toBe(3)
    expect(String(fetchMock.mock.calls[0][0])).toContain('/api/v1/account/clear-conversations')
  })
})
