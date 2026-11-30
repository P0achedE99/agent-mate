/**
 * 智能体 enabled_tools 引用的解析（F8/F9 界面部分）。
 *
 * custom:<工具ID> 与 mcp:<服务器ID>:<工具名> 要显示成「工具名」「服务器名 /
 * 工具名」，需要拉一遍工具与 MCP 服务器清单建映射；对应资源已被删除的引用
 * 显示为「已失效」（不自动剔除，由用户决定去留）。
 */
import { apiListTools, type Tool } from '@/api/tools'
import { apiListMcpServers, type McpServer } from '@/api/mcp'
import {
  customToolId,
  isBuiltinTool,
  isCustomToolRef,
  isMcpToolRef,
  parseMcpToolRef,
} from '@/lib/builtin-tools'

export interface ToolNameMaps {
  custom: Map<string, Tool>
  mcp: Map<string, McpServer>
}

/** 后端 page_size 上限（与其它列表一致） */
const MAX_PAGE_SIZE = 100
/** 分页取全的防御性封顶：异常 total 不能变成无限循环 */
const MAX_PAGES = 10

/** 拉全量清单建映射（工具与 MCP 服务器各自分页续拉；单个失败则整体失败） */
export async function loadToolNameMaps(): Promise<ToolNameMaps> {
  const [tools, servers] = await Promise.all([fetchAll(apiListTools), fetchAll(apiListMcpServers)])
  return {
    custom: new Map(tools.map((tool) => [tool.id, tool])),
    mcp: new Map(servers.map((server) => [server.id, server])),
  }
}

type PagedFetcher<T> = (query: { page: number; pageSize: number }) => Promise<{
  list: T[]
  total: number
}>

async function fetchAll<T>(fetchPage: PagedFetcher<T>): Promise<T[]> {
  const first = await fetchPage({ page: 1, pageSize: MAX_PAGE_SIZE })
  const list = [...first.list]
  const totalPages = Math.min(Math.ceil(first.total / MAX_PAGE_SIZE), MAX_PAGES)
  for (let page = 2; page <= totalPages; page += 1) {
    const next = await fetchPage({ page, pageSize: MAX_PAGE_SIZE })
    list.push(...next.list)
  }
  return list
}

/**
 * 引用解析不出展示文案的原因：
 * - missing：custom:/mcp: 引用对应的工具/服务器已不存在（映射加载成功后判定）
 * - unknown：不在内置清单里的裸名工具（后端新版本先行下发），界面上按未知工具
 *   提供移除入口，否则用户看不见也去不掉
 * - null：内置工具，或映射还在加载 / 加载失败（此时不能下「已失效」的结论）
 */
export type ToolRefIssue = 'missing' | 'unknown'

export function toolRefIssue(
  value: string,
  maps: ToolNameMaps | null,
  mapsError: boolean,
): ToolRefIssue | null {
  if (isBuiltinTool(value)) return null
  if (!isCustomToolRef(value) && !isMcpToolRef(value)) return 'unknown'
  // 映射加载中（maps 为空但没报错）与加载失败都不判失效，避免把没删的资源误标
  if (mapsError || !maps) return null
  if (isCustomToolRef(value)) {
    return maps.custom.has(customToolId(value)) ? null : 'missing'
  }
  const ref = parseMcpToolRef(value)
  if (!ref) return 'missing'
  const server = maps.mcp.get(ref.serverId)
  if (!server) return 'missing'
  return server.tools.some((tool) => tool.name === ref.toolName) ? null : 'missing'
}

/**
 * 把 enabled_tools 的值翻成展示文案：
 * - 内置工具：本地化名称；未知裸名（新版本后端先行下发）原样显示
 * - custom:/mcp: 引用：映射里能找到显示名称；找不到显示「已失效」
 * - 映射加载中或加载失败时退化成原样显示：两者都下不了「已失效」的结论，
 *   误标会让用户以为引用坏了而去动配置
 */
export function formatToolRef(
  value: string,
  maps: ToolNameMaps | null,
  mapsError: boolean,
  t: (key: string) => string,
): string {
  if (isBuiltinTool(value)) return t(`agents.tool.${value}`)
  const issue = toolRefIssue(value, maps, mapsError)
  if (!issue) {
    // 能落到这里的是「解析成功」的引用（或加载中 / 失败的原样退路）
    if (maps && !mapsError) {
      if (isCustomToolRef(value)) {
        return maps.custom.get(customToolId(value))!.displayName
      }
      const ref = parseMcpToolRef(value)
      if (ref) {
        const server = maps.mcp.get(ref.serverId)
        if (server && server.tools.some((tool) => tool.name === ref.toolName)) {
          return `${server.name} / ${ref.toolName}`
        }
      }
    }
    return value
  }
  return issue === 'missing' ? t('tools.refMissing') : value
}
