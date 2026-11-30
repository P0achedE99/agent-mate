import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, RouterLink, type Router } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import AgentTasksView from '@/views/AgentTasksView.vue'
import AgentTaskDetailView from '@/views/AgentTaskDetailView.vue'
import AgentTaskCreateDialog from '@/components/agentTasks/AgentTaskCreateDialog.vue'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import NavList from '@/components/layout/NavList.vue'
import { Select } from '@/components/ui'
import { toast } from 'vue-sonner'
import { useSyncStore } from '@/stores/sync'
import type { SyncStreamEvent } from '@/api/sync'

/**
 * 自主任务页（T3）：列表卡片摘要（目标 / 智能体 / 状态 / 已用时 / 步骤进度 /
 * 费用）、页签过滤、轮询（有进行中才轮、全部到终态停、页面隐藏停、回前台
 * 立即刷）、新建（校验、无智能体指引、提交跳详情）、agent_task.progress 实时
 * 接入、详情（步骤时间线排序与展开、结果、用量、干预按钮可用性与取消确认、
 * 404 空态）、侧栏入口。全部走 fetch 桩与内存令牌，不连真实后端。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

const NOW = new Date('2026-11-28T10:00:00Z').getTime()

/** 桩里可变任务的当前状态；轮询用例里推进到终态以停表 */
let mutableTaskStatus: string

function agentDto(over: Record<string, unknown> = {}) {
  return {
    id: 'agent-1',
    name: '调研助手',
    description: '',
    avatar_file_id: null,
    avatar_url: null,
    variables: [],
    system_prompt: '',
    model_config: { provider_id: '', model_id: 'gpt', temperature: 0.7, top_p: 1, max_output_tokens: 4096 },
    greeting: '',
    suggested_questions: [],
    enabled_tools: [],
    knowledge_base_ids: [],
    memory_enabled: true,
    memory_scope: 'global',
    allow_subagent: true,
    is_builtin: false,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
    ...over,
  }
}

function taskDto(over: Record<string, unknown> = {}) {
  return {
    id: 'task-1',
    conversation_id: null,
    agent_id: 'agent-1',
    goal: '调研三款手机的价格并给对比结论',
    context: null,
    constraints: { time_limit_minutes: 90 },
    status: 'queued',
    pause_reason: null,
    guidance: null,
    rounds_used: 2,
    duration_ms: null,
    usage: null,
    cost_amount: null,
    result: null,
    error_message: null,
    report_status: 'skipped',
    dispatch_message_id: null,
    started_at: '2026-11-28T09:59:00Z',
    finished_at: null,
    created_at: '2026-11-28T09:58:00Z',
    updated_at: '2026-11-28T09:59:00Z',
    ...over,
  }
}

function stepDto(over: Record<string, unknown> = {}) {
  return {
    index: 1,
    type: 'think',
    title: '拆解目标',
    input_summary: '目标原文',
    output_summary: '拆成 3 个子问题',
    status: 'done',
    duration_ms: 1500,
    created_at: '2026-11-28T09:59:10Z',
    ...over,
  }
}

/** 列表桩：带 status 过滤的请求只回同状态的条目，其余（无过滤 / 其他状态）回空 */
function stubList(list: Record<string, unknown>[]) {
  stub.on('GET', '/agent-tasks', (call) => {
    const status = new URL(call.url, 'http://localhost').searchParams.get('status')
    const filtered = status ? list.filter((task) => task.status === status) : list
    return envelope({ list: filtered, total: filtered.length, page: 1, page_size: 20 })
  })
}

function stubStepsFor(taskId: string, list: Record<string, unknown>[]) {
  stub.on('GET', `/agent-tasks/${taskId}/steps`, () =>
    envelope({ list, total: list.length, page: 1, page_size: 100 }),
  )
}

function stubDetail(over: Record<string, unknown> = {}, steps?: Record<string, unknown>[]) {
  stub.on('GET', '/agent-tasks/task-1', () =>
    envelope({
      ...taskDto({ status: 'running', started_at: '2026-11-28T09:59:00Z', ...over }),
      steps: steps ?? [stepDto()],
    }),
  )
}

async function makeRouter(): Promise<Router> {
  return createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/tasks', name: 'agent-tasks', component: AgentTasksView },
      { path: '/tasks/:taskId', name: 'agent-task-detail', component: AgentTaskDetailView },
      // 等待确认任务的「回到发起对话」入口跳这里（会话页本体不在本测试范围）
      { path: '/c/:id', name: 'conversation', component: { template: '<div />' } },
      // 无关联会话任务的「去主对话确认」入口跳首页（主对话入口在首页接管）
      { path: '/', name: 'home', component: { template: '<div />' } },
    ],
  })
}

