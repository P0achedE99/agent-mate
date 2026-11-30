import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'

/**
 * 同步事件分发入口的防护与异常隔离（审查 P1-1）。
 *
 * 全部用真实的 handleEvent（不 mock store）：
 * - 包装正确（{ document }）的 knowledge_document.updated 原地更新文档行；
 * - 数据缺失/形状不对的事件被忽略，不抛异常、连接不断开；
 * - 任一事件处理抛异常都不冒泡到连接层，后续事件继续被处理；
 * - api/sync 层（SSE 读循环）自身也有隔离，处理器抛错不打断读流。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import KnowledgeDetailView from '@/views/knowledge/KnowledgeDetailView.vue'
import {
  onSyncAgentTaskProgress,
  onSyncKnowledgeDocumentUpdated as subscribeDoc,
  useSyncStore,
} from '@/stores/sync'
import { createSyncChannel, type SyncStreamEvent } from '@/api/sync'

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
    document_count: 1,
    chunk_count: 12,
    document_status_counts: { pending: 0, processing: 1, ready: 0, failed: 0 },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z',
    ...over,
  }
}

type DocDto = import('@/api/schema').components['schemas']['KnowledgeDocument']
function docDto(over: Partial<DocDto> = {}): DocDto {
  return {
    id: 'd-1',
    knowledge_base_id: 'kb-1',
    title: '安装指南',
    source_type: 'upload',
    source_url: null,
    file_id: 'file-1',
    filename: 'guide.pdf',
    content_type: 'application/pdf',
    size_bytes: 2048,
    kind: 'pdf',
    status: 'processing',
    stage: 'embed',
    progress: 30,
    error_code: null,
    error_message: null,
    ocr_applied: false,
    page_count: 3,
    chunk_count: 0,
    token_count: 0,
    char_count: 0,
    attempts: 1,
    created_at: '2026-01-03T00:00:00Z',
    updated_at: '2026-01-04T00:00:00Z',
    ...over,
  }
}

async function mountDetail() {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/knowledge', name: 'knowledge', component: { template: '<div />' } },
      { path: '/knowledge/:kbId', name: 'knowledge-detail', component: KnowledgeDetailView },
    ],
  })
  await router.push('/knowledge/kb-1')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  stub.on('GET', '/knowledge-bases/kb-1', () => envelope(kbDto()))
  stub.on('GET', '/knowledge-bases/kb-1/documents', () =>
    envelope({ list: [docDto()], total: 1, page: 1, page_size: 20 }),
  )
  stub.on('GET', '/providers', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
  wrapper = mount(KnowledgeDetailView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return wrapper
}

/** 经真实 handleEvent 分发一条事件；dto 为 null 表示数据缺失/形状不对 */
function emitViaStore(dto: unknown | null) {
  const event = {
    event: 'knowledge_document.updated',
    data: dto === null ? undefined : { document: dto },
  } as unknown as SyncStreamEvent
  useSyncStore().handleEvent(event)
}

async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
  vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('测试未覆盖的 fetch')))
})

afterEach(async () => {
  wrapper?.unmount()
  wrapper = null
  document.body.innerHTML = ''
  useSyncStore().stop()
  vi.unstubAllGlobals()
  stub.restore()
})

