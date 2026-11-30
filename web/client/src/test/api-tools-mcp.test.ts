import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import {
  apiCreateTool,
  apiDeleteTool,
  apiGetTool,
  apiImportToolsFromOpenAPI,
  apiListTools,
  apiTestTool,
  apiUpdateTool,
  importRequestBodyBytes,
  IMPORT_BODY_MAX_BYTES,
} from '@/api/tools'
import {
  apiCreateMcpServer,
  apiDeleteMcpServer,
  apiDiscoverMcpServer,
  apiListMcpServers,
  apiUpdateMcpServer,
} from '@/api/mcp'
import { envelope, installFetchStub, type FetchStub } from './helpers'

/* 自定义工具与 MCP 服务器接口的契约对照（F8/F9）：路径、请求体形状、
 * api_key / auth_header 只写不读、删除 cascade 参数、试调与发现的结果映射 */

const TOOL_DTO = {
  id: 't-1',
  name: 'query_weather',
  display_name: '天气查询',
  description: '查询城市天气',
  kind: 'http' as const,
  definition: {
    base_url: 'https://api.example.com/v1',
    method: 'GET' as const,
    path: '/weather/{city}',
    headers: [{ name: 'X-Trace', value: '{{trace}}' }],
    query: [{ name: 'days', value: '3' }],
    body: { type: 'none' as const, template: '' },
    auth: { type: 'header' as const, header_name: 'X-Api-Key' },
    parameters: [
      {
        name: 'city',
        type: 'string' as const,
        required: true,
        description: '城市',
        in: 'path' as const,
      },
      {
        name: 'days',
        type: 'integer' as const,
        required: false,
        description: '天数',
        in: 'query' as const,
        default: 3,
      },
    ],
    timeout_ms: 10000,
  },
  has_api_key: true,
  api_key_masked: 'aB****xZ',
  sensitive: true,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

const MCP_DTO = {
  id: 'mcp-1',
  name: 'filesystem',
  description: '文件系统',
  transport: 'streamable_http' as const,
  url: 'https://mcp.example.com/fs',
  has_auth_header: true,
  auth_header_masked: 'Bearer ey****9x',
  sensitive: false,
  tools: [
    {
      name: 'read_file',
      description: '读取文件',
      input_schema: { type: 'object', properties: { path: { type: 'string' } } },
    },
  ],
  status: 'ok' as const,
  last_error: null,
  discovered_at: '2026-01-01T00:00:00Z',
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

describe('工具接口与契约对照（F8）', () => {
  it('列表：GET /tools，分页参数走 query；映射成驼峰模型', async () => {
    stub.on('GET', '/tools', () =>
      envelope({ list: [TOOL_DTO], total: 1, page: 1, page_size: 100 }),
    )
    const page = await apiListTools({ page: 1, pageSize: 100 })
    expect(stub.calls[0].url).toBe('/api/v1/tools?page=1&page_size=100')
    expect(page.total).toBe(1)
    expect(page.list[0]).toMatchObject({
      id: 't-1',
      name: 'query_weather',
      displayName: '天气查询',
      hasApiKey: true,
      apiKeyMasked: 'aB****xZ',
      sensitive: true,
    })
    expect(page.list[0].definition).toMatchObject({
      baseUrl: 'https://api.example.com/v1',
      method: 'GET',
      path: '/weather/{city}',
      auth: { type: 'header', headerName: 'X-Api-Key' },
      timeoutMs: 10000,
    })
  })

  it('新建：POST /tools，api_key 只在提供了时出现在请求体', async () => {
    stub.on('POST', '/tools', () => envelope(TOOL_DTO))
    await apiCreateTool({
      name: 'query_weather',
      displayName: '天气查询',
      description: '查询城市天气',
      definition: {
        baseUrl: 'https://api.example.com/v1',
        method: 'GET',
        path: '/weather/{city}',
        headers: [],
        query: [],
        body: { type: 'none', template: '' },
        auth: { type: 'none' },
        parameters: [
          { name: 'city', type: 'string', required: true, description: '城市', in: 'path' },
        ],
        timeoutMs: 10000,
      },
      apiKey: 'unit-test-secret',
      sensitive: true,
    })
    expect(stub.calls[0]).toMatchObject({ url: '/api/v1/tools', method: 'POST' })
    expect(stub.calls[0].body).toMatchObject({
      name: 'query_weather',
      display_name: '天气查询',
      kind: 'http',
      api_key: 'unit-test-secret',
      sensitive: true,
      definition: {
        base_url: 'https://api.example.com/v1',
        auth: { type: 'none' },
        parameters: [{ name: 'city', in: 'path', required: true }],
        timeout_ms: 10000,
      },
    })
  })

  it('修改：PATCH /tools/{id}；api_key 留空不出现（留空表示不改）', async () => {
    stub.on('PATCH', '/tools/t-1', () => envelope(TOOL_DTO))
    await apiUpdateTool('t-1', { displayName: '新名字', sensitive: false })
    expect(stub.calls[0].body).toEqual({ display_name: '新名字', sensitive: false })
    await apiUpdateTool('t-1', { apiKey: 'new-secret' })
    expect(stub.calls[1].body).toEqual({ api_key: 'new-secret' })
  })

  it('删除：DELETE /tools/{id}；cascade=true 带查询参数', async () => {
    stub.on('DELETE', '/tools/t-1', () => new Response(null, { status: 204 }))
    await apiDeleteTool('t-1')
    expect(stub.calls[0].url).toBe('/api/v1/tools/t-1')
    await apiDeleteTool('t-1', true)
    expect(stub.calls[1].url).toBe('/api/v1/tools/t-1?cascade=true')
  })

  it('试调：POST /tools/{id}/test，请求体是 { arguments }；结果映射成驼峰', async () => {
    stub.on('POST', '/tools/t-1/test', () =>
      envelope({
        success: false,
        status_code: 404,
        duration_ms: 521,
        content_type: 'application/json',
        body_preview: '{"error":"not found"}',
        error_message: '目标接口返回 404，请检查工具的请求配置',
      }),
    )
    const result = await apiTestTool('t-1', { city: '北京' })
    expect(stub.calls[0].url).toBe('/api/v1/tools/t-1/test')
    expect(stub.calls[0].body).toEqual({ arguments: { city: '北京' } })
    expect(result).toEqual({
      success: false,
      statusCode: 404,
      durationMs: 521,
      contentType: 'application/json',
      bodyPreview: '{"error":"not found"}',
      errorMessage: '目标接口返回 404，请检查工具的请求配置',
    })
  })

  it('导入：POST /tools/import-openapi，请求体是 { document }；返回候选清单', async () => {
    stub.on('POST', '/tools/import-openapi', () =>
      envelope({
        candidates: [
          {
            name: 'list_pets',
            display_name: '列出宠物',
            description: '列出全部宠物',
            definition: TOOL_DTO.definition,
          },
        ],
      }),
    )
    const candidates = await apiImportToolsFromOpenAPI('{"openapi":"3.0.0"}')
    expect(stub.calls[0].body).toEqual({ document: '{"openapi":"3.0.0"}' })
    expect(candidates).toHaveLength(1)
    expect(candidates[0]).toMatchObject({ name: 'list_pets', displayName: '列出宠物' })
    expect(candidates[0].definition.baseUrl).toBe('https://api.example.com/v1')
  })

  it('详情：GET /tools/{id}', async () => {
    stub.on('GET', '/tools/t-1', () => envelope(TOOL_DTO))
    const tool = await apiGetTool('t-1')
    expect(tool.id).toBe('t-1')
  })

  it('导入体积预检：按 JSON 转义后的请求体字节算，与后端 1 MiB 整体限制对齐', () => {
    // 普通短文档：请求体就是 {"document":"..."} 的字节数
    expect(importRequestBodyBytes('{"openapi":"3.0.0"}')).toBe(
      new TextEncoder().encode('{"document":"{\\"openapi\\":\\"3.0.0\\"}"}').length,
    )
    // 60 万个引号：原文 60 万字节，转义后翻倍超过 1 MiB（后端 413/10008）
    expect(importRequestBodyBytes('"'.repeat(600_000))).toBeGreaterThan(IMPORT_BODY_MAX_BYTES)
    // 40 万个引号：转义后仍在限内
    expect(importRequestBodyBytes('"'.repeat(400_000))).toBeLessThan(IMPORT_BODY_MAX_BYTES)
  })
})

describe('MCP 服务器接口与契约对照（F9）', () => {
  it('列表：GET /mcp-servers；工具与状态映射成驼峰', async () => {
    stub.on('GET', '/mcp-servers', () =>
      envelope({ list: [MCP_DTO], total: 1, page: 1, page_size: 100 }),
    )
    const page = await apiListMcpServers({ page: 1, pageSize: 100 })
    expect(stub.calls[0].url).toBe('/api/v1/mcp-servers?page=1&page_size=100')
    expect(page.list[0]).toMatchObject({
      id: 'mcp-1',
      transport: 'streamable_http',
      hasAuthHeader: true,
      authHeaderMasked: 'Bearer ey****9x',
      status: 'ok',
    })
    expect(page.list[0].tools[0]).toEqual({
      name: 'read_file',
      description: '读取文件',
      inputSchema: { type: 'object', properties: { path: { type: 'string' } } },
    })
  })

  it('新建：POST /mcp-servers，auth_header 只在提供了时出现', async () => {
    stub.on('POST', '/mcp-servers', () => envelope(MCP_DTO))
    await apiCreateMcpServer({
      name: 'filesystem',
      transport: 'streamable_http',
      url: 'https://mcp.example.com/fs',
      sensitive: false,
    })
    expect(stub.calls[0].body).toEqual({
      name: 'filesystem',
      transport: 'streamable_http',
      url: 'https://mcp.example.com/fs',
      sensitive: false,
    })
    await apiCreateMcpServer({
      name: 'fs2',
      transport: 'sse',
      url: 'https://mcp.example.com/sse',
      authHeader: 'Bearer unit-test-token',
      sensitive: true,
    })
    expect(stub.calls[1].body).toMatchObject({
      auth_header: 'Bearer unit-test-token',
      sensitive: true,
    })
  })

  it('修改：PATCH /mcp-servers/{id}；auth_header 留空不传（保持不变）', async () => {
    stub.on('PATCH', '/mcp-servers/mcp-1', () => envelope(MCP_DTO))
    await apiUpdateMcpServer('mcp-1', { name: '改名', url: 'https://new.example.com' })
    expect(stub.calls[0].body).toEqual({ name: '改名', url: 'https://new.example.com' })
  })

  it('删除：DELETE /mcp-servers/{id}；cascade=true 带查询参数', async () => {
    stub.on('DELETE', '/mcp-servers/mcp-1', () => new Response(null, { status: 204 }))
    await apiDeleteMcpServer('mcp-1')
    expect(stub.calls[0].url).toBe('/api/v1/mcp-servers/mcp-1')
    await apiDeleteMcpServer('mcp-1', true)
    expect(stub.calls[1].url).toBe('/api/v1/mcp-servers/mcp-1?cascade=true')
  })

  it('发现：POST /mcp-servers/{id}/discover；status=error 原样带回（失败不进状态码）', async () => {
    stub.on('POST', '/mcp-servers/mcp-1/discover', () =>
      envelope({ ...MCP_DTO, status: 'error', last_error: '连接超时', tools: [] }),
    )
    const server = await apiDiscoverMcpServer('mcp-1')
    expect(stub.calls[0].url).toBe('/api/v1/mcp-servers/mcp-1/discover')
    expect(server.status).toBe('error')
    expect(server.lastError).toBe('连接超时')
    expect(server.tools).toEqual([])
  })
})