async function mountView(
  component: typeof AgentTasksView | typeof AgentTaskDetailView,
  path = '/tasks',
): Promise<VueWrapper> {
  router = await makeRouter()
  await router.push(path)
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  const view = mount(component, {
    attachTo: document.body,
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  wrapper = view
  return view
}

function bodyElement(testid: string): HTMLElement | null {
  return document.querySelector<HTMLElement>(`[data-testid="${testid}"]`)
}

function viewElement(view: VueWrapper, testid: string): HTMLElement | null {
  const found = view.find(`[data-testid="${testid}"]`)
  return found.exists() ? (found.element as HTMLElement) : null
}

async function clickViewButton(view: VueWrapper, testid: string): Promise<void> {
  const button = view.find(`[data-testid="${testid}"]`)
  if (!button.exists()) throw new Error(`找不到按钮 ${testid}`)
  await button.trigger('click')
  await flushPromises()
}

/** 对话框内容经 Teleport 挂在 body 上：按钮一律从 body 查 */
async function clickBodyButton(testid: string): Promise<void> {
  await flushPromises()
  const button = bodyElement(testid)
  if (!button) throw new Error(`找不到按钮 ${testid}`)
  button.click()
  await flushPromises()
}

function setInputValue(testid: string, value: string): void {
  const input = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

/** jsdom 的 visibilityState 是原型上的只读访问器：实例级覆盖 + 文件级还原 */
let visibilityState: 'visible' | 'hidden' = 'visible'
Object.defineProperty(document, 'visibilityState', {
  configurable: true,
  get: () => visibilityState,
})

function setPageVisible(visible: 'visible' | 'hidden'): void {
  visibilityState = visible
  document.dispatchEvent(new Event('visibilitychange'))
}

beforeEach(() => {
  vi.useFakeTimers({
    now: NOW,
    toFake: ['Date', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'],
  })
  setActivePinia(createPinia())
  stub = installFetchStub()
  mutableTaskStatus = 'running'
  visibilityState = 'visible'
  stub.on('GET', '/agents', () =>
    envelope({ list: [agentDto()], total: 1, page: 1, page_size: 100 }),
  )
  // 默认列表桩：单条任务，状态跟 mutableTaskStatus 走（轮询用例推进到终态）
  stub.on('GET', '/agent-tasks', (call) => {
    const status = new URL(call.url, 'http://localhost').searchParams.get('status')
    const task = taskDto({ status: mutableTaskStatus })
    const filtered = !status || status === mutableTaskStatus ? [task] : []
    return envelope({ list: filtered, total: filtered.length, page: 1, page_size: 20 })
  })
  stubStepsFor('task-1', [
    stepDto({ index: 1, status: 'done', duration_ms: 1500 }),
    stepDto({ index: 2, type: 'tool', title: '搜索价格', status: 'running', duration_ms: null, input_summary: null, output_summary: null }),
  ])
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  vi.useRealTimers()
})

describe('列表页：卡片与页签', () => {
  it('卡片显示目标、状态、智能体、已用时、步骤进度；费用有值才显示', async () => {
    stubList([taskDto({ status: 'running' })])
    stubStepsFor('task-1', [
      stepDto({ index: 1, status: 'done', duration_ms: 1500 }),
      stepDto({ index: 2, type: 'tool', title: '搜索价格', status: 'done', duration_ms: 20_000 }),
    ])
    const view = await mountView(AgentTasksView, '/tasks')
    expect(view.find('[data-testid="agent-tasks-view"]').exists()).toBe(true)
    expect(viewElement(view, 'agent-task-goal-task-1')?.textContent).toContain('调研三款手机')
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('运行中')
    expect(viewElement(view, 'agent-task-agent-task-1')?.textContent).toContain('调研助手')
    // started_at = 09:59:00，now = 10:00:00 → 1 分钟
    expect(viewElement(view, 'agent-task-elapsed-task-1')?.textContent).toContain('1 分钟')
    expect(viewElement(view, 'agent-task-steps-task-1')?.textContent).toContain('2/2')
    expect(viewElement(view, 'agent-task-cost-task-1')).toBeNull()
  })

  it('排队中没有步骤时显示「准备中」与「等待执行」', async () => {
    stubList([taskDto({ id: 'task-q', status: 'queued', started_at: null, created_at: '2026-11-28T09:58:00Z', updated_at: '2026-11-28T09:58:00Z' })])
    stub.on('GET', '/agent-tasks/task-q/steps', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 100 }),
    )
    const view = await mountView(AgentTasksView, '/tasks')
    expect(viewElement(view, 'agent-task-steps-task-q')?.textContent).toContain('准备中')
    expect(viewElement(view, 'agent-task-elapsed-task-q')?.textContent).toContain('等待执行')
  })

  it('已完成的卡片显示费用（分 → 元，去尾零）', async () => {
    stubList([taskDto({ id: 'task-c', status: 'completed', cost_amount: 1050, started_at: null, created_at: '2026-11-28T08:00:00Z', updated_at: '2026-11-28T09:00:00Z' })])
    stub.on('GET', '/agent-tasks/task-c/steps', () =>
      envelope({ list: [stepDto()], total: 1, page: 1, page_size: 100 }),
    )
    const view = await mountView(AgentTasksView, '/tasks')
    // 已完成任务在「已完成」页签里
    await clickViewButton(view, 'agent-tasks-tab-completed')
    expect(viewElement(view, 'agent-task-cost-task-c')?.textContent).toContain('¥10.5')
  })

  it('切页签按对应状态重新取数', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    const callsBefore = stub.calls.length
    await clickViewButton(view, 'agent-tasks-tab-paused')
    const pausedCalls = stub.calls
      .slice(callsBefore)
      .map((call) => new URL(call.url, 'http://localhost').searchParams.get('status'))
    expect(pausedCalls).toEqual(['paused'])

    await clickViewButton(view, 'agent-tasks-tab-ended')
    const endedCalls = stub.calls
      .slice(callsBefore)
      .map((call) => new URL(call.url, 'http://localhost').searchParams.get('status'))
    expect(endedCalls.slice(-3).sort()).toEqual(['cancelled', 'failed', 'timeout'])
  })

  it('点击卡片跳详情', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    // 卡片根节点可点（role="button"）：data-testid 在卡片上，点击整卡进入详情
    await clickViewButton(view, 'agent-task-card-task-1')
    expect(router.currentRoute.value.name).toBe('agent-task-detail')
    expect(router.currentRoute.value.params.taskId).toBe('task-1')
  })

  it('paused(confirm)：显示「等待你确认」，卡内入口直达发起对话', async () => {
    stubList([taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: 'conv-1' })])
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('等待你确认')
    await clickViewButton(view, 'agent-task-go-conversation-task-1')
    expect(router.currentRoute.value.path).toBe('/c/conv-1')
  })

  it('paused(confirm) 无关联会话：显示「确认卡片在主对话里」并提供去主对话入口', async () => {
    stubList([taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: null })])
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('等待你确认')
    // 无会话：不出现发起对话入口，改给主对话说明与入口
    expect(view.find('[data-testid="agent-task-go-conversation-task-1"]').exists()).toBe(false)
    expect(viewElement(view, 'agent-task-card-task-1')?.textContent).toContain('确认卡片在主对话里')
    await clickViewButton(view, 'agent-task-go-main-task-1')
    expect(router.currentRoute.value.path).toBe('/')
  })

  it('paused(limit)：显示「已达上限」，无对话入口', async () => {
    stubList([taskDto({ status: 'paused', pause_reason: 'limit', conversation_id: 'conv-1' })])
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('已达上限')
    expect(view.find(`[data-testid="agent-task-go-conversation-task-1"]`).exists()).toBe(false)
  })

  it('运行中已请求暂停：徽标显示「暂停请求中」，不是「用户暂停」', async () => {
    stubList([taskDto({ status: 'running', pause_reason: 'user' })])
    const view = await mountView(AgentTasksView, '/tasks')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('暂停请求中')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).not.toContain('用户暂停')
  })

  it('键盘：焦点在「回到发起对话」按钮上时外层整卡不吞 Enter', async () => {
    stubList([taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: 'conv-1' })])
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')

    // 焦点在内层按钮：keydown 冒泡到外层被 .self 拦下，不误跳详情
    await view.find('[data-testid="agent-task-go-conversation-task-1"]').trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('agent-tasks')
    // 浏览器对聚焦按钮的 Enter 默认行为是 click（jsdom 不合成，这里等效触发）
    await view.find('[data-testid="agent-task-go-conversation-task-1"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/c/conv-1')
  })

  it('键盘：卡片聚焦时 Enter 与空格都进详情（role=button 的激活键）', async () => {
    stubList([taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: 'conv-1' })])
    let view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    await view.find('[data-testid="agent-task-card-task-1"]').trigger('keydown.enter')
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('agent-task-detail')

    // 新挂一份测空格
    view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    await view.find('[data-testid="agent-task-card-task-1"]').trigger('keydown', { key: ' ' })
    await flushPromises()
    expect(router.currentRoute.value.name).toBe('agent-task-detail')
  })
})

