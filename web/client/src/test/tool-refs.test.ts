import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { formatToolRef, loadToolNameMaps, toolRefIssue, type ToolNameMaps } from '@/components/tools/toolRefs'
import type { Tool } from '@/api/tools'
import type { McpServer } from '@/api/mcp'

/* 工具引用解析（F8/F9）：内置/自定义/MCP 三种引用的文案映射，
 * 映射加载中与加载失败都不得把引用误标成「已失效」，未知裸名按未知工具处理 */

vi.mock('@/api/tools', () => ({
  apiListTools: vi.fn(),
}))
vi.mock('@/api/mcp', () => ({
  apiListMcpServers: vi.fn(),
}))

import { apiListTools } from '@/api/tools'
import { apiListMcpServers } from '@/api/mcp'

const TOOL: Tool = {
  id: 'tool-1',
  name: 'query_weather',
  displayName: '天气查询',
  description: '',
  kind: 'http',
  definition: {
    baseUrl: 'https://api.example.com',
    method: 'GET',
    path: '/weather',
    headers: [],
    query: [],
    body: { type: 'none', template: '' },
    auth: { type: 'none' },
    parameters: [],
    timeoutMs: 10000,
  },
  hasApiKey: false,
  apiKeyMasked: null,
  sensitive: false,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const SERVER: McpServer = {
  id: 'server-1',
  name: 'filesystem',
  description: '',
  transport: 'streamable_http',
  url: 'https://mcp.example.com/fs',
  hasAuthHeader: false,
  authHeaderMasked: null,
  sensitive: false,
  tools: [{ name: 'read_file', description: '读取文件', inputSchema: {} }],
  status: 'ok',
  lastError: null,
  discoveredAt: null,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function maps(overrides?: Partial<Pick<ToolNameMaps, 'custom' | 'mcp'>>): ToolNameMaps {
  return {
    custom: overrides?.custom ?? new Map([[TOOL.id, TOOL]]),
    mcp: overrides?.mcp ?? new Map([[SERVER.id, SERVER]]),
  }
}

/** 界面同款文案函数：只关心键，不真的走 vue-i18n */
const t = (key: string) => (key === 'tools.refMissing' ? '已失效' : key)

beforeEach(() => {
  vi.mocked(apiListTools).mockResolvedValue({ list: [TOOL], total: 1, page: 1, pageSize: 100 })
  vi.mocked(apiListMcpServers).mockResolvedValue({
    list: [SERVER],
    total: 1,
    page: 1,
    pageSize: 100,
  })
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('formatToolRef：引用翻成展示文案', () => {
  it('内置工具给本地化名称；未知裸名原样显示', () => {
    expect(formatToolRef('web_search', maps(), false, t)).toBe('agents.tool.web_search')
    expect(formatToolRef('brand_new_tool', maps(), false, t)).toBe('brand_new_tool')
  })

  it('custom: 引用在映射里能找到时显示名称，找不到显示「已失效」', () => {
    expect(formatToolRef('custom:tool-1', maps(), false, t)).toBe('天气查询')
    expect(formatToolRef('custom:gone', maps(), false, t)).toBe('已失效')
  })

  it('mcp: 引用显示「服务器 / 工具」，服务器或工具不存在显示「已失效」', () => {
    expect(formatToolRef('mcp:server-1:read_file', maps(), false, t)).toBe('filesystem / read_file')
    expect(formatToolRef('mcp:gone-server:read_file', maps(), false, t)).toBe('已失效')
    expect(formatToolRef('mcp:server-1:gone_tool', maps(), false, t)).toBe('已失效')
  })

  it('mcp: 引用缺少冒号分隔时视为无效，显示「已失效」', () => {
    expect(formatToolRef('mcp:server-1', maps(), false, t)).toBe('已失效')
    expect(formatToolRef('mcp:server-1:', maps(), false, t)).toBe('已失效')
  })

  it('映射加载中（maps 为 null 且没报错）显示原值，不误标成「已失效」', () => {
    expect(formatToolRef('custom:tool-1', null, false, t)).toBe('custom:tool-1')
    expect(formatToolRef('mcp:server-1:read_file', null, false, t)).toBe('mcp:server-1:read_file')
  })

  it('映射加载失败时退化成原值显示，同样不误标', () => {
    expect(formatToolRef('custom:tool-1', null, true, t)).toBe('custom:tool-1')
    expect(formatToolRef('mcp:server-1:read_file', maps(), true, t)).toBe('mcp:server-1:read_file')
  })
})

describe('toolRefIssue：引用问题判定', () => {
  it('内置工具与解析成功的引用都没有问题', () => {
    expect(toolRefIssue('web_search', maps(), false)).toBeNull()
    expect(toolRefIssue('custom:tool-1', maps(), false)).toBeNull()
    expect(toolRefIssue('mcp:server-1:read_file', maps(), false)).toBeNull()
  })

  it('custom:/mcp: 引用对应资源已删除时判 missing', () => {
    expect(toolRefIssue('custom:gone', maps(), false)).toBe('missing')
    expect(toolRefIssue('mcp:gone-server:read_file', maps(), false)).toBe('missing')
    expect(toolRefIssue('mcp:server-1:gone_tool', maps(), false)).toBe('missing')
  })

  it('不在内置清单里的裸名工具判 unknown（不依赖映射）', () => {
    expect(toolRefIssue('brand_new_tool', maps(), false)).toBe('unknown')
    expect(toolRefIssue('brand_new_tool', null, false)).toBe('unknown')
  })

  it('映射加载中或失败时不判失效（未知裸名仍可判）', () => {
    expect(toolRefIssue('custom:tool-1', null, false)).toBeNull()
    expect(toolRefIssue('custom:tool-1', maps(), true)).toBeNull()
    expect(toolRefIssue('mcp:server-1:read_file', null, false)).toBeNull()
    expect(toolRefIssue('brand_new_tool', null, true)).toBe('unknown')
  })
})

describe('loadToolNameMaps：分页取全建映射', () => {
  it('total 超过一页时续拉，映射包含后续页的条目', async () => {
    const tool2: Tool = { ...TOOL, id: 'tool-2', name: 'send_mail', displayName: '发邮件' }
    // page_size 上限是 100：total=101 才会触发第二页
    vi.mocked(apiListTools)
      .mockResolvedValueOnce({ list: [TOOL], total: 101, page: 1, pageSize: 100 })
      .mockResolvedValueOnce({ list: [tool2], total: 101, page: 2, pageSize: 100 })
    const result = await loadToolNameMaps()
    expect(apiListTools).toHaveBeenCalledTimes(2)
    expect(vi.mocked(apiListTools).mock.calls[1]![0]).toEqual({ page: 2, pageSize: 100 })
    expect(result.custom.get('tool-2')?.displayName).toBe('发邮件')
    expect(result.mcp.get('server-1')?.name).toBe('filesystem')
  })

  it('任一清单失败则整体失败（调用方走重试分支）', async () => {
    vi.mocked(apiListMcpServers).mockRejectedValue(new Error('boom'))
    await expect(loadToolNameMaps()).rejects.toThrow('boom')
  })
})
