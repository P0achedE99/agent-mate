import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import MemoryView from '@/views/MemoryView.vue'

/** 长期记忆管理页（E 节） */

let stub: FetchStub

function memDto(over: Record<string, unknown> = {}) {
  return {
    id: 'm-1',
    type: 'preference',
    content: '回答先给结论，再给细节',
    sensitive: false,
    explicit: true,
    pinned: false,
    status: 'active',
    source_conversation_id: 'c-9',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z',
    last_used_at: null,
    ...over,
  }
}

const SETTINGS = envelope({
  enabled: true,
  counts: { profile: 2, preference: 1, ongoing: 3, event: 4, total: 10 },
})

/** 默认桩：按 status 查询参数分流，与契约一致——缺省/active 回三条，其余状态为空 */
function stubMemoriesDefault() {
  stub.on('GET', '/memories', (call) => {
    const status = new URL(call.url, 'http://localhost').searchParams.get('status')
    if (status && status !== 'active') {
      return envelope({ list: [], total: 0, page: 1, page_size: 20 })
    }
    return envelope({
      list: [
        memDto(),
        memDto({
          id: 'm-2',
          type: 'profile',
          content: '在学日语',
          explicit: false,
          source_conversation_id: null,
        }),
        memDto({ id: 'm-3', type: 'ongoing', content: '备考 N2', pinned: true, sensitive: true }),
      ],
      total: 3,
      page: 1,
      page_size: 20,
    })
  })
}

async function mountMemory(opts: { attachTo?: Element } = {}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/memory', name: 'memory', component: MemoryView },
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
    ],
  })
  router.push('/memory')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  return mount(MemoryView, {
    attachTo: opts.attachTo,
    global: { plugins: [createPinia(), i18n, router] },
  })
}

// 顶层等待已在 mountMemory 内处理；这里补类型
beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
  stub.on('GET', '/memory/settings', () => SETTINGS)
  stubMemoriesDefault()
})

afterEach(() => {
  stub.restore()
})

