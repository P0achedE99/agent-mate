import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  apiGetPreferences,
  apiListDevices,
  apiLogin,
  apiLogout,
  apiRevokeDevice,
  apiUpdatePreferences,
} from '@/api/auth'
import { apiGetMessageTrace } from '@/api/trace'
import { ApiError } from '@/api/client'
import { apiChangePassword, apiGetCurrentUser, apiUpdateProfile } from '@/api/users'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'

const USER = {
  id: 'u-1',
  email: 'user@example.com',
  nickname: '小明',
  avatar_file_id: null,
  role: 'user' as const,
  status: 'active' as const,
  created_at: '2026-01-01T00:00:00Z',
}

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1' })
})

afterEach(() => {
  stub.restore()
})

describe('认证接口与契约对照', () => {
  it('登录：POST /auth/login，请求体 snake_case；web 登录响应体无刷新令牌', async () => {
    stub.on('POST', '/auth/login', () =>
      envelope({
        token: {
          access_token: 'a',
          refresh_token: null,
          token_type: 'Bearer',
          access_token_expires_in: 7200,
          refresh_token_expires_in: 2592000,
        },
        user: USER,
      }),
    )
    const session = await apiLogin({
      email: 'user@example.com',
      password: 'password-8',
      deviceName: 'Chrome 130 · Windows',
      platform: 'web',
    })
    // 网页端刷新令牌经 HttpOnly Cookie 下发，映射结果只有访问令牌
    expect(session.token).toEqual({ accessToken: 'a' })
    expect(session.user.nickname).toBe('小明')
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/auth/login', method: 'POST' })
    expect(stub.calls[0].body).toEqual({
      email: 'user@example.com',
      password: 'password-8',
      device_name: 'Chrome 130 · Windows',
      platform: 'web',
    })
  })

  // 注册接口已随邀请码体系移除（账号一律由管理员创建），不再有注册用例。

  it('登出：POST /auth/logout，可带 all_devices', async () => {
    stub.on('POST', '/auth/logout', () => envelope(null))
    await apiLogout()
    expect(stub.calls[0].body).toBeUndefined()

    await apiLogout(true)
    expect(stub.calls[1].body).toEqual({ all_devices: true })
  })

  it('设备列表与下线', async () => {
    stub.on('GET', '/auth/devices', () =>
      envelope({
        list: [
          {
            id: 'd-1',
            device_name: 'Chrome 130 · Windows',
            platform: 'web',
            is_current: true,
            last_active_at: '2026-01-01T00:00:00Z',
            expires_at: '2026-01-31T00:00:00Z',
            created_at: '2026-01-01T00:00:00Z',
          },
        ],
        total: 1,
        page: 1,
        page_size: 100,
      }),
    )
    const page = await apiListDevices({ page: 1, pageSize: 100 })
    expect(stub.calls[0].url).toBe('/api/v1/auth/devices?page=1&page_size=100')
    expect(page.list[0]).toEqual({
      id: 'd-1',
      deviceName: 'Chrome 130 · Windows',
      platform: 'web',
      isCurrent: true,
      lastActiveAt: '2026-01-01T00:00:00Z',
      expiresAt: '2026-01-31T00:00:00Z',
      createdAt: '2026-01-01T00:00:00Z',
    })

    stub.on('DELETE', '/auth/devices/d-2', () => envelope(null))
    await apiRevokeDevice('d-2')
    expect(stub.calls[1]).toMatchObject({ url: '/api/v1/auth/devices/d-2', method: 'DELETE' })
  })
})

