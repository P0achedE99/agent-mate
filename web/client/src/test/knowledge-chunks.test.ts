import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { envelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { mapKnowledgeDocument } from '@/api/knowledge'
import ChunkViewerDialog from '@/components/knowledge/ChunkViewerDialog.vue'

/** 分块查看器（对话框）：分页列表、纯文本正文、三段上下文详情、空态与错误态 */

let stub: FetchStub
let wrapper: VueWrapper | null = null

function chunkDto(over: Record<string, unknown> = {}) {
  return {
    id: 'c-0',
    knowledge_base_id: 'kb-1',
    document_id: 'd1',
    chunk_index: 0,
    content: '第一块的正文。',
    page: 1,
    section: '安装',
    token_count: 20,
    ...over,
  }
}

const doc = mapKnowledgeDocument({
  id: 'd1',
  knowledge_base_id: 'kb-1',
  title: '安装指南',
  source_type: 'upload',
  source_url: null,
  file_id: 'file-1',
  filename: 'guide.pdf',
  content_type: 'application/pdf',
  size_bytes: 100,
  kind: 'pdf',
  status: 'ready',
  stage: null,
  progress: 100,
  error_code: null,
  error_message: null,
  ocr_applied: false,
  page_count: 2,
  chunk_count: 2,
  token_count: 40,
  char_count: 100,
  attempts: 1,
  created_at: '2026-01-03T00:00:00Z',
  updated_at: '2026-01-04T00:00:00Z',
})

function stubChunks(list: ReturnType<typeof chunkDto>[], total = list.length) {
  stub.on('GET', '/knowledge-bases/kb-1/documents/d1/chunks', (call) => {
    const params = new URL(call.url, 'http://localhost').searchParams
    const page = Number(params.get('page') ?? '1')
    const pageSize = Number(params.get('page_size') ?? '10')
    return envelope({ list, total, page, page_size: pageSize })
  })
}

async function mountViewer() {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(ChunkViewerDialog, {
    global: { plugins: [i18n] },
    props: { open: false, kbId: 'kb-1', doc },
  })
  // open 的 watch 不是 immediate：以「用户打开对话框」的方式触发加载
  await wrapper.setProps({ open: true })
  await flushPromises()
  return wrapper
}

function bodyEl<T extends Element>(selector: string): T | null {
  return document.body.querySelector<T>(selector)
}

async function clickBody(selector: string) {
  const el = bodyEl<HTMLElement>(selector)
  if (!el) throw new Error(`找不到控件：${selector}`)
  el.click()
  await flushPromises()
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  stub.restore()
})