describe('列表页：轮询控制', () => {
  function listCallsSince(count: number): number {
    return stub.calls
      .slice(count)
      .filter((call) => call.method === 'GET' && call.url.includes('/agent-tasks?') && !call.url.includes('/steps'))
      .length
  }

  it('有进行中的任务：每 5 秒静默刷新（无骨架屏），全部到终态即停', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    const callsAfterLoad = stub.calls.length
    expect(view.find('[data-testid="agent-tasks-loading"]').exists()).toBe(false)

    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    // 一轮轮询：queued + running 各一列列表 + 进行中任务的步骤重取
    expect(listCallsSince(callsAfterLoad)).toBe(2)
    expect(view.find('[data-testid="agent-tasks-loading"]').exists()).toBe(false)

    // 任务离开运行中：这一轮刷完轮询停止
    mutableTaskStatus = 'completed'
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    const callsAfterStop = stub.calls.length
    expect(callsAfterStop).toBeGreaterThan(callsAfterLoad)

    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(stub.calls.length).toBe(callsAfterStop)
  })

  it('页面隐藏即停，回前台立即刷一次并恢复轮询', async () => {
    await mountView(AgentTasksView, '/tasks')
    const callsAfterLoad = stub.calls.length

    setPageVisible('hidden')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(20_000)
    await flushPromises()
    expect(stub.calls.length).toBe(callsAfterLoad)

    setPageVisible('visible')
    await flushPromises()
    // 回前台立即静默刷新一次
    expect(stub.calls.length).toBeGreaterThan(callsAfterLoad)
    // 且轮询恢复：再走 5 秒又一轮
    const callsAfterResume = stub.calls.length
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(stub.calls.length).toBeGreaterThan(callsAfterResume)
  })

  it('加载态不轮询：静默刷新不把骨架屏拉起来', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(view.find('[data-testid="agent-tasks-loading"]').exists()).toBe(false)
    expect(view.find('[data-testid="agent-tasks-error"]').exists()).toBe(false)
  })
})

describe('列表页：agent_task.progress 实时接入', () => {
  it('列表里有该任务才刷新（事件合并 400ms 后一次重取）；未知任务与非法 status 忽略', async () => {
    await mountView(AgentTasksView, '/tasks')
    const sync = useSyncStore()
    const callsAfterLoad = stub.calls.length

    // 列表里的任务：合并窗口后一次静默刷新（连发三条也只刷一次）
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'paused', steps: [] },
    } as SyncStreamEvent)
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'running', steps: [] },
    } as SyncStreamEvent)
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'queued', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    expect(stub.calls.length).toBe(callsAfterLoad)
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(stub.calls.length).toBeGreaterThan(callsAfterLoad)
    const listRefreshCalls = stub.calls.length

    // 未知任务：不安排刷新
    const before = stub.calls.length
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-unknown', status: 'completed', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(stub.calls.length).toBe(before)

    // 非法 status：整条事件忽略
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'bogus', steps: [] },
    } as unknown as SyncStreamEvent)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(stub.calls.length).toBe(before)
    void listRefreshCalls
  })
})

