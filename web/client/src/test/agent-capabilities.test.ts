import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import { toast } from 'vue-sonner'
import {
  envelope,
  errorEnvelope,
  installFetchStub,
  jsonResponse,
  type FetchCall,
  type FetchStub,
} from './helpers'

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import {
  apiExportAgent,
  downloadAgentExport,
  mapAgent,
  parseContentDispositionFilename,
  readAgentExportFile,
  type Agent,
} from '@/api/agents'
import { sanitizeDownloadName } from '@/lib/filename'
import { DOWNLOAD_REVOKE_DELAY_MS } from '@/lib/download'
import AgentForm from '@/components/agents/AgentForm.vue'
import AgentEditView from '@/views/AgentEditView.vue'
import AgentsView from '@/views/AgentsView.vue'

/** 把 DTO 转成客户端模型（AgentForm 接收的是驼峰 Agent） */
function agentModel(overrides: Record<string, unknown> = {}): Agent {
  return mapAgent(agentDto(overrides) as Parameters<typeof mapAgent>[0])
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

function kbDto(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    name: `知识库-${id}`,
    description: `${id} 的描述`,
    visibility: 'private',
    embedding: { provider_id: 'p-1', model: 'embedding-1' },
    chunking: { strategy: 'fixed', chunk_size: 800, overlap: 120, separator: '\n\n' },
    rerank: false,
    is_owner: true,
    document_count: 0,
    chunk_count: 0,
    document_status_counts: { pending: 0, processing: 0, ready: 0, failed: 0 },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

function agentDto(overrides: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '写作助手',
    description: '',
    avatar_file_id: null,
    avatar_url: null,
    theme_color: null,
    variables: [],
    system_prompt: '你是写作助手',
    model_config: {
      provider_id: 'p-1',
      model_id: 'glm-4',
      temperature: 0.7,
      top_p: 1,
      max_output_tokens: 4096,
    },
    greeting: '',
    suggested_questions: [],
    enabled_tools: ['web_search', 'knowledge_search'],
    knowledge_base_ids: ['kb-1'],
    memory_enabled: true,
    memory_scope: 'global',
    tone: null,
    tone_custom: '',
    allow_subagent: false,
    is_builtin: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

function stubKnowledgeBases(stub: FetchStub, list: ReturnType<typeof kbDto>[]) {
  stub.on('GET', '/knowledge-bases', () =>
    envelope({ list, total: list.length, page: 1, page_size: 100 }),
  )
}

/** fetch 桩记录的 body 是 unknown：统一收窄成对象再断言 */
function bodyOf(call: FetchCall | undefined): Record<string, unknown> {
  return (call?.body ?? {}) as Record<string, unknown>
}

async function mountForm(stub: FetchStub, props: { agent: Agent | null; chatProviders: never[] }) {
  const wrapper = mount(AgentForm, {
    props,
    global: { plugins: [createPinia(), i18n] },
  })
  await flushPromises()
  void stub
  return wrapper
}

function checkKbOption(wrapper: ReturnType<typeof mount>, kbId: string) {
  const label = wrapper.find(`[data-testid="agent-kb-option-${kbId}"]`)
  const input = label.find('input[type="checkbox"]')
  return input.setValue(true)
}

beforeEach(() => {
  document.body.innerHTML = ''
})

afterEach(() => {
  vi.restoreAllMocks()
})

// ---------------------------------------------------------------------------
// AgentForm：能力字段（C5）
// ---------------------------------------------------------------------------

describe('智能体表单：能力字段（C5）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.on('POST', '/agents', () => envelope(agentDto()))
    stub.on('PATCH', '/agents/a-1', () => envelope(agentDto()))
  })

  afterEach(() => {
    stub.restore()
  })

  it('新建请求体带 knowledge_base_ids / memory_enabled / allow_subagent，且默认勾选全部内置工具', async () => {
    stubKnowledgeBases(stub, [kbDto('kb-1'), kbDto('kb-2', { is_owner: false, visibility: 'shared' })])
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    // 知识库列表来自 GET /knowledge-bases（scope 缺省即 all，首页全量一页）
    expect(
      stub.calls.some(
        (c) =>
          c.url.startsWith('/api/v1/knowledge-bases?') &&
          c.url.includes('page=1') &&
          c.url.includes('page_size=100'),
      ),
    ).toBe(true)
    // 共享库标「共享」
    expect(wrapper.text()).toContain('共享')

    await checkKbOption(wrapper, 'kb-1')
    await checkKbOption(wrapper, 'kb-2')
    // 打开两个开关
    await wrapper.find('[data-testid="agent-memory-switch"]').trigger('click')
    await wrapper.find('[data-testid="agent-subagent-switch"]').trigger('click')

    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(call).toBeTruthy()
    expect(bodyOf(call)).toMatchObject({
      name: '写作助手',
      knowledge_base_ids: ['kb-1', 'kb-2'],
      memory_enabled: false,
      allow_subagent: true,
    })
    // 六个内置工具默认全部勾选（含 knowledge_search）
    expect(bodyOf(call).enabled_tools).toEqual(
      expect.arrayContaining([
        'web_search',
        'fetch_url',
        'get_current_time',
        'calculator',
        'get_weather',
        'knowledge_search',
      ]),
    )
  })

  it('修改请求体带全部三个能力字段（关闭记忆、打开子 agent、替换挂载）', async () => {
    stubKnowledgeBases(stub, [kbDto('kb-1'), kbDto('kb-2')])
    const wrapper = await mountForm(stub, { agent: agentModel(), chatProviders: [] })

    // 已挂载 kb-1 显示为勾选；补挂 kb-2
    const kb1Input = wrapper.find('[data-testid="agent-kb-option-kb-1"] input')
    expect((kb1Input.element as HTMLInputElement).checked).toBe(true)
    await checkKbOption(wrapper, 'kb-2')
    // 关闭记忆、打开子 agent
    await wrapper.find('[data-testid="agent-memory-switch"]').trigger('click')
    await wrapper.find('[data-testid="agent-subagent-switch"]').trigger('click')

    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(call).toBeTruthy()
    expect(bodyOf(call)).toMatchObject({
      knowledge_base_ids: ['kb-1', 'kb-2'],
      memory_enabled: false,
      allow_subagent: true,
    })
    // 原有工具保留，不因默认勾选被放大
    expect(bodyOf(call).enabled_tools).toEqual(['web_search', 'knowledge_search'])
  })

  it('挂载超过 20 个被前端拦下：只保留 20 个并给出提示', async () => {
    stubKnowledgeBases(stub, Array.from({ length: 25 }, (_, i) => kbDto(`kb-${i + 1}`)))
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    const inputs = wrapper.findAll('[data-testid^="agent-kb-option-"] input[type="checkbox"]')
    expect(inputs).toHaveLength(25)
    for (const input of inputs) await input.setValue(true)

    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(bodyOf(call).knowledge_base_ids).toHaveLength(20)
    // 计数与上限提示
    expect(wrapper.text()).toContain('已选 20/20')
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('最多只能挂载 20 个知识库')
  })

  it('记忆范围：默认 global 随请求提交；选择独立记忆后请求体带 memory_scope: isolated', async () => {
    stubKnowledgeBases(stub, [])
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    // 默认全局记忆说明（外层 div 带稳定 testid）
    expect(wrapper.find('[data-testid="agent-memory-scope"]').text()).toContain(
      '所有用全局记忆的智能体共享',
    )

    await wrapper.find('#agent-name').setValue('写作助手')
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const createCall = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents')
    expect(bodyOf(createCall).memory_scope).toBe('global')

    // 切成独立记忆：说明随之切换，请求体带 isolated。
    // 表单 Select 顺序固定：渠道、模型、记忆范围（无渠道时前两个禁用但仍渲染）
    const selects = wrapper.findAllComponents({ name: 'Select' })
    expect(selects.length).toBeGreaterThanOrEqual(3)
    await selects[2]!.vm.$emit('update:modelValue', 'isolated')
    await flushPromises()
    expect(wrapper.find('[data-testid="agent-memory-scope"]').text()).toContain(
      '只属于这个智能体',
    )

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    // 第二次提交：取最后一次 POST（find 会拿到第一次的 global 提交）
    const call2 = stub.calls
      .filter((c) => c.method === 'POST' && c.url === '/api/v1/agents')
      .at(-1)
    expect(bodyOf(call2).memory_scope).toBe('isolated')
  })

  it('记忆范围编辑：回显 isolated 并随 PATCH 提交；内置智能体只读展示', async () => {
    stubKnowledgeBases(stub, [])
    const wrapper = await mountForm(stub, {
      agent: agentModel({ memory_scope: 'isolated' }),
      chatProviders: [],
    })

    // 编辑回显：说明是独立记忆口径
    expect(wrapper.find('[data-testid="agent-memory-scope"]').text()).toContain(
      '只属于这个智能体',
    )
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const patch = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(bodyOf(patch).memory_scope).toBe('isolated')
    wrapper.unmount()

    // 内置智能体恒为 global：选择器禁用 + 只读说明
    const builtin = await mountForm(stub, {
      agent: agentModel({ is_builtin: true, memory_scope: 'global' }),
      chatProviders: [],
    })
    const selects = builtin.findAllComponents({ name: 'Select' })
    expect(selects.length).toBeGreaterThanOrEqual(3)
    expect(selects[2]!.props('disabled')).toBe(true)
    expect(builtin.find('[data-testid="agent-memory-scope"]').text()).toContain(
      '内置智能体固定使用全局记忆',
    )
  })

  it('知识库列表加载失败不静默成空：显示原因，重试后加载成功', async () => {
    stub.on('GET', '/knowledge-bases', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500),
    )
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })
    expect(wrapper.text()).toContain('服务暂时不可用')

    // 后注册的处理器优先匹配：重试时列表正常返回
    stubKnowledgeBases(stub, [kbDto('kb-1')])
    wrapper.find('[data-testid="kb-reload"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="agent-kb-option-kb-1"]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('服务暂时不可用')
  })

  it('挂载了知识库但未启用「知识库检索」时出现提示，勾选后提示消失', async () => {
    stubKnowledgeBases(stub, [kbDto('kb-1')])
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    await checkKbOption(wrapper, 'kb-1')
    expect(wrapper.text()).not.toContain('未启用「知识库检索」工具')

    // 取消勾选 knowledge_search（标签为「知识库检索」）
    const toolCheckbox = wrapper
      .findAll('label')
      .find((l) => l.text().includes('知识库检索'))
    await toolCheckbox!.find('button, input').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="kb-search-tool-hint"]').exists()).toBe(true)

    // 重新勾选，提示消失
    await toolCheckbox!.find('button, input').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="kb-search-tool-hint"]').exists()).toBe(false)
  })

  it('已选满 20 个时点第 21 个：复选框保持未勾选，计数仍 20/20', async () => {
    stubKnowledgeBases(stub, Array.from({ length: 21 }, (_, i) => kbDto(`kb-${i + 1}`)))
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    const inputs = wrapper.findAll('[data-testid^="agent-kb-option-"] input[type="checkbox"]')
    expect(inputs).toHaveLength(21)
    for (let i = 0; i < 20; i += 1) await inputs[i]!.setValue(true)
    expect(wrapper.text()).toContain('已选 20/20')

    // 第 21 个被拦下：勾选态被回写为未勾选，而不是停在勾选态
    await inputs[20]!.setValue(true)
    expect((inputs[20]!.element as HTMLInputElement).checked).toBe(false)
    expect(wrapper.text()).toContain('已选 20/20')
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('最多只能挂载 20 个知识库')
  })

  it('失去访问权限的已挂载知识库显示「不可用」条目并可移除；保存发出剩余列表', async () => {
    stubKnowledgeBases(stub, [kbDto('kb-1')])
    const wrapper = await mountForm(stub, {
      agent: agentModel({ knowledge_base_ids: ['kb-1', 'kb-gone'] }),
      chatProviders: [],
    })

    // 「已选但列表里没有」的条目可见，且不自动剔除（分页截断时会误删合法选择）
    const gone = wrapper.find('[data-testid="agent-kb-unavailable-kb-gone"]')
    expect(gone.exists()).toBe(true)
    expect(gone.text()).toContain('不可用')

    // 手动移除后条目消失
    await wrapper.find('[data-testid="agent-kb-remove-kb-gone"]').trigger('click')
    expect(wrapper.find('[data-testid="agent-kb-unavailable-kb-gone"]').exists()).toBe(false)

    await wrapper.find('form').trigger('submit')
    await flushPromises()
    const call = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(call).toBeTruthy()
    expect(bodyOf(call).knowledge_base_ids).toEqual(['kb-1'])
  })

  it('修改时清空已挂载知识库：PATCH 发出 knowledge_base_ids 为 []', async () => {
    stubKnowledgeBases(stub, [kbDto('kb-1')])
    const wrapper = await mountForm(stub, { agent: agentModel(), chatProviders: [] })

    await wrapper.find('[data-testid="agent-kb-option-kb-1"] input').setValue(false)
    await wrapper.find('form').trigger('submit')
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'PATCH' && c.url === '/api/v1/agents/a-1')
    expect(bodyOf(call).knowledge_base_ids).toEqual([])
  })

  it('知识库列表按 total 续页取全（每页 100），不只取第 1 页', async () => {
    const all = Array.from({ length: 250 }, (_, i) => kbDto(`kb-${i + 1}`))
    stub.on('GET', '/knowledge-bases', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const page = Number(url.searchParams.get('page') ?? 1)
      return envelope({
        list: all.slice((page - 1) * 100, page * 100),
        total: all.length,
        page,
        page_size: 100,
      })
    })
    const wrapper = await mountForm(stub, { agent: null, chatProviders: [] })

    const kbCalls = stub.calls.filter((c) => c.url.startsWith('/api/v1/knowledge-bases'))
    expect(kbCalls).toHaveLength(3)
    expect(wrapper.findAll('[data-testid^="agent-kb-option-"]')).toHaveLength(250)
  })

  it('列表加载失败重试成功后，已挂载的知识库保持勾选', async () => {
    stub.on('GET', '/knowledge-bases', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500),
    )
    const wrapper = await mountForm(stub, { agent: agentModel(), chatProviders: [] })
    expect(wrapper.text()).toContain('服务暂时不可用')

    // 后注册的处理器优先匹配：重试时列表正常返回
    stub.on('GET', '/knowledge-bases', () =>
      envelope({ list: [kbDto('kb-1')], total: 1, page: 1, page_size: 100 }),
    )
    wrapper.find('[data-testid="kb-reload"]').trigger('click')
    await flushPromises()

    const input = wrapper.find('[data-testid="agent-kb-option-kb-1"] input')
    expect((input.element as HTMLInputElement).checked).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// 导出（C6）：文件名解析与下载
// ---------------------------------------------------------------------------

describe('智能体导出（C6）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
  })

  afterEach(() => {
    stub.restore()
  })

  const DOC = {
    format: 'agentmate.agent' as const,
    version: 1 as const,
    exported_at: '2026-03-01T00:00:00Z',
    agent: { name: '翻译助手', system_prompt: '你是一个翻译助手' },
  }

  it('解析 Content-Disposition：优先 RFC 5987 的 filename*，退回 filename', () => {
    expect(
      parseContentDispositionFilename(
        `attachment; filename="agent-8f3a2b1c.json"; filename*=UTF-8''agent-%E7%BF%BB%E8%AF%91%E5%8A%A9%E6%89%8B.json`,
      ),
    ).toBe('agent-翻译助手.json')
    expect(parseContentDispositionFilename('attachment; filename="agent-abc.json"')).toBe(
      'agent-abc.json',
    )
    expect(parseContentDispositionFilename('attachment; filename=agent-abc.json')).toBe(
      'agent-abc.json',
    )
    expect(parseContentDispositionFilename(null)).toBeNull()
    expect(parseContentDispositionFilename('attachment')).toBeNull()
  })

  it('导出请求返回文档与响应头里的文件名', async () => {
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
    stub.on('GET', '/agents/a-1/export', () =>
      new Response(JSON.stringify(DOC), {
        status: 200,
        headers: {
          'Content-Type': 'application/json',
          'Content-Disposition': `attachment; filename="agent-abc12345.json"; filename*=UTF-8''agent-%E7%BF%BB%E8%AF%91%E5%8A%A9%E6%89%8B.json`,
        },
      }),
    )

    const file = await apiExportAgent('a-1')
    expect(file.document).toEqual(DOC)
    expect(file.filename).toBe('agent-翻译助手.json')

    // 解析不了文件名时返回 null，由调用方兜底 agent-<名称>.json
    stub.on('GET', '/agents/a-2/export', () =>
      new Response(JSON.stringify(DOC), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    )
    const fallback = await apiExportAgent('a-2')
    expect(fallback.filename).toBeNull()
  })

  it('downloadAgentExport 清洗文件名触发下载，revokeObjectURL 延迟释放', async () => {
    vi.useFakeTimers()
    try {
      const created: { name: string }[] = []
      const revokeSpy = vi.fn()
      Object.defineProperty(URL, 'createObjectURL', {
        configurable: true,
        value: vi.fn(() => 'blob:mock'),
      })
      Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: revokeSpy })
      const clickSpy = vi
        .spyOn(HTMLAnchorElement.prototype, 'click')
        .mockImplementation(function (this: HTMLAnchorElement) {
          created.push({ name: this.download })
        })

      // 含路径分隔符与 Windows 保留字符的名字在下载前被清洗
      downloadAgentExport(DOC, 'bad/name:with*chars?.json')
      expect(created).toEqual([{ name: 'badnamewithchars.json' }])
      expect(clickSpy).toHaveBeenCalled()
      // 立即释放会让部分浏览器取消还没接管的下载：到延迟点才释放
      expect(revokeSpy).not.toHaveBeenCalled()
      vi.advanceTimersByTime(DOWNLOAD_REVOKE_DELAY_MS)
      expect(revokeSpy).toHaveBeenCalledWith('blob:mock')
    } finally {
      vi.useRealTimers()
    }
  })

  it('清洗正常名字不受影响；空名兜底 agent.json', () => {
    expect(sanitizeDownloadName('agent-翻译助手.json')).toBe('agent-翻译助手.json')
    expect(sanitizeDownloadName('  agent-abc.json  ')).toBe('agent-abc.json')
    expect(sanitizeDownloadName('a/b\\c:d*e?f"g<h>i|j.json')).toBe('abcdefghij.json')
    expect(sanitizeDownloadName('bad\u0007name.json')).toBe('badname.json')
    expect(sanitizeDownloadName('')).toBe('agent.json')
    expect(sanitizeDownloadName('///')).toBe('agent.json')
    expect(sanitizeDownloadName(null)).toBe('agent.json')
  })
})

