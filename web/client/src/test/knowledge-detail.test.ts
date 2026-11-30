import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, jsonResponse, type FetchCall, type FetchStub } from './helpers'
import { mapKnowledgeDocument } from '@/api/knowledge'
import { Select } from '@/components/ui'
import { toast } from 'vue-sonner'
import KnowledgeDetailView from '@/views/knowledge/KnowledgeDetailView.vue'

/** 知识库详情页（M2A）：页头、文档表格、实时进度、上传与导入、行操作、设置、删除、404 */

// 详情页只订阅 knowledge_document.updated：用可编程事件总线等价模拟
// stores/sync 的分发入口（dispatch 前 mapKnowledgeDocument，与真实 store 一致）
const syncBus = vi.hoisted(() => ({ handlers: [] as Array<(doc: unknown) => void> }))

vi.mock('@/stores/sync', () => ({
  onSyncKnowledgeDocumentUpdated: (handler: (doc: unknown) => void) => {
    syncBus.handlers.push(handler)
    return () => {
      const index = syncBus.handlers.indexOf(handler)
      if (index >= 0) syncBus.handlers.splice(index, 1)
    }
  },
}))

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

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
    document_count: 3,
    chunk_count: 30,
    document_status_counts: { pending: 1, processing: 1, ready: 2, failed: 1 },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z',
    ...over,
  }
}

let docSeq = 0
type DocDto = import('@/api/schema').components['schemas']['KnowledgeDocument']
function docDto(over: Partial<DocDto> = {}): DocDto {
  docSeq += 1
  return {
    id: `d-${docSeq}`,
    knowledge_base_id: 'kb-1',
    title: `文档${docSeq}`,
    source_type: 'upload',
    source_url: null,
    file_id: `file-${docSeq}`,
    filename: `doc-${docSeq}.pdf`,
    content_type: 'application/pdf',
    size_bytes: 2048,
    kind: 'pdf',
    status: 'ready',
    stage: null,
    progress: 100,
    error_code: null,
    error_message: null,
    ocr_applied: false,
    page_count: 3,
    chunk_count: 12,
    token_count: 800,
    char_count: 2000,
    attempts: 1,
    created_at: '2026-01-03T00:00:00Z',
    updated_at: '2026-01-04T00:00:00Z',
    ...over,
  }
}

function stubKb(over: Record<string, unknown> = {}) {
  stub.on('GET', '/knowledge-bases/kb-1', () => envelope(kbDto(over)))
}

function stubDocs(list: DocDto[], total = list.length) {
  stub.on('GET', '/knowledge-bases/kb-1/documents', (call) => {
    const params = new URL(call.url, 'http://localhost').searchParams
    const status = params.get('status')
    const q = params.get('q') ?? ''
    const filtered = list.filter((doc) => {
      if (status && doc.status !== status) return false
      if (q && !String(doc.title).includes(q)) return false
      return true
    })
    return envelope({ list: filtered, total, page: 1, page_size: 20 })
  })
}

async function mountDetail(query = '') {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/knowledge', name: 'knowledge', component: { template: '<div />' } },
      { path: '/knowledge/:kbId', name: 'knowledge-detail', component: KnowledgeDetailView },
    ],
  })
  await router.push(query ? `/knowledge/kb-1?${query}` : '/knowledge/kb-1')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(KnowledgeDetailView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

/** 对话框内容经 Teleport 挂到 body，从 document 侧查找控件 */
function bodyEl<T extends Element>(selector: string): T | null {
  return document.body.querySelector<T>(selector)
}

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

/**
 * jsdom 没有真实指针事件，reka-ui 的 Select 无法靠点击打开；
 * 改为在自家 Select 包装组件上按用户所选值触发 update 事件（等价交互）。
 */
async function pickSelect(ariaLabel: string, value: string) {
  const select = wrapper
    ?.findAllComponents(Select)
    .find((s) => s.props('ariaLabel') === ariaLabel)
  if (!select) throw new Error(`找不到下拉：${ariaLabel}`)
  select.vm.$emit('update:modelValue', value)
  await flushPromises()
}

/** 模拟同步通道推送 knowledge_document.updated（经 store 同款映射后分发） */
function emitDocumentUpdated(dto: ReturnType<typeof docDto>) {
  const doc = mapKnowledgeDocument(dto)
  for (const handler of [...syncBus.handlers]) handler(doc)
}

function docGets(): FetchCall[] {
  return stub.calls.filter((c) => c.method === 'GET' && pathOf(c.url).endsWith('/documents'))
}

function makeFile(name: string): File {
  return new File(['hello'], name, { type: 'application/pdf' })
}

/** 给隐藏的 file input 塞文件并派发 change */
async function chooseFiles(selector: string, files: File[]) {
  const input = bodyEl<HTMLInputElement>(selector) ?? (wrapper!.find(selector).element as HTMLInputElement)
  if (!input) throw new Error(`找不到文件控件：${selector}`)
  Object.defineProperty(input, 'files', { value: files, configurable: true })
  input.dispatchEvent(new Event('change'))
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  syncBus.handlers = []
  stub = installFetchStub()
  stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
  stubKb()
  stubDocs([])
  vi.mocked(toast.success).mockClear()
  vi.mocked(toast.error).mockClear()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  stub.restore()
  vi.useRealTimers()
})

describe('知识库详情页：页头', () => {
  it('渲染名称、描述、可见范围、向量模型、分块摘要与重排序徽标，所有者有设置入口', async () => {
    stubDocs([docDto({ id: 'd1', title: '安装指南' })])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-detail-name"]').text()).toContain('产品手册')
    expect(view.text()).toContain('产品使用说明')
    expect(view.text()).toContain('私有')
    expect(view.text()).toContain('text-embedding-3')
    expect(view.text()).toContain('(1024d)')
    expect(view.text()).toContain('固定长度')
    expect(view.text()).toContain('块 800 / 重叠 120')
    expect(view.text()).toContain('重排序：开')
    expect(view.find('[data-testid="kb-settings-open"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-tab-settings"]').exists()).toBe(true)
    // 文档行渲染
    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(true)
  })

  it('非所有者（共享库）只读：隐藏全部写操作并显示提示横幅', async () => {
    stubKb({ is_owner: false, visibility: 'shared' })
    stubDocs([docDto({ id: 'd1', title: '共享文档' })])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-readonly-banner"]').exists()).toBe(true)
    expect(view.text()).toContain('这是别人共享的知识库，只能检索，不能修改')
    expect(view.find('[data-testid="kb-settings-open"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-tab-settings"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-upload"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-import-url"]').exists()).toBe(false)
    // 行操作（含写操作）整体隐藏
    expect(view.find('[data-testid="kb-doc-rename-d1"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-delete-d1"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-reindex-d1"]').exists()).toBe(false)
  })
})