describe('列表页：新建', () => {
  it('目标为空提交：给校验提示且不发请求', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-create')
    await clickBodyButton('agent-task-form-submit')
    expect(bodyElement('agent-task-form-error')?.textContent).toContain('请填写目标')
    expect(stub.calls.filter((call) => call.method === 'POST')).toHaveLength(0)
  })

  it('时限越界给提示；提交成功后带约束跳详情', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    stub.on('POST', '/agent-tasks', () => jsonResponse(envelope(taskDto({ id: 'task-new' })), 201))
    await clickViewButton(view, 'agent-tasks-create')

    setInputValue('agent-task-form-goal', '  整理这份材料  ')
    setInputValue('agent-task-form-time-limit', '500')
    const dialog = view.findComponent(AgentTaskCreateDialog)
    await dialog.findAllComponents(Select)[0]!.vm.$emit('update:modelValue', 'agent-1')
    await flushPromises()
    await clickBodyButton('agent-task-form-submit')
    expect(bodyElement('agent-task-form-error')?.textContent).toContain('1–480')

    setInputValue('agent-task-form-time-limit', '120')
    const context = document.querySelector<HTMLTextAreaElement>('[data-testid="agent-task-form-context"]')!
    context.value = '背景：A 项目'
    context.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    await clickBodyButton('agent-task-form-submit')
    await flushPromises()

    const post = stub.calls.find((call) => call.method === 'POST' && call.url.endsWith('/agent-tasks'))
    expect(post?.body).toEqual({
      agent_id: 'agent-1',
      goal: '整理这份材料',
      context: '背景：A 项目',
      constraints: { time_limit_minutes: 120 },
    })
    expect(router.currentRoute.value.name).toBe('agent-task-detail')
    expect(router.currentRoute.value.params.taskId).toBe('task-new')
    expect(toast.success).toHaveBeenCalled()
  })

  it('费用上限输入按新口径说明（按已对账费用判定，有延迟）；填了折成分进 constraints', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    stub.on('POST', '/agent-tasks', () => jsonResponse(envelope(taskDto({ id: 'task-cost' })), 201))
    await clickViewButton(view, 'agent-tasks-create')

    // 说明里如实写明「按已对账的累计费用判定，对账有延迟」
    expect(document.body.textContent).toContain('按已对账的累计费用判定，对账有延迟')

    setInputValue('agent-task-form-goal', '做它')
    setInputValue('agent-task-form-cost-limit', '10.5')
    const dialog = view.findComponent(AgentTaskCreateDialog)
    await dialog.findAllComponents(Select)[0]!.vm.$emit('update:modelValue', 'agent-1')
    await flushPromises()
    await clickBodyButton('agent-task-form-submit')
    await flushPromises()

    const post = stub.calls.find((call) => call.method === 'POST' && call.url.endsWith('/agent-tasks'))
    expect(post?.body).toEqual({
      agent_id: 'agent-1',
      goal: '做它',
      constraints: { time_limit_minutes: 90, cost_limit: 1050 },
    })
  })

  it('费用上限非法（负数 / 三位小数）给校验文案且不发请求', async () => {
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-create')
    setInputValue('agent-task-form-goal', '做它')
    setInputValue('agent-task-form-cost-limit', '-1')
    const dialog = view.findComponent(AgentTaskCreateDialog)
    await dialog.findAllComponents(Select)[0]!.vm.$emit('update:modelValue', 'agent-1')
    await flushPromises()
    await clickBodyButton('agent-task-form-submit')
    expect(bodyElement('agent-task-form-error')?.textContent).toContain('费用上限')
    expect(stub.calls.filter((call) => call.method === 'POST')).toHaveLength(0)
  })

  it('智能体下拉只拿到允许派发的自建智能体', async () => {
    stub.on('GET', '/agents', () =>
      envelope({
        list: [
          agentDto({ id: 'builtin', name: '内置助手', is_builtin: true, allow_subagent: true }),
          agentDto({ id: 'agent-off', name: '未开派发', allow_subagent: false }),
          agentDto({ id: 'agent-1', name: '调研助手', allow_subagent: true }),
        ],
        total: 3,
        page: 1,
        page_size: 100,
      }),
    )
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-create')
    const dialog = view.findComponent(AgentTaskCreateDialog)
    expect(dialog.props('agents')).toEqual([{ id: 'agent-1', name: '调研助手' }])
  })

  it('一个可派发的智能体都没有：给指引与链接，不放表单', async () => {
    stub.on('GET', '/agents', () =>
      envelope({ list: [agentDto({ id: 'agent-off', name: '未开派发', allow_subagent: false })], total: 1, page: 1, page_size: 100 }),
    )
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-create')
    expect(bodyElement('agent-task-no-agents')).not.toBeNull()
    expect(bodyElement('agent-task-no-agents-body')?.textContent).toContain('允许派发')
    expect(document.querySelector('[data-testid="agent-task-no-agents-link"]')?.getAttribute('href')).toBe('/agents')
    expect(bodyElement('agent-task-form')).toBeNull()
  })
})