describe('用户接口与契约对照', () => {
  it('当前用户：GET /users/me', async () => {
    stub.on('GET', '/users/me', () => envelope(USER))
    const me = await apiGetCurrentUser()
    expect(me.email).toBe('user@example.com')
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/users/me', method: 'GET' })
  })

  it('修改资料：PATCH /users/me，头像传 avatar_file_id，null 表示清除', async () => {
    stub.on('PATCH', '/users/me', () => envelope({ ...USER, nickname: '新名字' }))
    await apiUpdateProfile({ nickname: '新名字' })
    expect(stub.calls[0].body).toEqual({ nickname: '新名字' })

    await apiUpdateProfile({ avatarFileId: null })
    expect(stub.calls[1].body).toEqual({ avatar_file_id: null })
  })

  it('修改密码：PUT /users/me/password，current_password/new_password', async () => {
    stub.on('PUT', '/users/me/password', () => envelope(null))
    await apiChangePassword('old-pass-1', 'new-pass-2')
    expect(stub.calls[0]).toMatchObject({
      url: '/api/v1/users/me/password',
      method: 'PUT',
      body: { current_password: 'old-pass-1', new_password: 'new-pass-2' },
    })
  })

  it('后端错误透传为 ApiError（保留 message；契约 400/11107）', async () => {
    stub.on('PUT', '/users/me/password', () =>
      jsonResponse(errorEnvelope(11107, '当前密码不正确'), 400),
    )
    await expect(apiChangePassword('bad', 'new-pass-2')).rejects.toThrow('当前密码不正确')
  })
})

describe('个人偏好接口与契约对照', () => {
  it('读取偏好：GET /auth/preferences，缺省 tone 兜底 auto', async () => {
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'warm', tone_custom: '像老朋友一样聊天' }),
    )
    const prefs = await apiGetPreferences()
    expect(prefs).toEqual({
      tone: 'warm',
      toneCustom: '像老朋友一样聊天',
      debugMode: false,
    })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/auth/preferences', method: 'GET' })

    // 服务端不返回 tone 时的防御性兜底与契约缺省 auto 同口径
    stub.on('GET', '/auth/preferences', () => envelope({}))
    const fallback = await apiGetPreferences()
    expect(fallback).toEqual({ tone: 'auto', toneCustom: '', debugMode: false })
  })

  it('读取偏好：debug_mode 布尔回传，缺省（未设置过）映射为 false', async () => {
    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: true }),
    )
    const opened = await apiGetPreferences()
    expect(opened.debugMode).toBe(true)

    stub.on('GET', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: false }),
    )
    const closed = await apiGetPreferences()
    expect(closed.debugMode).toBe(false)
  })

  it('修改偏好：PUT /auth/preferences，请求体 snake_case，返回归一后的值', async () => {
    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'auto', tone_custom: '', debug_mode: false }),
    )
    const saved = await apiUpdatePreferences({ tone: 'auto', toneCustom: '', debugMode: false })
    expect(stub.calls[0]).toMatchObject({
      url: '/api/v1/auth/preferences',
      method: 'PUT',
      // 整体提交契约：请求体必须带全部键，缺省的键会被服务端重置为默认值
      body: { tone: 'auto', tone_custom: '', debug_mode: false },
    })
    // 非 custom 语气：服务端把 tone_custom 归一为空串并回填
    expect(saved).toEqual({ tone: 'auto', toneCustom: '', debugMode: false })

    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'custom', tone_custom: '耐心的向导', debug_mode: false }),
    )
    const custom = await apiUpdatePreferences({
      tone: 'custom',
      toneCustom: '耐心的向导',
      debugMode: false,
    })
    expect(custom).toEqual({ tone: 'custom', toneCustom: '耐心的向导', debugMode: false })
  })

  it('修改偏好：debug_mode 原样提交，不落默认值', async () => {
    stub.on('PUT', '/auth/preferences', () =>
      envelope({ tone: 'warm', tone_custom: '', debug_mode: true }),
    )
    const saved = await apiUpdatePreferences({ tone: 'warm', toneCustom: '', debugMode: true })
    expect(stub.calls[0]).toMatchObject({
      method: 'PUT',
      body: { tone: 'warm', tone_custom: '', debug_mode: true },
    })
    expect(saved.debugMode).toBe(true)
  })

  it('custom 而描述为空被 422 拒绝：透传后端说明', async () => {
    stub.on('PUT', '/auth/preferences', () =>
      jsonResponse(errorEnvelope(11100, 'tone 为 custom 时必须提供 tone_custom 描述'), 422),
    )
    await expect(
      apiUpdatePreferences({ tone: 'custom', toneCustom: '   ', debugMode: false }),
    ).rejects.toThrow('tone 为 custom 时必须提供 tone_custom 描述')
  })
})