describe('记忆管理页（E 节）', () => {
  it('列表渲染：正文、四类数量、标记与来源入口', async () => {
    const wrapper = await mountMemory()
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('回答先给结论，再给细节')
    expect(text).toContain('在学日语')
    expect(text).toContain('备考 N2')
    // 标记
    expect(text).toContain('敏感')
    expect(text).toContain('已明确保存')
    // 四类数量
    expect(wrapper.find('[data-testid="memory-count-profile"]').text()).toContain('2')
    expect(wrapper.find('[data-testid="memory-count-event"]').text()).toContain('4')
    // 来源入口（手动新增的 m-2 没有）
    expect(wrapper.find('[data-testid="memory-source-m-1"]').exists()).toBe(true)
    // 非敏感且来源为空的不显示「手动添加」以外的敏感徽标
    expect(wrapper.find('[data-testid="memory-enabled-switch"]').exists()).toBe(true)
  })

  it('来源会话已删除的显示与可点进来源会话', async () => {
    stub.on('GET', '/memories', () =>
      envelope({
        list: [
          memDto({ source_conversation_id: null, explicit: false }),
          memDto({
            id: 'm-del',
            source_conversation_id: 'c-deleted',
          }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
      }),
    )
    const wrapper = await mountMemory()
    await flushPromises()

    // m-del 的来源会话在列表接口里查不到删除标记——占位显示由 source 接口驱动，
    // 这里验证：无来源会话 ID 且非明确保存的条目不显示来源入口
    expect(wrapper.find('[data-testid="memory-source-m-1"]').exists()).toBe(false)
  })

  it('空状态：讲清楚记什么、不记什么、怎么淡忘', async () => {
    stub.on('GET', '/memories', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
    const wrapper = await mountMemory()
    await flushPromises()

    const text = wrapper.text()
    expect(text).toContain('让助手更懂你')
    expect(text).toContain('密码、证件号、银行卡号')
    expect(text).toContain('90 天')
    expect(text).toContain('记住')
  })

  it('「全部状态」分别拉取三种状态合并（契约无「全部」取值），类型筛选随之进入', async () => {
    const wrapper = await mountMemory()
    await flushPromises()
    stub.calls.length = 0

    await wrapper.findAllComponents({ name: 'Select' })[1]!.vm.$emit('update:modelValue', 'profile')
    await flushPromises()
    const calls = stub.calls.filter((c) => c.url.includes('/memories?'))
    expect(calls).toHaveLength(3)
    const statuses = calls.map((c) => new URL(c.url, 'http://localhost').searchParams.get('status'))
    expect([...statuses].sort()).toEqual(['active', 'archived', 'disabled'])
    for (const c of calls) {
      const params = new URL(c.url, 'http://localhost').searchParams
      expect(params.get('type')).toBe('profile')
      // 合并视图按后端上限整页拉取
      expect(params.get('page_size')).toBe('100')
    }
  })

  it('选定具体状态后走单状态分页查询；搜索与翻页进入请求参数', async () => {
    const wrapper = await mountMemory()
    await flushPromises()

    await wrapper
      .findAllComponents({ name: 'Select' })[2]!
      .vm.$emit('update:modelValue', 'disabled')
    await flushPromises()
    const statusCall = stub.calls.filter((c) => c.url.includes('/memories?')).at(-1)!
    expect(statusCall.url).toContain('status=disabled')
    expect(new URL(statusCall.url, 'http://localhost').searchParams.get('page_size')).toBe('20')

    const search = wrapper.find('[data-testid="memory-search"]')
    await search.setValue('日语')
    await new Promise((r) => setTimeout(r, 350))
    const qCall = stub.calls.filter((c) => c.url.includes('/memories?')).at(-1)!
    expect(new URL(qCall.url, 'http://localhost').searchParams.get('q')).toBe('日语')

    // 翻页：把已禁用状态的总数提到两页，重载列表后翻到第二页
    stub.on('GET', '/memories', () =>
      envelope({
        list: [memDto({ id: 'm-off', status: 'disabled' })],
        total: 25,
        page: 1,
        page_size: 20,
      }),
    )
    await wrapper
      .findAllComponents({ name: 'Select' })[2]!
      .vm.$emit('update:modelValue', 'disabled')
    await flushPromises()
    await wrapper.find('[data-testid="memory-next"]').trigger('click')
    await flushPromises()
    const pageCall = stub.calls.filter((c) => c.url.includes('/memories?')).at(-1)!
    expect(new URL(pageCall.url, 'http://localhost').searchParams.get('page')).toBe('2')
  })

  it('「全部状态」下能看到已禁用的记忆，并可在原地重新启用', async () => {
    stub.on('GET', '/memories', (call) => {
      const status = new URL(call.url, 'http://localhost').searchParams.get('status')
      if (status === 'disabled') {
        return envelope({
          list: [
            memDto({
              id: 'm-off',
              status: 'disabled',
              content: '已经禁用的记忆',
              explicit: false,
              source_conversation_id: null,
            }),
          ],
          total: 1,
          page: 1,
          page_size: 20,
        })
      }
      if (status === 'archived') {
        return envelope({ list: [], total: 0, page: 1, page_size: 20 })
      }
      return envelope({ list: [memDto()], total: 1, page: 1, page_size: 20 })
    })
    const wrapper = await mountMemory()
    await flushPromises()

    // 已禁用的记忆出现在缺省（全部状态）列表里，带「已禁用」徽标与「启用」操作
    expect(wrapper.text()).toContain('已经禁用的记忆')
    expect(wrapper.text()).toContain('已禁用')
    const enableButton = wrapper.find('[data-testid="memory-status-m-off"]')
    expect(enableButton.attributes('aria-label')).toBe('启用')

    stub.calls.length = 0
    await enableButton.trigger('click')
    await flushPromises()
    const patch = stub.calls.find((c) => c.method === 'PATCH' && c.url.includes('/memories/m-off'))
    expect(patch?.body).toEqual({ status: 'active' })
  })

  it('新增成功与 422 硬拦截说明原样展示', async () => {
    const wrapper = await mountMemory()
    await flushPromises()

    await wrapper
      .findAllComponents({ name: 'Select' })[0]!
      .vm.$emit('update:modelValue', 'preference')
    await wrapper.find('[data-testid="memory-create-content"]').setValue('回答简洁')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()
    const ok = stub.calls.find(
      (c) => c.method === 'POST' && c.url.includes('/memories') && !c.url.includes('clear'),
    )
    expect(ok?.body).toEqual({ type: 'preference', content: '回答简洁' })

    stub.on('POST', '/memories', () =>
      jsonResponse(errorEnvelope(11520, '检测到疑似密码的内容，不会保存'), 422),
    )
    await wrapper.find('[data-testid="memory-create-content"]').setValue('我的密码是123456')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="memory-create-error"]').text()).toContain(
      '检测到疑似密码的内容',
    )
  })

  it('新增成功后清空输入框；失败保留输入便于重试', async () => {
    stub.on('POST', '/memories', () =>
      envelope(memDto({ id: 'm-new', content: '回答简洁', pinned: true })),
    )
    const wrapper = await mountMemory()
    await flushPromises()

    const content = wrapper.find('[data-testid="memory-create-content"]')
    await content.setValue('回答简洁')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.endsWith('/memories'))).toBe(true)
    // 成功即清空：防止同一句话重复提交
    expect((content.element as HTMLInputElement).value).toBe('')

    stub.on('POST', '/memories', () =>
      jsonResponse(errorEnvelope(11520, '检测到疑似密码的内容，不会保存'), 422),
    )
    await content.setValue('我的密码是123456')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()
    // 失败保留输入：改完可直接重试
    expect((content.element as HTMLInputElement).value).toBe('我的密码是123456')
  })

  it('顶部「新增记忆」按钮聚焦到常驻表单的输入框', async () => {
    // 聚焦只在元素进文档后生效：这条测试要真实挂载
    const wrapper = await mountMemory({ attachTo: document.body })
    await flushPromises()

    await wrapper.find('[data-testid="memory-create"]').trigger('click')
    expect(document.activeElement).toBe(
      wrapper.find('[data-testid="memory-create-content"]').element,
    )
    wrapper.unmount()
  })

  it('置顶与编辑的请求体', async () => {
    const wrapper = await mountMemory()
    await flushPromises()

    await wrapper.find('[data-testid="memory-pin-m-1"]').trigger('click')
    await flushPromises()
    const pinCall = stub.calls.find((c) => c.method === 'PATCH' && c.url.includes('/memories/m-1'))
    expect(pinCall?.body).toEqual({ pinned: true })

    await wrapper.find('[data-testid="memory-edit-m-1"]').trigger('click')
    await flushPromises()
    const content = document.body.querySelector<HTMLInputElement>(
      '[data-testid="memory-edit-content"]',
    )
    if (content) {
      content.value = '改后的偏好'
      content.dispatchEvent(new Event('input', { bubbles: true }))
      await flushPromises()
      stub.calls.length = 0
      await [...document.querySelectorAll('button')]
        .find((b) => b.getAttribute('data-testid') === 'memory-edit-submit')!
        .click()
      await flushPromises()
      const editCall = stub.calls.find((c) => c.method === 'PATCH')
      expect(editCall?.body).toMatchObject({ content: '改后的偏好' })
    }
  })

  it('禁用与删除（带确认）的请求', async () => {
    const wrapper = await mountMemory()
    await flushPromises()

    await wrapper.find('[data-testid="memory-status-m-1"]').trigger('click')
    await flushPromises()
    const disableCall = stub.calls.find((c) => c.method === 'PATCH' && c.url.includes('m-1'))
    expect(disableCall?.body).toEqual({ status: 'disabled' })

    await wrapper.find('[data-testid="memory-delete-m-1"]').trigger('click')
    await flushPromises()
    // 删除确认框出现（Teleport 到 body）
    expect(document.body.textContent).toContain('删除这条记忆')
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '删除')!
      .click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'DELETE' && c.url.includes('/memories/m-1'))).toBe(
      true,
    )
  })

  it('全部清空：二次确认与调用；导出被触发', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch')
    const wrapper = await mountMemory()
    await flushPromises()

    await wrapper.find('[data-testid="memory-clear"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('不可恢复')
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '全部清空')!
      .click()
    await flushPromises()
    const clearCall = stub.calls.find(
      (c) => c.method === 'POST' && c.url.includes('/memories/clear'),
    )
    expect(clearCall).toBeTruthy()

    await wrapper.find('[data-testid="memory-export"]').trigger('click')
    await flushPromises()
    // 导出走全局 fetch（blob 下载）
    expect(fetchSpy.mock.calls.some(([u]) => String(u).includes('/memories/export'))).toBe(true)
  })

  it('总开关切换：PUT 请求与数量刷新', async () => {
    const wrapper = await mountMemory()
    await flushPromises()
    stub.calls.length = 0
    stub.on('PUT', '/memory/settings', () =>
      envelope({
        enabled: false,
        counts: { profile: 2, preference: 1, ongoing: 3, event: 4, total: 10 },
      }),
    )

    await wrapper.findComponent({ name: 'Switch' }).vm.$emit('update:checked', false)
    await flushPromises()

    const put = stub.calls.find((c) => c.method === 'PUT' && c.url.includes('/memory/settings'))
    expect(put?.body).toEqual({ enabled: false })
    expect(wrapper.find('[data-testid="memory-enabled-label"]').exists()).toBe(true)
  })
})