describe('详情页：步骤时间线、结果与用量', () => {
  it('乱序步骤按序号渲染；展开看输入 / 输出摘要；完成步骤显示耗时', async () => {
    stubDetail({}, [
      stepDto({ index: 2, type: 'tool', title: '搜索价格', status: 'done', duration_ms: 20_000, input_summary: '三款手机', output_summary: '价格表' }),
      stepDto({ index: 1 }),
    ])
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    const stepNodes = view
      .findAll('[data-testid^="agent-task-step-"]')
      .filter((node) => /agent-task-step-\d+$/.test(node.attributes('data-testid') as string))
    expect(stepNodes.map((node) => node.attributes('data-testid'))).toEqual(['agent-task-step-1', 'agent-task-step-2'])
    expect(viewElement(view, 'agent-task-step-duration-1')?.textContent).toContain('1 秒')
    expect(viewElement(view, 'agent-task-step-duration-2')?.textContent).toContain('20 秒')

    await clickViewButton(view, 'agent-task-step-toggle-2')
    const detail = viewElement(view, 'agent-task-step-detail-2')
    expect(detail?.textContent).toContain('三款手机')
    expect(detail?.textContent).toContain('价格表')
  })

  it('已完成：结果区渲染、用量区给轮数与 token 与费用、干预区显示已结束', async () => {
    stubDetail({
      status: 'completed',
      result: '# 结论\nA 最划算',
      duration_ms: 61_000,
      started_at: '2026-11-28T09:01:00Z',
      finished_at: '2026-11-28T09:02:01Z',
      usage: { input_tokens: 100, output_tokens: 200, cost: '0.35' },
      cost_amount: 35,
    })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    // 结果经 MarkdownContent 渲染（markdown-it 的动态 import 在假定时器下不保证
    // 上屏时机），这里断言接线：结果卡存在且把 result 原文交给了渲染组件；
    // markdown-it 渲染链本身由 markdown.test.ts 覆盖
    const markdown = view.findComponent(MarkdownContent)
    expect(markdown.exists()).toBe(true)
    expect(markdown.props('text')).toContain('结论')
    expect(viewElement(view, 'agent-task-intervene-ended')?.textContent).toContain('无需干预')
    const usage = viewElement(view, 'agent-task-usage')!.textContent ?? ''
    expect(usage).toContain('2')
    expect(usage).toContain('100')
    expect(usage).toContain('200')
    expect(usage).toContain('0.35')
  })

  it('失败显示后端原因；超时无原因给兜底文案', async () => {
    stubDetail({ status: 'failed', error_message: '渠道调用失败' })
    let view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-failure')?.textContent).toContain('渠道调用失败')
    view.unmount()
    wrapper = null

    stubDetail({ status: 'timeout', error_message: null })
    view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-failure')?.textContent).toContain('超')
  })

  it('404 给「任务不存在」空态', async () => {
    // 不注册 /agent-tasks/task-1 处理器：桩默认回 404
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-detail-not-found')?.textContent).toContain('任务不存在')
  })

  it('详情轮询：进行中每 5 秒静默刷新，到终态即停', async () => {
    stubDetail({ status: 'running' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    const callsAfterLoad = stub.calls.length

    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    expect(stub.calls.length).toBeGreaterThan(callsAfterLoad)

    stubDetail({ status: 'completed', duration_ms: 61_000, finished_at: '2026-11-28T09:02:01Z', result: '完成' })
    await vi.advanceTimersByTimeAsync(5000)
    await flushPromises()
    const callsAfterStop = stub.calls.length
    expect(viewElement(view, 'agent-task-intervene-ended')).not.toBeNull()

    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(stub.calls.length).toBe(callsAfterStop)
  })

  it('agent_task.progress 事件命中本任务时刷新（事件合并 400ms 后一次重取）', async () => {
    stubDetail({ status: 'running' })
    await mountView(AgentTaskDetailView, '/tasks/task-1')
    const callsAfterLoad = stub.calls.length

    const sync = useSyncStore()
    // 连发三条事件：合并窗口内只安排一次重取
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'paused', steps: [] },
    } as SyncStreamEvent)
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'running', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    expect(stub.calls.length).toBe(callsAfterLoad)
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(stub.calls.length).toBeGreaterThan(callsAfterLoad)

    // 别的任务的事件不触发重取
    const before = stub.calls.length
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-other', status: 'completed', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(stub.calls.length).toBe(before)
  })

  it('agent_task.progress 的步骤就地替换渲染，不等重取（页面不刷新也能看到步骤逐步出现）', async () => {
    stubDetail({ status: 'running' }, [stepDto({ index: 1 })])
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(view.find('[data-testid="agent-task-step-2"]').exists()).toBe(false)

    // 让合并窗口后的重取详情挂起：事件里的步骤必须先于重取结果上屏
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    stub.on('GET', '/agent-tasks/task-1', async () => {
      await gate
      return envelope({ ...taskDto({ status: 'running' }), steps: [stepDto({ index: 1 })] })
    })

    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: {
        task_id: 'task-1',
        status: 'running',
        steps: [
          {
            index: 1,
            type: 'think',
            title: '拆解目标',
            status: 'done',
            duration_ms: 1500,
          },
          { index: 2, type: 'tool', title: '搜索价格', status: 'running', duration_ms: null },
        ],
      },
    } as unknown as SyncStreamEvent)
    await flushPromises()
    // 重取还挂在窗口定时器与 GET 门后：步骤已就地出现
    expect(view.find('[data-testid="agent-task-step-2"]').exists()).toBe(true)
    expect(viewElement(view, 'agent-task-step-2')?.textContent).toContain('搜索价格')
    expect(viewElement(view, 'agent-task-step-status-2')?.textContent).toContain('执行中')

    release()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
  })

  it('agent_task.progress 的事件 status 就地更新状态徽标', async () => {
    stubDetail({ status: 'running' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('运行中')

    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    stub.on('GET', '/agent-tasks/task-1', async () => {
      await gate
      return envelope({ ...taskDto({ status: 'running' }), steps: [stepDto()] })
    })

    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'paused', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已暂停')

    release()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
  })

  it('首屏加载在途时收到进度事件：放行后骨架消失、详情渲染（不永久停留）', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    let firstCall = true
    stub.on('GET', '/agent-tasks/task-1', async () => {
      // 第一次是首屏加载：挂起不放行
      if (firstCall) {
        firstCall = false
        await gate
      }
      return envelope({
        ...taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: 'conv-1' }),
        steps: [stepDto()],
      })
    })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    // 首屏还在骨架
    expect(view.find('[data-testid="agent-task-detail-loading"]').exists()).toBe(true)

    // 进度事件在首屏在途时到达（就地应用无处可落：detail 还是 null），随后
    // 合并窗口到点触发静默重取——它作废首屏请求序号但必须把骨架收走
    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'paused', steps: [] },
    } as SyncStreamEvent)
    await flushPromises()
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(view.find('[data-testid="agent-task-detail-loading"]').exists()).toBe(false)
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已暂停')
    expect(view.find('[data-testid="agent-task-await-confirm"]').exists()).toBe(true)

    // 首屏请求放行：序号已作废，不得覆盖静默重取的结果
    release()
    await flushPromises()
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已暂停')
    expect(view.find('[data-testid="agent-task-await-confirm"]').exists()).toBe(true)
  })

  it('静默重取失败安排一次重试：paused(confirm) 的入口在补取后出现', async () => {
    stubDetail({ status: 'running' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('运行中')

    // 之后一次失败、随后成功（paused(confirm) 带会话 ID）
    let failed = false
    stub.on('GET', '/agent-tasks/task-1', () => {
      if (!failed) {
        failed = true
        return jsonResponse(errorEnvelope(50000, '服务暂时不可用，请稍后再试'), 500)
      }
      return envelope({
        ...taskDto({ status: 'paused', pause_reason: 'confirm', conversation_id: 'conv-1' }),
        steps: [stepDto()],
      })
    })

    const sync = useSyncStore()
    sync.dispatch({
      event: 'agent_task.progress',
      data: { task_id: 'task-1', status: 'paused', steps: [] },
    } as SyncStreamEvent)
    // 合并窗口到点：静默重取失败（500）→ 不打断用户，安排一次重试
    await vi.advanceTimersByTimeAsync(400)
    await flushPromises()
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已暂停')
    expect(view.find('[data-testid="agent-task-await-confirm"]').exists()).toBe(false)

    // 重试到点：补取成功，回到发起对话的入口出现
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(view.find('[data-testid="agent-task-await-confirm"]').exists()).toBe(true)
  })
})