describe('知识库详情页：文档表格', () => {
  it('渲染待处理、处理中（含阶段与进度条）、就绪、失败（含错误信息）各状态', async () => {
    stubDocs([
      docDto({ id: 'd-pending', title: '待处理文档', status: 'pending', stage: null, progress: 0 }),
      docDto({ id: 'd-proc', title: '处理中文档', status: 'processing', stage: 'ocr', progress: 45 }),
      docDto({ id: 'd-ready', title: '就绪文档', status: 'ready', progress: 100 }),
      docDto({
        id: 'd-failed',
        title: '失败文档',
        status: 'failed',
        error_code: 'parse_failed',
        error_message: '文件解析失败：内容已损坏',
        progress: 20,
      }),
    ])
    const view = await mountDetail()

    const statusOf = (id: string) => view.find(`[data-testid="kb-doc-status-${id}"]`).text()
    expect(statusOf('d-pending')).toContain('排队中')
    expect(statusOf('d-proc')).toContain('处理中')
    expect(statusOf('d-ready')).toContain('已就绪')
    expect(statusOf('d-failed')).toContain('失败')

    // 处理中的行展示阶段与进度条；就绪的行没有进度条
    expect(view.find('[data-testid="kb-doc-progress-d-proc"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-doc-progress-d-proc"]').text()).toContain('识别中')
    const bar = view.find('[data-testid="kb-doc-progress-d-proc"] [role="progressbar"]')
    expect(bar.attributes('aria-valuenow')).toBe('45')
    expect(view.find('[data-testid="kb-doc-progress-d-ready"]').exists()).toBe(false)
    // 失败行的错误信息
    expect(view.find('[data-testid="kb-doc-error"]').text()).toContain('文件解析失败：内容已损坏')
  })

  it('OCR 标记：经过 OCR 的行显示徽标，否则显示占位符', async () => {
    stubDocs([docDto({ id: 'd1', ocr_applied: true }), docDto({ id: 'd2', ocr_applied: false })])
    const view = await mountDetail()
    const row1 = view.find('[data-testid="kb-doc-row-d1"]')
    expect(row1.text()).toContain('OCR')
    const row2 = view.find('[data-testid="kb-doc-row-d2"]')
    expect(row2.text()).not.toContain('OCR')
  })

  it('重试按钮只在失败的行显示；查看分块、重命名、重新索引、替换、删除每行都有', async () => {
    stubDocs([docDto({ id: 'd-ok' }), docDto({ id: 'd-bad', status: 'failed', error_message: '失败' })])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-doc-retry-d-ok"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-retry-d-bad"]').exists()).toBe(true)
    for (const op of ['chunks', 'rename', 'reindex', 'replace', 'delete']) {
      expect(view.find(`[data-testid="kb-doc-${op}-d-ok"]`).exists()).toBe(true)
    }
  })

  it('状态筛选与搜索写进请求：带 status 挂载按状态请求，切换下拉更新请求', async () => {
    stubDocs([
      docDto({ id: 'd1', status: 'failed', error_message: '失败' }),
      docDto({ id: 'd2', status: 'processing', stage: 'parse', progress: 10 }),
    ])
    const view = await mountDetail('status=failed')
    const first = docGets()[0]
    expect(first?.url).toContain('status=failed')
    expect(view.find('[data-testid="kb-doc-row-d2"]').exists()).toBe(false)

    await pickSelect('状态筛选', 'processing')
    const call = docGets().at(-1)
    expect(call?.url).toContain('status=processing')
  })

  it('文档搜索 300 毫秒防抖后才带 q 请求', async () => {
    stubDocs([docDto({ id: 'd1', title: '安装指南' })])
    const view = await mountDetail()
    const base = docGets().length

    vi.useFakeTimers()
    await view.find('[data-testid="kb-doc-search"]').setValue('安装')
    expect(docGets().length).toBe(base) // 防抖窗口内不发请求
    await vi.advanceTimersByTimeAsync(300)
    vi.useRealTimers()
    await flushPromises()

    const call = docGets().at(-1)
    expect(call?.url).toContain('q=%E5%AE%89%E8%A3%85')
    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(true)
  })

  it('文档为空时展示空态', async () => {
    stubDocs([])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-docs-empty"]').exists()).toBe(true)
    expect(view.text()).toContain('还没有文档')
  })

  it('文档接口失败展示错误，可重试', async () => {
    stub.on('GET', '/knowledge-bases/kb-1/documents', () =>
      jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500),
    )
    const view = await mountDetail()
    expect(view.text()).toContain('服务开小差了')

    stubDocs([docDto({ id: 'd1' })])
    const retry = view.findAll('button').find((b) => b.text() === '重试')
    expect(retry).toBeDefined()
    await retry!.trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(true)
  })
})

describe('知识库详情页：上传与从链接导入', () => {
  it('多文件上传：每个文件先 POST /files（purpose=document）再创建文档', async () => {
    stubDocs([docDto({ id: 'd-old', title: '旧文档' })])
    let fileSeq = 0
    stub.on('POST', '/files', (call) => {
      fileSeq += 1
      const form = call.body as FormData
      const picked = form.get('file')
      return envelope({
        id: `file-${fileSeq}`,
        file_name: picked instanceof File ? picked.name : String(picked),
        mime_type: 'application/pdf',
        size_bytes: 5,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      })
    })
    const created: unknown[] = []
    stub.on('POST', '/knowledge-bases/kb-1/documents', (call) => {
      created.push((call.body as Record<string, unknown>).file_id)
      return envelope(docDto({ id: `d-new-${created.length}`, title: '新文档', status: 'pending', progress: 0 }))
    })
    const view = await mountDetail()

    await chooseFiles('[data-testid="kb-doc-file-input"]', [makeFile('a.pdf'), makeFile('b.pdf')])
    await flushPromises()

    // 每个文件一次 /files + 一次创建文档，顺序一致，purpose 都是 document
    const uploads = stub.calls.filter((c) => c.method === 'POST' && pathOf(c.url).endsWith('/files'))
    const creates = stub.calls.filter(
      (c) => c.method === 'POST' && pathOf(c.url).endsWith('/documents'),
    )
    expect(uploads).toHaveLength(2)
    expect(uploads.map((c) => (c.body as FormData).get('purpose'))).toEqual(['document', 'document'])
    expect(creates).toHaveLength(2)
    expect(created).toEqual(['file-1', 'file-2'])
    // 新文档插到列表最前
    const rows = view.findAll('[data-testid^="kb-doc-row-"]').map((r) => r.attributes('data-testid'))
    expect(rows[0]).toBe('kb-doc-row-d-new-2')
    // 逐文件结果显示成功
    expect(view.find('[data-testid="kb-upload-result-0"]').text()).toContain('已加入知识库')
    expect(view.find('[data-testid="kb-upload-result-1"]').text()).toContain('已加入知识库')
  })

  it('某个文件失败时逐个显示结果，其余文件继续', async () => {
    stubDocs([])
    stub.on('POST', '/files', (call) => {
      const form = call.body as FormData
      const picked = form.get('file')
      const name = picked instanceof File ? picked.name : String(picked)
      if (name.includes('bad')) {
        return jsonResponse({ code: 12102, message: '文件超过大小上限', data: null }, 422)
      }
      return envelope({
        id: 'file-ok',
        file_name: name,
        mime_type: 'application/pdf',
        size_bytes: 5,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      })
    })
    stub.on('POST', '/knowledge-bases/kb-1/documents', () =>
      envelope(docDto({ id: 'd-new', status: 'pending', progress: 0 })),
    )
    const view = await mountDetail()

    await chooseFiles('[data-testid="kb-doc-file-input"]', [makeFile('bad.pdf'), makeFile('good.pdf')])
    await flushPromises()

    expect(view.find('[data-testid="kb-upload-result-0"]').text()).toContain('文件超过大小上限')
    expect(view.find('[data-testid="kb-upload-result-1"]').text()).toContain('已加入知识库')
    expect(view.find('[data-testid="kb-doc-row-d-new"]').exists()).toBe(true)
  })

  it('从链接导入：网址非法被拦截，合法网址与可选标题提交到 from-url 并插入列表', async () => {
    stubDocs([docDto({ id: 'd-old', title: '旧文档' })])
    let fromUrlBody: unknown = null
    stub.on('POST', '/knowledge-bases/kb-1/documents/from-url', (call) => {
      fromUrlBody = call.body
      return envelope(
        docDto({
          id: 'd-url',
          title: '网页文档',
          source_type: 'url',
          source_url: 'https://example.com/a',
          kind: 'url',
          filename: 'a',
          file_id: null,
        }),
      )
    })
    const view = await mountDetail()
    await view.find('[data-testid="kb-doc-import-url"]').trigger('click')
    await flushPromises()

    // 非法网址拦截
    await setBodyValue('[data-testid="kb-url-input"]', 'not-a-url')
    await clickBody('[data-testid="kb-url-submit"]')
    expect(document.body.textContent).toContain('请输入 http 或 https 开头的网址')
    expect(fromUrlBody).toBeNull()

    // 合法网址 + 标题
    await setBodyValue('[data-testid="kb-url-input"]', 'https://example.com/a')
    await setBodyValue('[data-testid="kb-url-title"]', '网页文档')
    await clickBody('[data-testid="kb-url-submit"]')
    await flushPromises()

    expect(fromUrlBody).toEqual({ url: 'https://example.com/a', title: '网页文档' })
    expect(view.find('[data-testid="kb-doc-row-d-url"]').exists()).toBe(true)
    const rows = view.findAll('[data-testid^="kb-doc-row-"]').map((r) => r.attributes('data-testid'))
    expect(rows[0]).toBe('kb-doc-row-d-url')
  })
})