describe('同步事件分发：真实 handleEvent（P1-1）', () => {
  it('包装正确的 knowledge_document.updated 原地更新文档行', async () => {
    const view = await mountDetail()
    const bar = view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]')
    expect(bar.attributes('aria-valuenow')).toBe('30')

    emitViaStore(docDto({ progress: 66, updated_at: '2026-01-07T00:00:00Z' }))
    await flushPromises()

    const updated = view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]')
    expect(updated.attributes('aria-valuenow')).toBe('66')
  })

  it('数据缺失（无 document 包装）时忽略事件：不抛异常、行不变、分发不被打断', async () => {
    const view = await mountDetail()
    // 通道真实启动（fetch 被桩为必败：立即进入退避重连），才能断言异常分发不伤连接
    useSyncStore().ensureStarted()
    await settle()
    expect(useSyncStore().state).toBe('waiting')

    expect(() => emitViaStore(null)).not.toThrow()
    expect(() => emitViaStore({ something: 'else' })).not.toThrow()
    await flushPromises()

    const bar = view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]')
    expect(bar.attributes('aria-valuenow')).toBe('30')
    // 忽略之后分发通道仍然健康：后续正确事件照常更新
    emitViaStore(docDto({ progress: 60, updated_at: '2026-01-06T00:00:00Z' }))
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('60')
    // 连接状态机没有被打断：仍在退避重连（waiting），不是被异常关停（closed）
    expect(useSyncStore().state).toBe('waiting')
  })

  it('抛错的订阅者排在前面时，后面的订阅者仍然被调用', async () => {
    const view = await mountDetail()
    const received: unknown[] = []
    const unsubscribeBomb = subscribeDoc(() => {
      throw new Error('前排炸弹')
    })
    const unsubscribeNext = subscribeDoc((doc) => {
      received.push(doc)
    })

    expect(() =>
      emitViaStore(docDto({ progress: 40, updated_at: '2026-01-08T00:00:00Z' })),
    ).not.toThrow()
    await flushPromises()
    // 炸弹之后的订阅者照常收到事件（逐个隔离前会被前面的抛错连坐）
    expect(received).toHaveLength(1)
    // 详情页自己的订阅（更早注册）也不受影响
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('40')

    unsubscribeBomb()
    unsubscribeNext()
  })

  it('某个事件处理抛异常不冒泡：后续事件仍被处理', async () => {
    const view = await mountDetail()
    // 详情页的订阅在前，炸弹订阅在后：前者先执行更新行，后者抛异常
    const unsubscribe = subscribeDoc(() => {
      throw new Error('处理器炸弹')
    })

    expect(() =>
      emitViaStore(docDto({ progress: 50, updated_at: '2026-01-08T00:00:00Z' })),
    ).not.toThrow()
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('50')

    // 后续事件仍然被处理
    emitViaStore(docDto({ progress: 80, updated_at: '2026-01-09T00:00:00Z' }))
    await flushPromises()
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('80')

    unsubscribe()
  })
})

describe('同步事件分发：agent_task.progress 载荷（第二棒）', () => {
  it('载荷带任务 ID、状态与防御性映射后的全量步骤（整页替换渲染）', () => {
    const received: unknown[] = []
    const unsubscribe = onSyncAgentTaskProgress((event) => received.push(event))
    try {
      useSyncStore().handleEvent({
        event: 'agent_task.progress',
        data: {
          task_id: 'task-1',
          status: 'running',
          steps: [
            { index: 1, type: 'think', title: '拆解目标', status: 'done', duration_ms: 1200 },
            { index: 2, type: 'tool', title: '搜索价格', status: 'running', duration_ms: null },
            // type 可省略（契约）：不丢弃条目，type 透出 undefined
            { index: 3, title: '无类型步骤', status: 'done' },
            // 坏条目：status 非法——整条丢弃
            { index: 4, type: 'tool', title: '坏条目', status: 'bogus' },
          ],
        },
      } as unknown as SyncStreamEvent)

      expect(received).toEqual([
        {
          taskId: 'task-1',
          status: 'running',
          steps: [
            {
              index: 1,
              type: 'think',
              title: '拆解目标',
              inputSummary: null,
              outputSummary: null,
              status: 'done',
              durationMs: 1200,
            },
            {
              index: 2,
              type: 'tool',
              title: '搜索价格',
              inputSummary: null,
              outputSummary: null,
              status: 'running',
              durationMs: null,
            },
            {
              index: 3,
              type: undefined,
              title: '无类型步骤',
              inputSummary: null,
              outputSummary: null,
              status: 'done',
              durationMs: null,
            },
          ],
        },
      ])
    } finally {
      unsubscribe()
    }
  })

  it('status 非法或缺 task_id 时整条忽略；steps 缺失按空列表透出', () => {
    const received: unknown[] = []
    const unsubscribe = onSyncAgentTaskProgress((event) => received.push(event))
    try {
      const sync = useSyncStore()
      sync.handleEvent({
        event: 'agent_task.progress',
        data: { task_id: 'task-1', status: 'bogus', steps: [] },
      } as unknown as SyncStreamEvent)
      sync.handleEvent({ event: 'agent_task.progress', data: { status: 'running' } } as unknown as SyncStreamEvent)
      sync.handleEvent({
        event: 'agent_task.progress',
        data: { task_id: 'task-2', status: 'paused' },
      } as unknown as SyncStreamEvent)
      expect(received).toEqual([{ taskId: 'task-2', status: 'paused', steps: [] }])
    } finally {
      unsubscribe()
    }
  })
})

