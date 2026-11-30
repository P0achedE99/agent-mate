import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import TaskCard from '@/components/chat/TaskCard.vue'
import TaskConfirmCard from '@/components/chat/TaskConfirmCard.vue'
import MessageItem from '@/components/chat/MessageItem.vue'
import type { AgentTaskCardData, AgentTaskConfirmCardData, ChatMessage } from '@/api/conversations'
import { apiConfirmToolCall } from '@/api/conversations'
import { useSyncStore } from '@/stores/sync'
import type { SyncStreamEvent } from '@/api/sync'
import { errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'

/**
 * 子 agent 任务卡片（第二棒）：task 卡片（状态徽标 + 目标摘要，点击进任务
 * 详情，agent_task.progress 事件命中时就地更新状态，卸载退订）、task_confirm
 * 卡片（批准 / 拒绝调确认接口——路径用卡片里的无头会话 ID；请求中禁用；
 * 204 后只读；resolution 回写后的持久只读态；409/11520 已回答、409/11524
 * 已超时、404 已失效或超时、其它失败可重试；非 ApiError 走通用兜底）。
 * MessageItem 接入：task 卡片消息显示「任务汇报」小标，task_confirm 消息
 * 显示「任务确认」小标。fetch 一律走桩，不连真实后端。
 */

/** 记录 TaskCard 订阅 / 退订 agent_task.progress 的轨迹（卸载退订用例用） */
const { taskSyncLog } = vi.hoisted(() => ({ taskSyncLog: [] as string[] }))

vi.mock('@/stores/sync', async (importOriginal) => {
  const mod = await importOriginal<typeof import('@/stores/sync')>()
  return {
    ...mod,
    onSyncAgentTaskProgress: (handler: Parameters<typeof mod.onSyncAgentTaskProgress>[0]) => {
      const off = mod.onSyncAgentTaskProgress(handler)
      taskSyncLog.push('subscribe')
      return () => {
        taskSyncLog.push('unsubscribe')
        off()
      }
    },
  }
})

// apiConfirmToolCall 包一层可编程 mock：客户端会把 fetch 拒绝统一翻成
// ApiError，非 ApiError 分支只有从这里抛才能到达
vi.mock('@/api/conversations', async (importOriginal) => {
  const mod = await importOriginal<typeof import('@/api/conversations')>()
  return { ...mod, apiConfirmToolCall: vi.fn(mod.apiConfirmToolCall) }
})

const zhMessages = (await import('@/locales/zh-CN')).default

function makeI18n() {
  return createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhMessages },
  })
}

async function makeRouter(): Promise<Router> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/tasks/:taskId', name: 'agent-task-detail', component: { template: '<div />' } }],
  })
  await router.push('/')
  await router.isReady()
  return router
}

const wrappers: ReturnType<typeof mount>[] = []

function track<T extends ReturnType<typeof mount>>(wrapper: T): T {
  wrappers.push(wrapper)
  return wrapper
}

beforeEach(() => {
  document.body.innerHTML = ''
  setActivePinia(createPinia())
  taskSyncLog.length = 0
})

afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

// ---- task 卡片 ----

function taskCard(over: Partial<AgentTaskCardData> = {}): AgentTaskCardData {
  return {
    type: 'task',
    taskId: 'task-1',
    status: 'completed',
    title: '调研三款手机的价格与口碑',
    ...over,
  }
}

