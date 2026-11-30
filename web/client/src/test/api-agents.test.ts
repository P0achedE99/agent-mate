import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  apiCloneAgent,
  apiCreateAgent,
  apiGenerateAgentAvatar,
  apiGetAgent,
  apiListAgents,
} from '@/api/agents'
import { apiCreateFileUrl, apiDownloadFileContent, apiUploadFile } from '@/api/files'
import { ApiError } from '@/api/client'
import { envelope, installFetchStub, jsonResponse, errorEnvelope, type FetchStub } from './helpers'

const AGENT = {
  id: 'a-1',
  name: '通用助手',
  description: '什么都能聊一点',
  avatar_file_id: null,
  theme_color: '#8b5cf6',
  system_prompt: '你是一个通用助手',
  model_config: {
    provider_id: 'p-1',
    model_id: 'glm-4-plus',
    temperature: 0.7,
    top_p: 1,
    max_output_tokens: 4096,
  },
  greeting: '你好！',
  suggested_questions: ['帮我写周报'],
  enabled_tools: ['web_search', 'calculator'],
  memory_scope: 'global',
  is_builtin: false,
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

describe('智能体接口与契约对照', () => {
  it('列表：GET /agents，映射驼峰视图模型', async () => {
    stub.on('GET', '/agents', () => envelope({ list: [AGENT], total: 1, page: 1, page_size: 100 }))
    const page = await apiListAgents({ page: 1, pageSize: 100 })
    expect(stub.calls[0].url).toBe('/api/v1/agents?page=1&page_size=100')
    expect(page.list[0]).toMatchObject({
      id: 'a-1',
      isBuiltin: false,
      modelConfig: { providerId: 'p-1', modelId: 'glm-4-plus', topP: 1 },
      enabledTools: ['web_search', 'calculator'],
    })
    // 主题色（跟随头像，只读）：snake_case → 驼峰；缺失时归一为 null
    expect(page.list[0].themeColor).toBe('#8b5cf6')

    stub.on('GET', '/agents', () => envelope({ list: [{ ...AGENT, theme_color: null }] }))
    const page2 = await apiListAgents()
    expect(page2.list[0].themeColor).toBeNull()
  })

  it('详情：GET /agents/{id}', async () => {
    stub.on('GET', '/agents/a-1', () => envelope(AGENT))
    const agent = await apiGetAgent('a-1')
    expect(stub.calls[0].url).toBe('/api/v1/agents/a-1')
    expect(agent.name).toBe('通用助手')
  })

  it('新建：POST /agents，模型配置 snake_case', async () => {
    stub.on('POST', '/agents', () => envelope(AGENT))
    await apiCreateAgent({
      name: '通用助手',
      description: '什么都能聊一点',
      systemPrompt: '你是一个通用助手',
      modelConfig: {
        providerId: 'p-1',
        modelId: 'glm-4-plus',
        temperature: 0.7,
        topP: 1,
        maxOutputTokens: 4096,
      },
      greeting: '你好！',
      suggestedQuestions: ['帮我写周报'],
      enabledTools: ['web_search', 'calculator'],
    })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/agents', method: 'POST' })
    expect(stub.calls[0].body).toEqual({
      name: '通用助手',
      description: '什么都能聊一点',
      system_prompt: '你是一个通用助手',
      model_config: {
        provider_id: 'p-1',
        model_id: 'glm-4-plus',
        temperature: 0.7,
        top_p: 1,
        max_output_tokens: 4096,
      },
      greeting: '你好！',
      suggested_questions: ['帮我写周报'],
      enabled_tools: ['web_search', 'calculator'],
    })
  })

  it('克隆：POST /agents/{id}/clone，可指定新名称', async () => {
    stub.on('POST', '/agents/a-1/clone', () => envelope({ ...AGENT, id: 'a-2', name: '副本' }))
    const cloned = await apiCloneAgent('a-1', '副本')
    expect(stub.calls[0].url).toBe('/api/v1/agents/a-1/clone')
    expect(stub.calls[0].body).toEqual({ name: '副本' })
    expect(cloned.id).toBe('a-2')

    await apiCloneAgent('a-1')
    expect(stub.calls[1].body).toBeUndefined()
  })
})

describe('生成头像接口（智能体形象）', () => {
  it('200：头像已换上，返回 ready + 更新后的智能体（含主题色）', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(envelope({ ...AGENT, avatar_url: 'https://cdn/new.png' }), 200),
    )
    const result = await apiGenerateAgentAvatar('a-1', '极简扁平风的狐狸头像')
    expect(stub.calls[0]).toMatchObject({
      method: 'POST',
      url: '/api/v1/agents/a-1/avatar/generate',
    })
    expect(stub.calls[0].body).toEqual({ prompt: '极简扁平风的狐狸头像' })
    expect(result).toEqual({
      kind: 'ready',
      agent: expect.objectContaining({
        id: 'a-1',
        avatarUrl: 'https://cdn/new.png',
        themeColor: '#8b5cf6',
      }),
    })
  })

  it('202：任务受理，返回 pending + job_id', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(envelope({ job_id: 'job-7', status: 'pending' }), 202),
    )
    const result = await apiGenerateAgentAvatar('a-1', '3D 机器人')
    expect(result).toEqual({ kind: 'pending', jobId: 'job-7' })
  })

  it('429 限速：抛可展示的 ApiError（消息来自服务端信封）', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(errorEnvelope(11429, '生成太频繁了，每小时最多 5 次'), 429),
    )
    await expect(apiGenerateAgentAvatar('a-1', '再来一张')).rejects.toMatchObject({
      status: 429,
      message: '生成太频繁了，每小时最多 5 次',
    })
  })

  it('502 上游失败：抛 ApiError（message 说明原因）', async () => {
    stub.on(
      'POST',
      '/agents/a-1/avatar/generate',
      () => jsonResponse(errorEnvelope(11502, '生成服务暂时不可用'), 502),
    )
    await expect(apiGenerateAgentAvatar('a-1', '水彩猫头鹰')).rejects.toMatchObject({ status: 502 })
  })
})