describe('同步事件分发：经真实连接层（api/sync 隔离）', () => {
  /** 打一条保持打开的 SSE 流：全局 fetch 换成可控流，事件用 emit 推入 */
  async function openChannel() {
    const encoder = new TextEncoder()
    let controller: ReadableStreamDefaultController<Uint8Array> | null = null
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        controller = c
      },
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })),
    )
    const sync = useSyncStore()
    sync.ensureStarted()
    await settle()
    expect(sync.state).toBe('open')
    return {
      emit(payload: string) {
        controller!.enqueue(encoder.encode(payload))
      },
    }
  }

  it('数据缺失的事件经连接层分发：不抛异常、连接保持 open、后续事件照常', async () => {
    const view = await mountDetail()
    const channel = await openChannel()

    channel.emit(`event: knowledge_document.updated\ndata: {"other":1}\n\n`)
    channel.emit(`event: knowledge_document.updated\ndata: {"document":${JSON.stringify(docDto({ progress: 70, updated_at: '2026-01-08T00:00:00Z' }))}}\n\n`)
    await settle()

    expect(useSyncStore().state).toBe('open')
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('70')
  })

  it('处理器抛异常时 SSE 读循环不断开：后续事件继续派发', async () => {
    await mountDetail()
    const unsubscribe = subscribeDoc(() => {
      throw new Error('处理器炸弹')
    })
    const channel = await openChannel()

    channel.emit(`event: knowledge_document.updated\ndata: {"document":${JSON.stringify(docDto({ updated_at: '2026-01-08T00:00:00Z' }))}}\n\n`)
    await settle()
    // 第一条触发了炸弹，但连接没有被判定为故障
    expect(useSyncStore().state).toBe('open')

    // 炸弹退订后，后续事件照常派发到详情页
    unsubscribe()
    channel.emit(`event: knowledge_document.updated\ndata: {"document":${JSON.stringify(docDto({ progress: 90, updated_at: '2026-01-09T00:00:00Z' }))}}\n\n`)
    await settle()
    const view = wrapper!
    expect(view.find('[data-testid="kb-doc-progress-d-1"] [role="progressbar"]').attributes('aria-valuenow')).toBe('90')
  })

  it('处理器抛异常时通道自身不被关闭（api/sync 层隔离）', async () => {
    const received: string[] = []
    let controller: ReadableStreamDefaultController<Uint8Array> | null = null
    const encoder = new TextEncoder()
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        controller = c
      },
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })),
    )
    const channel = createSyncChannel({
      onEvent: (event) => {
        const name = event.event as string
        received.push(name)
        if (name === 'boom') throw new Error('分发炸弹')
      },
    })
    channel.start()
    await settle()
    expect(channel.state).toBe('open')

    controller!.enqueue(encoder.encode('event: boom\ndata: {}\n\n'))
    await settle()
    expect(channel.state).toBe('open')

    controller!.enqueue(encoder.encode('event: ping\ndata: {}\n\n'))
    await settle()
    expect(received).toEqual(['boom', 'ping'])

    channel.close()
  })
})