describe('task 卡片', () => {
  it('显示目标摘要与终态徽标；点击进入 /tasks/{task_id}', async () => {
    const router = await makeRouter()
    const wrapper = track(
      mount(TaskCard, {
        props: { card: taskCard() },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    expect(wrapper.find('[data-testid="task-card-title"]').text()).toBe('调研三款手机的价格与口碑')
    expect(wrapper.find('[data-testid="task-card-status"]').text()).toBe('已完成')
    await wrapper.find('[data-testid="task-card"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('agent-task-detail')
    expect(router.currentRoute.value.params.taskId).toBe('task-1')
  })

  it('失败 / 超时终态用对应徽标文案', async () => {
    const router = await makeRouter()
    const failed = track(
      mount(TaskCard, {
        props: { card: taskCard({ status: 'failed' }) },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    expect(failed.find('[data-testid="task-card-status"]').text()).toBe('失败')

    const timeout = track(
      mount(TaskCard, {
        props: { card: taskCard({ status: 'timeout' }) },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    expect(timeout.find('[data-testid="task-card-status"]').text()).toBe('已超时')
  })

  it('agent_task.progress 命中同一任务时就地更新状态（不刷新页面）', async () => {
    const router = await makeRouter()
    const wrapper = track(
      mount(TaskCard, {
        props: { card: taskCard({ status: 'completed' }) },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    expect(wrapper.find('[data-testid="task-card-status"]').text()).toBe('已完成')

    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'running', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    expect(wrapper.find('[data-testid="task-card-status"]').text()).toBe('运行中')
    expect(wrapper.find('[data-testid="task-card"]').attributes('data-task-status')).toBe('running')
  })

  it('别的事件（其他任务 / 非本事件）不改动卡片状态', async () => {
    const router = await makeRouter()
    const wrapper = track(
      mount(TaskCard, {
        props: { card: taskCard({ status: 'completed' }) },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-other', status: 'running', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    expect(wrapper.find('[data-testid="task-card-status"]').text()).toBe('已完成')
  })

  it('卸载时退订 agent_task.progress（不留下悬挂订阅）', async () => {
    const router = await makeRouter()
    const wrapper = track(
      mount(TaskCard, {
        props: { card: taskCard() },
        global: { plugins: [makeI18n(), router] },
      }),
    )
    expect(taskSyncLog).toEqual(['subscribe'])
    wrapper.unmount()
    expect(taskSyncLog).toEqual(['subscribe', 'unsubscribe'])
  })
})

// ---- task_confirm 卡片 ----

function confirmCard(over: Partial<AgentTaskConfirmCardData> = {}): AgentTaskConfirmCardData {
  return {
    type: 'task_confirm',
    taskId: 'task-1',
    // 无头会话：与消息所在的发起对话（c-1）不同
    conversationId: 'headless-9',
    callId: 'call-9',
    toolName: 'web_search',
    summary: '将联网搜索三款手机的价格',
    actions: ['approve', 'reject'],
    resolution: null,
    ...over,
  }
}

describe('task_confirm 卡片：批准 / 拒绝与错误口径（fetch 桩）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  async function mountCard(data: AgentTaskConfirmCardData = confirmCard()) {
    const wrapper = track(
      mount(TaskConfirmCard, {
        props: { card: data },
        global: { plugins: [makeI18n()] },
      }),
    )
    await flushPromises()
    return wrapper
  }

  it('显示标题、工具中文名与操作摘要', async () => {
    const wrapper = await mountCard()
    const text = wrapper.text()
    expect(text).toContain('子任务操作确认')
    expect(text).toContain('联网搜索')
    expect(wrapper.find('[data-testid="task-confirm-summary"]').text()).toContain('三款手机')
  })

  it('自定义工具显示原始工具名；无摘要不渲染摘要块', async () => {
    const wrapper = await mountCard(confirmCard({ toolName: 'mcp_deploy_bot', summary: null }))
    expect(wrapper.text()).toContain('mcp_deploy_bot')
    expect(wrapper.find('[data-testid="task-confirm-summary"]').exists()).toBe(false)
  })

  it('批准：POST 确认接口用卡片里的无头会话 ID，请求体 { approve: true }，成功后只读「已批准」', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()

    expect(stub.calls).toHaveLength(1)
    expect(stub.calls[0]!.method).toBe('POST')
    // 关键口径：路径里的会话 ID 是卡片里的 conversation_id，不是消息所在会话
    expect(stub.calls[0]!.url).toBe('/api/v1/conversations/headless-9/tool-calls/call-9/confirm')
    expect(stub.calls[0]!.body).toEqual({ approve: true })
    expect(wrapper.find('[data-testid="task-confirm-approved"]').text()).toContain('已批准')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('approved')
  })

  it('拒绝：请求体 { approve: false }，成功后只读「已拒绝」', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-reject"]').trigger('click')
    await flushPromises()

    expect(stub.calls[0]!.body).toEqual({ approve: false })
    expect(wrapper.find('[data-testid="task-confirm-rejected"]').text()).toContain('已拒绝')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
  })

  it('409/11520（该确认已回答过）：显示「该确认已回答」，卡片变只读', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(11520, '该确认已回答过，不能重复回答'), 409),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="task-confirm-answered"]').text()).toBe('该确认已回答')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('answered')
  })

  it('409/11524（确认已超时，任务已按拒绝继续）：显示超时文案，卡片变只读', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(11524, '该确认已超时，任务已按拒绝继续'), 409),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-reject"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="task-confirm-timeout"]').text()).toBe('该确认已超时，任务已按拒绝继续')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('timeout')
  })

  it('404（已失效或超时）：显示「该确认已失效或超时」，卡片变只读', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(11521, '该确认已失效'), 404),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-reject"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="task-confirm-invalid"]').text()).toBe('该确认已失效或超时')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
  })

  it('其它失败：显示后端中文说明，按钮保留可重试，重试成功进入已批准', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用，请稍后再试'), 500),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="task-confirm-error"]').text()).toBe('服务暂时不可用，请稍后再试')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(true)

    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()
    expect(stub.calls).toHaveLength(2)
    expect(wrapper.find('[data-testid="task-confirm-approved"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="task-confirm-error"]').exists()).toBe(false)
  })

  it('非 ApiError 的异常走通用失败兜底，按钮保留可重试', async () => {
    vi.mocked(apiConfirmToolCall).mockRejectedValueOnce(new TypeError('network boom'))
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="task-confirm-error"]').text()).toBe('操作失败，请稍后再试')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(true)
    // 后续调用回到真实实现（fetch 桩没覆盖 → 404 信封）：按失效只读
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="task-confirm-invalid"]').exists()).toBe(true)
  })

  it('请求在途时守卫拦截重复提交，只发出一次请求', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', async () => {
      await gate
      return new Response(null, { status: 204 })
    })
    const wrapper = await mountCard()

    const button = wrapper.find('[data-testid="task-confirm-approve"]')
    // 连续两次不等待：第一次同步把 submitting 置真，第二次命中守卫直接返回
    // （不等下一次渲染，真正走到 submitting 守卫而不是靠按钮 disabled）
    const first = button.trigger('click')
    const second = button.trigger('click')
    await flushPromises()
    void first
    void second
    expect(stub.calls).toHaveLength(1)

    release()
    await flushPromises()
    expect(stub.calls).toHaveLength(1)
    expect(wrapper.find('[data-testid="task-confirm-approved"]').exists()).toBe(true)
  })
})