describe('文件接口与契约对照', () => {
  it('上传：POST /files，multipart 带 purpose 字段', async () => {
    stub.on('POST', '/files', () =>
      envelope({
        id: 'f-1',
        file_name: 'avatar.png',
        mime_type: 'image/png',
        size_bytes: 69,
        purpose: 'avatar',
        created_at: '2026-01-01T00:00:00Z',
      }),
    )
    const file = new File(['png'], 'avatar.png', { type: 'image/png' })
    const meta = await apiUploadFile(file, 'avatar')

    const call = stub.calls[0]
    expect(call.url).toBe('/api/v1/files')
    expect(call.method).toBe('POST')
    // 浏览器自动生成 multipart 头；测试桩里 FormData 保持原样
    expect(call.body).toBeInstanceOf(FormData)
    const form = call.body as FormData
    expect(form.get('purpose')).toBe('avatar')
    expect(form.get('file')).toBeInstanceOf(File)
    expect(meta.id).toBe('f-1')
    // Content-Type 由浏览器设置，客户端不得手动写 JSON 头
    expect(call.headers['Content-Type']).toBeUndefined()
  })

  it('临时地址：POST /files/{id}/url', async () => {
    stub.on('POST', '/files/f-1/url', () => envelope({ url: 'https://minio/signed' }))
    const url = await apiCreateFileUrl('f-1', 3600)
    expect(stub.calls[0].url).toBe('/api/v1/files/f-1/url')
    expect(stub.calls[0].body).toEqual({ expires_in: 3600 })
    expect(url).toBe('https://minio/signed')

    await apiCreateFileUrl('f-1')
    expect(stub.calls[1].body).toBeUndefined()
  })

  it('下载文件内容：GET /files/{id}/content?disposition=attachment，按 Content-Disposition 命名并返回 Blob', async () => {
    const blob = new Blob(['png-data'], { type: 'image/png' })
    stub.on('GET', '/files/f-9/content', () =>
      new Response(blob, {
        status: 200,
        headers: {
          'Content-Type': 'image/png',
          // 服务端格式：ASCII 兜底 filename + RFC 5987 filename*（中文文件名）
          'Content-Disposition':
            'attachment; filename="gen.png"; filename*=UTF-8\'\'%E7%94%9F%E6%88%90%E5%9B%BE.png',
        },
      }),
    )
    const { blob: out, filename } = await apiDownloadFileContent('f-9', '兜底.png')

    const call = stub.calls.at(-1)!
    expect(call.method).toBe('GET')
    const url = new URL(call.url, 'http://localhost')
    expect(url.pathname).toBe('/api/v1/files/f-9/content')
    expect(url.searchParams.get('disposition')).toBe('attachment')
    // 文件名优先 filename*（与导出 Word 同一解析）；响应体按 Blob 返回
    // （jsdom 环境下测试桩边界会把 Blob 序列化，字节级校验放在组件层）
    expect(filename).toBe('生成图.png')
    // 跨 realm 安全：响应体由运行时的 fetch 实现产生（Node 的 Blob），而测试全局的
    // Blob 来自 jsdom，instanceof 在 Node 22 上会判否（CI 偶发失败点），改用类型标签判断
    expect(Object.prototype.toString.call(out)).toBe('[object Blob]')
    expect(out.type).toBe('image/png')
    expect(out.size).toBeGreaterThan(0)
  })

  it('响应头没有文件名时用调用方的兜底名（附件文件名 / 「图片-日期」）', async () => {
    stub.on('GET', '/files/f-8/content', () =>
      new Response(new Blob(['x']), { headers: { 'Content-Type': 'image/png' } }),
    )
    const { filename } = await apiDownloadFileContent('f-8', '截图.png')
    expect(filename).toBe('截图.png')
  })

  it('已过期（410/11309）：抛 ApiError，message 为后端中文说明，调用方直接展示', async () => {
    stub.on('GET', '/files/f-old/content', () =>
      jsonResponse(errorEnvelope(11309, '文件已过期（对话里的图片和视频只保留 7 天）'), 410),
    )
    const caught = await apiDownloadFileContent('f-old', 'a.png').catch((e: unknown) => e)
    expect(caught).toBeInstanceOf(ApiError)
    const error = caught as ApiError
    expect(error.status).toBe(410)
    expect(error.code).toBe('11309')
    expect(error.message).toBe('文件已过期（对话里的图片和视频只保留 7 天）')
  })
})
