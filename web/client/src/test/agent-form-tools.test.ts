import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import AgentForm from '@/components/agents/AgentForm.vue'
import type { Agent } from '@/api/agents'
import type { Provider } from '@/api/providers'
import type { Tool } from '@/api/tools'
import type { McpServer } from '@/api/mcp'

/* 智能体表单的三组工具选择（F8/F9）：内置（含图片生成）、我的自定义工具、
 * MCP 工具；默认勾选规则（图片生成不默认勾）、编辑回显、失效值展示与移除 */

vi.mock('@/api/agents', () => ({
  apiCreateAgent: vi.fn(),
  apiUpdateAgent: vi.fn(),
  apiGenerateAgentAvatar: vi.fn(),
}))
vi.mock('@/api/knowledge', () => ({
  apiListKnowledgeBases: vi.fn(async () => ({ list: [], total: 0, page: 1, pageSize: 100 })),
}))
vi.mock('@/api/tools', () => ({
  apiListTools: vi.fn(),
}))
vi.mock('@/api/mcp', () => ({
  apiListMcpServers: vi.fn(),
}))
vi.mock('@/api/files', () => ({
  apiUploadFile: vi.fn(),
}))
vi.mock('@/lib/chat/image', () => ({
  isSupportedImage: () => true,
  prepareSquareAvatar: vi.fn(async () => ({
    file: new File(['x'], 'avatar.jpg', { type: 'image/jpeg' }),
  })),
  MAX_AVATAR_BYTES: 2 * 1024 * 1024,
}))

import { apiCreateAgent, apiUpdateAgent } from '@/api/agents'
import { apiListTools } from '@/api/tools'
import { apiListMcpServers } from '@/api/mcp'

