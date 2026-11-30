import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { Select } from '@/components/ui'
import KnowledgeListView from '@/views/knowledge/KnowledgeListView.vue'

/** 知识库列表页（M2A）：筛选请求、卡片渲染、新建载荷、409 级联删除、空态错误态 */

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

function kbDto(over: Record<string, unknown> = {}) {
  return {
    id: 'kb-1',
    name: '产品手册',
    description: '产品使用说明',
    visibility: 'private',
    embedding: { provider_id: 'p-1', model: 'text-embedding-3', dims: 1024 },
    chunking: { strategy: 'fixed', chunk_size: 800, overlap: 120, separator: '\n\n' },
    rerank: true,
    is_owner: true,
    document_count: 4,
    chunk_count: 40,
    document_status_counts: { pending: 1, processing: 1, ready: 2, failed: 1 },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z',
    ...over,
  }
}

function stubList(list: ReturnType<typeof kbDto>[]) {
  stub.on('GET', '/knowledge-bases', (call) => {
    const params = new URL(call.url, 'http://localhost').searchParams
    const scope = params.get('scope') ?? 'all'
    const q = params.get('q') ?? ''
    const filtered = list.filter((kb) => {
      if (scope === 'mine' && !kb.is_owner) return false
      if (scope === 'shared' && kb.visibility !== 'shared') return false
      if (q && !String(kb.name).includes(q) && !String(kb.description).includes(q)) return false
      return true
    })
    return envelope({ list: filtered, total: filtered.length, page: 1, page_size: 20 })
  })
}

async function mountList(query = '') {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/knowledge', name: 'knowledge', component: KnowledgeListView },
      { path: '/knowledge/:kbId', name: 'knowledge-detail', component: { template: '<div />' } },
    ],
  })
  await router.push(query ? `/knowledge?${query}` : '/knowledge')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(KnowledgeListView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

/** 对话框内容经 Teleport 挂到 body，从 document 侧查找控件 */
function bodyEl<T extends Element>(selector: string): T | null {
  return document.body.querySelector<T>(selector)
}

/** 调用记录的路径（去掉查询串），便于按路径断言 */
function pathOf(url: string): string {
  return url.split('?')[0]
}

async function setBodyValue(selector: string, value: string) {
  const el = bodyEl<HTMLInputElement>(selector)
  if (!el) throw new Error(`找不到控件：${selector}`)
  el.value = value
  el.dispatchEvent(new Event('input'))
  await flushPromises()
}

async function clickBody(selector: string) {
  const el = bodyEl<HTMLElement>(selector)
  if (!el) throw new Error(`找不到控件：${selector}`)
  el.click()
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.on('GET', '/providers', () =>
    envelope({ list: [], total: 0, page: 1, page_size: 20 }),
  )
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  stub.restore()
})