// ---------------------------------------------------------------------------
// 导入（C6）：列表页入口
// ---------------------------------------------------------------------------

async function pickImportFile(wrapper: ReturnType<typeof mount>, content: string, name = 'agent.json') {
  const input = wrapper.find('[data-testid="agent-import-input"]')
  const file = new File([content], name, { type: 'application/json' })
  Object.defineProperty(input.element, 'files', { value: [file] })
  await input.trigger('change')
  // FileReader 的 load 是宏任务，导入链路（读文件 → 校验 → 请求）要几个事件循环回合
  for (let i = 0; i < 4; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0))
    await flushPromises()
  }
}

describe('智能体导入（C6）', () => {
  let stub: FetchStub
  let router: ReturnType<typeof createRouter>

  beforeEach(() => {
    stub = installFetchStub()
    stub.on('GET', '/agents', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
    stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
    router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents', name: 'agents', component: AgentsView },
        {
          path: '/agents/:id',
          name: 'agent-detail',
          component: { template: '<div />' },
        },
        { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
      ],
    })
  })

  afterEach(() => {
    stub.restore()
  })

  async function mountView() {
    await router.push('/')
    await router.isReady()
    const pushSpy = vi.spyOn(router, 'push')
    const wrapper = mount(AgentsView, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    return { wrapper, pushSpy }
  }

  const DOC = JSON.stringify({
    format: 'agentmate.agent',
    version: 1,
    exported_at: '2026-03-01T00:00:00Z',
    agent: { name: '翻译助手', system_prompt: '你是一个翻译助手' },
  })

  it('合法文件：POST /agents/import，成功提示并跳到新智能体的编辑页', async () => {
    stub.on('POST', '/agents/import', () => envelope(agentDto({ id: 'a-new', name: '翻译助手' })))
    const { wrapper, pushSpy } = await mountView()

    await pickImportFile(wrapper, DOC)

    const call = stub.calls.find((c) => c.method === 'POST' && c.url === '/api/v1/agents/import')
    expect(call).toBeTruthy()
    expect(bodyOf(call).format).toBe('agentmate.agent')
    expect((bodyOf(call).agent as { name: string }).name).toBe('翻译助手')
    expect(toast.success).toHaveBeenCalledWith('已导入为「翻译助手」，现在可以编辑')
    expect(pushSpy).toHaveBeenCalledWith({ name: 'agent-detail', params: { id: 'a-new' } })
  })

  it('非法 JSON：页内 Alert 给出中文说明，不发请求', async () => {
    const { wrapper, pushSpy } = await mountView()
    await pickImportFile(wrapper, '这不是 JSON')

    expect(wrapper.find('[data-testid="agent-import-error"]').text()).toContain(
      '文件不是合法的 JSON，无法导入',
    )
    expect(stub.calls.some((c) => c.url.endsWith('/agents/import'))).toBe(false)
    expect(pushSpy).not.toHaveBeenCalled()
  })

  it('format 不匹配：页内 Alert 给出中文说明，不发请求', async () => {
    const { wrapper } = await mountView()
    await pickImportFile(wrapper, JSON.stringify({ format: 'other.tool', version: 1, agent: {} }))
    expect(wrapper.find('[data-testid="agent-import-error"]').text()).toContain(
      '导入文件不是有效的智能体导出文件',
    )
    expect(stub.calls.some((c) => c.url.endsWith('/agents/import'))).toBe(false)
  })

  it('后端拒绝（版本不匹配等）：把后端的中文说明显示在页内 Alert', async () => {
    stub.on('POST', '/agents/import', () =>
      jsonResponse(errorEnvelope(11411, '导入文件版本不受支持，请先升级后再导入'), 422),
    )
    const { wrapper, pushSpy } = await mountView()
    await pickImportFile(wrapper, DOC)

    expect(wrapper.find('[data-testid="agent-import-error"]').text()).toContain(
      '导入文件版本不受支持，请先升级后再导入',
    )
    expect(pushSpy).not.toHaveBeenCalled()
  })

  it('超过 1 MB 的文件在读取前拦截：页内 Alert 说明，不发请求', async () => {
    const { wrapper } = await mountView()
    const input = wrapper.find('[data-testid="agent-import-input"]')
    const file = new File(['x'.repeat(1024 * 1024 + 1)], 'big.json', { type: 'application/json' })
    Object.defineProperty(input.element, 'files', { value: [file] })
    await input.trigger('change')
    await flushPromises()

    expect(wrapper.find('[data-testid="agent-import-error"]').text()).toContain('1 MB')
    expect(stub.calls.some((c) => c.url.endsWith('/agents/import'))).toBe(false)
  })

  it('带 BOM 的 UTF-8 导出文件可正常导入', async () => {
    stub.on('POST', '/agents/import', () => envelope(agentDto({ id: 'a-new', name: '翻译助手' })))
    const { wrapper, pushSpy } = await mountView()
    await pickImportFile(wrapper, `\uFEFF${DOC}`)

    expect(stub.calls.some((c) => c.url.endsWith('/agents/import'))).toBe(true)
    expect(pushSpy).toHaveBeenCalledWith({ name: 'agent-detail', params: { id: 'a-new' } })
  })
})

