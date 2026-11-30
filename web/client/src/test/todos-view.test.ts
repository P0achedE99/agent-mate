import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, RouterLink, type Router } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import TodosView from '@/views/TodosView.vue'
import TaskFormDialog from '@/components/todos/TaskFormDialog.vue'
import NavList from '@/components/layout/NavList.vue'
import { Select } from '@/components/ui'
import { toast } from 'vue-sonner'

/**
 * 待办页（H5）：三态、筛选、一句话解析填表、新建（含「提醒为空不能带重复
 * 规则」的前置校验）、完成/重开、延后、删除。全部走 fetch 桩，不连真实后端。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null

const NOW = new Date('2026-11-28T10:00:00Z').getTime()

function taskDto(over: Record<string, unknown> = {}) {
  return {
    id: 't-1',
    title: '交季度报告',
    notes: '',
    due_at: '2026-12-20T07:00:00Z',
    remind_at: '2026-12-20T01:00:00Z',
    repeat_rule: null,
    status: 'pending',
    delivery_status: 'scheduled',
    delivered_count: 0,
    last_delivered_at: null,
    source: 'manual',
    completed_at: null,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-02T00:00:00Z',
    ...over,
  }
}

/** 默认桩：pending 两条（一条已过期、一条来自助手），done 空，all 三条 */
function stubTasksDefault() {
  stub.on('GET', '/tasks', (call) => {
    const status = new URL(call.url, 'http://localhost').searchParams.get('status') ?? 'pending'
    if (status === 'done') return envelope({ list: [], total: 0, page: 1, page_size: 20 })
    if (status === 'all') {
      return envelope({
        list: [
          taskDto(),
          taskDto({ id: 't-overdue', due_at: '2026-01-01T00:00:00Z', remind_at: null, delivery_status: 'none' }),
          taskDto({ id: 't-done', status: 'done', completed_at: '2026-11-10T00:00:00Z', remind_at: null, due_at: null, delivery_status: 'none' }),
          taskDto({ id: 't-cancelled', status: 'cancelled', remind_at: null, due_at: null, delivery_status: 'none' }),
        ],
        total: 4,
        page: 1,
        page_size: 20,
      })
    }
    return envelope({
      list: [
        taskDto(),
        taskDto({
          id: 't-overdue',
          title: '给花草浇水',
          due_at: '2026-01-01T00:00:00Z',
          remind_at: null,
          delivery_status: 'none',
          source: 'agent',
        }),
      ],
      total: 2,
      page: 1,
      page_size: 20,
    })
  })
}

/** mountTodos 里建的路由放在模块级：路由意图用例要主动 push ?new=1 */
let todosRouter: Router

async function mountTodos(settle = true, initialPath = '/todos') {
  todosRouter = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/todos', name: 'todos', component: TodosView }],
  })
  // 先把导航落定再挂载：意图用例 (?new=1) 依赖挂载时 route.query 已经就位
  await todosRouter.push(initialPath)
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(TodosView, {
    // 真实挂到文档：jsdom 只对「已连接」的表单派发 submit 事件（快速解析的
    // 表单提交、对话框内容都依赖这一点）
    attachTo: document.body,
    global: { plugins: [createPinia(), i18n, todosRouter] },
  })
  // settle=false：不 flush，留给用例断言加载骨架等中间态
  if (settle) await flushPromises()
  return wrapper
}

/** 对话框经 Teleport 挂在 body 上，用 document 查 */
function bodyButton(testid: string): HTMLButtonElement | null {
  return document.querySelector(`[data-testid="${testid}"]`)
}

/** 组件树内的输入框用 wrapper 的 setValue；对话框内容经 Teleport 在 body 上 */
async function setQuickInput(view: VueWrapper, value: string): Promise<void> {
  await view.find('[data-testid="todos-quick-input"]').setValue(value)
}

