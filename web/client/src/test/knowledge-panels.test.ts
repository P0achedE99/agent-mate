import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { envelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import type { ChunkingConfig } from '@/api/knowledge'
import SearchPanel from '@/components/knowledge/SearchPanel.vue'
import PreviewPanel from '@/components/knowledge/PreviewPanel.vue'

/** 检索测试面板与分块预览面板（M2A D8 / D9）：请求载荷、结果渲染、校验与错误态 */

let stub: FetchStub
let wrapper: VueWrapper | null = null

async function makeI18n() {
  return createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
}

async function mountSearch(props: { kbId: string; defaultRerank: boolean }) {
  wrapper = mount(SearchPanel, { global: { plugins: [await makeI18n()] }, props })
  await flushPromises()
  return wrapper
}

async function mountPreview(props: { kbId: string; chunking: ChunkingConfig }) {
  wrapper = mount(PreviewPanel, { global: { plugins: [await makeI18n()] }, props })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
})

describe('检索测试面板', () => {
  function hitDto(over: Record<string, unknown> = {}) {
    return {
      chunk_id: 'c-hit-1',
      document_id: 'd1',
      document_title: '退货政策',
      knowledge_base_id: 'kb-1',
      knowledge_base_name: '产品手册',
      content: '签收后 7 天内可退货，运费由商家承担。',
      page: 3,
      section: '售后',
      score: 0.81234,
      vector_score: 0.7,
      rerank_score: null,
      ...over,
    }
  }

  it('空问题被拦截：提示必填且不发请求', async () => {
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    expect(view.find('[data-testid="kb-search-query-error"]').text()).toContain('请输入问题')
    expect(stub.calls.filter((c) => c.method === 'POST')).toHaveLength(0)
  })

  it('提交问题、前 K 条与重排序开关，载荷为 query/top_k/rerank；渲染综合分、向量分、重排分、标题、页码', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', (call) => {
      expect(call.body).toEqual({ query: '退货政策', top_k: 5, rerank: false })
      return envelope({ hits: [hitDto()] })
    })
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })

    await view.find('[data-testid="kb-search-query"]').setValue('退货政策')
    await view.find('[data-testid="kb-search-topk"]').setValue('5')
    // 默认重排序开：点开关关掉
    const rerankSwitch = view.find('[data-testid="kb-search-rerank"]')
    expect(rerankSwitch.exists()).toBe(true)
    await rerankSwitch.trigger('click')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    const hits = view.find('[data-testid="kb-search-hits"]')
    expect(hits.exists()).toBe(true)
    expect(hits.text()).toContain('综合 0.8123')
    expect(hits.text()).toContain('向量 0.7000')
    expect(hits.text()).toContain('重排 —') // rerank_score 为 null 显示占位符
    expect(hits.text()).toContain('退货政策')
    expect(hits.text()).toContain('第 3 页')
    expect(hits.text()).toContain('售后')
    expect(hits.text()).toContain('签收后 7 天内可退货')
  })

  it('重排分有值时按四位小数展示', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', () =>
      envelope({ hits: [hitDto({ rerank_score: 0.9, vector_score: null })] }),
    )
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: false })
    await view.find('[data-testid="kb-search-query"]').setValue('退货')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    const hits = view.find('[data-testid="kb-search-hits"]')
    expect(hits.text()).toContain('向量 —')
    expect(hits.text()).toContain('重排 0.9000')
  })

  it('点击命中调用分块详情并展示三段上下文，可返回结果列表', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', () => envelope({ hits: [hitDto()] }))
    stub.on('GET', '/knowledge-bases/kb-1/chunks/c-hit-1', () =>
      envelope({
        chunk_id: 'c-hit-1',
        document_id: 'd1',
        knowledge_base_id: 'kb-1',
        chunk_index: 4,
        content: '签收后 7 天内可退货，运费由商家承担。',
        page: 3,
        section: '售后',
        token_count: 30,
        context_before: '商品签收须知。',
        context_after: '换货流程说明。',
      }),
    )
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })
    await view.find('[data-testid="kb-search-query"]').setValue('退货')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    await view.find('[data-testid="kb-search-hit-c-hit-1"]').trigger('click')
    await flushPromises()

    const detail = view.find('[data-testid="kb-search-detail"]')
    expect(detail.exists()).toBe(true)
    expect(detail.text()).toContain('来自「退货政策」')
    expect(view.find('[data-testid="chunk-context-before"]').text()).toContain('商品签收须知。')
    expect(view.find('[data-testid="chunk-context-current"]').text()).toContain('签收后 7 天内可退货')
    expect(view.find('[data-testid="chunk-context-after"]').text()).toContain('换货流程说明。')

    await view.find('[data-testid="kb-search-detail-close"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-search-hits"]').exists()).toBe(true)
  })

  it('检索失败展示后端错误信息；无命中时展示空态', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', () =>
      jsonResponse({ code: 50000, message: '检索服务暂时不可用', data: null }, 500),
    )
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })
    await view.find('[data-testid="kb-search-query"]').setValue('退货')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()
    expect(view.text()).toContain('检索服务暂时不可用')

    stub.on('POST', '/knowledge-bases/kb-1/search', () => envelope({ hits: [] }))
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="kb-search-empty"]').exists()).toBe(true)
  })

  it('命中标题含 HTML 标签时按纯文本展示，不被渲染成元素', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', () =>
      envelope({
        hits: [
          hitDto({
            chunk_id: 'c-html',
            document_title: '<b>加粗标题</b>',
            content: '正文 <i>斜体</i> 内容。',
          }),
        ],
      }),
    )
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })
    await view.find('[data-testid="kb-search-query"]').setValue('退货')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    const hits = view.find('[data-testid="kb-search-hits"]')
    expect(hits.text()).toContain('<b>加粗标题</b>')
    expect(hits.html()).not.toContain('<b>')
    expect(hits.text()).toContain('<i>斜体</i>')
    expect(hits.html()).not.toContain('<i>')
  })

  it('连点两条命中时上下文按最新请求落地，晚到的旧上下文被丢弃', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/search', () =>
      envelope({
        hits: [
          hitDto({ chunk_id: 'c-slow', document_title: '慢的命中' }),
          hitDto({ chunk_id: 'c-fast', document_title: '快的命中' }),
        ],
      }),
    )
    let resolveSlow: ((value: Response) => void) | null = null
    stub.on('GET', '/knowledge-bases/kb-1/chunks/c-slow', () =>
      new Promise<Response>((resolve) => {
        resolveSlow = resolve
      }),
    )
    stub.on('GET', '/knowledge-bases/kb-1/chunks/c-fast', () =>
      envelope({
        chunk_id: 'c-fast',
        document_id: 'd1',
        knowledge_base_id: 'kb-1',
        chunk_index: 1,
        content: '快的正文。',
        page: null,
        section: null,
        token_count: 10,
        context_before: '快的上文。',
        context_after: null,
      }),
    )
    const view = await mountSearch({ kbId: 'kb-1', defaultRerank: true })
    await view.find('[data-testid="kb-search-query"]').setValue('退货')
    await view.find('[data-testid="kb-search-submit"]').trigger('click')
    await flushPromises()

    // 先点慢的（上下文挂起），返回列表后再点快的
    await view.find('[data-testid="kb-search-hit-c-slow"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="kb-search-detail-close"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="kb-search-hit-c-fast"]').trigger('click')
    await flushPromises()

    expect(view.find('[data-testid="kb-search-detail"]').text()).toContain('快的命中')
    expect(view.find('[data-testid="chunk-context-before"]').text()).toContain('快的上文。')

    // 慢的上下文此刻才返回：按序号丢弃
    resolveSlow!(
      jsonResponse({
        chunk_id: 'c-slow',
        document_id: 'd1',
        knowledge_base_id: 'kb-1',
        chunk_index: 0,
        content: '慢的正文。',
        page: null,
        section: null,
        token_count: 10,
        context_before: '慢的上文。',
        context_after: null,
      }),
    )
    await flushPromises()

    expect(view.find('[data-testid="chunk-context-before"]').text()).toContain('快的上文。')
    expect(view.find('[data-testid="chunk-context-before"]').text()).not.toContain('慢的上文。')
  })
})

