import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  apiCreateProvider,
  apiDeleteProvider,
  apiListProviders,
  apiTestProvider,
  apiUpdateProvider,
  type ProviderInput,
} from '@/api/providers'
import { envelope, installFetchStub, type FetchStub } from './helpers'

const PROVIDER = {
  id: 'p-1',
  name: '我的智谱渠道',
  type: 'openai_compatible' as const,
  base_url: 'https://open.bigmodel.cn/api/paas/v4',
  api_key_masked: 'aB****xZ',
  capabilities: ['chat', 'embedding'] as string[],
  models: [
    { model_id: 'glm-4-plus', display_name: '智谱清言', capabilities: ['chat'] as string[] },
  ],
  speech_voice: 'tide' as const,
  is_default: true,
  status: 'enabled' as const,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

let stub: FetchStub

beforeEach(() => {
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
})

afterEach(() => {
  stub.restore()
})

describe('服务渠道接口与契约对照', () => {
  it('列表：GET /providers，分页参数走 query', async () => {
    stub.on('GET', '/providers', () =>
      envelope({ list: [PROVIDER], total: 1, page: 1, page_size: 100 }),
    )
    const page = await apiListProviders({ page: 1, pageSize: 100 })
    expect(stub.calls[0].url).toBe('/api/v1/providers?page=1&page_size=100')
    expect(page.total).toBe(1)
    expect(page.list[0]).toMatchObject({
      id: 'p-1',
      name: '我的智谱渠道',
      baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
      apiKeyMasked: 'aB****xZ',
      models: [{ modelId: 'glm-4-plus', displayName: '智谱清言', capabilities: ['chat'] }],
      speechVoice: 'tide',
      isDefault: true,
      status: 'enabled',
    })
  })

  it('列表：speech_voice 缺省或 null 都映射为 null（未配置默认音色）', async () => {
    // 模拟老版本响应不带这个字段：解构剔除后下发
    const { speech_voice: _omitted, ...legacyDto } = { ...PROVIDER, id: 'p-2' }
    stub.on('GET', '/providers', () =>
      envelope({
        list: [{ ...PROVIDER, speech_voice: null }, legacyDto],
        total: 2,
        page: 1,
        page_size: 20,
      }),
    )
    const page = await apiListProviders()
    expect(page.list[0].speechVoice).toBeNull()
    expect(page.list[1].speechVoice).toBeNull()
  })

  it('新建：POST /providers，密钥只在请求体出现', async () => {
    stub.on('POST', '/providers', () => envelope(PROVIDER))
    await apiCreateProvider({
      name: '我的智谱渠道',
      type: 'openai_compatible',
      baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
      apiKey: 'unit-test-secret',
      capabilities: ['chat', 'embedding'],
      models: [{ modelId: 'glm-4-plus', displayName: '智谱清言', capabilities: ['chat'] }],
    })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/providers', method: 'POST' })
    expect(stub.calls[0].body).toEqual({
      name: '我的智谱渠道',
      type: 'openai_compatible',
      base_url: 'https://open.bigmodel.cn/api/paas/v4',
      api_key: 'unit-test-secret',
      capabilities: ['chat', 'embedding'],
      models: [{ model_id: 'glm-4-plus', display_name: '智谱清言', capabilities: ['chat'] }],
    })
  })

  it('新建：设置默认音色时提交 speech_voice；未设置不下发该字段', async () => {
    stub.on('POST', '/providers', () => envelope(PROVIDER))
    const base: ProviderInput = {
      name: '语音渠道',
      type: 'openai_compatible',
      baseUrl: 'https://api.example.com/v1',
      apiKey: 'unit-test-secret',
      capabilities: ['tts'],
      models: [],
    }
    await apiCreateProvider({ ...base, speechVoice: 'tide' })
    expect(stub.calls[0].body).toMatchObject({ speech_voice: 'tide' })
    // 不设置：请求体里不出现 speech_voice
    await apiCreateProvider(base)
    expect(stub.calls[1].body).not.toHaveProperty('speech_voice')
  })

  it('修改：PATCH /providers/{id}，api_key 留空不出现', async () => {
    stub.on('PATCH', '/providers/p-1', () => envelope(PROVIDER))
    await apiUpdateProvider('p-1', {
      name: '新名字',
      baseUrl: 'https://new.example.com/v1',
      capabilities: ['chat'],
      models: [],
    })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/providers/p-1', method: 'PATCH' })
    expect(stub.calls[0].body).toEqual({
      name: '新名字',
      base_url: 'https://new.example.com/v1',
      capabilities: ['chat'],
      models: [],
    })

    await apiUpdateProvider('p-1', { apiKey: 'new-key' })
    expect(stub.calls[1].body).toEqual({ api_key: 'new-key' })
  })

  it('修改：status 启停与 is_default 设默认按需出现', async () => {
    stub.on('PATCH', '/providers/p-1', () => envelope(PROVIDER))
    await apiUpdateProvider('p-1', { status: 'disabled' })
    expect(stub.calls[0].body).toEqual({ status: 'disabled' })

    await apiUpdateProvider('p-1', { isDefault: true })
    expect(stub.calls[1].body).toEqual({ is_default: true })

    await apiUpdateProvider('p-1', { status: 'enabled', isDefault: true })
    expect(stub.calls[2].body).toEqual({ status: 'enabled', is_default: true })
  })

  it('修改：speech_voice 按需出现，显式 null 表示清除、缺省不改', async () => {
    stub.on('PATCH', '/providers/p-1', () => envelope(PROVIDER))
    await apiUpdateProvider('p-1', { speechVoice: 'stella' })
    expect(stub.calls[0].body).toEqual({ speech_voice: 'stella' })

    await apiUpdateProvider('p-1', { speechVoice: null })
    expect(stub.calls[1].body).toEqual({ speech_voice: null })

    await apiUpdateProvider('p-1', { name: '新名字' })
    expect(stub.calls[2].body).not.toHaveProperty('speech_voice')
  })

  it('删除：DELETE /providers/{id}', async () => {
    stub.on('DELETE', '/providers/p-1', () => envelope(null))
    await apiDeleteProvider('p-1')
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/providers/p-1', method: 'DELETE' })
  })

  it('连通性测试：POST /providers/{id}/test，模型可省略', async () => {
    stub.on('POST', '/providers/p-1/test', () =>
      envelope({
        success: false,
        capability: 'chat',
        model_id: 'glm-4-plus',
        duration_ms: 5210,
        error_message: '上游返回 401，请检查密钥是否有效',
        tested_at: '2026-01-01T00:00:00Z',
      }),
    )
    const result = await apiTestProvider('p-1', { capability: 'chat' })
    expect(stub.calls[0].body).toEqual({ capability: 'chat' })
    expect(result).toEqual({
      success: false,
      capability: 'chat',
      modelId: 'glm-4-plus',
      durationMs: 5210,
      errorMessage: '上游返回 401，请检查密钥是否有效',
      testedAt: '2026-01-01T00:00:00Z',
    })

    await apiTestProvider('p-1', { capability: 'chat', modelId: 'glm-4-plus' })
    expect(stub.calls[1].body).toEqual({ capability: 'chat', model_id: 'glm-4-plus' })
  })
})