// ---------------------------------------------------------------------------
// readAgentExportFile：本地校验（导入前置）
// ---------------------------------------------------------------------------

describe('readAgentExportFile 前置校验', () => {
  it('通过校验返回文档；非法 JSON / format / version 分别给出说明', async () => {
    const ok = await readAgentExportFile(
      new File([JSON.stringify({ format: 'agentmate.agent', version: 1, agent: { name: 'x' } })], 'a.json'),
    )
    expect(ok.agent.name).toBe('x')

    await expect(
      readAgentExportFile(new File(['{oops'], 'a.json')),
    ).rejects.toMatchObject({ message: '文件不是合法的 JSON，无法导入' })
    await expect(
      readAgentExportFile(new File([JSON.stringify({ format: 'x', version: 1 })], 'a.json')),
    ).rejects.toMatchObject({ message: '导入文件不是有效的智能体导出文件' })
    await expect(
      readAgentExportFile(new File([JSON.stringify({ format: 'agentmate.agent', version: 2 })], 'a.json')),
    ).rejects.toMatchObject({ message: '导入文件版本不受支持，请先升级后再导入' })
  })

  it('带 BOM 的 UTF-8 文件正常解析', async () => {
    const ok = await readAgentExportFile(
      new File(['\uFEFF' + JSON.stringify({ format: 'agentmate.agent', version: 1, agent: { name: 'x' } })], 'bom.json'),
    )
    expect(ok.agent.name).toBe('x')
  })

  it('超过 1 MB 在读取前拦截（后端请求体同上限）', async () => {
    const big = new File(['x'.repeat(1024 * 1024 + 1)], 'big.json')
    await expect(readAgentExportFile(big)).rejects.toMatchObject({ code: 'import_too_large' })
  })
})

// ---------------------------------------------------------------------------
// 导出失败（C6 审查补充）：非 2xx 不落文件
// ---------------------------------------------------------------------------

describe('智能体导出失败', () => {
  it('导出接口非 2xx：不创建下载，给出错误说明', async () => {
    const stub = installFetchStub()
    stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 100 }))
    stub.on('GET', '/agents/a-1', () => envelope(agentDto()))
    stub.on('GET', '/agents/a-1/export', () =>
      jsonResponse(errorEnvelope(50000, '导出失败，请稍后再试'), 500),
    )
    const createSpy = vi.fn(() => 'blob:mock')
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createSpy })

    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/', name: 'home', component: { template: '<div />' } },
        { path: '/agents', name: 'agents', component: { template: '<div />' } },
        { path: '/agents/new', name: 'agent-new', component: { template: '<div />' } },
        { path: '/agents/:id', name: 'agent-detail', component: AgentEditView },
      ],
    })
    await router.push('/agents/a-1')
    await router.isReady()
    const wrapper = mount(AgentEditView, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()

    wrapper.find('[data-testid="agent-export"]').trigger('click')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('导出失败，请稍后再试')
    expect(createSpy).not.toHaveBeenCalled()
    stub.restore()
  })
})