describe('知识库列表页', () => {
  it('渲染卡片：名称、可见范围、所有者操作、状态计数与向量模型', async () => {
    stubList([
      kbDto(),
      kbDto({
        id: 'kb-2',
        name: '共享资料',
        visibility: 'shared',
        is_owner: false,
        document_status_counts: { pending: 0, processing: 0, ready: 5, failed: 0 },
        embedding: { provider_id: 'p-2', model: 'bge-m3', dims: 1024 },
      }),
    ])
    const view = await mountList()

    const text = view.text()
    expect(text).toContain('产品手册')
    expect(text).toContain('共享资料')
    expect(text).toContain('私有')
    expect(text).toContain('共享')
    expect(text).toContain('我的')
    expect(text).toContain('待处理 1')
    expect(text).toContain('失败 1')
    expect(text).toContain('分块 40 条')
    expect(text).toContain('text-embedding-3')
    // 所有者操作齐备
    expect(view.find('[data-testid="kb-settings-kb-1"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-reindex-kb-1"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-delete-kb-1"]').exists()).toBe(true)
    // 非所有者只有打开
    expect(view.find('[data-testid="kb-settings-kb-2"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-detail-kb-2"]').exists()).toBe(true)
  })

  it('失败数大于 0 的计数高亮为危险色', async () => {
    stubList([kbDto()])
    const view = await mountList()
    const failed = view.find('[data-testid="kb-count-failed"]')
    expect(failed.classes().join(' ')).toContain('text-danger')
  })

  it('筛选与搜索写进 URL 并按参数发请求', async () => {
    stubList([kbDto()])
    await mountList()
    await router.push({ query: { scope: 'mine', q: '手册', page: '2' } })
    await flushPromises()

    const call = stub.calls.find((c) => c.method === 'GET' && c.url.includes('scope=mine'))
    expect(call).toBeDefined()
    expect(call?.url).toContain('q=%E6%89%8B%E5%86%8C')
    expect(call?.url).toContain('page=2')
    // 页码回到有效范围时写回 URL
    await router.push({ query: { scope: 'all', page: '9' } })
    await flushPromises()
    expect(router.currentRoute.value.query.page).toBeUndefined()
  })

  it('新建对话框：名称必填、分块校验拦截，提交载荷不带 embedding', async () => {
    stubList([kbDto()])
    stub.on('POST', '/knowledge-bases', () =>
      envelope(kbDto({ id: 'kb-new', name: '产品手册' })),
    )
    const view = await mountList()
    await view.find('[data-testid="kb-create"]').trigger('click')

    // 名称必填
    await clickBody('[data-testid="kb-form-submit"]')
    expect(bodyEl('[data-testid="kb-name-error"]')?.textContent).toContain('请输入名称')

    await setBodyValue('[data-testid="kb-name"]', '产品手册')
    await setBodyValue('[data-testid="kb-description"]', '使用说明')

    // 重叠必须小于块大小：默认块大小 800，重叠填 800 应被拦下
    await setBodyValue('[data-testid="chunking-overlap"]', '800')
    await clickBody('[data-testid="kb-form-submit"]')
    expect(bodyEl('[data-testid="chunking-overlap-error"]')?.textContent).toContain('重叠必须小于块大小')
    const before = stub.calls.filter(
      (c) => c.method === 'POST' && pathOf(c.url).endsWith('/knowledge-bases'),
    ).length
    expect(before).toBe(0)

    await setBodyValue('[data-testid="chunking-overlap"]', '120')
    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()

    const create = stub.calls.find(
      (c) => c.method === 'POST' && pathOf(c.url).endsWith('/knowledge-bases'),
    )
    expect(create).toBeDefined()
    // 不选向量渠道表示用默认：payload 里不带 embedding 字段
    expect(create?.body).toEqual({
      name: '产品手册',
      description: '使用说明',
      visibility: 'private',
      chunking: { strategy: 'fixed', chunk_size: 800, overlap: 120, separator: '\n\n' },
      rerank: true,
    })
    // 创建成功后列表刷新（关闭动画可能让 DOM 短暂残留，只断言数据行为）
    const reloads = stub.calls.filter(
      (c) => c.method === 'GET' && pathOf(c.url).endsWith('/knowledge-bases'),
    )
    expect(reloads.length).toBeGreaterThan(1)
  })

  it('删除被挂载的库返回 409：展示智能体数量，级联删除带 cascade=true', async () => {
    stubList([kbDto()])
    stub.on('DELETE', '/knowledge-bases/kb-1', (call) => {
      if (call.url.includes('cascade=true')) return new Response(null, { status: 204 })
      return jsonResponse(
        {
          code: 12101,
          message: '有 2 个智能体挂载了这个知识库，可改用级联删除',
          data: { agent_count: 2 },
        },
        409,
      )
    })
    const view = await mountList()
    await view.find('[data-testid="kb-delete-kb-1"]').trigger('click')
    await flushPromises()

    // 先级联前的按钮存在
    expect(bodyEl('[data-testid="kb-delete-confirm"]')).not.toBeNull()
    await clickBody('[data-testid="kb-delete-confirm"]')
    await flushPromises()

    // 409 后展示引用数量与级联选项
    expect(document.body.textContent).toContain('有 2 个智能体正在使用')
    expect(bodyEl('[data-testid="kb-delete-cascade"]')).not.toBeNull()

    await clickBody('[data-testid="kb-delete-cascade"]')
    await flushPromises()

    const deletes = stub.calls.filter((c) => c.method === 'DELETE')
    expect(deletes).toHaveLength(2)
    expect(deletes[0]?.url).not.toContain('cascade=true')
    expect(deletes[1]?.url).toContain('cascade=true')
  })

  it('重新索引全部需确认，确认后发 POST reindex', async () => {
    stubList([kbDto()])
    stub.on('POST', '/knowledge-bases/kb-1/reindex', () => envelope({ queued: 3 }))
    const view = await mountList()
    await view.find('[data-testid="kb-reindex-kb-1"]').trigger('click')
    await flushPromises()
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/reindex')),
    ).toHaveLength(0)
    await clickBody('[data-testid="kb-reindex-confirm"]')
    await flushPromises()
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/reindex')),
    ).toHaveLength(1)
  })

  it('空态给出引导并可直接新建', async () => {
    stubList([])
    const view = await mountList()
    expect(view.find('[data-testid="kb-empty"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-empty-create"]').exists()).toBe(true)
  })

  it('错误态可重试', async () => {
    stub.on('GET', '/knowledge-bases', () => jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500))
    const view = await mountList()
    expect(view.find('[data-testid="kb-error"]').exists()).toBe(true)

    stub.on('GET', '/knowledge-bases', () =>
      envelope({ list: [kbDto()], total: 1, page: 1, page_size: 20 }),
    )
    await view.find('[data-testid="kb-error"] button').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-list"]').exists()).toBe(true)
  })
})