describe('task_confirm 卡片：resolution 回写后的持久只读态', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  async function mountCard(data: AgentTaskConfirmCardData) {
    const wrapper = track(
      mount(TaskConfirmCard, {
        props: { card: data },
        global: { plugins: [makeI18n()] },
      }),
    )
    await flushPromises()
    return wrapper
  }

  it('刷新后按 resolution 只读：approved → 已批准、rejected → 已拒绝，无按钮', async () => {
    const approved = await mountCard(confirmCard({ resolution: 'approved', actions: [] }))
    expect(approved.find('[data-testid="task-confirm-approved"]').exists()).toBe(true)
    expect(approved.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('approved')
    expect(approved.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)

    const rejected = await mountCard(confirmCard({ resolution: 'rejected', actions: [] }))
    expect(rejected.find('[data-testid="task-confirm-rejected"]').exists()).toBe(true)
    expect(rejected.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('rejected')
    expect(rejected.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
  })

  it('resolution=expired 显示「已超时，任务已按拒绝继续」的只读态', async () => {
    const wrapper = await mountCard(confirmCard({ resolution: 'expired', actions: [] }))
    expect(wrapper.find('[data-testid="task-confirm-timeout"]').text()).toBe('该确认已超时，任务已按拒绝继续')
    expect(wrapper.find('[data-testid="task-confirm-card"]').attributes('data-confirm-status')).toBe('timeout')
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
  })

  it('actions 为空且无 resolution（旧快照 / 形状未知）：按只读失效处理', async () => {
    const wrapper = await mountCard(confirmCard({ actions: [], resolution: null }))
    expect(wrapper.find('[data-testid="task-confirm-invalid"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-reject"]').exists()).toBe(false)
  })

  it('message.updated 整条替换后以消息为准：本地已答让位于回写的 resolution', async () => {
    stub.on('POST', '/conversations/headless-9/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const wrapper = await mountCard(confirmCard())
    // 本地即时反馈：批准成功
    await wrapper.find('[data-testid="task-confirm-approve"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="task-confirm-approved"]').exists()).toBe(true)

    // 后端回写 rejected 并广播 message.updated（整条替换 → card prop 换新对象）
    await wrapper.setProps({ card: confirmCard({ resolution: 'rejected', actions: [] }) })
    expect(wrapper.find('[data-testid="task-confirm-rejected"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="task-confirm-approved"]').exists()).toBe(false)

    // 超时兜底的回写同理：显示「已超时」只读态
    await wrapper.setProps({ card: confirmCard({ resolution: 'expired', actions: [] }) })
    expect(wrapper.find('[data-testid="task-confirm-timeout"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="task-confirm-approve"]').exists()).toBe(false)
  })
})

// ---- MessageItem 接入 ----

function taskMessage(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'm-task',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'assistant',
    content: '任务已完成：A 最划算。',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    origin: 'task',
    card: taskCard(),
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

function mountItem(message: ChatMessage, router: Router): VueWrapper {
  return track(
    mount(MessageItem, {
      attachTo: document.body,
      props: { message, streaming: false, conversationGenerating: false, branch: null },
      global: { plugins: [createPinia(), makeI18n(), router] },
    }),
  )
}

describe('MessageItem 渲染子 agent 任务卡片', () => {
  it('带 task 卡片的消息渲染卡片与「任务汇报」来源小标；点击进任务详情', async () => {
    const router = await makeRouter()
    const wrapper = mountItem(taskMessage(), router)
    await flushPromises()
    expect(wrapper.find('[data-testid="message-origin"]').text()).toBe('任务汇报')
    expect(wrapper.find('[data-testid="task-card"]').exists()).toBe(true)
    await wrapper.find('[data-testid="task-card"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.params.taskId).toBe('task-1')
  })

  it('确认请求消息（task_confirm 卡片）显示「任务确认」小标，不用「任务汇报」', async () => {
    const router = await makeRouter()
    const wrapper = mountItem(
      taskMessage({
        id: 'm-confirm',
        origin: 'task',
        card: confirmCard(),
        content: '任务需要确认一个敏感操作。',
      }),
      router,
    )
    await flushPromises()
    expect(wrapper.find('[data-testid="message-origin"]').text()).toBe('任务确认')
    expect(wrapper.find('[data-testid="task-confirm-card"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="task-card"]').exists()).toBe(false)
  })

  it('卡片形状不对（映射层降级为 null）时按纯文本展示', async () => {
    const router = await makeRouter()
    const wrapper = mountItem(taskMessage({ card: null }), router)
    await flushPromises()
    expect(wrapper.find('[data-testid="task-card"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="task-confirm-card"]').exists()).toBe(false)
    // 正文交给 MarkdownContent 渲染（渲染链由 markdown.test.ts 覆盖），卡片不存在即可
    expect(wrapper.findComponent({ name: 'MarkdownContent' }).exists()).toBe(true)
  })
})