describe('列表页：删除终态任务', () => {
  it('终态卡片显示删除；确认后 DELETE 并就地移除条目', async () => {
    stubList([taskDto({ id: 'task-c', status: 'completed' })])
    stub.on('DELETE', '/agent-tasks/task-c', () => new Response(null, { status: 204 }))
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-completed')
    expect(view.find('[data-testid="agent-task-delete-task-c"]').exists()).toBe(true)

    // 弹层先取消：不发请求
    await clickViewButton(view, 'agent-task-delete-task-c')
    expect(bodyElement('agent-tasks-delete-dialog')).not.toBeNull()
    await clickBodyButton('agent-tasks-delete-cancel')
    expect(stub.calls.filter((call) => call.method === 'DELETE')).toHaveLength(0)

    // 确认：DELETE 发出，条目就地移除、计数收口
    await clickViewButton(view, 'agent-task-delete-task-c')
    await clickBodyButton('agent-tasks-delete-confirm')
    const del = stub.calls.find((call) => call.method === 'DELETE')
    expect(del?.url).toBe('/api/v1/agent-tasks/task-c')
    expect(view.find('[data-testid="agent-task-card-task-c"]').exists()).toBe(false)
    expect(bodyElement('agent-tasks-empty')).not.toBeNull()
    expect(toast.success).toHaveBeenCalledWith('任务已删除')
  })

  it('非终态任务不显示删除入口（queued / running / paused）', async () => {
    stubList([
      taskDto({ id: 'task-q', status: 'queued' }),
      taskDto({ id: 'task-r', status: 'running' }),
      taskDto({ id: 'task-p', status: 'paused', pause_reason: 'user' }),
    ])
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-paused')
    expect(view.find('[data-testid="agent-task-delete-task-p"]').exists()).toBe(false)

    await clickViewButton(view, 'agent-tasks-tab-active')
    expect(view.find('[data-testid="agent-task-delete-task-q"]').exists()).toBe(false)
    expect(view.find('[data-testid="agent-task-delete-task-r"]').exists()).toBe(false)
  })

  it('409（任务尚未结束）：显示后端中文说明，条目保留', async () => {
    stubList([taskDto({ id: 'task-c', status: 'completed' })])
    stub.on('DELETE', '/agent-tasks/task-c', () =>
      jsonResponse(errorEnvelope(14104, '任务尚未结束，请先取消再删除'), 409),
    )
    const view = await mountView(AgentTasksView, '/tasks')
    await clickViewButton(view, 'agent-tasks-tab-completed')
    await clickViewButton(view, 'agent-task-delete-task-c')
    await clickBodyButton('agent-tasks-delete-confirm')
    expect(toast.error).toHaveBeenCalledWith('任务尚未结束，请先取消再删除')
    expect(view.find('[data-testid="agent-task-card-task-c"]').exists()).toBe(true)
  })
})