const CUSTOM_TOOL: Tool = {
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

const MCP_SERVER: McpServer = {
  id: 'server-1',
  name: 'filesystem',
  description: '',
  transport: 'streamable_http',
  url: 'https://mcp.example.com/fs',
  hasAuthHeader: false,
  authHeaderMasked: null,
  sensitive: false,
  tools: [
    { name: 'read_file', description: '读取文件', inputSchema: {} },
    { name: 'write_file', description: null, inputSchema: {} },
  ],
  status: 'ok',
  lastError: null,
  discoveredAt: null,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

const AGENT: Agent = {
  id: 'a-1',
  name: '我的助手',
  description: '',
  avatarFileId: null,
  avatarUrl: null,
  themeColor: null,
  variables: [],
  systemPrompt: '',
  modelConfig: { providerId: '', modelId: '', temperature: 0.7, topP: 1, maxOutputTokens: 4096 },
  greeting: '',
  suggestedQuestions: [],
  enabledTools: [],
  knowledgeBaseIds: [],
  memoryEnabled: true,
  memoryScope: 'global',
  tone: null,
  toneCustom: '',
  allowSubagent: false,
  isBuiltin: false,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function mountForm(agent: Agent | null) {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  return mount(AgentForm, {
    props: { agent, chatProviders: [] as Provider[] },
    global: { plugins: [createPinia(), i18n] },
  })
}

/** 复选框状态：label 里的 reka-ui CheckboxRoot 是 data-state 标记的按钮 */
function checkboxState(wrapper: ReturnType<typeof mount>, testid: string): string | undefined {
  const root = wrapper.find(`[data-testid="${testid}"] button`)
  return root.attributes('data-state')
}

async function toggleCheckbox(wrapper: ReturnType<typeof mount>, testid: string) {
  await wrapper.find(`[data-testid="${testid}"] button`).trigger('click')
  await flushPromises()
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.mocked(apiListTools).mockResolvedValue({
    list: [CUSTOM_TOOL],
    total: 1,
    page: 1,
    pageSize: 100,
  })
  vi.mocked(apiListMcpServers).mockResolvedValue({
    list: [MCP_SERVER],
    total: 1,
    page: 1,
    pageSize: 100,
  })
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('智能体表单：三组工具（F8/F9）', () => {
  it('内置组包含图片生成；自定义组显示工具名；MCP 组按服务器分组显示「服务器 / 工具」', async () => {
    const wrapper = mountForm(null)
    await flushPromises()

    const text = wrapper.text()
    expect(wrapper.find('[data-testid="agent-tools-builtin"]').exists()).toBe(true)
    expect(text).toContain('图片生成')
    expect(wrapper.find('[data-testid="agent-tool-custom-tool-1"]').text()).toContain('天气查询')
    expect(wrapper.find('[data-testid="agent-tools-mcp-server-1"]').text()).toContain('filesystem')
    expect(wrapper.find('[data-testid="agent-tool-mcp-server-1-read_file"]').text()).toContain(
      'filesystem / read_file',
    )
    expect(wrapper.find('[data-testid="agent-tool-mcp-server-1-write_file"]').exists()).toBe(true)
  })

  it('新建默认勾选：六个内置工具全勾；image_generation / todo_manage / expense_manage 与自定义、MCP 不勾', async () => {
    const wrapper = mountForm(null)
    await flushPromises()

    expect(checkboxState(wrapper, 'agent-tool-builtin-web_search')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-knowledge_search')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-image_generation')).toBe('unchecked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-todo_manage')).toBe('unchecked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-expense_manage')).toBe('unchecked')
    expect(checkboxState(wrapper, 'agent-tool-custom-tool-1')).toBe('unchecked')
    expect(checkboxState(wrapper, 'agent-tool-mcp-server-1-read_file')).toBe('unchecked')

    // 提交后 enabled_tools 只有六个默认项，没有 image_generation/todo_manage/expense_manage，也没有 custom:/mcp:
    vi.mocked(apiCreateAgent).mockResolvedValue(AGENT)
    await wrapper.find('input#agent-name').setValue('助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const input = vi.mocked(apiCreateAgent).mock.calls[0]![0]
    expect(input.enabledTools).toEqual([
      'web_search',
      'fetch_url',
      'get_current_time',
      'calculator',
      'get_weather',
      'knowledge_search',
    ])
  })

  it('可以勾选内置的 todo_manage 与 expense_manage，提交裸名引用', async () => {
    vi.mocked(apiCreateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm(null)
    await flushPromises()

    await toggleCheckbox(wrapper, 'agent-tool-builtin-todo_manage')
    await toggleCheckbox(wrapper, 'agent-tool-builtin-expense_manage')
    expect(checkboxState(wrapper, 'agent-tool-builtin-todo_manage')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-expense_manage')).toBe('checked')

    await wrapper.find('input#agent-name').setValue('助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const tools = vi.mocked(apiCreateAgent).mock.calls[0]![0].enabledTools
    expect(tools).toContain('todo_manage')
    expect(tools).toContain('expense_manage')
    expect(tools).not.toContain('image_generation')
  })

  it('可以勾选图片生成、自定义工具与 MCP 工具，提交对应的引用值', async () => {
    vi.mocked(apiCreateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm(null)
    await flushPromises()

    await toggleCheckbox(wrapper, 'agent-tool-builtin-image_generation')
    await toggleCheckbox(wrapper, 'agent-tool-custom-tool-1')
    await toggleCheckbox(wrapper, 'agent-tool-mcp-server-1-read_file')

    await wrapper.find('input#agent-name').setValue('助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const tools = vi.mocked(apiCreateAgent).mock.calls[0]![0].enabledTools
    expect(tools).toContain('image_generation')
    expect(tools).toContain('custom:tool-1')
    expect(tools).toContain('mcp:server-1:read_file')
    expect(tools).not.toContain('mcp:server-1:write_file')
  })

  it('编辑回显：enabled_tools 里的 custom:/mcp: 值正确勾选', async () => {
    const wrapper = mountForm({
      ...AGENT,
      enabledTools: ['web_search', 'custom:tool-1', 'mcp:server-1:write_file'],
    })
    await flushPromises()

    expect(checkboxState(wrapper, 'agent-tool-builtin-web_search')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-builtin-knowledge_search')).toBe('unchecked')
    expect(checkboxState(wrapper, 'agent-tool-custom-tool-1')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-mcp-server-1-write_file')).toBe('checked')
    expect(checkboxState(wrapper, 'agent-tool-mcp-server-1-read_file')).toBe('unchecked')
  })

  it('失效的引用显示「已失效」并可手动移除；不自动剔除', async () => {
    const wrapper = mountForm({
      ...AGENT,
      enabledTools: ['web_search', 'custom:gone-tool', 'mcp:server-1:gone_tool', 'mcp:gone-server:read_file'],
    })
    await flushPromises()

    const stale = wrapper.find('[data-testid="agent-tools-stale"]')
    expect(stale.exists()).toBe(true)
    expect(stale.text()).toContain('已失效')
    expect(stale.text()).not.toContain('未知工具')
    expect(stale.text()).toContain('custom:gone-tool')
    expect(stale.text()).toContain('mcp:server-1:gone_tool')
    expect(stale.text()).toContain('mcp:gone-server:read_file')

    // 提交前失效值原样保留（不自动剔除）
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const before = vi.mocked(apiUpdateAgent).mock.calls[0]![1].enabledTools
    expect(before).toContain('custom:gone-tool')
    expect(before).toContain('mcp:server-1:gone_tool')

    // 手动移除一个：只剩另外两个失效值
    await wrapper.find('[data-testid="agent-tool-remove-custom:gone-tool"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-tool-stale-custom:gone-tool"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="agent-tool-stale-mcp:server-1:gone_tool"]').exists()).toBe(true)

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const after = vi.mocked(apiUpdateAgent).mock.calls[1]![1].enabledTools
    expect(after).not.toContain('custom:gone-tool')
    expect(after).toContain('mcp:server-1:gone_tool')
    expect(after).toContain('web_search')
  })

  it('未知裸名工具显示「未知工具」徽标，可移除；不移除则原样提交', async () => {
    vi.mocked(apiUpdateAgent).mockResolvedValue(AGENT)
    const wrapper = mountForm({
      ...AGENT,
      enabledTools: ['web_search', 'brand_new_tool'],
    })
    await flushPromises()

    const stale = wrapper.find('[data-testid="agent-tools-stale"]')
    expect(stale.exists()).toBe(true)
    expect(stale.text()).toContain('brand_new_tool')
    expect(stale.text()).toContain('未知工具')

    // 先提交：未知值原样保留（不自动剔除）
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(vi.mocked(apiUpdateAgent).mock.calls[0]![1].enabledTools).toContain('brand_new_tool')

    // 手动移除后提交：不再带上
    await wrapper.find('[data-testid="agent-tool-remove-brand_new_tool"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-tools-stale"]').exists()).toBe(false)
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(vi.mocked(apiUpdateAgent).mock.calls[1]![1].enabledTools).not.toContain('brand_new_tool')
  })

  it('清单加载中：两组都显示加载态，不渲染勾选项也不误标失效', async () => {
    vi.mocked(apiListTools).mockReturnValue(new Promise(() => {}))
    const wrapper = mountForm({
      ...AGENT,
      enabledTools: ['custom:tool-1', 'mcp:server-1:read_file'],
    })
    await flushPromises()

    expect(wrapper.find('[data-testid="agent-tools-loading"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="agent-tools-custom"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="agent-tools-mcp"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="agent-tools-stale"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('已失效')
    wrapper.unmount()
  })

  it('清单加载失败：不把引用误标成失效，给重试；自定义与 MCP 两组共用重试入口', async () => {
    vi.mocked(apiListTools).mockRejectedValue(new Error('boom'))
    const wrapper = mountForm({ ...AGENT, enabledTools: ['custom:tool-1'] })
    await flushPromises()

    expect(wrapper.find('[data-testid="agent-tools-stale"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('重试')
    expect(wrapper.find('[data-testid="agent-tools-reload"]').exists()).toBe(true)
    // 加载失败时两组勾选区都不渲染，只剩共享的错误与重试
    expect(wrapper.find('[data-testid="agent-tools-mcp"]').exists()).toBe(false)

    vi.mocked(apiListTools).mockResolvedValue({
      list: [CUSTOM_TOOL],
      total: 1,
      page: 1,
      pageSize: 100,
    })
    await wrapper.find('[data-testid="agent-tools-reload"]').trigger('click')
    await flushPromises()
    // 重试成功后 custom:tool-1 能正常回显且不再算失效
    expect(wrapper.find('[data-testid="agent-tools-stale"]').exists()).toBe(false)
    expect(checkboxState(wrapper, 'agent-tool-custom-tool-1')).toBe('checked')
    expect(wrapper.find('[data-testid="agent-tool-mcp-server-1-read_file"]').exists()).toBe(true)
  })

  it('挂载了知识库但未启用知识库检索工具的提醒保持可用（既有行为不回退）', async () => {
    const wrapper = mountForm({ ...AGENT, knowledgeBaseIds: ['kb-1'] })
    await flushPromises()
    expect(wrapper.find('[data-testid="kb-search-tool-hint"]').exists()).toBe(true)
  })
})

describe('审查修复：绑定的渠道被停用时给出提示', () => {
  it('编辑绑定已停用渠道的智能体：渠道下拉下提示该渠道已停用', async () => {
    // 渠道被停用后不在可用列表里（列表只列启用的），表单里 providerId 悬空：
    // 不提示的话用户只看到模型下拉莫名变空
    const wrapper = mountForm({
      ...AGENT,
      modelConfig: { ...AGENT.modelConfig, providerId: 'p-gone', modelId: 'glm-4-plus' },
    })
    await wrapper.vm.$nextTick()

    const hint = wrapper.find('[data-testid="agent-provider-disabled"]')
    expect(hint.exists()).toBe(true)
    expect(hint.text()).toContain('该渠道已停用')
  })

  it('新建智能体（未选渠道）不显示停用提示', async () => {
    const wrapper = mountForm(null)
    await wrapper.vm.$nextTick()

    expect(wrapper.find('[data-testid="agent-provider-disabled"]').exists()).toBe(false)
  })
})