describe('分块查看器', () => {
  it('分页列出分块：序号、页码、所属标题、tokens；正文按纯文本展示不渲染 Markdown', async () => {
    stubChunks([
      chunkDto({ id: 'c-1', content: '包含 **加粗** 与 [链接](x) 的文字' }),
      chunkDto({ id: 'c-2', chunk_index: 1, content: '第二块正文', page: 2, section: '配置', token_count: 30 }),
    ])
    await mountViewer()

    const call = stub.calls.find((c) => c.method === 'GET' && c.url.includes('/documents/d1/chunks'))
    expect(call?.url).toContain('page=1')
    expect(call?.url).toContain('page_size=10')
    expect(document.body.textContent).toContain('分块：安装指南')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.textContent).toContain('第 1 块')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.textContent).toContain('第 1 页')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.textContent).toContain('安装')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.textContent).toContain('20 tokens')
    expect(bodyEl('[data-testid="kb-chunk-c-2"]')?.textContent).toContain('第 2 块')
    expect(bodyEl('[data-testid="kb-chunk-c-2"]')?.textContent).toContain('第 2 页')
    // 纯文本：Markdown 语法原样可见，不产生 strong/a 元素
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.textContent).toContain('**加粗**')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.innerHTML).not.toContain('<strong')
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')?.innerHTML).not.toContain('<a ')
    // 只有一页时不显示翻页
    expect(bodyEl('[data-testid="kb-chunks-next"]')).toBeNull()
    // 打开对话框只触发一次列表加载
    expect(
      stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/documents/d1/chunks')),
    ).toHaveLength(1)
  })

  it('翻页：下一页带 page=2 请求，共 N 页与总数可见', async () => {
    stubChunks(
      Array.from({ length: 10 }, (_, i) => chunkDto({ id: `c-${i}`, chunk_index: i })),
      25,
    )
    await mountViewer()

    expect(bodyEl('[data-testid="kb-chunks-prev"]')?.hasAttribute('disabled')).toBe(true)
    expect(document.body.textContent).toContain('1 / 3')
    expect(document.body.textContent).toContain('共 25 块')

    await clickBody('[data-testid="kb-chunks-next"]')
    const call = stub.calls
      .filter((c) => c.method === 'GET' && c.url.includes('/documents/d1/chunks'))
      .at(-1)!
    expect(call.url).toContain('page=2')
    expect(document.body.textContent).toContain('2 / 3')
    expect(bodyEl('[data-testid="kb-chunks-prev"]')?.hasAttribute('disabled')).toBe(false)
  })

  it('点击一块调用分块详情，展示上一块 / 本块 / 下一块三段，可返回列表', async () => {
    stubChunks([chunkDto({ id: 'c-1' })])
    stub.on('GET', '/knowledge-bases/kb-1/chunks/c-1', () =>
      envelope({
        ...chunkDto({ id: 'c-1' }),
        context_before: '上一块的正文。',
        context_after: '下一块的正文。',
      }),
    )
    await mountViewer()

    await clickBody('[data-testid="kb-chunk-c-1"]')
    const detail = stub.calls.find((c) => c.method === 'GET' && c.url.includes('/chunks/c-1'))
    expect(detail).toBeDefined()

    expect(bodyEl('[data-testid="chunk-context-before"]')?.textContent).toContain('上一块的正文。')
    expect(bodyEl('[data-testid="chunk-context-current"]')?.textContent).toContain('第一块的正文。')
    expect(bodyEl('[data-testid="chunk-context-after"]')?.textContent).toContain('下一块的正文。')

    await clickBody('[data-testid="kb-chunks-back"]')
    expect(bodyEl('[data-testid="kb-chunk-list"]')).not.toBeNull()
    expect(bodyEl('[data-testid="chunk-context-current"]')).toBeNull()
  })

  it('第一个块没有上一块、最后一块没有下一块时对应段不出现', async () => {
    stubChunks([chunkDto({ id: 'c-first' })])
    stub.on('GET', '/knowledge-bases/kb-1/chunks/c-first', () =>
      envelope({ ...chunkDto({ id: 'c-first' }), context_before: null, context_after: null }),
    )
    await mountViewer()
    await clickBody('[data-testid="kb-chunk-c-first"]')

    expect(bodyEl('[data-testid="chunk-context-before"]')).toBeNull()
    expect(bodyEl('[data-testid="chunk-context-current"]')).not.toBeNull()
    expect(bodyEl('[data-testid="chunk-context-after"]')).toBeNull()
  })

  it('分块接口失败展示错误与重试，重试成功后渲染列表', async () => {
    stub.on('GET', '/knowledge-bases/kb-1/documents/d1/chunks', () =>
      jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500),
    )
    await mountViewer()
    expect(document.body.textContent).toContain('服务开小差了')
    expect(bodyEl('[data-testid="kb-chunk-list"]')).toBeNull()

    stubChunks([chunkDto({ id: 'c-1' })])
    const retry = [...document.body.querySelectorAll('button')].find(
      (b) => b.textContent?.trim() === '重试',
    )
    expect(retry).toBeDefined()
    retry!.click()
    await flushPromises()
    expect(bodyEl('[data-testid="kb-chunk-c-1"]')).not.toBeNull()
    expect(document.body.textContent).not.toContain('服务开小差了')
  })

  it('文档还没有分块时展示空态提示', async () => {
    stubChunks([], 0)
    await mountViewer()
    expect(document.body.textContent).toContain('这个文档还没有分块')
    expect(bodyEl('[data-testid="kb-chunk-list"]')).toBeNull()
  })
})
