/**
 * 内置工具清单与工具引用格式（共享常量）：表单勾选集、列表/详情页的徽标文案
 * 映射共用同一份。之前在三个组件里各抄一份，清单变动要同步三处，抽到 lib 统一维护。
 */
export const BUILTIN_TOOLS = [
  'web_search',
  'fetch_url',
  'get_current_time',
  'calculator',
  'get_weather',
  'knowledge_search',
  // 对话里让助手画图（F8 配套）：按张计费，新建智能体不默认勾选
  'image_generation',
  // 内置生活工具（F7 / P5）：待办与记账；与图片生成一样不默认勾选，由用户按需打开
  'todo_manage',
  'expense_manage',
] as const

export type BuiltinTool = (typeof BUILTIN_TOOLS)[number]

/** 新建智能体不默认勾选的内置工具：按张计费与写操作类（待办/记账要动用户数据） */
const NOT_DEFAULT_TOOLS: readonly string[] = ['image_generation', 'todo_manage', 'expense_manage']

/** 新建智能体默认勾选的内置工具：保持原有六项不变 */
export const DEFAULT_ENABLED_TOOLS: BuiltinTool[] = BUILTIN_TOOLS.filter(
  (tool) => !NOT_DEFAULT_TOOLS.includes(tool),
)

/** 已知工具按本地化文案显示；未知工具（新版本后端先行下发）原样显示 */
export function isBuiltinTool(tool: string): boolean {
  return (BUILTIN_TOOLS as readonly string[]).includes(tool)
}

/**
 * 对话 tool_calls 里会出现、但不在 enabled_tools 勾选清单里的运行时内置工具：
 * read_attachment 读取用户附件；generate_image / generate_video 是画图与
 * 生视频工具在运行器里的实际执行名；memory_manage 是记忆系统（S5/S1）的读写入口；
 * voice_note_manage 是速记（录音与文字速记共用）的读写入口；
 * automation_manage 是自动化的创建与查询入口；
 * history_search / history_read 是对话内检索与读取历史对话的入口；
 * clip_page 是网页剪藏入口；
 * task_dispatch 是把目标派给子 agent 的隐式工具（智能体勾了「允许派发」才有，
 * 提交即返回任务 ID，结果之后以 origin=task 的汇报消息回到发起对话）；
 * skill_read 是技能包读取入口（智能体挂了技能包才有；触发词命中时后端也会
 * 用同名工具事件下发「参考了技能包：X」的过程行）。
 * 显示名走 agents.tool 下同一份映射。
 */
export const RUNTIME_TOOL_NAMES = [
  'read_attachment',
  'generate_image',
  'generate_video',
  'memory_manage',
  'voice_note_manage',
  'automation_manage',
  'history_search',
  'history_read',
  'clip_page',
  'task_dispatch',
  'skill_read',
] as const

/**
 * 工具调用显示名的 i18n 键后缀（agents.tool.<返回值>）。
 * 入参是 tool_calls 记录的 tool_name（不是 enabled_tools 的引用格式，两者
 * 不可混用）。内置与运行时工具返回名字本身；自定义 / MCP 工具返回 null，
 * 由调用方原样显示工具名（MCP 重名时后端带 mcp_ 前缀，也按原名显示）。
 */
export function chatToolNameKey(toolName: string): string | null {
  if (isBuiltinTool(toolName)) return toolName
  if ((RUNTIME_TOOL_NAMES as readonly string[]).includes(toolName)) return toolName
  return null
}

// ---- 智能体 enabled_tools 里的引用格式 ----
// 内置工具用裸名；自定义工具 custom:<工具ID>；MCP 工具 mcp:<服务器ID>:<工具名>

export const CUSTOM_TOOL_PREFIX = 'custom:'
export const MCP_TOOL_PREFIX = 'mcp:'

export function isCustomToolRef(value: string): boolean {
  return value.startsWith(CUSTOM_TOOL_PREFIX)
}

export function isMcpToolRef(value: string): boolean {
  return value.startsWith(MCP_TOOL_PREFIX)
}

/** custom:<工具ID> 里的工具 ID；不是 custom 引用时返回原值 */
export function customToolId(value: string): string {
  return value.slice(CUSTOM_TOOL_PREFIX.length)
}

/** mcp:<服务器ID>:<工具名> 拆解；工具名里不允许再出现冒号，缺冒号视为无效引用 */
export function parseMcpToolRef(value: string): { serverId: string; toolName: string } | null {
  const rest = value.slice(MCP_TOOL_PREFIX.length)
  const sep = rest.indexOf(':')
  if (sep <= 0 || sep === rest.length - 1) return null
  return { serverId: rest.slice(0, sep), toolName: rest.slice(sep + 1) }
}