describe('分块预览面板', () => {
  const CHUNKING: ChunkingConfig = { strategy: 'fixed', chunkSize: 800, overlap: 120, separator: '\n\n' }

  function chunkDto(index: number, content: string) {
    return {
      id: `cp-${index}`,
      knowledge_base_id: 'kb-1',
      document_id: 'd-preview',
      chunk_index: index,
      content,
      page: null,
      section: null,
      token_count: 15,
    }
  }

  it('空文字被拦截：提示必填且不发请求', async () => {
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()

    expect(view.text()).toContain('请粘贴一段文字')
    expect(stub.calls.filter((c) => c.method === 'POST')).toHaveLength(0)
  })

  it('粘贴文字提交到 /chunks/preview，临时改块大小只影响本次载荷；分块按顺序展示', async () => {
    const bodies: unknown[] = []
    stub.on('POST', '/knowledge-bases/kb-1/chunks/preview', (call) => {
      bodies.push(call.body)
      return envelope({
        chunks: [chunkDto(0, '第一段：概述。'), chunkDto(1, '第二段：安装步骤。')],
      })
    })
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })

    // 用库的当前配置提交
    await view.find('[data-testid="kb-preview-text"]').setValue('概述与安装步骤的示例文字')
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()
    expect(bodies[0]).toEqual({
      text: '概述与安装步骤的示例文字',
      chunking: { strategy: 'fixed', chunk_size: 800, overlap: 120, separator: '\n\n' },
    })

    // 临时改块大小再试一次：载荷反映临时值
    await view.find('[data-testid="chunking-size"]').setValue('400')
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()
    expect(bodies[1]).toMatchObject({
      chunking: { strategy: 'fixed', chunk_size: 400, overlap: 120, separator: '\n\n' },
    })

    expect(view.find('[data-testid="kb-preview-count"]').text()).toContain('共试出 2 块')
    const items = view.findAll('[data-testid="kb-preview-chunks"] li')
    expect(items).toHaveLength(2)
    expect(items[0]?.text()).toContain('第 1 块')
    expect(items[0]?.text()).toContain('第一段：概述。')
    expect(items[1]?.text()).toContain('第 2 块')
    expect(items[1]?.text()).toContain('第二段：安装步骤。')
  })

  it('选择文件模式：先 POST /files（purpose=document）再以 file_id 预览', async () => {
    stub.on('POST', '/files', (call) => {
      const picked = (call.body as FormData).get('file')
      expect((call.body as FormData).get('purpose')).toBe('document')
      return envelope({
        id: 'file-preview',
        file_name: picked instanceof File ? picked.name : String(picked),
        mime_type: 'text/plain',
        size_bytes: 4,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      })
    })
    let previewBody: Record<string, unknown> | null = null
    stub.on('POST', '/knowledge-bases/kb-1/chunks/preview', (call) => {
      previewBody = call.body as Record<string, unknown>
      return envelope({ chunks: [chunkDto(0, '文件内容切出的第一块。')] })
    })
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })

    await view.find('[data-testid="kb-preview-mode-file"]').trigger('click')
    const input = view.find('[data-testid="kb-preview-file-input"]')
    expect(input.exists()).toBe(true)
    Object.defineProperty(input.element, 'files', {
      value: [new File(['hi'], 'notes.txt', { type: 'text/plain' })],
      configurable: true,
    })
    await input.trigger('change')
    await flushPromises()
    expect(view.find('[data-testid="kb-preview-file-name"]').text()).toContain('notes.txt')

    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()

    expect(previewBody).not.toBeNull()
    expect(previewBody).toMatchObject({ file_id: 'file-preview' })
    expect(previewBody).not.toHaveProperty('text')
    expect(view.find('[data-testid="kb-preview-count"]').text()).toContain('共试出 1 块')
  })

  it('预览接口失败展示后端错误信息', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/chunks/preview', () =>
      jsonResponse({ code: 50000, message: '预览失败：模型渠道未配置', data: null }, 500),
    )
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })
    await view.find('[data-testid="kb-preview-text"]').setValue('示例')
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()

    expect(view.text()).toContain('预览失败：模型渠道未配置')
    expect(view.find('[data-testid="kb-preview-chunks"]').exists()).toBe(false)
  })

  it('同一个文件预览多次只上传一次（file_id 按文件缓存）', async () => {
    stub.on('POST', '/files', () =>
      envelope({
        id: 'file-preview',
        file_name: 'notes.txt',
        mime_type: 'text/plain',
        size_bytes: 4,
        purpose: 'document',
        created_at: '2026-01-05T00:00:00Z',
      }),
    )
    const bodies: Record<string, unknown>[] = []
    stub.on('POST', '/knowledge-bases/kb-1/chunks/preview', (call) => {
      bodies.push(call.body as Record<string, unknown>)
      return envelope({ chunks: [chunkDto(0, '文件内容切出的第一块。')] })
    })
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })

    await view.find('[data-testid="kb-preview-mode-file"]').trigger('click')
    const input = view.find('[data-testid="kb-preview-file-input"]')
    Object.defineProperty(input.element, 'files', {
      value: [new File(['hi'], 'notes.txt', { type: 'text/plain' })],
      configurable: true,
    })
    await input.trigger('change')
    await flushPromises()

    // 第一次预览上传，第二次直接复用缓存的 file_id
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()

    expect(stub.calls.filter((c) => c.method === 'POST' && c.url.endsWith('/files'))).toHaveLength(1)
    expect(bodies).toHaveLength(2)
    expect(bodies[0]).toMatchObject({ file_id: 'file-preview' })
    expect(bodies[1]).toMatchObject({ file_id: 'file-preview' })
  })

  it('分块正文含 HTML 标签时按纯文本展示，不被渲染成元素', async () => {
    stub.on('POST', '/knowledge-bases/kb-1/chunks/preview', () =>
      envelope({ chunks: [chunkDto(0, '<img src=x onerror=alert(1)>正文接着写')] }),
    )
    const view = await mountPreview({ kbId: 'kb-1', chunking: CHUNKING })
    await view.find('[data-testid="kb-preview-text"]').setValue('任意')
    await view.find('[data-testid="kb-preview-submit"]').trigger('click')
    await flushPromises()

    const item = view.find('[data-testid="kb-preview-chunks"] li')
    expect(item.text()).toContain('<img src=x onerror=alert(1)>正文接着写')
    expect(item.html()).not.toContain('<img')
  })
})
