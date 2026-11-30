import { describe, expect, it } from 'vitest'
import {
  BUILTIN_TOOLS,
  DEFAULT_ENABLED_TOOLS,
  chatToolNameKey,
  isBuiltinTool,
} from '@/lib/builtin-tools'
import zhCN from '@/locales/zh-CN'
import en from '@/locales/en'

/** 内置工具清单：新工具（todo_manage / expense_manage）接入与默认勾选不变 */

const ORIGINAL_DEFAULT_TOOLS = [
  'web_search',
  'fetch_url',
  'get_current_time',
  'calculator',
  'get_weather',
  'knowledge_search',
]

describe('内置工具清单', () => {
  it('清单包含 todo_manage 与 expense_manage，且可被 isBuiltinTool 识别', () => {
    expect(BUILTIN_TOOLS).toContain('todo_manage')
    expect(BUILTIN_TOOLS).toContain('expense_manage')
    expect(isBuiltinTool('todo_manage')).toBe(true)
    expect(isBuiltinTool('expense_manage')).toBe(true)
  })

  it('新建智能体的默认勾选清单保持原有六项不变（新工具不默认打开）', () => {
    expect(DEFAULT_ENABLED_TOOLS).toEqual(ORIGINAL_DEFAULT_TOOLS)
  })

  it('chatToolNameKey 能解析两个新工具名（对话过程卡显示本地化名）', () => {
    expect(chatToolNameKey('todo_manage')).toBe('todo_manage')
    expect(chatToolNameKey('expense_manage')).toBe('expense_manage')
    expect(chatToolNameKey('read_attachment')).toBe('read_attachment')
    expect(chatToolNameKey('brand_new_tool')).toBeNull()
  })

  it('运行时工具名映射包含速记与自动化（主对话第二棒），未知工具仍返回 null', () => {
    expect(chatToolNameKey('voice_note_manage')).toBe('voice_note_manage')
    expect(chatToolNameKey('automation_manage')).toBe('automation_manage')
    expect(chatToolNameKey('voice_note_manage_x')).toBeNull()
  })

  it('历史对话与网页剪藏工具名可解析为本地化键（过程条不露原始名）', () => {
    expect(chatToolNameKey('history_search')).toBe('history_search')
    expect(chatToolNameKey('history_read')).toBe('history_read')
    expect(chatToolNameKey('clip_page')).toBe('clip_page')
  })

  it('生图与生视频的运行时执行名都可解析为本地化键', () => {
    expect(chatToolNameKey('generate_image')).toBe('generate_image')
    expect(chatToolNameKey('generate_video')).toBe('generate_video')
  })

  it('task_dispatch（派发子任务）可解析为本地化键，中英文都有显示名', () => {
    expect(chatToolNameKey('task_dispatch')).toBe('task_dispatch')
    expect(zhCN.agents.tool.task_dispatch).toBe('派发子任务')
    expect(en.agents.tool.task_dispatch).toBe('Dispatch subtask')
    // 隐式工具不进 enabled_tools 勾选清单：默认勾选保持原有六项不变
    expect(DEFAULT_ENABLED_TOOLS).not.toContain('task_dispatch')
  })

  it('中英文文案都有两个新工具的显示名键', () => {
    expect(zhCN.agents.tool.todo_manage).toBe('待办')
    expect(zhCN.agents.tool.expense_manage).toBe('记账')
    expect(en.agents.tool.todo_manage).toBe('Todo')
    expect(en.agents.tool.expense_manage).toBe('Expense')
  })

  it('中英文文案都有速记与自动化的显示名键（过程条与确认卡共用）', () => {
    expect(zhCN.agents.tool.voice_note_manage).toBe('速记')
    expect(zhCN.agents.tool.automation_manage).toBe('自动化')
    expect(en.agents.tool.voice_note_manage).toBe('Voice notes')
    expect(en.agents.tool.automation_manage).toBe('Automations')
  })

  it('中英文文案都有历史对话、剪藏与生视频的显示名键', () => {
    expect(zhCN.agents.tool.history_search).toBe('检索历史对话')
    expect(zhCN.agents.tool.history_read).toBe('读取历史对话')
    expect(zhCN.agents.tool.clip_page).toBe('网页剪藏')
    expect(zhCN.agents.tool.generate_video).toBe('生视频')
    // 生图是既有键（image_generation 的运行时执行名），确认未丢
    expect(zhCN.agents.tool.generate_image).toBe('生成图片')
    expect(en.agents.tool.history_search).toBe('Search history')
    expect(en.agents.tool.history_read).toBe('Read history')
    expect(en.agents.tool.clip_page).toBe('Clip webpage')
    expect(en.agents.tool.generate_video).toBe('Generate video')
    expect(en.agents.tool.generate_image).toBe('Generate image')
  })
})

/** 记账页文案键（finance 节）中英一一对应：键集合一致、占位符一致 */
describe('finance 文案中英对照', () => {
  const zhFinance = zhCN.finance as unknown as Record<string, unknown>
  const enFinance = en.finance as unknown as Record<string, unknown>

  function flatten(prefix: string, value: Record<string, unknown>, into: Map<string, string>): void {
    for (const [key, raw] of Object.entries(value)) {
      const path = `${prefix}${key}`
      if (typeof raw === 'string') into.set(path, raw)
      else flatten(`${path}.`, raw as Record<string, unknown>, into)
    }
  }

  function placeholders(text: string): string[] {
    return [...text.matchAll(/\{(\w+)\}/g)].map((m) => m[1]).sort()
  }

  it('两个语言文件里 finance 节的叶子键集合完全一致', () => {
    const zhKeys = new Map<string, string>()
    const enKeys = new Map<string, string>()
    flatten('', zhFinance, zhKeys)
    flatten('', enFinance, enKeys)
    expect([...enKeys.keys()].sort()).toEqual([...zhKeys.keys()].sort())
  })

  it('带占位符的文案两边占位符一致', () => {
    const zhKeys = new Map<string, string>()
    const enKeys = new Map<string, string>()
    flatten('', zhFinance, zhKeys)
    flatten('', enFinance, enKeys)
    for (const [key, zhText] of zhKeys) {
      const enText = enKeys.get(key)
      if (enText === undefined) continue
      expect(placeholders(enText)).toEqual(placeholders(zhText))
    }
  })
})
