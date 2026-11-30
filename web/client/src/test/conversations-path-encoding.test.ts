import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { installFetchStub, type FetchStub } from './helpers'

import { apiConfirmToolCall, apiGetConversation } from '@/api/conversations'

/**
 * 路径参数编码：ID 里出现 / ? # 等保留字符时必须做 encodeURIComponent，
 * 否则路径被截断，请求打到错误的端点上。
 */

describe('会话接口路径参数编码', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  it('apiConfirmToolCall 对 conversationId 与 callId 做百分号编码', async () => {
    stub.on('POST', '/conversations/c%2F1/tool-calls/call%2F9%3Fx/confirm', () =>
      new Response(null, { status: 204 }),
    )
    await apiConfirmToolCall('c/1', 'call/9?x', true)

    expect(stub.calls).toHaveLength(1)
    expect(stub.calls[0]!.url).toBe('/api/v1/conversations/c%2F1/tool-calls/call%2F9%3Fx/confirm')
    expect(stub.calls[0]!.body).toEqual({ approve: true })
  })

  it('apiGetConversation 的会话 ID 同样编码', async () => {
    const convDto = {
      id: 'c#1',
      agent_id: 'agent-1',
      agent: { id: 'agent-1', name: '助手', avatar_file_id: null, avatar_url: null },
      title: '会话',
      pinned: false,
      archived: false,
      variables: {},
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    }
    stub.on('GET', '/conversations/c%231', () => convDto)
    const conversation = await apiGetConversation('c#1')

    expect(stub.calls[0]!.url).toBe('/api/v1/conversations/c%231')
    expect(conversation.id).toBe('c#1')
  })
})