describe('知识库详情页：行操作', () => {
  beforeEach(() => {
    stubDocs([docDto({ id: 'd1', title: '旧标题' }), docDto({ id: 'd-bad', status: 'failed', error_message: '解析失败' })])
  })

  it('重命名：提交 PATCH {title}，行原地更新', async () => {
    const view = await mountDetail()
    stub.on('PATCH', '/knowledge-bases/kb-1/documents/d1', (call) => {
      expect(call.body).toEqual({ title: '新标题' })
      return envelope(docDto({ id: 'd1', title: '新标题', updated_at: '2026-01-06T00:00:00Z' }))
    })
    await view.find('[data-testid="kb-doc-rename-d1"]').trigger('click')
    await flushPromises()
    await setBodyValue('[data-testid="kb-rename-title"]', '新标题')
    await clickBody('[data-testid="kb-rename-submit"]')

    expect(view.find('[data-testid="kb-doc-row-d1"]').text()).toContain('新标题')
    expect(toast.success).toHaveBeenCalledWith('文档已重命名')
  })

  it('重新索引：POST reindex 后行原地更新为最新文档', async () => {
    const view = await mountDetail()
    stub.on('POST', '/knowledge-bases/kb-1/documents/d1/reindex', () =>
      envelope(docDto({ id: 'd1', status: 'processing', stage: 'parse', progress: 5 })),
    )
    await view.find('[data-testid="kb-doc-reindex-d1"]').trigger('click')
    await flushPromises()

    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/reindex')),
    ).toHaveLength(1)
    expect(view.find('[data-testid="kb-doc-status-d1"]').text()).toContain('处理中')
    expect(view.find('[data-testid="kb-doc-progress-d1"]').text()).toContain('解析中')
    expect(toast.success).toHaveBeenCalledWith('文档已重新开始处理')
  })

  it('重试：POST retry 后行更新；只对失败的行可用', async () => {
    const view = await mountDetail()
    stub.on('POST', '/knowledge-bases/kb-1/documents/d-bad/retry', () =>
      envelope(docDto({ id: 'd-bad', status: 'pending', progress: 0, error_message: null })),
    )
    await view.find('[data-testid="kb-doc-retry-d-bad"]').trigger('click')
    await flushPromises()

    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/retry')),
    ).toHaveLength(1)
    expect(view.find('[data-testid="kb-doc-status-d-bad"]').text()).toContain('排队中')
  })

  it('替换文件：先上传新文件再 POST replace {file_id}，行更新', async () => {
    const view = await mountDetail()
    stub.on('POST', '/files', () =>
      envelope({
        id: 'file-new',
        file_name: 'new.pdf',
        mime_type: 'application/pdf',
        size_bytes: 9,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      }),
    )
    stub.on('POST', '/knowledge-bases/kb-1/documents/d1/replace', (call) => {
      expect(call.body).toEqual({ file_id: 'file-new' })
      return envelope(docDto({ id: 'd1', filename: 'new.pdf', status: 'pending', progress: 0 }))
    })
    await view.find('[data-testid="kb-doc-replace-d1"]').trigger('click')
    await flushPromises()
    await chooseFiles('[data-testid="kb-doc-replace-input"]', [makeFile('new.pdf')])

    expect(view.find('[data-testid="kb-doc-row-d1"]').text()).toContain('new.pdf')
    expect(toast.success).toHaveBeenCalledWith('源文件已替换，文档重新处理中')
  })

  it('删除文档：确认后 DELETE 并刷新列表', async () => {
    const view = await mountDetail()
    stub.on('DELETE', '/knowledge-bases/kb-1/documents/d1', () => new Response(null, { status: 204 }))
    stubDocs([docDto({ id: 'd-bad', status: 'failed', error_message: '解析失败' })])

    await view.find('[data-testid="kb-doc-delete-d1"]').trigger('click')
    await flushPromises()
    expect(bodyEl('[data-testid="kb-doc-delete-confirm"]')).not.toBeNull()
    await clickBody('[data-testid="kb-doc-delete-confirm"]')
    await flushPromises()

    expect(
      stub.calls.filter(
        (c) => c.method === 'DELETE' && pathOf(c.url).endsWith('/knowledge-bases/kb-1/documents/d1'),
      ),
    ).toHaveLength(1)
    expect(toast.success).toHaveBeenCalledWith('文档已删除')
    // 列表已刷新：d1 不再渲染
    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(false)
  })
})