function setInput(testid: string, value: string): void {
  const input = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

beforeEach(() => {
  // 只假 Date（固定「现在」，过期判断可复现）；定时器保持真实，避免浮层动画被冻结
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] })
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubTasksDefault()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  vi.useRealTimers()
  document.body.innerHTML = ''
})

describe('待办页（H5）', () => {
  it('列表渲染：标题、时间、来源徽标与过期标记；分页总数', async () => {
    const view = await mountTodos()
    expect(view.find('[data-testid="todos-loading"]').exists()).toBe(false)
    expect(view.text()).toContain('交季度报告')
    expect(view.text()).toContain('给花草浇水')
    // 已过期未完成的视觉标记（due_at 在假时钟之前）
    expect(view.find('[data-testid="todo-overdue-t-overdue"]').exists()).toBe(true)
    expect(view.find('[data-testid="todo-overdue-t-1"]').exists()).toBe(false)
    // 非手动来源徽标
    expect(view.text()).toContain('来自助手')
    // 无提醒时间的任务不出现延后入口
    expect(view.find('[data-testid="todo-snooze-t-overdue"]').exists()).toBe(false)
    expect(view.find('[data-testid="todo-snooze-t-1"]').exists()).toBe(true)
    expect(view.find('[data-testid="todos-load-more"]').exists()).toBe(false)
    expect(view.text()).toContain('共 2 条')
  })

  it('三态：加载骨架、失败重试、空态主操作', async () => {
    // 首屏请求挂起：骨架先出现，响应到达后消失（settle=false 不先 flush）
    let release: () => void = () => {}
    const gated = new Promise<unknown>((resolve) => {
      release = () => resolve(envelope({ list: [], total: 0, page: 1, page_size: 20 }))
    })
    stub.on('GET', '/tasks', () => gated)
    const view = await mountTodos(false)
    expect(view.find('[data-testid="todos-loading"]').exists()).toBe(true)
    release()
    await flushPromises()
    expect(view.find('[data-testid="todos-loading"]').exists()).toBe(false)
    expect(view.find('[data-testid="todos-empty"]').exists()).toBe(true)

    // 失败 → 重试
    stub.on('GET', '/tasks', () => envelope({ code: 50000, message: '服务暂时不可用' }))
    await view.find('[data-testid="todos-filter-done"]').trigger('click')
    await flushPromises()
    // done 桩已被覆盖成 500：落到错误态
    expect(view.find('[data-testid="todos-error"]').exists()).toBe(true)
    stub.on('GET', '/tasks', () => envelope({ list: [], total: 0, page: 1, page_size: 20 }))
    await view.find('[data-testid="todos-retry"]').trigger('click')
    await flushPromises()
    // done 筛选的空态：不同标题、不给新建主操作
    expect(view.find('[data-testid="todos-empty"]').exists()).toBe(true)
    expect(view.text()).toContain('还没有已完成的待办')
    expect(view.find('[data-testid="todos-empty-create"]').exists()).toBe(false)
    // 回到未完成：空态给主操作（新建待办）
    await view.find('[data-testid="todos-filter-pending"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todos-empty-create"]').exists()).toBe(true)
  })

  it('筛选切换带 status 参数；已完成的任务完成后从未完成列表移除', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    await view.find('[data-testid="todos-filter-all"]').trigger('click')
    await flushPromises()
    const listCall = stub.calls.find((c) => c.method === 'GET')
    expect(listCall?.url).toContain('status=all')

    // 回到未完成：完成 t-1 → POST complete → done 不再匹配 → 从列表原地移除
    await view.find('[data-testid="todos-filter-pending"]').trigger('click')
    await flushPromises()
    stub.calls.length = 0
    stub.on('POST', '/tasks/t-1/complete', () =>
      envelope(taskDto({ status: 'done', completed_at: '2026-11-28T10:00:00Z' })),
    )
    await view.find('[data-testid="todo-toggle-t-1"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todo-item-t-1"]').exists()).toBe(false)
    const completeCall = stub.calls.find((c) => c.method === 'POST' && c.url.includes('/complete'))
    expect(completeCall).toBeTruthy()
  })

  it('重开：done 徽标任务切到全部后可重开', async () => {
    const view = await mountTodos()
    await view.find('[data-testid="todos-filter-all"]').trigger('click')
    await flushPromises()
    stub.on('POST', '/tasks/t-done/reopen', () => envelope(taskDto({ id: 't-done', status: 'pending' })))
    await view.find('[data-testid="todo-toggle-t-done"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.includes('/tasks/t-done/reopen'))).toBe(true)
    // 重开后回到 pending，在「全部」里保留（状态徽标消失）
    expect(view.find('[data-testid="todo-item-t-done"]').exists()).toBe(true)
  })

  it('一句话解析：结果回填新建表单并按创建入参提交', async () => {
    const view = await mountTodos()
    stub.on('POST', '/tasks/parse', () =>
      envelope({
        title: '交报告',
        due_at: '2026-11-29T07:00:00Z',
        remind_at: '2026-11-29T07:00:00Z',
      }),
    )
    await setQuickInput(view, '明天下午三点提醒我交报告')
    await view.find('[data-testid="todos-quick-parse"]').trigger('click')
    await flushPromises()
    // 表单对话框被解析结果预填
    const title = document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')
    expect(title?.value).toBe('交报告')
    const due = document.querySelector<HTMLInputElement>('[data-testid="todo-form-due"]')
    expect(due?.value).not.toBe('')

    stub.calls.length = 0
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    const createCall = stub.calls.find((c) => c.method === 'POST' && c.url.endsWith('/tasks'))
    expect(createCall?.body).toMatchObject({ title: '交报告' })
    expect((createCall?.body as Record<string, unknown>).due_at).toBe(
      new Date('2026-11-29T07:00:00Z').toISOString(),
    )
  })

  it('解析失败：就地给可重试提示，重试成功后照常回填', async () => {
    const view = await mountTodos()
    // 模型调用失败按契约是 503：直接给 Response（信封的中文说明走 ApiError.message）
    stub.on('POST', '/tasks/parse', () =>
      new Response(
        JSON.stringify({ code: 13703, message: '暂时无法解析，请换个说法或手动填写', data: null }),
        { status: 503, headers: { 'Content-Type': 'application/json' } },
      ),
    )
    await setQuickInput(view, '明天提醒我喝水')
    await view.find('[data-testid="todos-quick-parse"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todos-parse-failed"]').exists()).toBe(true)
    // 输入原文保留，重试不用重打一遍
    expect((view.find('[data-testid="todos-quick-input"]').element as HTMLInputElement).value).toBe(
      '明天提醒我喝水',
    )

    stub.on('POST', '/tasks/parse', () => envelope({ title: '喝水', remind_at: '2026-11-29T01:00:00Z' }))
    await view.find('[data-testid="todos-parse-retry"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todos-parse-failed"]').exists()).toBe(false)
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe('喝水')
  })

  it('前置校验：标题必填、提醒为空不能带重复规则（不发出请求）', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    await view.find('[data-testid="todos-create"]').trigger('click')
    await flushPromises()

    // 空标题直接提交
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(document.querySelector('[data-testid="todo-form-error"]')?.textContent).toContain(
      '请输入标题',
    )

    // 填标题 + 选「每天」但提醒时间为空 → 拦下
    setInput('todo-form-title', '重复的事')
    const dialog = view.findComponent(TaskFormDialog)
    await dialog.findAllComponents(Select)[0].vm.$emit('update:modelValue', 'daily')
    await flushPromises()
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(document.querySelector('[data-testid="todo-form-error"]')?.textContent).toContain(
      '请先设置提醒时间',
    )
    expect(stub.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('手动新建：表单入参转 snake_case（显式 null 提交）', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    await view.find('[data-testid="todos-create"]').trigger('click')
    await flushPromises()
    setInput('todo-form-title', '手动建的待办')
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    const createCall = stub.calls.find((c) => c.method === 'POST' && c.url.endsWith('/tasks'))
    expect(createCall?.body).toMatchObject({ title: '手动建的待办', remind_at: null, repeat_rule: null })
  })

  it('延后：对话框选档位，POST /snooze 带 minutes', async () => {
    const view = await mountTodos()
    stub.on('POST', '/tasks/t-1/snooze', () =>
      envelope(taskDto({ remind_at: '2026-12-20T03:00:00Z' })),
    )
    await view.find('[data-testid="todo-snooze-t-1"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('延后提醒')
    await bodyButton('todo-snooze-option-60')!.click()
    await flushPromises()
    const snoozeCall = stub.calls.find((c) => c.method === 'POST' && c.url.includes('/snooze'))
    expect(snoozeCall?.body).toEqual({ minutes: 60 })
  })

  it('删除：二次确认后才发 DELETE', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    stub.on('DELETE', '/tasks/t-1', () => new Response(null, { status: 204 }))
    await view.find('[data-testid="todo-delete-t-1"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('删除这条待办')
    expect(stub.calls.some((c) => c.method === 'DELETE')).toBe(false)
    await bodyButton('todos-delete-confirm-button')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'DELETE' && c.url.includes('/tasks/t-1'))).toBe(true)
    expect(view.find('[data-testid="todo-item-t-1"]').exists()).toBe(false)
  })

  it('加载更多：追加下一页且不重复（第 2 页含已知 ID 时按已知去重）', async () => {
    const view = await mountTodos()
    // 服务端 total=25：首屏 2 条后仍判有更多（hasMore 按条数 < total）
    stub.on('GET', '/tasks', (call) => {
      const page = new URL(call.url, 'http://localhost').searchParams.get('page')
      if (page === '2') {
        // 第 2 页桩返回首屏已有的 t-1（服务端排序窗口移动的常见形状）：
        // 去重分支必须真的执行，不得把 t-1 渲染两遍
        return envelope({
          list: [taskDto(), taskDto({ id: 't-page2' })],
          total: 25,
          page: 2,
          page_size: 20,
        })
      }
      return envelope({
        list: [taskDto(), taskDto({ id: 't-overdue', title: '给花草浇水', due_at: '2026-01-01T00:00:00Z', remind_at: null, delivery_status: 'none' })],
        total: 25,
        page: 1,
        page_size: 20,
      })
    })
    // 重新触发首屏加载（上面的桩在 mount 时已被消费过一次）
    await view.find('[data-testid="todos-filter-pending"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todos-load-more"]').exists()).toBe(true)
    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todo-item-t-page2"]').exists()).toBe(true)
    // 重复的 t-1 只保留一份
    expect(view.findAll('[data-testid="todo-item-t-1"]')).toHaveLength(1)
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(3)
  })

  it('加载更多与筛选切换竞态：晚到的加载更多响应不得混入新筛选（修复前会失败）', async () => {
    const view = await mountTodos()
    // A：未完成第 2 页在途；B：切到「已完成」的首屏。用可控的延迟桩让 A 晚于 B 返回
    let releaseA: () => void = () => {}
    const page2A = new Promise<unknown>((resolve) => {
      releaseA = () =>
        resolve(envelope({ list: [taskDto({ id: 't-stale' })], total: 25, page: 2, page_size: 20 }))
    })
    stub.on('GET', '/tasks', (call) => {
      const url = new URL(call.url, 'http://localhost')
      if (url.searchParams.get('page') === '2') return page2A
      if (url.searchParams.get('status') === 'done') {
        return envelope({
          list: [
            taskDto({
              id: 't-done-x',
              status: 'done',
              completed_at: '2026-11-10T00:00:00Z',
              remind_at: null,
              due_at: null,
              delivery_status: 'none',
            }),
          ],
          total: 1,
          page: 1,
          page_size: 20,
        })
      }
      return envelope({
        list: [
          taskDto(),
          taskDto({ id: 't-overdue', title: '给花草浇水', due_at: '2026-01-01T00:00:00Z', remind_at: null, delivery_status: 'none' }),
        ],
        total: 25,
        page: 1,
        page_size: 20,
      })
    })
    // 重新触发首屏加载（total=25 → 出现「加载更多」）
    await view.find('[data-testid="todos-filter-pending"]').trigger('click')
    await flushPromises()
    // A 在途（不 flush）；切到「已完成」，B 先返回
    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await view.find('[data-testid="todos-filter-done"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="todo-item-t-done-x"]').exists()).toBe(true)
    // A 晚到：未完成条目不得追加进「已完成」，total 也不得被旧响应覆盖
    releaseA()
    await flushPromises()
    expect(view.find('[data-testid="todo-item-t-stale"]').exists()).toBe(false)
    expect(view.text()).toContain('共 1 条')
  })

  it('连续移除超过一页后「加载更多」一次补回被顶进来的条目（修复前会永久丢失）', async () => {
    // 50 条进行中，完成后动态分页：page_size=20，共 3 页
    const completed = new Set<string>()
    const pendingIds = () =>
      Array.from({ length: 50 }, (_, i) => `t-${String(i + 1).padStart(2, '0')}`).filter(
        (id) => !completed.has(id),
      )
    stub.on('GET', '/tasks', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const page = Number(url.searchParams.get('page') ?? '1')
      const list = pendingIds().slice((page - 1) * 20, page * 20)
      return envelope({
        list: list.map((id) => taskDto({ id })),
        total: pendingIds().length,
        page,
        page_size: 20,
      })
    })
    for (let i = 1; i <= 50; i += 1) {
      const id = `t-${String(i).padStart(2, '0')}`
      stub.on('POST', `/tasks/${id}/complete`, () => {
        completed.add(id)
        return envelope(
          taskDto({
            id,
            status: 'done',
            completed_at: '2026-11-28T10:00:00Z',
            remind_at: null,
            due_at: null,
            delivery_status: 'none',
          }),
        )
      })
    }
    const view = await mountTodos()
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(20)
    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await flushPromises()
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(40)

    // 连续勾掉 25 条（t-01..t-25）：本地剩 t-26..t-40，服务端窗口前移 25 条
    for (let i = 1; i <= 25; i += 1) {
      const id = `t-${String(i).padStart(2, '0')}`
      await view.find(`[data-testid="todo-toggle-${id}"]`).trigger('click')
      await flushPromises()
    }
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(15)

    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await flushPromises()
    // 位移 25 超过一页：从 page − floor(25/20) 起重取到当前页，一次补齐
    // （修复前按 page+1 请求第 3 页空页，t-46..t-50 永远不在列表里）
    expect(view.find('[data-testid="todo-item-t-45"]').exists()).toBe(true)
    expect(view.find('[data-testid="todo-item-t-50"]').exists()).toBe(true)
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(25)
    // 全部补齐：「加载更多」消失
    expect(view.find('[data-testid="todos-load-more"]').exists()).toBe(false)
  })

  it('「加载更多」失败后漂移账不清：重试仍按漂移口径重取（修复前第二次会跳页）', async () => {
    // 21 条：首屏 20 条 + 第 21 条；删除 1 条产生 1 页内漂移
    const deleted = new Set<string>()
    const ids = () =>
      Array.from({ length: 21 }, (_, i) => `t-${String(i + 1).padStart(2, '0')}`).filter(
        (id) => !deleted.has(id),
      )
    let failNextPage1 = false
    stub.on('GET', '/tasks', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const page = Number(url.searchParams.get('page') ?? '1')
      if (page === 1 && failNextPage1) {
        failNextPage1 = false
        return jsonResponse(errorEnvelope(50000, '服务暂时不可用'), 500)
      }
      const list = ids().slice((page - 1) * 20, page * 20)
      return envelope({ list: list.map((id) => taskDto({ id })), total: ids().length, page, page_size: 20 })
    })
    stub.on('DELETE', '/tasks/t-01', () => {
      deleted.add('t-01')
      return new Response(null, { status: 204 })
    })
    const view = await mountTodos()
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(20)
    await view.find('[data-testid="todo-delete-t-01"]').trigger('click')
    await flushPromises()
    await document.body
      .querySelector<HTMLButtonElement>('[data-testid="todos-delete-confirm-button"]')!
      .click()
    await flushPromises()
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(19)

    // 第一次「加载更多」失败：漂移账不清（修复前标志在 await 前就清掉）
    failNextPage1 = true
    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(toast.error)).toHaveBeenCalled()
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(19)

    // 重试：仍重取第 1 页（漂移口径），补回被顶进来的 t-21
    await view.find('[data-testid="todos-load-more"]').trigger('click')
    await flushPromises()
    const lastPage = new URL(stub.calls.filter((c) => c.method === 'GET').at(-1)!.url, 'http://localhost').searchParams.get('page')
    // 修复前：失败已清账，重试按 page+1 请求第 2 页（空页），t-21 补不回来
    expect(lastPage).toBe('1')
    expect(view.find('[data-testid="todo-item-t-21"]').exists()).toBe(true)
    expect(view.findAll('[data-testid^="todo-item-"]')).toHaveLength(20)
    expect(view.find('[data-testid="todos-load-more"]').exists()).toBe(false)
  })

  it('视图层编辑流程：PATCH /tasks/{id} 后原位回写、不整页重拉', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    stub.on('PATCH', '/tasks/t-1', () =>
      envelope(taskDto({ title: '交季度报告（改）', remind_at: '2026-12-21T01:00:00Z' })),
    )
    await view.find('[data-testid="todo-edit-t-1"]').trigger('click')
    await flushPromises()
    // 编辑表单按任务原文预填
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe(
      '交季度报告',
    )
    setInput('todo-form-title', '交季度报告（改）')
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    const patchCall = stub.calls.find((c) => c.method === 'PATCH')
    expect(patchCall?.url).toContain('/tasks/t-1')
    // 只提交变化的字段：未改动的提醒时间不再按 datetime-local 精度原样回传
    // （修复前全字段提交，remind_at 也会带着回传）
    expect(patchCall?.body).toEqual({ title: '交季度报告（改）' })
    expect(view.text()).toContain('交季度报告（改）')
    // 原位回写：编辑路径不再发列表请求（新建才整页重拉）
    expect(stub.calls.some((c) => c.method === 'GET')).toBe(false)
  })

  it('原值带秒的提醒时间：未改动提交不带 remind_at（不截秒）', async () => {
    // 智能体落库的任务提醒时间可能带秒：datetime-local 回填会截到分钟
    stub.on('GET', '/tasks', () =>
      envelope({
        list: [taskDto({ id: 't-s', remind_at: '2026-12-20T01:00:45.123Z' })],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    const view = await mountTodos()
    stub.calls.length = 0
    stub.on('PATCH', '/tasks/t-s', (call) =>
      envelope(taskDto({ id: 't-s', ...(call.body as Record<string, unknown>) })),
    )
    await view.find('[data-testid="todo-edit-t-s"]').trigger('click')
    await flushPromises()
    // 只改标题：提醒时间未动，patch 不含 remind_at（修复前会回传并截成 :00）
    setInput('todo-form-title', '改个标题')
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(stub.calls.find((c) => c.method === 'PATCH')!.body).toEqual({ title: '改个标题' })
  })

  it('编辑没有任何改动：不发请求（空 patch 后端会 422），直接关对话框', async () => {
    const view = await mountTodos()
    stub.calls.length = 0
    await view.find('[data-testid="todo-edit-t-1"]').trigger('click')
    await flushPromises()
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(document.querySelector('[data-testid="todo-form"]')).toBeNull()
  })

  it('后端 422 的中文说明就地提示，表单保持打开可直接改', async () => {
    const view = await mountTodos()
    stub.on('PATCH', '/tasks/t-1', () =>
      new Response(
        JSON.stringify({ code: 13702, message: '提醒时间不能晚于截止时间', data: null }),
        { status: 422, headers: { 'Content-Type': 'application/json' } },
      ),
    )
    await view.find('[data-testid="todo-edit-t-1"]').trigger('click')
    await flushPromises()
    // 改动标题让 patch 非空（空 patch 不发请求、直接关对话框，到不了后端）
    setInput('todo-form-title', '改个标题')
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('提醒时间不能晚于截止时间')
    expect(document.querySelector('[data-testid="todo-form"]')).not.toBeNull()
  })

  it('延后改了提醒时间后按服务端排序口径本地重排（修复前会失败）', async () => {
    // 两条都有提醒时间：t-1（12-24）在 t-2（12-25）前；延后一天后应排到 t-2 之后
    stub.on('GET', '/tasks', () =>
      envelope({
        list: [
          taskDto({ id: 't-1', remind_at: '2026-12-24T23:00:00Z' }),
          taskDto({ id: 't-2', title: '另一条', remind_at: '2026-12-25T10:00:00Z' }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
      }),
    )
    const view = await mountTodos()
    const order = () =>
      view.findAll('[data-testid^="todo-item-"]').map((node) => node.attributes('data-testid'))
    expect(order()).toEqual(['todo-item-t-1', 'todo-item-t-2'])
    stub.on('POST', '/tasks/t-1/snooze', () =>
      envelope(taskDto({ id: 't-1', remind_at: '2026-12-25T23:00:00Z' })),
    )
    await view.find('[data-testid="todo-snooze-t-1"]').trigger('click')
    await flushPromises()
    await bodyButton('todo-snooze-option-1440')!.click()
    await flushPromises()
    // 修复前：原位替换让 t-1 滞留首位，与服务端「提醒时间升序」不一致
    expect(order()).toEqual(['todo-item-t-2', 'todo-item-t-1'])
  })

  it('已取消任务的勾选钮不复用已完成的绿色样式（a11y 区分）', async () => {
    const view = await mountTodos()
    await view.find('[data-testid="todos-filter-all"]').trigger('click')
    await flushPromises()
    const doneToggle = view.find('[data-testid="todo-toggle-t-done"]')
    expect(doneToggle.classes()).toContain('bg-success-soft')
    const cancelledToggle = view.find('[data-testid="todo-toggle-t-cancelled"]')
    expect(cancelledToggle.classes()).not.toContain('bg-success-soft')
    expect(cancelledToggle.classes()).toContain('bg-panel-secondary')
  })

  it('筛选是切换按钮组语义：aria-pressed 标注选中态（不再是 tab）', async () => {
    const view = await mountTodos()
    const pending = view.find('[data-testid="todos-filter-pending"]')
    expect(pending.attributes('role')).toBeUndefined()
    expect(pending.attributes('aria-pressed')).toBe('true')
    const done = view.find('[data-testid="todos-filter-done"]')
    expect(done.attributes('aria-pressed')).toBe('false')
  })

  it('命令面板意图：/todos?new=1 挂载即打开新建对话框，并去掉意图参数', async () => {
    await mountTodos(true, '/todos?new=1')
    // 新建对话框经 Teleport 挂在 body 上
    expect(document.querySelector('[data-testid="todo-form"]')).not.toBeNull()
    expect(todosRouter.currentRoute.value.query.new).toBeUndefined()
    // 意图消费是打开空表单，不是编辑
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe('')
  })

  it('已在待办页时收到 ?new=1（命令面板带意图跳转）也会打开新建对话框', async () => {
    await mountTodos()
    expect(document.querySelector('[data-testid="todo-form"]')).toBeNull()
    await todosRouter.push('/todos?new=1')
    await flushPromises()
    expect(document.querySelector('[data-testid="todo-form"]')).not.toBeNull()
    // 消费后意图参数被移除：刷新不会再次弹出
    expect(todosRouter.currentRoute.value.query.new).toBeUndefined()
  })

  it('编辑对话框开着时收到 ?new=1：忽略新建意图，保持编辑语义（防御）', async () => {
    const view = await mountTodos()
    await view.find('[data-testid="todo-edit-t-1"]').trigger('click')
    await flushPromises()
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe(
      '交季度报告',
    )
    // 对话框开着时命令面板再发新建意图：只消费参数，不换表单
    await todosRouter.push('/todos?new=1')
    await flushPromises()
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe(
      '交季度报告',
    )
    expect(todosRouter.currentRoute.value.query.new).toBeUndefined()
    // 提交仍是编辑语义：PATCH 原任务，而不是 POST 新建出一条重复任务
    stub.calls.length = 0
    stub.on('PATCH', '/tasks/t-1', () => envelope(taskDto({ title: '交季度报告（改）' })))
    setInput('todo-form-title', '交季度报告（改）')
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PATCH' && c.url.includes('/tasks/t-1'))).toBe(true)
    expect(stub.calls.some((c) => c.method === 'POST')).toBe(false)
  })

  it('一句话解析缺标题：原句预填进表单；创建成功后清空一句话输入', async () => {
    const view = await mountTodos()
    // 后端解析不出标题：title 返回空串
    stub.on('POST', '/tasks/parse', () =>
      envelope({ title: '', remind_at: '2026-11-29T01:00:00Z' }),
    )
    await setQuickInput(view, '明天提醒我喝水')
    await view.find('[data-testid="todos-quick-parse"]').trigger('click')
    await flushPromises()
    // 用户刚输入的那句话没有丢：预填进标题
    expect(document.querySelector<HTMLInputElement>('[data-testid="todo-form-title"]')?.value).toBe(
      '明天提醒我喝水',
    )
    stub.calls.length = 0
    stub.on('POST', '/tasks', () => envelope(taskDto({ title: '明天提醒我喝水' })))
    await bodyButton('todo-form-submit')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.endsWith('/tasks'))).toBe(true)
    // 创建成功后顶部一句话输入被清空：再点「帮我填好」不会重复建同一条
    expect((view.find('[data-testid="todos-quick-input"]').element as HTMLInputElement).value).toBe(
      '',
    )
  })
})

describe('侧栏待办入口', () => {
  it('功能组有「待办」链接指向 /todos，点击真的跳过去', async () => {
    // 侧栏还渲染其它功能的 RouterLink：路由只注册 /todos 的话运行时会刷一屏
    // 「No match found for location」警告，把侧栏用到的路径都注册上
    const routes = [
      '/',
      '/agents',
      '/memory',
      '/knowledge',
      '/tools',
      '/mcp',
      '/stats',
      '/automations',
      '/todos',
      '/voice-notes',
      '/finance',
      '/admin/users',
      '/settings/account',
    ].map((path) => ({ path, component: { template: '<div />' } }))
    const router = createRouter({
      history: createMemoryHistory(),
      routes,
    })
    // isReady 要等第一次导航：先 push 落地，否则永远等不到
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
    const link = navWrapper.findAllComponents(RouterLink).find((l) => l.props('to') === '/todos')
    expect(link).toBeDefined()
    expect(link!.text()).toContain('待办')
    await link!.find('a').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/todos')
    navWrapper.unmount()
  })
})