describe('运行轨迹接口与契约对照', () => {
  it('读取轨迹：请求正确的 URL 并解包 data 成驼峰模型', async () => {
    stub.on('GET', `/conversations/c-1/messages/m-1/trace`, () =>
      envelope({
        message_id: 'm-1',
        conversation_id: 'c-1',
        created_at: '2026-11-29T11:43:05+08:00',
        trace: {
          context: {
            system_prompt_segments: [{ name: '智能体人设', chars: 273 }],
            memories: [{ id: 'mem-1', type: 'profile', preview: '喜欢简洁的回复' }],
            knowledge_chunks: [
              {
                knowledge_base_id: 'kb-1',
                document_id: 'doc-1',
                chunk_id: 'chunk-1',
                score: 0.83,
                preview: '公司报销制度……',
              },
            ],
            skills: [{ id: null, name: '日报模板' }],
            history: {
              replayed_messages: 6,
              estimated_tokens: 800,
              trimmed_messages: 2,
              summary_used: true,
            },
            system_prompt: '你是助手……',
            events: [{ name: 'context_trimmed', detail: '上下文超出预算，裁掉 2 条历史消息' }],
          },
          rounds: [
            {
              round: 1,
              model: 'deepseek-chat',
              input_tokens: 2000,
              output_tokens: 30,
              cost: null,
              duration_ms: 1200,
              finish_reason: 'tool_calls',
              tool_calls: [
                {
                  call_id: 'call-1',
                  tool_name: 'get_current_time',
                  arguments: { timezone: 'Asia/Shanghai' },
                  success: true,
                  skipped: false,
                  result: '当前时间：2026-11-29T11:43:00+08:00',
                  result_truncated: false,
                  duration_ms: 15,
                },
              ],
            },
            {
              round: 2,
              model: 'deepseek-chat',
              input_tokens: 3559,
              output_tokens: 69,
              cost: null,
              duration_ms: 800,
              finish_reason: 'stop',
              tool_calls: [],
            },
          ],
          totals: {
            rounds: 2,
            max_rounds: 8,
            input_tokens: 5559,
            output_tokens: 99,
            cost: null,
            duration_ms: 4017,
            final_status: 'completed',
            error: null,
          },
        },
      }),
    )
    const trace = await apiGetMessageTrace('c-1', 'm-1')
    expect(stub.calls[0]).toMatchObject({
      url: '/api/v1/conversations/c-1/messages/m-1/trace',
      method: 'GET',
    })
    expect(trace.messageId).toBe('m-1')
    expect(trace.conversationId).toBe('c-1')
    expect(trace.trace.totals).toEqual({
      rounds: 2,
      maxRounds: 8,
      inputTokens: 5559,
      outputTokens: 99,
      cost: null,
      durationMs: 4017,
      finalStatus: 'completed',
      error: null,
    })
    expect(trace.trace.rounds[0]).toMatchObject({
      round: 1,
      model: 'deepseek-chat',
      finishReason: 'tool_calls',
    })
    expect(trace.trace.rounds[0].toolCalls[0]).toEqual({
      callId: 'call-1',
      toolName: 'get_current_time',
      arguments: { timezone: 'Asia/Shanghai' },
      success: true,
      skipped: false,
      result: '当前时间：2026-11-29T11:43:00+08:00',
      resultTruncated: false,
      durationMs: 15,
    })
    expect(trace.trace.context.systemPromptSegments).toEqual([{ name: '智能体人设', chars: 273 }])
    expect(trace.trace.context.history).toEqual({
      replayedMessages: 6,
      estimatedTokens: 800,
      trimmedMessages: 2,
      summaryUsed: true,
    })
    expect(trace.trace.context.knowledgeChunks[0]).toMatchObject({ score: 0.83 })
    expect(trace.trace.context.events).toEqual([
      { name: 'context_trimmed', detail: '上下文超出预算，裁掉 2 条历史消息' },
    ])
  })

  it('读取轨迹：debug_mode 关闭 / 未记录时后端 404，透传为 ApiError.status', async () => {
    stub.on('GET', `/conversations/c-1/messages/m-404/trace`, () =>
      jsonResponse(errorEnvelope(404, '消息不存在'), 404),
    )
    try {
      await apiGetMessageTrace('c-1', 'm-404')
      throw new Error('应当抛出 ApiError')
    } catch (e) {
      expect(e).toBeInstanceOf(ApiError)
      expect((e as ApiError).status).toBe(404)
    }
  })
})