describe('知识库列表页：审查修复（P2 / P3）', () => {
  /** 新建对话框里的向量渠道下拉选项 */
  function providerItems() {
    const select = wrapper!
      .findAllComponents(Select)
      .find((s) => s.props('ariaLabel') === '向量渠道与模型')
    if (!select) throw new Error('找不到向量渠道下拉')
    return select.props('items') as { value: string; label: string }[]
  }

  function providerDto() {
    return {
      id: 'p-1',
      name: '智谱渠道',
      type: 'openai_compatible',
      base_url: 'https://api.example.com',
      api_key_masked: 'ab***cd',
      capabilities: ['embedding'],
      models: [
        { model_id: 'text-embedding-3', display_name: 'Embedding 3', capabilities: ['embedding'] },
      ],
      is_default: false,
      status: 'enabled',
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    }
  }

  it('筛选无结果时展示区分文案与「清除筛选」，点击后回到默认列表', async () => {
    stubList([])
    const view = await mountList('?q=不存在的名字')

    expect(view.find('[data-testid="kb-empty-filtered"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-empty-create"]').exists()).toBe(false)
    expect(view.text()).toContain('没有符合条件的知识库')

    await view.find('[data-testid="kb-empty-clear"]').trigger('click')
    await flushPromises()

    expect(router.currentRoute.value.query).toEqual({})
    // 清除后是「还没有知识库」的原始空态
    expect(view.find('[data-testid="kb-empty-filtered"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-empty-create"]').exists()).toBe(true)
  })

  it('离开页面时清除搜索防抖定时器，不再把查询参数写到新地址', async () => {
    stubList([])
    const view = await mountList()

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const replaceSpy = vi.spyOn(router, 'replace')
    await view.find('[data-testid="kb-search"]').setValue('关键词')
    wrapper?.unmount()
    wrapper = null
    await vi.advanceTimersByTimeAsync(400)
    vi.useRealTimers()
    await flushPromises()

    // 卸载后防抖窗口到期：不得再发起任何路由替换
    expect(replaceSpy).not.toHaveBeenCalled()
  })

  it('新建表单提交返回 422 时展示后端中文说明', async () => {
    stubList([kbDto()])
    stub.on('POST', '/knowledge-bases', () =>
      jsonResponse({ code: 12100, message: '分块配置不合法：重叠必须小于块大小', data: null }, 422),
    )
    const view = await mountList()
    await view.find('[data-testid="kb-create"]').trigger('click')
    await setBodyValue('[data-testid="kb-name"]', '合法名称')
    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()

    expect(document.body.textContent).toContain('分块配置不合法：重叠必须小于块大小')
    // 对话框未关闭，用户可修正后重试
    expect(bodyEl('[data-testid="kb-form-submit"]')).not.toBeNull()
  })

  it('新建模式提供「使用默认」；渠道列表失败时对话框给出提示与重试', async () => {
    stubList([kbDto()])
    stub.on('GET', '/providers', () => jsonResponse({ code: 50000, message: '渠道服务不可用', data: null }, 500))
    const view = await mountList()
    await view.find('[data-testid="kb-create"]').trigger('click')
    await flushPromises()

    expect(bodyEl('[data-testid="kb-providers-error"]')?.textContent).toContain('渠道服务不可用')

    // 渠道修好后重试成功：错误提示消失，选项里出现渠道（新建模式同时保留「使用默认」）
    stub.on('GET', '/providers', () =>
      envelope({ list: [providerDto()], total: 1, page: 1, page_size: 20 }),
    )
    await clickBody('[data-testid="kb-providers-retry"]')
    await flushPromises()

    expect(bodyEl('[data-testid="kb-providers-error"]')).toBeNull()
    const labels = providerItems().map((item) => item.label)
    expect(labels).toContain('使用默认（不指定渠道与模型）')
    expect(labels).toContain('智谱渠道')
  })

  it('列表搜索框限长 100，翻页按钮不低于 40 像素', async () => {
    stubList([kbDto()])
    const view = await mountList()
    expect(view.find('[data-testid="kb-search"]').attributes('maxlength')).toBe('100')
    expect(view.find('[data-testid="kb-prev"]').classes()).toContain('h-10')
    expect(view.find('[data-testid="kb-next"]').classes()).toContain('h-10')
    expect(view.find('[data-testid="kb-delete-kb-1"]').classes()).toContain('h-10')
  })
})