describe('知识库详情页：实时进度', () => {
  it('同步事件 knowledge_document.updated 后对应行原地更新并刷新计数', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', stage: 'parse', progress: 10 })])
    const view = await mountDetail()
    const bar = view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]')
    expect(bar.attributes('aria-valuenow')).toBe('10')

    // 计数刷新带 500 毫秒防抖：行先原地更新，防抖窗口过后才拉一次概要
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 55, updated_at: '2026-01-07T00:00:00Z' }))
    await flushPromises()

    const updatedBar = view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]')
    expect(updatedBar.attributes('aria-valuenow')).toBe('55')
    expect(view.find('[data-testid="kb-doc-progress-d1"]').text()).toContain('向量化中')
    // 防抖窗口内不发计数请求
    const countGets = () =>
      stub.calls.filter((c) => c.method === 'GET' && pathOf(c.url).endsWith('/knowledge-bases/kb-1')).length
    const before = countGets()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(countGets()).toBe(before)
    // 防抖到期后刷新一次计数
    await vi.advanceTimersByTimeAsync(200)
    await flushPromises()
    expect(countGets()).toBe(before + 1)
    vi.useRealTimers()
  })

  it('存在待处理或处理中的文档时每 5 秒轮询，离开页面后停止', async () => {
    // 假定时器须在挂载前启用，轮询 interval 才受控；setImmediate 不 fake，
    // 这样 flushPromises 在假定时器下仍能工作
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    stubKb({ document_status_counts: { pending: 0, processing: 1, ready: 2, failed: 0 } })
    stubDocs([docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 50 })])
    await mountDetail()
    const base = docGets().length

    await vi.advanceTimersByTimeAsync(5000)
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(docGets().length).toBe(base + 2) // 两轮轮询各拉一次文档列表
    expect(
      stub.calls.filter((c) => c.method === 'GET' && pathOf(c.url).endsWith('/knowledge-bases/kb-1')).length,
    ).toBeGreaterThan(1) // 轮询同时刷新计数

    // 全部就绪后：事件触发的计数刷新防抖（500ms）先于下一次轮询到期，
    // 发现没有活跃文档即停表，不再产生额外的收尾轮询
    emitDocumentUpdated(docDto({ id: 'd1', status: 'ready', progress: 100, updated_at: '2026-01-08T00:00:00Z' }))
    stubDocs([docDto({ id: 'd1', status: 'ready', progress: 100 })])
    stubKb({ document_status_counts: { pending: 0, processing: 0, ready: 3, failed: 0 } })
    await vi.advanceTimersByTimeAsync(500)
    await flushPromises()
    const quiet = docGets().length
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(docGets().length).toBe(quiet)

    // 卸载后轮询停止
    wrapper?.unmount()
    wrapper = null
    const afterUnmount = docGets().length
    await vi.advanceTimersByTimeAsync(30000)
    await flushPromises()
    expect(docGets().length).toBe(afterUnmount)
  })
})

describe('知识库详情页：设置、重新索引全部与删除', () => {
  it('设置对话框：修改名称、描述与分块参数后 PATCH（不动向量模型时不带 embedding），页头同步更新', async () => {
    stubDocs([docDto({ id: 'd1' })])
    stub.on('PATCH', '/knowledge-bases/kb-1', (call) => {
      // 只发改动过的字段：visibility 与 rerank 保持原值，不带
      expect(call.body).toEqual({
        name: '产品手册 V2',
        description: '新描述',
        chunking: { strategy: 'fixed', chunk_size: 400, overlap: 120, separator: '\n\n' },
      })
      return envelope(
        kbDto({
          name: '产品手册 V2',
          description: '新描述',
          chunking: { strategy: 'fixed', chunk_size: 400, overlap: 120, separator: '\n\n' },
        }),
      )
    })
    const view = await mountDetail()
    await view.find('[data-testid="kb-settings-open"]').trigger('click')
    await flushPromises()

    // 打开时回填当前值
    expect((bodyEl<HTMLInputElement>('[data-testid="kb-name"]') as HTMLInputElement).value).toBe('产品手册')
    await setBodyValue('[data-testid="kb-name"]', '产品手册 V2')
    await setBodyValue('[data-testid="kb-description"]', '新描述')
    await setBodyValue('[data-testid="chunking-size"]', '400')
    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()

    const patch = stub.calls.find((c) => c.method === 'PATCH' && pathOf(c.url).endsWith('/knowledge-bases/kb-1'))
    expect(patch).toBeDefined()
    expect(patch?.body).not.toHaveProperty('embedding')
    expect(view.find('[data-testid="kb-detail-name"]').text()).toContain('产品手册 V2')
  })

  it('修改向量模型时显示清空分块的警告，PATCH 携带 embedding', async () => {
    stub.on('GET', '/providers', () =>
      envelope({
        list: [
          {
            id: 'p-1',
            name: '智谱渠道',
            type: 'openai_compatible',
            base_url: 'https://api.example.com',
            api_key_masked: 'ab***cd',
            capabilities: ['embedding'],
            models: [
              { model_id: 'text-embedding-3', display_name: 'Embedding 3', capabilities: ['embedding'] },
              { model_id: 'emb-2', display_name: '向量模型 2', capabilities: ['embedding'] },
            ],
            is_default: false,
            status: 'enabled',
            created_at: '2026-01-01T00:00:00Z',
            updated_at: '2026-01-01T00:00:00Z',
          },
        ],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    stubDocs([docDto({ id: 'd1' })])
    // 关键断言记录请求体、在用例主体里断言：桩内断言抛错会被组件 catch 吞掉，测不出失败
    let patchBody: unknown = null
    stub.on('PATCH', '/knowledge-bases/kb-1', (call) => {
      patchBody = call.body
      return envelope(kbDto({ embedding: { provider_id: 'p-1', model: 'emb-2', dims: 1024 } }))
    })
    const view = await mountDetail()
    await view.find('[data-testid="kb-settings-open"]').trigger('click')
    await flushPromises()

    // 未改模型时没有警告
    expect(bodyEl('[data-testid="kb-embedding-warning"]')).toBeNull()
    await pickSelect('向量模型', 'emb-2')
    expect(bodyEl('[data-testid="kb-embedding-warning"]')?.textContent).toContain(
      '修改向量模型会清空这个知识库的全部分块',
    )

    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()
    const patch = stub.calls.find((c) => c.method === 'PATCH' && pathOf(c.url).endsWith('/knowledge-bases/kb-1'))
    expect(patch).toBeDefined()
    // PATCH 携带改动后的向量模型（触发全量重建）
    expect(patchBody).toMatchObject({ embedding: { provider_id: 'p-1', model: 'emb-2' } })
  })

  it('设置对话框什么都没改时保存不发 PATCH，直接关闭', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail()
    await view.find('[data-testid="kb-settings-open"]').trigger('click')
    await flushPromises()

    // 原样打开就点保存：无一处改动，不发任何请求，对话框直接关闭
    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(toast.success).not.toHaveBeenCalled()
    expect(bodyEl('[data-testid="kb-form-submit"]')).toBeNull()
  })

  it('设置面板三个入口齐备；重新索引全部需确认，确认后 POST reindex', async () => {
    stubDocs([docDto({ id: 'd1' })])
    stub.on('POST', '/knowledge-bases/kb-1/reindex', () => envelope({ queued: 3 }))
    const view = await mountDetail()
    await view.find('[data-testid="kb-tab-settings"]').trigger('click')
    await flushPromises()

    expect(view.find('[data-testid="kb-settings-panel"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-reindex-entry"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-delete-entry"]').exists()).toBe(true)

    await view.find('[data-testid="kb-reindex-entry"]').trigger('click')
    await flushPromises()
    expect(stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/reindex'))).toHaveLength(0)
    await clickBody('[data-testid="kb-reindex-confirm"]')
    await flushPromises()

    expect(stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/reindex'))).toHaveLength(1)
    expect(toast.success).toHaveBeenCalledWith('已排入队列 3 篇文档')
  })

  it('删除知识库：被挂载返回 409 时展示 agent_count，级联删除带 cascade=true 并返回列表', async () => {
    stubDocs([docDto({ id: 'd1' })])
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
    const view = await mountDetail()
    await view.find('[data-testid="kb-tab-settings"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="kb-delete-entry"]').trigger('click')
    await flushPromises()

    await clickBody('[data-testid="kb-delete-confirm"]')
    await flushPromises()
    expect(document.body.textContent).toContain('有 2 个智能体正在使用这个知识库')
    expect(bodyEl('[data-testid="kb-delete-cascade"]')).not.toBeNull()

    await clickBody('[data-testid="kb-delete-cascade"]')
    await flushPromises()

    const deletes = stub.calls.filter((c) => c.method === 'DELETE')
    expect(deletes).toHaveLength(2)
    expect(deletes[0]?.url).not.toContain('cascade=true')
    expect(deletes[1]?.url).toContain('cascade=true')
    // 删除成功后返回列表
    expect(router.currentRoute.value.name).toBe('knowledge')
  })
})

describe('知识库详情页：异常与边界', () => {
  it('知识库不存在或无权访问（404）时展示提示与返回入口', async () => {
    stub.on('GET', '/knowledge-bases/kb-1', () =>
      jsonResponse({ code: 40400, message: '资源不存在', data: null }, 404),
    )
    stubDocs([])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-notfound"]').exists()).toBe(true)
    expect(view.text()).toContain('知识库不存在或无权访问')

    await view.find('[data-testid="kb-notfound-back"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('knowledge')
  })

  it('详情页点击「查看分块」打开分块查看器并按文档拉取分块', async () => {
    stubDocs([docDto({ id: 'd1', title: '安装指南' })])
    stub.on('GET', '/knowledge-bases/kb-1/documents/d1/chunks', () =>
      envelope({
        list: [
          {
            id: 'c-1',
            knowledge_base_id: 'kb-1',
            document_id: 'd1',
            chunk_index: 0,
            content: '第一步：安装依赖。',
            page: 1,
            section: '安装',
            token_count: 20,
          },
        ],
        total: 1,
        page: 1,
        page_size: 10,
      }),
    )
    const view = await mountDetail()
    await view.find('[data-testid="kb-doc-chunks-d1"]').trigger('click')
    await flushPromises()

    expect(
      stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/documents/d1/chunks')),
    ).toHaveLength(1)
    expect(document.body.textContent).toContain('第 1 块')
    expect(document.body.textContent).toContain('第一步：安装依赖。')
  })

  it('切换到检索测试与分块预览区块', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail()

    await view.find('[data-testid="kb-tab-search"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-search-panel"]').exists()).toBe(true)

    await view.find('[data-testid="kb-tab-preview"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-preview-panel"]').exists()).toBe(true)
  })

  // 假定时器须在同步事件之前启用：修复后 applyDocumentUpdate 会在事件处理
  // 完成时启动轮询，interval 必须落在受控时钟上才能断言（对照上一条用例）。
  it('同步事件把文档推进为处理中时应启动兜底轮询', async () => {
    stubKb({ document_status_counts: { pending: 0, processing: 0, ready: 3, failed: 0 } })
    stubDocs([docDto({ id: 'd1', status: 'ready' })])
    await mountDetail()
    const base = docGets().length

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 30, updated_at: '2026-01-08T00:00:00Z' }))
    stubKb({ document_status_counts: { pending: 0, processing: 1, ready: 2, failed: 0 } })
    await flushPromises()

    // 500 毫秒计数防抖到期后启动兜底轮询，再过 5 秒产生第一轮文档列表拉取
    await vi.advanceTimersByTimeAsync(6000)
    vi.useRealTimers()
    await flushPromises()
    expect(docGets().length).toBe(base + 1) // 兜底轮询已启动，多拉一次文档列表
  })

  it('非所有者仍可从文档行查看分块（只读操作）', async () => {
    stubKb({ is_owner: false, visibility: 'shared' })
    stubDocs([docDto({ id: 'd1', title: '共享文档' })])
    const view = await mountDetail()
    expect(view.find('[data-testid="kb-doc-chunks-d1"]').exists()).toBe(true)
    expect(view.find('[data-testid="kb-doc-rename-d1"]').exists()).toBe(false)
  })
})