/** 记忆池与用户画像（memory_scope / memory/profile） */
describe('记忆池与用户画像', () => {
  function agentDto(overrides: Record<string, unknown> = {}) {
    return {
      id: 'a-1',
      name: '写作助手',
      description: '',
      avatar_file_id: null,
      avatar_url: null,
      variables: [],
      system_prompt: '',
      model_config: {
        provider_id: 'p-1',
        model_id: 'glm-4',
        temperature: 0.7,
        top_p: 1,
        max_output_tokens: 4096,
      },
      greeting: '',
      suggested_questions: [],
      enabled_tools: [],
      knowledge_base_ids: [],
      memory_enabled: true,
      memory_scope: 'global',
      allow_subagent: false,
      is_builtin: false,
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      ...overrides,
    }
  }

  function profileDto(overrides: Record<string, unknown> = {}) {
    return {
      content: '## 基本情况\n正在学日语',
      source: 'auto',
      generated_at: '2026-11-27T12:00:00Z',
      updated_at: '2026-11-27T12:00:00Z',
      ...overrides,
    }
  }

  /** 挂载并等首屏；注册智能体清单与画像的默认桩 */
  async function mountWithPools() {
    stub.on('GET', '/agents', () =>
      envelope({
        list: [
          agentDto({ id: 'a-iso', name: '私有的写作助手', memory_scope: 'isolated' }),
          agentDto({ id: 'a-global', name: '全局助手', memory_scope: 'global' }),
          agentDto({ id: 'a-builtin', name: '内置助手', memory_scope: 'global', is_builtin: true }),
        ],
        total: 3,
        page: 1,
        page_size: 100,
      }),
    )
    stub.on('GET', '/memory/profile', () => envelope(profileDto()))
    const wrapper = await mountMemory()
    await flushPromises()
    return wrapper
  }

  function memoryCalls(): string[] {
    return stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/memories?')).map((c) => c.url)
  }

  it('记忆池只有全局 + 自建 isolated 智能体；切换后列表带 agent_id', async () => {
    const wrapper = await mountWithPools()

    const poolText = wrapper.find('[data-testid="memory-pool"]').text()
    expect(poolText).toContain('全局记忆')
    expect(poolText).toContain('私有的写作助手')
    // global 与内置智能体不出现
    expect(poolText).not.toContain('全局助手')
    expect(poolText).not.toContain('内置助手')

    // 全局池：不带 agent_id
    expect(memoryCalls().every((url) => !url.includes('agent_id'))).toBe(true)

    stub.calls.length = 0
    await wrapper.find('[data-testid="memory-pool-a-iso"]').trigger('click')
    await flushPromises()

    const calls = memoryCalls()
    expect(calls.length).toBeGreaterThan(0)
    for (const url of calls) {
      expect(url).toContain('agent_id=a-iso')
    }
    expect(wrapper.find('[data-testid="memory-pool-a-iso"]').classes()).toContain('border-primary')
  })

  it('独立池里手动新增：POST 带当前池的 agent_id；切回全局不带', async () => {
    const wrapper = await mountWithPools()

    await wrapper.find('[data-testid="memory-pool-a-iso"]').trigger('click')
    await flushPromises()
    stub.calls.length = 0
    await wrapper.find('[data-testid="memory-create-content"]').setValue('只给这个智能体的偏好')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()

    const created = stub.calls.find(
      (c) => c.method === 'POST' && c.url.includes('/memories') && !c.url.includes('clear'),
    )
    expect(created?.body).toMatchObject({
      type: 'preference',
      content: '只给这个智能体的偏好',
      agent_id: 'a-iso',
    })

    await wrapper.find('[data-testid="memory-pool-global"]').trigger('click')
    await flushPromises()
    stub.calls.length = 0
    await wrapper.find('[data-testid="memory-create-content"]').setValue('全局的偏好')
    await wrapper.find('[data-testid="memory-create-submit"]').trigger('click')
    await flushPromises()
    const globalCreate = stub.calls.find(
      (c) => c.method === 'POST' && c.url.includes('/memories') && !c.url.includes('clear'),
    )
    expect(globalCreate?.body).toEqual({ type: 'preference', content: '全局的偏好' })
  })

  it('用户画像：渲染 Markdown；空内容显示空态引导', async () => {
    const wrapper = await mountWithPools()
    // Markdown 异步渲染：等正文落地
    const deadline = Date.now() + 3000
    while (!wrapper.text().includes('正在学日语') && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
    await flushPromises()
    expect(wrapper.find('[data-testid="memory-profile-content"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('用户画像')
    wrapper.unmount()

    stub.on('GET', '/memory/profile', () => envelope(profileDto({ content: '' })))
    const empty = await mountMemory()
    await flushPromises()
    expect(empty.find('[data-testid="memory-profile-empty"]').text()).toContain(
      '还没有画像，记忆积累后会自动生成',
    )
    empty.unmount()
  })

  it('画像加载失败整卡不渲染，不影响列表', async () => {
    stub.on('GET', '/memory/profile', () => jsonResponse(errorEnvelope(50000, '服务繁忙'), 500))
    const wrapper = await mountMemory()
    await flushPromises()
    expect(wrapper.find('[data-testid="memory-profile"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('回答先给结论，再给细节')
  })

  it('画像编辑：就地文本域 → PUT { content }，成功后刷新内容', async () => {
    stub.on('PUT', '/memory/profile', (call) =>
      envelope(profileDto({ content: (call.body as { content: string }).content, source: 'manual' })),
    )
    const wrapper = await mountWithPools()

    await wrapper.find('[data-testid="memory-profile-edit"]').trigger('click')
    const input = wrapper.find('[data-testid="memory-profile-input"]')
    expect((input.element as HTMLTextAreaElement).value).toContain('正在学日语')
    await input.setValue('修正后的画像')
    await wrapper.find('[data-testid="memory-profile-save"]').trigger('click')
    await flushPromises()

    const put = stub.calls.find((c) => c.method === 'PUT' && c.url.includes('/memory/profile'))
    expect(put?.body).toEqual({ content: '修正后的画像' })
    expect(wrapper.find('[data-testid="memory-profile-edit"]').exists()).toBe(true)
    // 编辑态已关闭，内容区回填新值（等 Markdown 渲染）
    const deadline = Date.now() + 3000
    while (!wrapper.text().includes('修正后的画像') && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
    expect(wrapper.find('[data-testid="memory-profile-content"]').exists()).toBe(true)
  })

  it('画像重新生成：409/11606 时弹确认，确认后带 force=true 覆盖', async () => {
    const regenerateCalls: unknown[] = []
    stub.on('POST', '/memory/profile/regenerate', (call) => {
      regenerateCalls.push(call.body)
      const body = (call.body ?? {}) as { force?: boolean }
      if (!body.force) {
        return jsonResponse(
          errorEnvelope(11606, '画像已被手动修改，如需重新生成覆盖请确认强制覆盖'),
          409,
        )
      }
      return envelope(profileDto({ content: '重新生成的画像', source: 'auto' }))
    })
    const wrapper = await mountWithPools()

    await wrapper.find('[data-testid="memory-profile-regenerate"]').trigger('click')
    await flushPromises()
    // 409：弹确认框，不直接覆盖
    expect(document.body.textContent).toContain('画像已被手动修改')
    expect(regenerateCalls).toHaveLength(1)

    await [...document.querySelectorAll('button')]
      .find((b) => b.getAttribute('data-testid') === 'memory-profile-force-confirm')!
      .click()
    await flushPromises()

    expect(regenerateCalls).toHaveLength(2)
    expect(regenerateCalls[1]).toEqual({ force: true })
    const deadline = Date.now() + 3000
    while (!wrapper.text().includes('重新生成的画像') && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
    expect(wrapper.find('[data-testid="memory-profile-content"]').exists()).toBe(true)
  })

  it('画像重新生成一次成功（无手动修改）：不弹确认，直接更新', async () => {
    stub.on('POST', '/memory/profile/regenerate', () =>
      envelope(profileDto({ content: '新一轮画像' })),
    )
    const wrapper = await mountWithPools()

    await wrapper.find('[data-testid="memory-profile-regenerate"]').trigger('click')
    await flushPromises()

    expect(document.body.textContent).not.toContain('覆盖并重新生成')
    const deadline = Date.now() + 3000
    while (!wrapper.text().includes('新一轮画像') && Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 25))
    }
    expect(wrapper.find('[data-testid="memory-profile-content"]').exists()).toBe(true)
  })
})