/** 这两个 helper 与上面 describe 内的同名实现相同：文件尾的用例独立使用 */
function enabledProviderDto() {
  return {
    id: 'p-1',
    name: '智谱渠道',
    type: 'openai_compatible',
    base_url: 'https://api.example.com',
    api_key_masked: 'ab***cd',
    capabilities: ['embedding'],
    models: [
      { model_id: 'text-embedding-3', display_name: 'Embedding 3', capabilities: ['embedding'] },
    ],
    is_default: false,
    status: 'enabled',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

function providerItems(): { value: string; label: string }[] {
  // 与 describe 内 providerItems 相同的取法：aria-label 定位对话框里的渠道下拉
  const select = wrapper!
    .findAllComponents(Select)
    .find((s) => s.props('ariaLabel') === '向量渠道与模型')
  if (!select) throw new Error('找不到向量渠道下拉')
  return select.props('items') as { value: string; label: string }[]
}

describe('审查修复：绑定的向量渠道被停用时给出提示', () => {
  it('编辑绑定已停用渠道的知识库：渠道下拉下提示该渠道已停用', async () => {
    stubList([kbDto()])
    // 可用渠道列表为空（原渠道 p-1 已被停用，列表只列启用的）
    stub.on('GET', '/providers', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20 }),
    )
    const view = await mountList()
    await flushPromises()

    await view.find('[data-testid="kb-settings-kb-1"]').trigger('click')
    await flushPromises()

    const hint = document.querySelector('[data-testid="kb-provider-disabled"]')
    expect(hint).not.toBeNull()
    expect(hint?.textContent).toContain('该渠道已停用')
  })
})

describe('审查修复：只列启用的渠道', () => {
  it('停用的渠道不进向量渠道下拉，新建模式仍保留「使用默认」', async () => {
    stubList([kbDto()])
    const disabled = {
      ...enabledProviderDto(),
      id: 'p-off',
      name: '停用的渠道',
      status: 'disabled',
    }
    stub.on('GET', '/providers', () =>
      envelope({ list: [enabledProviderDto(), disabled], total: 2, page: 1, page_size: 20 }),
    )
    const view = await mountList()
    await flushPromises()

    await view.find('[data-testid="kb-create"]').trigger('click')
    await flushPromises()

    const labels = providerItems().map((item) => item.label)
    expect(labels).toContain('使用默认（不指定渠道与模型）')
    expect(labels).toContain('智谱渠道')
    expect(labels).not.toContain('停用的渠道')
  })
})