describe('知识库详情页：审查修复（P1-3 / P2）', () => {
  /** 可控的文档列表响应：defer 开启后挂起请求并记录 resolve */
  function deferDocsWhen(deferred: { on: boolean }) {
    let resolvePending: ((value: Response) => void) | null = null
    stub.on('GET', '/knowledge-bases/kb-1/documents', () => {
      if (!deferred.on) {
        return envelope({ list: [docDto({ id: 'd1', status: 'processing', progress: 10 })], total: 1, page: 1, page_size: 20 })
      }
      return new Promise<Response>((resolve) => {
        resolvePending = resolve
      }).then((value) => {
        resolvePending = null
        return value
      })
    })
    return {
      resolve(value: Response) {
        resolvePending?.(value)
      },
      get pending() {
        return resolvePending !== null
      },
    }
  }

  it('非所有者带 ?tab=settings 进入时回落到文档页签，设置面板不可见', async () => {
    stubKb({ is_owner: false, visibility: 'shared' })
    stubDocs([docDto({ id: 'd1', title: '共享文档' })])
    const view = await mountDetail('?tab=settings')

    expect(view.find('[data-testid="kb-settings-panel"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-tab-settings"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-tab-documents"]').exists()).toBe(true)
    // 地址也被修回文档页签，刷新后不会再闪设置面板
    expect(router.currentRoute.value.query.tab).toBeUndefined()
  })

  it('详情页按 ?tab= 挂载：所有者带 ?tab=settings 直接落在设置面板', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail('?tab=settings')
    expect(view.find('[data-testid="kb-settings-panel"]').exists()).toBe(true)
  })

  it('所有者带 ?tab=search 挂载时直接落在检索测试面板', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail('?tab=search')
    expect(view.find('[data-testid="kb-search-panel"]').exists()).toBe(true)
  })

  it('多文件上传中途离开页面：未处理文件中止，不产生孤儿请求也不建到别的库', async () => {
    stubDocs([])
    let resolveUpload: ((value: Response) => void) | null = null
    stub.on('POST', '/files', () => new Promise<Response>((resolve) => { resolveUpload = resolve }))
    await mountDetail()

    await chooseFiles('[data-testid="kb-doc-file-input"]', [makeFile('a.pdf'), makeFile('b.pdf')])
    await flushPromises()
    // 第一个文件的上传还挂着，第二个文件尚未开始
    expect(stub.calls.filter((c) => c.method === 'POST' && pathOf(c.url).endsWith('/files'))).toHaveLength(1)

    // 页面卸载（真实导航时组件随之卸载）：上传循环必须就此打住
    wrapper?.unmount()
    wrapper = null

    // 第一个文件此刻才上传完成：不允许再有第二步创建，第二个文件不再上传
    resolveUpload!(
      jsonResponse(
        envelope({
          id: 'file-a',
          file_name: 'a.pdf',
          mime_type: 'application/pdf',
          size_bytes: 1,
          purpose: 'document',
          created_at: '2026-01-05T00:00:00Z',
        }),
      ),
    )
    await flushPromises()

    expect(stub.calls.filter((c) => c.method === 'POST' && pathOf(c.url).endsWith('/files'))).toHaveLength(1)
    expect(
      stub.calls.filter((c) => c.method === 'POST' && c.url.includes('/documents')),
    ).toHaveLength(0)
  })

  it('替换文件在上传中途离开页面：不再发出替换请求', async () => {
    stubDocs([docDto({ id: 'd1' })])
    // 上传第一步挂起，由用例控制在卸载之后落地
    let resolveUpload: ((value: Response) => void) | null = null
    stub.on('POST', '/files', () => new Promise<Response>((resolve) => { resolveUpload = resolve }))
    const view = await mountDetail()
    await view.find('[data-testid="kb-doc-replace-d1"]').trigger('click')
    await flushPromises()
    await chooseFiles('[data-testid="kb-doc-replace-input"]', [makeFile('new.pdf')])
    // 第一步上传还挂着
    expect(stub.calls.filter((c) => c.method === 'POST' && pathOf(c.url).endsWith('/files'))).toHaveLength(1)

    // 页面卸载，上传此刻才完成：第二步 replace 不得发出
    wrapper?.unmount()
    wrapper = null
    resolveUpload!(
      jsonResponse(
        envelope({
          id: 'file-new',
          file_name: 'new.pdf',
          mime_type: 'application/pdf',
          size_bytes: 9,
          purpose: 'document',
          created_at: '2026-01-05T00:00:00Z',
        }),
      ),
    )
    await flushPromises()

    expect(stub.calls.filter((c) => c.method === 'POST' && c.url.includes('/documents/d1/replace'))).toHaveLength(0)
  })

  it('上传第二步（创建文档）失败时逐文件显示后端错误', async () => {
    stubDocs([])
    stub.on('POST', '/files', () =>
      envelope({
        id: 'file-x',
        file_name: 'x.pdf',
        mime_type: 'application/pdf',
        size_bytes: 1,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      }),
    )
    stub.on('POST', '/knowledge-bases/kb-1/documents', () =>
      jsonResponse({ code: 40400, message: '知识库已被删除', data: null }, 404),
    )
    const view = await mountDetail()

    await chooseFiles('[data-testid="kb-doc-file-input"]', [makeFile('x.pdf')])
    await flushPromises()

    expect(view.find('[data-testid="kb-upload-result-0"]').text()).toContain('知识库已被删除')
    // 上传结果列表对屏幕阅读器可感知（审查 P3-17）
    expect(view.find('[data-testid="kb-upload-results"]').attributes('aria-live')).toBe('polite')
    // 创建失败的文档不得插入文档表（一行都不应有）
    expect(view.findAll('[data-testid^="kb-doc-row-"]')).toHaveLength(0)
  })

  it('离开页面时清除文档搜索防抖定时器，不再把查询参数写到新地址', async () => {
    stubDocs([])
    const view = await mountDetail()

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const replaceSpy = vi.spyOn(router, 'replace')
    await view.find('[data-testid="kb-doc-search"]').setValue('关键词')
    wrapper?.unmount()
    wrapper = null
    await vi.advanceTimersByTimeAsync(400)
    vi.useRealTimers()
    await flushPromises()

    // 卸载后防抖窗口到期：不得再发起任何路由替换
    expect(replaceSpy).not.toHaveBeenCalled()
  })

  it('设置保存后重新拉取文档表并恢复兜底轮询', async () => {
    stubDocs([docDto({ id: 'd1', status: 'ready' })])
    stub.on('PATCH', '/knowledge-bases/kb-1', () =>
      envelope(
        kbDto({
          chunking: { strategy: 'fixed', chunk_size: 400, overlap: 120, separator: '\n\n' },
          document_status_counts: { pending: 0, processing: 2, ready: 0, failed: 0 },
        }),
      ),
    )
    // 假定时器须在挂载前启用：挂载即拉起的兜底轮询 interval 要落在受控时钟上
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const view = await mountDetail()
    const base = docGets().length

    await view.find('[data-testid="kb-settings-open"]').trigger('click')
    await flushPromises()
    await setBodyValue('[data-testid="chunking-size"]', '400')
    await clickBody('[data-testid="kb-form-submit"]')
    await flushPromises()

    // 保存成功后文档表立即重新拉取
    expect(docGets().length).toBe(base + 1)

    // 计数显示有处理中的文档：兜底轮询恢复，5 秒后再拉一次
    await vi.advanceTimersByTimeAsync(5000)
    vi.useRealTimers()
    await flushPromises()
    expect(docGets().length).toBe(base + 2)
  })

  it('轮询遇到 404（库在另一端被删除）时进入不存在状态并停止轮询', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', progress: 10 })])
    // 假定时器须在挂载前启用，轮询 interval 才受控
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const view = await mountDetail()

    stub.on('GET', '/knowledge-bases/kb-1/documents', () =>
      jsonResponse({ code: 40400, message: '资源不存在', data: null }, 404),
    )
    await vi.advanceTimersByTimeAsync(5000)
    vi.useRealTimers()
    await flushPromises()

    expect(view.find('[data-testid="kb-notfound"]').exists()).toBe(true)
    // 之后不再空转打 404
    const calls = docGets().length
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    await vi.advanceTimersByTimeAsync(15000)
    vi.useRealTimers()
    await flushPromises()
    expect(docGets().length).toBe(calls)
  })

  it('用户请求在途撞上轮询点：静默轮询落地后解除加载态，骨架屏不卡死', async () => {
    // 假定时器须在挂载前启用，轮询 interval 才受控
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    // gate 开启后文档列表请求全部挂起，由用例控制落地顺序
    const gate = { on: false }
    const pendingDocs: Array<(value: Response) => void> = []
    stub.on('GET', '/knowledge-bases/kb-1/documents', () => {
      if (!gate.on) {
        return envelope({ list: [docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 10 })], total: 1, page: 1, page_size: 20 })
      }
      return new Promise<Response>((resolve) => {
        pendingDocs.push(resolve)
      })
    })
    stubKb({ document_status_counts: { pending: 0, processing: 1, ready: 0, failed: 0 } })
    const view = await mountDetail()

    gate.on = true
    // 用户改筛选：请求在途，随后撞上 5 秒轮询点（静默轮询的序号更新）
    await pickSelect('状态筛选', 'processing')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(pendingDocs).toHaveLength(2) // [用户请求, 静默轮询]

    // 静默轮询（序号最新）先落地：数据更新，加载态必须一并解除
    pendingDocs[1]!(
      jsonResponse(envelope({ list: [docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 60 })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    expect(view.find('[data-testid="kb-docs-loading"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-progress-d1"]').exists()).toBe(true)

    // 用户旧请求后落地：序号过期被丢弃，不得把骨架屏拉回来
    pendingDocs[0]!(
      jsonResponse(envelope({ list: [docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 20 })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    expect(view.find('[data-testid="kb-docs-loading"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('60')
    vi.useRealTimers()
  })

  it('首屏请求返回前离开页面：不注册同步订阅，也不拉起兜底轮询', async () => {
    // 假定时器须在挂载前启用：若轮询被拉起，interval 才受控可断言
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    // 文档列表请求挂起：onMounted 卡在 await，离开发生在订阅之前
    let resolveDocs: ((value: Response) => void) | null = null
    stub.on('GET', '/knowledge-bases/kb-1/documents', () => new Promise<Response>((resolve) => { resolveDocs = resolve }))
    stubKb({ document_status_counts: { pending: 0, processing: 2, ready: 0, failed: 0 } })
    const view = await mountDetail()

    // 首屏未返回就离开页面，此刻首屏请求才返回
    view.unmount()
    wrapper = null
    resolveDocs!(
      jsonResponse(envelope({ list: [docDto({ id: 'd1', status: 'processing', progress: 10 })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    // 订阅表保持为空：实例不能常驻订阅表
    expect(syncBus.handlers).toHaveLength(0)
    // 轮询没有拉起：时间推进后不产生新的文档列表请求
    const calls = docGets().length
    await vi.advanceTimersByTimeAsync(15000)
    vi.useRealTimers()
    await flushPromises()
    expect(docGets().length).toBe(calls)
  })

  it('轮询快照发现页码越界时也回退到第 1 页', async () => {
    // 假定时器须在挂载前启用，轮询 interval 才受控
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    // 初始 21 条（两页），停在末页
    const rows = Array.from({ length: 21 }, (_, i) => docDto({ id: `d-${i + 1}` }))
    stubDocs(rows, 21)
    const view = await mountDetail('?page=2')
    expect(router.currentRoute.value.query.page).toBe('2')
    const base = docGets().length

    // 文档在别处被删：轮询快照只剩第 1 页的内容
    stubDocs([docDto({ id: 'd-remaining' })], 1)
    await vi.advanceTimersByTimeAsync(5000)
    vi.useRealTimers()
    await flushPromises()

    // 越界被修回第 1 页并重新拉取，翻页控件与总数恢复可见
    expect(router.currentRoute.value.query.page).toBeUndefined()
    expect(docGets().length).toBe(base + 2)
    expect(docGets().at(-1)?.url).toContain('page=1')
    expect(view.text()).toContain('1 / 1')
    expect(view.find('[data-testid="kb-doc-row-d-remaining"]').exists()).toBe(true)
  })

  it('乱序的同步事件不回退进度：只接受 updated_at 更新的快照', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 10 })])
    await mountDetail()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })

    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 80, updated_at: '2026-01-10T00:00:00Z' }))
    await flushPromises()
    expect(view_sync_progress()).toBe('80')

    // 迟到的旧快照（updated_at 更早）：忽略，进度不回退
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'parse', progress: 30, updated_at: '2026-01-09T00:00:00Z' }))
    await flushPromises()
    expect(view_sync_progress()).toBe('80')

    // 与当前行同时刻的重放：同样忽略
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'parse', progress: 20, updated_at: '2026-01-10T00:00:00Z' }))
    await flushPromises()
    expect(view_sync_progress()).toBe('80')

    await vi.advanceTimersByTimeAsync(800)
    vi.useRealTimers()
    await flushPromises()
  })

  it('文档不再符合当前筛选时移出列表（处理中筛选下文档已就绪）', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 50 })])
    const view = await mountDetail('status=processing')
    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(true)

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    emitDocumentUpdated(docDto({ id: 'd1', status: 'ready', progress: 100, updated_at: '2026-01-08T00:00:00Z' }))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(800)
    vi.useRealTimers()
    await flushPromises()

    expect(view.find('[data-testid="kb-doc-row-d1"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-docs-empty-filtered"]').exists()).toBe(true)
  })

  it('页码越界时回退到第 1 页且翻页控件可见', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail('?page=5')

    expect(docGets()[0]?.url).toContain('page=5')
    // 越界页码被修回第 1 页
    expect(router.currentRoute.value.query.page).toBeUndefined()
    expect(docGets().at(-1)?.url).toContain('page=1')
    expect(docGets().at(-1)?.url).not.toContain('page=5')
    expect(view.text()).toContain('1 / 1')
    expect(view.find('[data-testid="kb-doc-next"]').exists()).toBe(true)
  })

  it('不属于当前库的同步事件被忽略：行不变、不拉计数', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', progress: 10 })])
    const view = await mountDetail()
    const kbGets = () =>
      stub.calls.filter((c) => c.method === 'GET' && pathOf(c.url).endsWith('/knowledge-bases/kb-1')).length
    const before = kbGets()

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    emitDocumentUpdated(docDto({ id: 'd1', knowledge_base_id: 'kb-other', progress: 77 }))
    await flushPromises()
    await vi.advanceTimersByTimeAsync(800)
    vi.useRealTimers()
    await flushPromises()

    expect(view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('10')
    expect(kbGets()).toBe(before)
  })

  it('连续多个同步事件只触发一次计数刷新（防抖合并）', async () => {
    stubDocs([docDto({ id: 'd1', status: 'processing', progress: 10 })])
    await mountDetail()
    const kbGets = () =>
      stub.calls.filter((c) => c.method === 'GET' && pathOf(c.url).endsWith('/knowledge-bases/kb-1')).length
    const before = kbGets()

    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 40, updated_at: '2026-01-07T00:00:00Z' }))
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 50, updated_at: '2026-01-08T00:00:00Z' }))
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', stage: 'embed', progress: 60, updated_at: '2026-01-09T00:00:00Z' }))
    await flushPromises()
    expect(view_sync_progress()).toBe('60')
    await vi.advanceTimersByTimeAsync(600)
    vi.useRealTimers()
    await flushPromises()

    expect(kbGets()).toBe(before + 1)
  })

  /** 当前行进度的 aria-valuenow（防抖用例的可读断言） */
  function view_sync_progress(): string | undefined {
    return wrapper!
      .find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]')
      .attributes('aria-valuenow')
  }

  it('迟到的旧响应不覆盖新结果（按请求序号丢弃），卸载后落地也安静', async () => {
    // 可重入的挂起桩：每个「旧」查询的请求都进队列，由用例控制落地时机
    const pendingOld: Array<(value: Response) => void> = []
    stub.on('GET', '/knowledge-bases/kb-1/documents', (call) => {
      const q = new URL(call.url, 'http://localhost').searchParams.get('q') ?? ''
      if (q !== '旧') {
        return envelope({ list: [docDto({ id: 'd-new', title: '新结果' })], total: 1, page: 1, page_size: 20 })
      }
      return new Promise<Response>((resolve) => {
        pendingOld.push(resolve)
      })
    })
    const view = await mountDetail()

    // 连发两次筛选：旧的挂起，新的立即返回
    await router.push({ query: { q: '旧' } })
    await flushPromises()
    await router.push({ query: { q: '新' } })
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-row-d-new"]').exists()).toBe(true)

    // 旧查询的响应此刻才到：按序号丢弃，不得覆盖
    pendingOld[0]!(
      jsonResponse(envelope({ list: [docDto({ id: 'd-old', title: '旧结果' })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-row-d-old"]').exists()).toBe(false)
    expect(view.find('[data-testid="kb-doc-row-d-new"]').exists()).toBe(true)

    // 再挂起一个旧查询请求，卸载之后它才落地：不渲染、不发新请求、不报错
    await router.push({ query: { q: '旧' } })
    await flushPromises()
    wrapper?.unmount()
    wrapper = null
    const callsBeforeLate = docGets().length
    pendingOld[1]!(
      jsonResponse(envelope({ list: [docDto({ id: 'd-old2', title: '卸载后才到的旧结果' })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    expect(document.querySelector('[data-testid="kb-doc-row-d-old2"]')).toBeNull()
    expect(docGets().length).toBe(callsBeforeLate)
  })

  it('轮询与同步事件并发时不互相干扰，均能落到文档表', async () => {
    const gate = { on: false }
    // 先注册兜底处理器，再注册可控处理器（桩按注册倒序匹配，后者优先）
    stubDocs([])
    const pending = deferDocsWhen(gate)
    // 假定时器须在挂载前启用，轮询 interval 才受控
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'] })
    const view = await mountDetail()

    gate.on = true
    await vi.advanceTimersByTimeAsync(5000) // 轮询发出，请求被挂起
    vi.useRealTimers()
    await flushPromises()
    expect(pending.pending).toBe(true)

    // 事件先到：原地更新
    emitDocumentUpdated(docDto({ id: 'd1', status: 'processing', progress: 80, updated_at: '2026-01-08T00:00:00Z' }))
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('80')

    // 轮询快照后到（服务器视角进度 40）：按快照落地，无异常
    pending.resolve(
      jsonResponse(envelope({ list: [docDto({ id: 'd1', status: 'processing', progress: 40 })], total: 1, page: 1, page_size: 20 })),
    )
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-progress-d1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('40')
  })

  it('删除文档返回 409 时原样展示后端中文说明', async () => {
    stubDocs([docDto({ id: 'd1' }), docDto({ id: 'd-proc', status: 'processing', stage: 'parse', progress: 5 })])
    stub.on('DELETE', '/knowledge-bases/kb-1/documents/d-proc', () =>
      jsonResponse({ code: 12103, message: '文档正在处理中，不能删除', data: null }, 409),
    )
    const view = await mountDetail()
    await view.find('[data-testid="kb-doc-delete-d-proc"]').trigger('click')
    await flushPromises()
    await clickBody('[data-testid="kb-doc-delete-confirm"]')
    await flushPromises()

    expect(toast.error).toHaveBeenCalledWith('文档正在处理中，不能删除')
  })

  it('级联删除再次失败时错误提示可见（不被 409 分支挡住）', async () => {
    stubDocs([docDto({ id: 'd1' })])
    stub.on('DELETE', '/knowledge-bases/kb-1', (call) => {
      if (call.url.includes('cascade=true')) {
        return jsonResponse({ code: 50000, message: '级联删除失败：部分智能体取消挂载未成功', data: null }, 500)
      }
      return jsonResponse(
        { code: 12101, message: '有 2 个智能体挂载了这个知识库，可改用级联删除', data: { agent_count: 2 } },
        409,
      )
    })
    const view = await mountDetail()
    await view.find('[data-testid="kb-tab-settings"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="kb-delete-entry"]').trigger('click')
    await flushPromises()
    await clickBody('[data-testid="kb-delete-confirm"]')
    await flushPromises()
    expect(bodyEl('[data-testid="kb-delete-cascade"]')).not.toBeNull()

    await clickBody('[data-testid="kb-delete-cascade"]')
    await flushPromises()

    expect(bodyEl('[data-testid="kb-delete-error"]')?.textContent).toContain('级联删除失败')
    // 级联按钮仍在，用户可再试
    expect(bodyEl('[data-testid="kb-delete-cascade"]')).not.toBeNull()
  })

  it('页签带 aria-controls 与方向键切换，面板带 tabpanel 语义', async () => {
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail()

    const tabBtn = view.find('[data-testid="kb-tab-documents"]')
    expect(tabBtn.attributes('aria-controls')).toBe('kb-tabpanel-documents')
    const panel = view.find('#kb-tabpanel-documents')
    expect(panel.exists()).toBe(true)
    expect(panel.attributes('role')).toBe('tabpanel')
    expect(panel.attributes('aria-labelledby')).toBe('kb-tab-documents')

    // 方向键：文档 → 检索测试
    await tabBtn.trigger('keydown', { key: 'ArrowRight' })
    await flushPromises()
    expect(router.currentRoute.value.query.tab).toBe('search')
    expect(view.find('#kb-tabpanel-search').exists()).toBe(true)

    // End 直接跳到最后一个可见页签（所有者可见设置）
    await view.find('[data-testid="kb-tab-search"]').trigger('keydown', { key: 'End' })
    await flushPromises()
    expect(router.currentRoute.value.query.tab).toBe('settings')
  })

  it('进度条带可读名称；重命名对话框有描述；搜索框限长 100', async () => {
    stubDocs([docDto({ id: 'd1', title: '安装指南', status: 'processing', stage: 'embed', progress: 42 })])
    const view = await mountDetail()

    const bar = view.find('[role="progressbar"]')
    expect(bar.attributes('aria-label')).toContain('安装指南')
    expect(view.find('[data-testid="kb-doc-search"]').attributes('maxlength')).toBe('100')

    await view.find('[data-testid="kb-doc-rename-d1"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('修改文档标题')
  })

  it('触控目标不低于 40 像素（工具栏、翻页与文档行操作按钮）', async () => {
    // 25 条出两页：翻页按钮可见；d2 是失败行：重试按钮也渲染
    stubDocs([docDto({ id: 'd1' }), docDto({ id: 'd2', status: 'failed', error_message: '失败' })], 25)
    const view = await mountDetail()
    for (const id of ['kb-doc-upload', 'kb-doc-import-url', 'kb-doc-prev', 'kb-doc-next']) {
      expect(view.find(`[data-testid="${id}"]`).classes()).toContain('h-10')
    }
    // DocumentTable 的 6 个行操作按钮改为 40 像素（size-10）：触控达标
    for (const op of ['chunks', 'rename', 'reindex', 'replace', 'retry', 'delete']) {
      const btn = view.find(`[data-testid="kb-doc-${op}-d2"]`)
      expect(btn.exists()).toBe(true)
      expect(btn.classes()).toContain('!size-10')
    }
  })

  it('编辑模式的向量渠道下拉不提供「使用默认」（选了也不算改动，只会误导）', async () => {
    stub.on('GET', '/providers', () =>
      envelope({
        list: [
          {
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
          },
        ],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    stubDocs([docDto({ id: 'd1' })])
    const view = await mountDetail()
    await view.find('[data-testid="kb-settings-open"]').trigger('click')
    await flushPromises()

    const select = view.findAllComponents(Select).find((s) => s.props('ariaLabel') === '向量渠道与模型')
    expect(select).toBeDefined()
    const labels = (select!.props('items') as { label: string }[]).map((item) => item.label)
    expect(labels).not.toContain('使用默认（不指定渠道与模型）')
    expect(labels).toContain('智谱渠道')
  })
})