describe('详情页：干预', () => {
  function stubDetailForIntervene(status: string, over: Record<string, unknown> = {}) {
    stubDetail({ status, started_at: status === 'queued' ? null : '2026-11-28T09:59:00Z', ...over })
  }

  it('排队中：可暂停、可取消；暂停成功就地更新状态', async () => {
    stubDetailForIntervene('queued')
    stub.on('POST', '/agent-tasks/task-1/pause', () =>
      jsonResponse(envelope(taskDto({ status: 'paused', pause_reason: 'user' }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(view.find('[data-testid="agent-task-pause"]').attributes('disabled')).toBeUndefined()
    expect(view.find('[data-testid="agent-task-cancel"]').attributes('disabled')).toBeUndefined()

    await clickViewButton(view, 'agent-task-pause')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/pause'))
    expect(post?.body).toBeUndefined()
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已暂停')
    expect(viewElement(view, 'agent-task-intervene-paused-note')).not.toBeNull()
  })

  it('运行中：可请求暂停，成功后提示「将在本轮结束后暂停」且按钮不可重复点击', async () => {
    stubDetailForIntervene('running')
    stub.on('POST', '/agent-tasks/task-1/pause', () =>
      jsonResponse(envelope(taskDto({ status: 'running', pause_reason: 'user' }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-pause-hint-running')?.textContent).toContain('当前轮')
    expect(view.find('[data-testid="agent-task-pause"]').attributes('disabled')).toBeUndefined()

    await clickViewButton(view, 'agent-task-pause')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/pause'))
    expect(post?.body).toBeUndefined()
    // 请求暂停已受理（状态仍是 running、pause_reason=user）：提示出现，按钮禁用
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('运行中')
    expect(viewElement(view, 'agent-task-pause-requested-note')?.textContent).toContain('将在本轮结束后暂停')
    expect(view.find('[data-testid="agent-task-pause"]').attributes('disabled')).toBeDefined()
    expect(toast.success).toHaveBeenCalledWith('已请求暂停，将在本轮结束后暂停')
  })

  it('运行中：取消走二次确认', async () => {
    stubDetailForIntervene('running')
    stub.on('POST', '/agent-tasks/task-1/cancel', () =>
      jsonResponse(envelope(taskDto({ status: 'cancelled', finished_at: '2026-11-28T10:00:00Z', duration_ms: 60_000 }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')

    await clickViewButton(view, 'agent-task-cancel')
    expect(bodyElement('agent-task-cancel-confirm')).not.toBeNull()
    // 确认框里点「取消任务」按钮之前先点「取消」关闭：不发生取消请求
    const dialogButtons = Array.from(document.querySelectorAll('[data-testid="agent-task-cancel-confirm"] button'))
    const closeButton = dialogButtons.find(
      (button): button is HTMLButtonElement =>
        button.textContent!.includes('取消') && button.getAttribute('data-testid') !== 'agent-task-cancel-confirm-button',
    )
    closeButton?.click()
    await flushPromises()
    expect(stub.calls.filter((call) => call.url.includes('/cancel'))).toHaveLength(0)

    await clickViewButton(view, 'agent-task-cancel')
    await clickBodyButton('agent-task-cancel-confirm-button')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/cancel'))
    expect(post?.body).toBeUndefined()
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('已取消')
    expect(viewElement(view, 'agent-task-intervene-ended')).not.toBeNull()
  })

  it('已暂停：恢复对话框可填指示（paused(user) 不显示放宽上限输入），提交体正确', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'user' })
    stub.on('POST', '/agent-tasks/task-1/resume', () =>
      jsonResponse(envelope(taskDto({ status: 'queued', pause_reason: null }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    // 对话框默认关闭：恢复按钮只打开弹层，不发请求
    await clickViewButton(view, 'agent-task-resume')
    expect(bodyElement('agent-task-resume-form')).not.toBeNull()
    expect(bodyElement('agent-task-resume-max-rounds')).toBeNull()
    expect(bodyElement('agent-task-resume-cost-limit')).toBeNull()

    setInputValue('agent-task-resume-guidance', '跳过第二步，直接总结')
    await clickBodyButton('agent-task-resume-submit')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/resume'))
    expect(post?.body).toEqual({ guidance: '跳过第二步，直接总结' })
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('排队中')
    expect(toast.success).toHaveBeenCalled()
  })

  it('paused(limit)：恢复对话框显示放宽上限输入；提交体带 max_rounds 与 cost_limit（元折分）', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'limit' })
    stub.on('POST', '/agent-tasks/task-1/resume', () =>
      jsonResponse(envelope(taskDto({ status: 'queued', pause_reason: null }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    expect(bodyElement('agent-task-resume-max-rounds')).not.toBeNull()
    expect(bodyElement('agent-task-resume-cost-limit')).not.toBeNull()

    setInputValue('agent-task-resume-guidance', '继续')
    setInputValue('agent-task-resume-max-rounds', '50')
    setInputValue('agent-task-resume-cost-limit', '5')
    await clickBodyButton('agent-task-resume-submit')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/resume'))
    expect(post?.body).toEqual({ guidance: '继续', max_rounds: 50, cost_limit: 500 })
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('排队中')
  })

  it('paused(limit)：上限字段清空后不发送（沿用任务原约束）', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'limit' })
    stub.on('POST', '/agent-tasks/task-1/resume', () =>
      jsonResponse(envelope(taskDto({ status: 'queued', pause_reason: null }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    // 预填了建议值，用户手动清空：沿用任务原约束，上限字段不发送
    setInputValue('agent-task-resume-max-rounds', '')
    setInputValue('agent-task-resume-cost-limit', '')
    await clickBodyButton('agent-task-resume-submit')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/resume'))
    expect(post?.body).toBeUndefined()
  })

  it('非 limit 暂停不预填隐藏的上限字段（提交体只有 guidance）', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'user', rounds_used: 2 })
    stub.on('POST', '/agent-tasks/task-1/resume', () =>
      jsonResponse(envelope(taskDto({ status: 'queued', pause_reason: null }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    // 上限输入不渲染（paused(user)），预填若发生会变成隐藏字段悄悄改请求：
    // 只填指示提交，请求体必须只有 guidance
    setInputValue('agent-task-resume-guidance', '继续')
    await clickBodyButton('agent-task-resume-submit')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/resume'))
    expect(post?.body).toEqual({ guidance: '继续' })
  })

  it('恢复对话框：显示现状信息行（已用轮数 / 上限 / 已对账费用）并预填当前约束', async () => {
    stubDetailForIntervene('paused', {
      pause_reason: 'limit',
      rounds_used: 4,
      cost_amount: 120,
      constraints: { time_limit_minutes: 90, max_rounds: 6, cost_limit: 350 },
    })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')

    const info = bodyElement('agent-task-resume-info')?.textContent ?? ''
    expect(info).toContain('已用轮数')
    expect(info).toContain('4 / 6')
    expect(info).toContain('已对账费用')
    expect(info).toContain('¥1.2')
    // 预填放宽建议值 max(上限 6, 已用 4) + 5 = 11；费用上限预填当前约束（350 分 = 3.5 元）
    const maxRounds = document.querySelector<HTMLInputElement>('input[data-testid="agent-task-resume-max-rounds"]')
    const costLimit = document.querySelector<HTMLInputElement>('input[data-testid="agent-task-resume-cost-limit"]')
    expect(maxRounds?.value).toBe('11')
    expect(costLimit?.value).toBe('3.5')
  })

  it('撞上限暂停（1 轮 / 上限 1）：预填建议值 6，不改直接提交能通过校验', async () => {
    stubDetailForIntervene('paused', {
      pause_reason: 'limit',
      rounds_used: 1,
      constraints: { time_limit_minutes: 90, max_rounds: 1 },
    })
    stub.on('POST', '/agent-tasks/task-1/resume', () =>
      jsonResponse(envelope(taskDto({ status: 'queued', pause_reason: null }))),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    // 预填 max(1, 1) + 5 = 6，而不是必然触发「必须大于已用轮数」的旧上限 1
    expect(
      document.querySelector<HTMLInputElement>('input[data-testid="agent-task-resume-max-rounds"]')?.value,
    ).toBe('6')
    // 不改动直接提交：校验通过，发送放宽后的上限
    await clickBodyButton('agent-task-resume-submit')
    const post = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/resume'))
    expect(post?.body).toEqual({ max_rounds: 6 })
    expect(viewElement(view, 'agent-task-status-task-1')?.textContent).toContain('排队中')
  })

  it('skipped 步骤显示「已跳过」中性徽标（不套失败红色）；message 类型显示「消息」', async () => {
    stubDetail({}, [
      stepDto({ index: 1 }),
      stepDto({ index: 2, type: 'message', title: '汇报结果', status: 'done', duration_ms: 800 }),
      stepDto({
        index: 3,
        type: 'tool',
        title: '超限不再执行的工具',
        status: 'skipped',
        duration_ms: null,
        input_summary: null,
        output_summary: null,
      }),
    ])
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')

    // skipped：徽标走中性配色，整行无 danger 样式
    const skippedBadge = view.find('[data-testid="agent-task-step-status-3"]')
    expect(skippedBadge.text()).toBe('已跳过')
    expect(skippedBadge.classes()).toContain('text-fg-secondary')
    expect(skippedBadge.classes()).not.toContain('text-danger')
    const skippedNode = view.find('[data-testid="agent-task-step-3"]')
    expect(skippedNode.find('.text-danger').exists()).toBe(false)
    expect(skippedNode.find('.bg-panel-secondary').exists()).toBe(true)

    // 最后一步「汇报结果」是 message 类型：文案「消息」，不是「工具」
    const messageStep = view.find('[data-testid="agent-task-step-2"]')
    expect(messageStep.text()).toContain('汇报结果')
    expect(messageStep.text()).toContain('消息')
    expect(messageStep.text()).not.toContain('工具')
  })

  it('恢复对话框：放宽的轮数上限必须大于已用轮数，否则给校验且不发请求', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'limit', rounds_used: 4 })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    setInputValue('agent-task-resume-max-rounds', '4')
    await clickBodyButton('agent-task-resume-submit')
    expect(bodyElement('agent-task-resume-error')?.textContent).toContain('必须大于已用轮数')
    expect(stub.calls.filter((call) => call.method === 'POST')).toHaveLength(0)
  })

  it('恢复对话框：轮数上限非法给校验文案且不发请求', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'limit' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-resume')
    setInputValue('agent-task-resume-max-rounds', '500')
    await clickBodyButton('agent-task-resume-submit')
    expect(bodyElement('agent-task-resume-error')?.textContent).toContain('1')
    expect(stub.calls.filter((call) => call.method === 'POST')).toHaveLength(0)
  })

  it('运行中已请求暂停：详情徽标显示「暂停请求中」，暂停按钮不可再点', async () => {
    stubDetailForIntervene('running', { pause_reason: 'user' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('暂停请求中')
    expect(view.find('[data-testid="agent-task-pause"]').attributes('disabled')).toBeDefined()
    expect(viewElement(view, 'agent-task-pause-requested-note')).not.toBeNull()
  })

  it('paused(confirm)：详情显示等待确认与回到发起对话入口', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'confirm', conversation_id: 'conv-1' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('等待你确认')
    expect(view.find('[data-testid="agent-task-await-confirm"]').exists()).toBe(true)
    await clickViewButton(view, 'agent-task-open-conversation')
    expect(router.currentRoute.value.path).toBe('/c/conv-1')
  })

  it('paused(confirm) 无关联会话：详情给主对话说明与去主对话入口', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'confirm', conversation_id: null })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(viewElement(view, 'agent-task-pause-reason-task-1')?.textContent).toContain('等待你确认')
    // 无会话：不出现发起对话入口，改给主对话说明与入口
    expect(view.find('[data-testid="agent-task-open-conversation"]').exists()).toBe(false)
    expect(viewElement(view, 'agent-task-await-confirm')?.textContent).toContain('确认卡片在主对话里')
    await clickViewButton(view, 'agent-task-open-main-conversation')
    expect(router.currentRoute.value.path).toBe('/')
  })

  it('已用轮数带约束上限显示（2 / 5）', async () => {
    stubDetailForIntervene('running', { rounds_used: 2, constraints: { max_rounds: 5 } })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    const usage = viewElement(view, 'agent-task-usage')!.textContent ?? ''
    expect(usage).toContain('2 / 5')
  })

  it('终态任务不给任何干预按钮（删除入口是清理动作，仍可用）', async () => {
    stubDetailForIntervene('completed', {
      result: '结论',
      started_at: '2026-11-28T09:59:00Z',
      finished_at: '2026-11-28T10:00:00Z',
      duration_ms: 60_000,
    })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(view.find('[data-testid="agent-task-pause"]').exists()).toBe(false)
    expect(view.find('[data-testid="agent-task-resume"]').exists()).toBe(false)
    expect(view.find('[data-testid="agent-task-cancel"]').exists()).toBe(false)
    expect(view.find('[data-testid="agent-task-delete"]').exists()).toBe(true)
  })

  it('终态任务：确认删除后 DELETE 并返回列表', async () => {
    stubDetailForIntervene('completed', {
      started_at: '2026-11-28T09:59:00Z',
      finished_at: '2026-11-28T10:00:00Z',
      duration_ms: 60_000,
    })
    stub.on('DELETE', '/agent-tasks/task-1', () => new Response(null, { status: 204 }))
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(view.find('[data-testid="agent-task-delete"]').exists()).toBe(true)

    // 弹层先取消：不发请求
    await clickViewButton(view, 'agent-task-delete')
    expect(bodyElement('agent-task-delete-dialog')).not.toBeNull()
    await clickBodyButton('agent-task-delete-cancel')
    expect(stub.calls.filter((call) => call.method === 'DELETE')).toHaveLength(0)

    // 确认：DELETE 发出，回列表
    await clickViewButton(view, 'agent-task-delete')
    await clickBodyButton('agent-task-delete-confirm-button')
    const del = stub.calls.find((call) => call.method === 'DELETE')
    expect(del?.url).toBe('/api/v1/agent-tasks/task-1')
    expect(toast.success).toHaveBeenCalledWith('任务已删除')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/tasks')
  })

  it('删除 409（任务尚未结束）：显示后端中文说明，留在详情页', async () => {
    stubDetailForIntervene('completed', {
      started_at: '2026-11-28T09:59:00Z',
      finished_at: '2026-11-28T10:00:00Z',
      duration_ms: 60_000,
    })
    stub.on('DELETE', '/agent-tasks/task-1', () =>
      jsonResponse(errorEnvelope(14104, '任务尚未结束，请先取消再删除'), 409),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-delete')
    await clickBodyButton('agent-task-delete-confirm-button')
    expect(toast.error).toHaveBeenCalledWith('任务尚未结束，请先取消再删除')
    expect(router.currentRoute.value.name).toBe('agent-task-detail')
  })

  it('非终态任务不显示删除入口', async () => {
    stubDetailForIntervene('paused', { pause_reason: 'user' })
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    expect(view.find('[data-testid="agent-task-delete"]').exists()).toBe(false)
  })

  it('干预动作失败：展示后端中文说明（14104）', async () => {
    stubDetailForIntervene('queued')
    stub.on('POST', '/agent-tasks/task-1/pause', () =>
      jsonResponse(errorEnvelope(14104, '当前状态不允许该操作'), 409),
    )
    const view = await mountView(AgentTaskDetailView, '/tasks/task-1')
    await clickViewButton(view, 'agent-task-pause')
    expect(toast.error).toHaveBeenCalledWith('当前状态不允许该操作')
  })
})

describe('侧栏入口', () => {
  it('自主任务入口挂在 /tasks（与自动化相邻）', async () => {
    router = await makeRouter()
    await router.push('/')
    await router.isReady()
    const i18n = createI18n({
      legacy: false,
      locale: 'zh-CN',
      fallbackLocale: 'zh-CN',
      missingWarn: false,
      fallbackWarn: false,
      messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
    })
    const navWrapper = mount(NavList, {
      props: { variant: 'drawer' },
      global: {
        plugins: [createPinia(), i18n, router],
        stubs: { ConversationSidebar: true },
      },
    })
    await flushPromises()
    const link = navWrapper.findAllComponents(RouterLink).find((l) => l.props('to') === '/tasks')
    expect(link).toBeDefined()
    expect(link!.text()).toContain('自主任务')
    // 在「自动化」旁边
    const entries = navWrapper
      .findAllComponents(RouterLink)
      .map((l) => l.props('to'))
      .filter((to) => typeof to === 'string')
    expect(entries.indexOf('/automations')).toBe(entries.indexOf('/tasks') - 1)
    navWrapper.unmount()
  })
})
