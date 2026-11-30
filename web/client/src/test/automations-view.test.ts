import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, RouterLink } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import AutomationsView from '@/views/AutomationsView.vue'
import AutomationFormDialog from '@/components/automations/AutomationFormDialog.vue'
import NavList from '@/components/layout/NavList.vue'
import { Select, Switch } from '@/components/ui'
import { toast } from 'vue-sonner'
import { useSyncStore } from '@/stores/sync'
import { useConversationsStore } from '@/stores/conversations'
import type { SyncStreamEvent } from '@/api/sync'

/**
 * 自动化页（H1–H4）：三态、卡片摘要（cron 人话、下次运行、动作标签、最近
 * 一次运行）、开关、新建（含一句话起草与 webhook 一次性令牌）、编辑（secret
 * 掩码与留空保留）、删除、手动运行（202/409）、轮换令牌、运行记录展开区、
 * automation.completed 实时更新。全部走 fetch 桩与内存令牌，不连真实后端。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null

const NOW = new Date('2026-11-28T10:00:00Z').getTime()

function agentDto(over: Record<string, unknown> = {}) {
  return {
    id: 'agent-1',
    name: '邮箱助手',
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
    allow_subagent: false,
    is_builtin: false,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
    ...over,
  }
}

function automationDto(over: Record<string, unknown> = {}) {
  return {
    id: 'a-1',
    name: '每天邮件摘要',
    description: '每天早上九点汇总邮件',
    enabled: true,
    agent_id: 'agent-1',
    prompt: '看看今天的邮件并给我一份摘要',
    trigger: { type: 'schedule', cron: '0 9 * * *' },
    actions: [{ type: 'notify' }],
    webhook_token_set: false,
    next_run_at: '2026-11-29T01:00:00Z',
    last_run_at: '2026-11-28T01:00:00Z',
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-02T00:00:00Z',
    ...over,
  }
}

function webhookAutomationDto(over: Record<string, unknown> = {}) {
  return automationDto({
    id: 'a-2',
    name: '外部建待办',
    description: '',
    enabled: false,
    trigger: { type: 'webhook', cron: null },
    actions: [
      { type: 'create_todo', title_template: '处理{{output}}' },
      { type: 'webhook', url: 'https://example.com/hook', secret_set: true, secret_masked: 'ab****yz' },
    ],
    webhook_token_set: true,
    next_run_at: null,
    last_run_at: null,
    ...over,
  })
}

function runDto(over: Record<string, unknown> = {}) {
  return {
    id: 'r-1',
    automation_id: 'a-1',
    status: 'success',
    trigger_type: 'schedule',
    started_at: '2026-11-28T01:00:00Z',
    finished_at: '2026-11-28T01:00:20Z',
    duration_ms: 20000,
    output: '今天的邮件摘要……',
    error_message: null,
    usage: { input_tokens: 10, output_tokens: 20 },
    conversation_id: 'c-1',
    action_results: [
      { type: 'notify', ok: true, error: null, status_code: null },
      { type: 'webhook', ok: false, error: '连接被拒绝', status_code: 502 },
    ],
    created_at: '2026-11-28T00:59:00Z',
    ...over,
  }
}

/** 默认桩：列表两条（定时 + webhook），运行记录 a-1 三条（2 + 加载更多 1）、a-2 空 */
function stubDefaults() {
  stub.on('GET', '/agents', () =>
    envelope({ list: [agentDto()], total: 1, page: 1, page_size: 100 }),
  )
  stub.on('GET', '/automations', () =>
    envelope({
      list: [automationDto(), webhookAutomationDto()],
      total: 2,
      page: 1,
      page_size: 20,
    }),
  )
  stub.on('GET', '/automations/a-1/runs', (call) => {
    const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
    if (page >= 2) {
      return envelope({
        list: [runDto({ id: 'r-3', status: 'running', started_at: '2026-11-27T01:00:00Z', finished_at: null, duration_ms: null, output: null, action_results: null, conversation_id: null })],
        total: 3,
        page: 2,
        page_size: 10,
      })
    }
    return envelope({
      list: [runDto(), runDto({ id: 'r-2', status: 'failed', error_message: '智能体调用失败', conversation_id: null, action_results: [{ type: 'notify', ok: false, error: '通知投递失败', status_code: null }] })],
      total: 3,
      page: 1,
      page_size: 10,
    })
  })
  stub.on('GET', '/automations/a-2/runs', () =>
    envelope({ list: [], total: 0, page: 1, page_size: 10 }),
  )
}

async function mountView(settle = true, pinia: ReturnType<typeof createPinia> = createPinia()): Promise<VueWrapper> {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/automations', name: 'automations', component: AutomationsView }],
  })
  await router.push('/automations')
  await router.isReady()
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  const view = mount(AutomationsView, {
    attachTo: document.body,
    global: { plugins: [pinia, i18n, router] },
  })
  if (settle) await flushPromises()
  wrapper = view
  return view
}

function bodyButton(testid: string): HTMLButtonElement | null {
  return document.querySelector<HTMLButtonElement>(`[data-testid="${testid}"]`)
}

async function clickBodyButton(testid: string): Promise<void> {
  // 先 flush：setInput 触发的重渲染在微任务里，立即点击会撞上未解除的 disabled
  await flushPromises()
  const button = bodyButton(testid)
  if (!button) throw new Error(`找不到按钮 ${testid}`)
  button.click()
  await flushPromises()
}

function setInput(testid: string, value: string): void {
  const input = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

/** 对话框内容经 Teleport 挂在 body 上：输入框一律用 document 查 */
function inputOf(testid: string): HTMLInputElement {
  const input = document.querySelector<HTMLInputElement>(`[data-testid="${testid}"]`)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  return input
}

async function openCreate(view: VueWrapper): Promise<void> {
  await view.find('[data-testid="automations-create"]').trigger('click')
  await flushPromises()
}

/** 打开创建对话框并填好必填项（名称/智能体/提示词）；对话框内容经 Teleport 挂在 body 上 */
async function fillRequiredFields(view: VueWrapper, name = '新自动化'): Promise<void> {
  setInput('automation-form-name', name)
  const dialog = view.findComponent(AutomationFormDialog)
  await dialog.findAllComponents(Select)[0]!.vm.$emit('update:modelValue', 'agent-1')
  await flushPromises()
  const prompt = document.querySelector<HTMLTextAreaElement>('[data-testid="automation-form-prompt"]')!
  prompt.value = '处理它'
  prompt.dispatchEvent(new Event('input', { bubbles: true }))
  await flushPromises()
}

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ['Date'] })
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubDefaults()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  vi.useRealTimers()
  document.body.innerHTML = ''
})

describe('自动化页（H1–H4）', () => {
  it('三态：加载骨架、失败重试、空态', async () => {
    const loading = await mountView(false)
    expect(loading.find('[data-testid="automations-loading"]').exists()).toBe(true)
    await flushPromises()
    expect(loading.find('[data-testid="automations-loading"]').exists()).toBe(false)
    loading.unmount()
    wrapper = null

    stub.on('GET', '/automations', () => jsonResponse(errorEnvelope(10007, '服务暂时不可用'), 500))
    const failed = await mountView()
    expect(failed.find('[data-testid="automations-error"]').exists()).toBe(true)
    failed.unmount()
    wrapper = null

    stub.on('GET', '/automations', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 20 }),
    )
    const empty = await mountView()
    expect(empty.find('[data-testid="automations-empty"]').exists()).toBe(true)
  })

  it('列表渲染：cron 人话摘要（带北京时间口径）、下次运行（本机时区）、动作标签、智能体名、webhook 令牌状态与最近一次运行', async () => {
    const view = await mountView()
    // 定时任务：cron 翻译成人话（翻译在 UTC+8 墙上时间做，与浏览器时区无关），卡片标注口径
    const scheduleTrigger = view.find('[data-testid="automation-trigger-a-1"]')
    expect(scheduleTrigger.text()).toContain('每天 09:00')
    expect(scheduleTrigger.text()).toContain('北京时间')
    expect(view.find('[data-testid="automation-next-run-a-1"]').text()).toContain('本机时区')
    expect(view.text()).toContain('邮箱助手')
    expect(view.find('[data-testid="automation-action-badge-a-1-0"]').text()).toBe('通知')
    // 最近一次运行：时间与状态徽标同源（补查的最新一条记录）
    expect(view.text()).toContain('最近一次运行')
    expect(view.find('[data-testid="automation-last-run-status-a-1"]').text()).toBe('成功')

    // webhook 触发器：外部触发 + 已配置令牌；从未运行
    expect(view.find('[data-testid="automation-trigger-a-2"]').text()).toContain('外部触发')
    expect(view.find('[data-testid="automation-token-state-a-2"]').text()).toContain('已配置触发令牌')
    expect(view.find('[data-testid="automation-last-run-a-2"]').text()).toContain('从未运行')
    expect(view.find('[data-testid="automation-action-badge-a-2-0"]').text()).toBe('建待办')
    expect(view.find('[data-testid="automation-action-badge-a-2-1"]').text()).toBe('Webhook')
  })

  it('卡片最近一次运行以补查的最新记录为准：列表 last_run_at 为空也显示时间与状态', async () => {
    // webhook 自动化由外部触发跑过，但列表接口的 last_run_at 还是空（历史数据口径不一）
    stub.on('GET', '/automations', () =>
      envelope({ list: [webhookAutomationDto()], total: 1, page: 1, page_size: 20 }),
    )
    let a2RunsCalls = 0
    stub.on('GET', '/automations/a-2/runs', () => {
      a2RunsCalls += 1
      return envelope({
        list: [runDto({ automation_id: 'a-2', trigger_type: 'webhook', conversation_id: null })],
        total: 1,
        page: 1,
        page_size: 10,
      })
    })
    const view = await mountView()
    // 修复前：卡片只看列表的 last_run_at → 显示「从未运行」，徽标却是「成功」
    const lastRun = view.find('[data-testid="automation-last-run-a-2"]')
    expect(lastRun.text()).not.toContain('从未运行')
    expect(lastRun.text()).toContain('最近一次运行')
    expect(view.find('[data-testid="automation-last-run-status-a-2"]').text()).toBe('成功')
    // 每条只补查一次：没有多余的并发请求
    expect(a2RunsCalls).toBe(1)
  })

  it('补查有正负缓存：整页重拉后已缓存的条目不再重发运行记录请求', async () => {
    let a2RunsCalls = 0
    stub.on('GET', '/automations/a-2/runs', () => {
      a2RunsCalls += 1
      return envelope({ list: [], total: 0, page: 1, page_size: 10 })
    })
    stub.on('POST', '/automations', () =>
      jsonResponse({ code: 0, message: '成功', data: automationDto({ id: 'a-new', name: '新自动化' }) }, 201),
    )
    const view = await mountView()
    // 首屏补查一次并落负缓存（查不到记录也记下）
    expect(a2RunsCalls).toBe(1)
    await openCreate(view)
    await fillRequiredFields(view, '新自动化')
    await clickBodyButton('automation-form-submit')
    await flushPromises()
    // 新建成功触发整页重拉：a-2 已在负缓存里，不再重发
    expect(a2RunsCalls).toBe(1)
  })

  it('补查响应比事件旧时不得倒灌：迟到的「成功」盖不掉刚收到事件的「失败」', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    let a1RunsCalls = 0
    stub.on('GET', '/automations/a-1/runs', async () => {
      a1RunsCalls += 1
      if (a1RunsCalls === 1) {
        // 首屏补查在事件之前发出：卡在半路，返回的是事件前的旧「成功」
        await gate
        return envelope({ list: [runDto()], total: 1, page: 1, page_size: 10 })
      }
      // 事件之后重取：服务端最新记录已经是这次失败的运行
      return envelope({
        list: [
          runDto({
            id: 'r-x',
            status: 'failed',
            error_message: '外部接口失败',
            finished_at: '2026-11-28T09:59:00Z',
            conversation_id: null,
            action_results: null,
          }),
        ],
        total: 2,
        page: 1,
        page_size: 10,
      })
    })
    const view = await mountView()
    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-1', run_id: 'r-x', status: 'failed', summary: null },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    expect(view.find('[data-testid="automation-last-run-status-a-1"]').text()).toBe('失败')
    release()
    await flushPromises()
    // 修复前：旧补查结果直接写缓存 → 旧「成功」盖掉新「失败」
    expect(view.find('[data-testid="automation-last-run-status-a-1"]').text()).toBe('失败')
  })

  it('完成事件先照事件显示，随后重取记录换上准确状态（超时/已跳过不显示成失败）', async () => {
    let a2RunsCalls = 0
    stub.on('GET', '/automations/a-2/runs', () => {
      a2RunsCalls += 1
      if (a2RunsCalls === 1) return envelope({ list: [], total: 0, page: 1, page_size: 10 })
      return envelope({
        list: [
          runDto({
            id: 'r-t',
            automation_id: 'a-2',
            trigger_type: 'webhook',
            status: 'timeout',
            started_at: '2026-11-28T09:55:00Z',
            finished_at: '2026-11-28T09:59:00Z',
            conversation_id: null,
            action_results: null,
          }),
        ],
        total: 1,
        page: 1,
        page_size: 10,
      })
    })
    const view = await mountView()
    expect(view.find('[data-testid="automation-last-run-status-a-2"]').exists()).toBe(false)
    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-2', run_id: 'r-t', status: 'done', summary: null },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    // 事件负载只有 done/failed：显示后立即重取，拿到准确的「超时」
    expect(view.find('[data-testid="automation-last-run-status-a-2"]').text()).toBe('超时')
    expect(view.find('[data-testid="automation-last-run-a-2"]').text()).not.toContain('从未运行')
    expect(a2RunsCalls).toBe(2)
  })

  it('开关：直接调 toggle 接口并回写卡片', async () => {
    stub.on('POST', '/automations/a-2/toggle', (call) => {
      expect(call.body).toEqual({ enabled: true })
      return envelope(webhookAutomationDto({ enabled: true }))
    })
    const view = await mountView()
    const card = view.find('[data-testid="automation-item-a-2"]')
    await card.findComponent(Switch).vm.$emit('update:checked', true)
    await flushPromises()
    expect(toast.success).toHaveBeenCalledWith('自动化已启用')
    expect(view.find('[data-testid="automation-item-a-2"]').text()).toContain('外部建待办')
  })

  it('启用开关的可访问名是稳定的「启用「名称」」，不随状态变成 toast 文案', async () => {
    const view = await mountView()
    // 修复前：启用中的自动化读作「自动化已停用」，停用的同名且不含名称
    expect(view.find('[data-testid="automation-toggle-a-1"]').attributes('aria-label')).toBe(
      '启用「每天邮件摘要」',
    )
    expect(view.find('[data-testid="automation-toggle-a-2"]').attributes('aria-label')).toBe(
      '启用「外部建待办」',
    )
  })

  it('切换进行中只禁用正在切换的那一个开关', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => {
      release = resolve
    })
    stub.on('POST', '/automations/a-2/toggle', async () => {
      await gate
      return envelope(webhookAutomationDto({ enabled: true }))
    })
    const view = await mountView()
    await view
      .find('[data-testid="automation-item-a-2"]')
      .findComponent(Switch)
      .vm.$emit('update:checked', true)
    await flushPromises()
    // 修复前：togglingId 全页生效，其他开关一起变灰
    expect(view.find('[data-testid="automation-toggle-a-2"]').attributes('disabled')).toBeDefined()
    expect(view.find('[data-testid="automation-toggle-a-1"]').attributes('disabled')).toBeUndefined()
    release()
    await flushPromises()
    expect(view.find('[data-testid="automation-toggle-a-2"]').attributes('disabled')).toBeUndefined()
  })

  it('新建（定时）：预设与 cron 输入联动、非法表达式先拦、成功后整页重拉', async () => {
    let createCalls = 0
    stub.on('POST', '/automations', () => {
      createCalls += 1
      return jsonResponse({ code: 0, message: '成功', data: automationDto({ id: 'a-new', name: '加班提醒' }) }, 201)
    })
    const view = await mountView()
    await openCreate(view)
    await fillRequiredFields(view, '加班提醒')
    const dialog = view.findComponent(AutomationFormDialog)

    // 预设选择联动 cron 输入
    await dialog.findAllComponents(Select)[1]!.vm.$emit('update:modelValue', 'weekday9')
    await flushPromises()
    expect(inputOf('automation-form-cron').value).toBe('0 9 * * 1-5')
    expect(document.querySelector('[data-testid="automation-cron-label"]')?.textContent).toBe('工作日 09:00')
    expect(document.querySelector('[data-testid="automation-cron-next"]')?.textContent).toContain('下次运行')

    // 手改 cron：预设落回自定义；非法表达式提交时前端先拦（不发请求）
    setInput('automation-form-cron', '70 * * * *')
    await flushPromises()
    await clickBodyButton('automation-form-submit')
    expect(document.querySelector('[data-testid="automation-form-error"]')?.textContent).toContain(
      'cron 表达式不合法',
    )
    expect(createCalls).toBe(0)

    setInput('automation-form-cron', '*/10 * * * *')
    await flushPromises()
    expect(document.querySelector('[data-testid="automation-cron-label"]')?.textContent).toBe('每 10 分钟')
    await clickBodyButton('automation-form-submit')
    await flushPromises()
    expect(createCalls).toBe(1)
    expect(toast.success).toHaveBeenCalledWith('自动化已创建')
  })

  it('一句话起草：草稿预填表单；失败保留原文并给重试/手动填写', async () => {
    stub.on('POST', '/automations/parse', () =>
      envelope({
        name: '每天邮件摘要',
        trigger: { type: 'schedule', cron: '0 8 * * *' },
        prompt: '看看今天的邮件并给我一份摘要',
        actions: [{ type: 'notify', title_template: null }],
      }),
    )
    const view = await mountView()
    await openCreate(view)
    setInput('automation-draft-input', '每天早上八点看看邮件')
    await clickBodyButton('automation-draft-submit')
    await flushPromises()
    // 草稿预填：名称 / cron / 提示词 / 动作开关（reka-ui Switch 的 aria-checked）
    expect(inputOf('automation-form-name').value).toBe('每天邮件摘要')
    expect(inputOf('automation-form-cron').value).toBe('0 8 * * *')
    const prompt = document.querySelector<HTMLTextAreaElement>('[data-testid="automation-form-prompt"]')!
    expect(prompt.value).toBe('看看今天的邮件并给我一份摘要')
    expect(document.querySelector('[data-testid="automation-action-notify"]')?.getAttribute('aria-checked')).toBe(
      'true',
    )

    // 失败：503/13808 保留原文
    stub.on('POST', '/automations/parse', () =>
      jsonResponse(errorEnvelope(13808, '暂时无法解析，请换个说法或手动填写'), 503),
    )
    setInput('automation-draft-input', '每周一提醒我开会')
    await clickBodyButton('automation-draft-submit')
    await flushPromises()
    const failedAlert = document.querySelector('[data-testid="automation-draft-failed"]')
    expect(failedAlert?.textContent).toContain('暂时无法解析')
    expect(inputOf('automation-draft-input').value).toBe('每周一提醒我开会')
    await clickBodyButton('automation-draft-manual')
    expect(document.querySelector('[data-testid="automation-draft-failed"]')).toBeNull()
  })

  it('新建（webhook 触发器）：令牌只显示一次，带请求头写法、curl 与醒目提示', async () => {
    stub.on('POST', '/automations', () =>
      jsonResponse(
        {
          code: 0,
          message: '成功',
          data: {
            ...automationDto({ trigger: { type: 'webhook', cron: null }, webhook_token_set: true }),
            webhook_token: 'tok-once-123',
          },
        },
        201,
      ),
    )
    const view = await mountView()
    await openCreate(view)
    await fillRequiredFields(view, '外部触发')
    // 切到 webhook 触发器（对话框在 body 上，用 document 查）
    await clickBodyButton('automation-trigger-webhook')
    await clickBodyButton('automation-form-submit')
    await flushPromises()

    const dialog = document.querySelector('[data-testid="automation-token-dialog"]')
    expect(dialog?.textContent).toContain('令牌只显示这一次')
    expect(document.querySelector('[data-testid="automation-token-value"]')?.textContent).toBe('tok-once-123')
    expect(document.querySelector('[data-testid="automation-token-url"]')?.textContent).toBe(
      `${window.location.origin}/api/v1/hooks/automations`,
    )
    expect(document.querySelector('[data-testid="automation-token-header"]')?.textContent).toBe(
      'X-Agentmate-Hook-Token: tok-once-123',
    )
    expect(document.querySelector('[data-testid="automation-token-curl"]')?.textContent).toContain('tok-once-123')
    // 关掉即不可再取：对话框关闭后令牌不再出现在界面上
    await clickBodyButton('automation-token-done')
    expect(document.querySelector('[data-testid="automation-token-dialog"]')).toBeNull()
    expect(document.body.textContent).not.toContain('tok-once-123')
  })

  it('编辑（webhook 动作）：掩码回显、secret 留空提交时省略（保留原密钥）', async () => {
    let patchBody: unknown = null
    stub.on('PATCH', '/automations/a-2', (call) => {
      patchBody = call.body
      return envelope(webhookAutomationDto({ name: '外部建待办改' }))
    })
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-2"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="automation-edit-a-2"]').trigger('click')
    await flushPromises()

    // secret 只写不读：输入框留空，掩码单独回显
    const secret = document.querySelector<HTMLInputElement>('[data-testid="automation-action-webhook-secret"]')!
    expect(secret.value).toBe('')
    expect(document.querySelector('[data-testid="automation-action-webhook-secret-hint"]')?.textContent).toContain(
      '已设置（ab****yz）',
    )
    setInput('automation-form-name', '外部建待办改')
    await flushPromises()
    await clickBodyButton('automation-form-submit')
    await flushPromises()
    expect(toast.success).toHaveBeenCalledWith('自动化已更新')
    const body = patchBody as { actions: { type: string; url?: string; secret?: string }[] }
    expect(body.actions[1]).toEqual({ type: 'webhook', url: 'https://example.com/hook' })
    expect(JSON.stringify(patchBody)).not.toContain('"secret"')
  })

  it('删除：二次确认说明连带删除运行记录，成功后移出列表', async () => {
    let deleted = false
    stub.on('DELETE', '/automations/a-1', () => {
      deleted = true
      return new Response(null, { status: 204 })
    })
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="automation-delete-a-1"]').trigger('click')
    await flushPromises()
    // 说明文案在对话框头部（确认按钮容器之外），断言整页文本
    expect(document.body.textContent).toContain('及其全部运行记录将被删除')
    await clickBodyButton('automations-delete-confirm-button')
    expect(deleted).toBe(true)
    expect(view.find('[data-testid="automation-item-a-1"]').exists()).toBe(false)
  })

  it('手动运行：202 排队记录就地进展开区顶部（不整页重拉）；409 展示后端中文说明', async () => {
    let runCalls = 0
    let runsLoads = 0
    stub.on('POST', '/automations/a-1/run', () => {
      runCalls += 1
      return jsonResponse({ code: 0, message: '成功', data: runDto({ id: 'r-q', status: 'queued', started_at: null, finished_at: null, duration_ms: null, output: null, error_message: null, conversation_id: null, action_results: null }) }, 202)
    })
    stub.on('GET', '/automations/a-1/runs', () => {
      runsLoads += 1
      return envelope({ list: [runDto()], total: 1, page: 1, page_size: 10 })
    })
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    const loadsAfterExpand = runsLoads
    await view.find('[data-testid="automation-run-a-1"]').trigger('click')
    await flushPromises()
    expect(runCalls).toBe(1)
    expect(toast.success).toHaveBeenCalledWith('已开始运行，结果稍后出现在运行记录里')
    // 排队中的记录也计入「最近一次运行」
    expect(view.find('[data-testid="automation-last-run-status-a-1"]').text()).toBe('排队中')
    // 运行接口已带回完整记录：不再重拉运行记录列表
    expect(runsLoads).toBe(loadsAfterExpand)
    // 排队记录插在顶部
    const runsList = view.find('[data-testid="automation-runs-a-1"]')
    expect(runsList.find('[data-testid="automation-run-r-q"]').exists()).toBe(true)
    // 第一条就是排队记录（querySelector 不匹配元素自身，直接读 li 的 testid）
    expect(runsList.element.children[0].getAttribute('data-testid')).toBe('automation-run-r-q')

    stub.on('POST', '/automations/a-1/run', () =>
      jsonResponse(errorEnvelope(13805, '该自动化已有一次运行在进行中，请等它结束后再试'), 409),
    )
    await view.find('[data-testid="automation-run-a-1"]').trigger('click')
    await flushPromises()
    expect(toast.error).toHaveBeenCalledWith('该自动化已有一次运行在进行中，请等它结束后再试')
  })

  it('加载更多整页都是重复条目时不再显示按钮（没有新条目就没有更多）', async () => {
    const many = Array.from({ length: 20 }, (_, i) => automationDto({ id: `a-${i + 1}`, name: `自动化 ${i + 1}` }))
    stub.on('GET', '/automations', (call) => {
      const page = Number(new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1')
      if (page >= 2) {
        // 服务端插入了新记录导致整页错位：第二页全是已加载过的条目
        return envelope({ list: many.slice(0, 5).map((item) => ({ ...item })), total: 25, page: 2, page_size: 20 })
      }
      return envelope({ list: many, total: 25, page: 1, page_size: 20 })
    })
    const view = await mountView()
    expect(view.find('[data-testid="automations-load-more"]').exists()).toBe(true)
    await view.find('[data-testid="automations-load-more"]').trigger('click')
    await flushPromises()
    // 修复前 items.length < total 恒成立：按钮一直显示，点了却没内容
    expect(view.find('[data-testid="automations-load-more"]').exists()).toBe(false)
  })

  it('运行记录展开区：状态徽标、触发方式、耗时、动作结果、完整回答链接与加载更多', async () => {
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    expect(view.text()).toContain('运行记录')
    expect(view.find('[data-testid="automation-run-r-1"]').exists()).toBe(true)
    expect(view.find('[data-testid="run-status-r-1"]').text()).toBe('成功')
    expect(view.find('[data-testid="automation-run-r-1"]').text()).toContain('定时触发')
    expect(view.find('[data-testid="run-output-r-1"]').text()).toContain('今天的邮件摘要')
    // 动作结果：成功/失败原因/状态码
    const failedAction = view.find('[data-testid="run-action-r-1-1"]')
    expect(failedAction.text()).toContain('连接被拒绝')
    expect(failedAction.text()).toContain('HTTP 502')
    // 查看完整回答：链到归档会话
    const link = view.find('[data-testid="run-conversation-r-1"]')
    expect(link.attributes('href')).toBe('/c/c-1')
    // 加载更多
    await view.find('[data-testid="automation-runs-load-more-a-1"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="automation-run-r-3"]').exists()).toBe(true)
    // 失败记录：错误信息与无会话时不显示链接
    expect(view.find('[data-testid="run-error-r-2"]').text()).toContain('智能体调用失败')
    expect(view.find('[data-testid="run-conversation-r-2"]').exists()).toBe(false)
  })

  it('完成事件：列表里已有的记录就地推进状态（运行中 → 成功），不重拉', async () => {
    // 只数展开区的取数（page_size=10）；卡片补查（page_size=1）单独走
    let panelLoads = 0
    const latestRecord = () =>
      runDto({ id: 'r-3', status: 'success', started_at: '2026-11-27T01:00:00Z', finished_at: '2026-11-27T01:05:00Z', duration_ms: 240000, output: 'done', action_results: null, conversation_id: null })
    stub.on('GET', '/automations/a-1/runs', (call) => {
      const params = new URL(call.url, 'http://localhost').searchParams
      const page = Number(params.get('page') ?? '1')
      const pageSize = Number(params.get('page_size') ?? '10')
      const firstPage = [runDto(), runDto({ id: 'r-2', status: 'failed', error_message: '智能体调用失败', conversation_id: null, action_results: null })]
      if (pageSize <= 1) {
        return envelope({ list: [latestRecord()], total: 3, page: 1, page_size: 1 })
      }
      panelLoads += 1
      if (page >= 2) {
        return envelope({
          list: [runDto({ id: 'r-3', status: 'running', started_at: '2026-11-27T01:00:00Z', finished_at: null, duration_ms: null, output: null, action_results: null, conversation_id: null })],
          total: 3,
          page: 2,
          page_size: 10,
        })
      }
      return envelope({ list: firstPage, total: 3, page: 1, page_size: 10 })
    })
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="automation-runs-load-more-a-1"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="run-status-r-3"]').text()).toBe('运行中')
    const loadsBefore = panelLoads
    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-1', run_id: 'r-3', status: 'done', summary: null },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    // 同一条运行就地推进状态：展开区不再取数（修复前整页重拉会闪骨架屏并丢弃已加载页）
    expect(view.find('[data-testid="run-status-r-3"]').text()).toBe('成功')
    expect(view.find('[data-testid="automation-run-r-1"]').exists()).toBe(true)
    expect(panelLoads).toBe(loadsBefore)
  })

  it('完成事件：新记录合并到顶部并保留已加载的页（不闪骨架屏）', async () => {
    let completed = false
    let panelLoads = 0
    stub.on('GET', '/automations/a-1/runs', (call) => {
      const params = new URL(call.url, 'http://localhost').searchParams
      const page = Number(params.get('page') ?? '1')
      const pageSize = Number(params.get('page_size') ?? '10')
      const firstPage = completed
        ? [
            runDto({ id: 'r-new', status: 'failed', error_message: '外部接口失败', finished_at: '2026-11-28T09:59:00Z', conversation_id: null, action_results: null }),
            runDto(),
            runDto({ id: 'r-2', status: 'failed', error_message: '智能体调用失败', conversation_id: null, action_results: null }),
          ]
        : [runDto(), runDto({ id: 'r-2', status: 'failed', error_message: '智能体调用失败', conversation_id: null, action_results: null })]
      if (pageSize <= 1) {
        return envelope({ list: firstPage.slice(0, 1), total: completed ? 4 : 3, page: 1, page_size: 1 })
      }
      panelLoads += 1
      if (page >= 2) {
        return envelope({
          list: [runDto({ id: 'r-3', status: 'running', started_at: '2026-11-27T01:00:00Z', finished_at: null, duration_ms: null, output: null, action_results: null, conversation_id: null })],
          total: completed ? 4 : 3,
          page: 2,
          page_size: 10,
        })
      }
      return envelope({ list: firstPage, total: completed ? 4 : 3, page: 1, page_size: 10 })
    })
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="automation-runs-load-more-a-1"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="automation-run-r-3"]').exists()).toBe(true)
    const loadsBefore = panelLoads
    completed = true
    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-1', run_id: 'r-new', status: 'failed', summary: null },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    // 静默合并：骨架屏不闪（loading 从未置真）、第 2 页加载的 r-3 保留、新记录在顶部
    expect(view.find('[data-testid="automation-runs-loading-a-1"]').exists()).toBe(false)
    const runsList = view.find('[data-testid="automation-runs-a-1"]')
    expect(runsList.element.children[0].getAttribute('data-testid')).toBe('automation-run-r-new')
    expect(view.find('[data-testid="automation-run-r-3"]').exists()).toBe(true)
    // 展开区只多取了合并用的第一页
    expect(panelLoads).toBe(loadsBefore + 1)
  })

  it('轮换令牌：二次确认后新令牌只显示一次', async () => {
    stub.on('POST', '/automations/a-2/webhook-token/rotate', () => envelope({ webhook_token: 'tok-rotated' }))
    const view = await mountView()
    await view.find('[data-testid="automation-expand-a-2"]').trigger('click')
    await flushPromises()
    await view.find('[data-testid="automation-rotate-a-2"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('旧令牌将立即失效')
    await clickBodyButton('automations-rotate-confirm-button')
    await flushPromises()
    expect(document.querySelector('[data-testid="automation-token-value"]')?.textContent).toBe('tok-rotated')
    expect(document.querySelector('[data-testid="automation-token-warning"]')?.textContent).toContain(
      '令牌只显示这一次',
    )
  })

  it('automation.completed 实时更新卡片最近一次运行，并在展开时合并运行记录', async () => {
    let runsLoads = 0
    stub.on('GET', '/automations/a-2/runs', () => {
      runsLoads += 1
      return envelope({ list: [], total: 0, page: 1, page_size: 10 })
    })
    const view = await mountView()
    // a-2 原本「从未运行」且没有状态徽标
    expect(view.find('[data-testid="automation-last-run-status-a-2"]').exists()).toBe(false)
    // 展开它的详情（订阅已在挂载时建立）
    await view.find('[data-testid="automation-expand-a-2"]').trigger('click')
    await flushPromises()
    const loadsAfterExpand = runsLoads

    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-2', run_id: 'r-x', status: 'failed', summary: null },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(event)
    await flushPromises()
    // 卡片：状态徽标实时出现（失败）；重取记录查不到时也不丢事件的印象
    expect(view.find('[data-testid="automation-last-run-status-a-2"]').text()).toBe('失败')
    // 卡片补查 + 展开区合并各取一次
    expect(runsLoads).toBe(loadsAfterExpand + 2)

    // 同一条运行补发去重：不再触发重复刷新
    useSyncStore().handleEvent(event)
    await flushPromises()
    expect(runsLoads).toBe(loadsAfterExpand + 2)
  })

  it('组件卸载后解除订阅：事件不再触发任何请求', async () => {
    let runsLoads = 0
    stub.on('GET', '/automations/a-1/runs', () => {
      runsLoads += 1
      return envelope({ list: [runDto()], total: 1, page: 1, page_size: 10 })
    })
    const view = await mountView()
    await flushPromises()
    // 先展开卡片：处理函数只在列表里有这条自动化时才会发请求（补查/合并），
    // 不展开就断言请求数的话，删掉退订逻辑也照样通过（恒真）
    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    const loadsBefore = runsLoads
    view.unmount()
    wrapper = null
    const event = {
      event: 'automation.completed',
      data: { automation_id: 'a-1', run_id: 'r-after-unmount', status: 'done', summary: 'ok' },
    } as unknown as SyncStreamEvent
    expect(() => useSyncStore().handleEvent(event)).not.toThrow()
    await flushPromises()
    // 若订阅未解除，处理函数仍持有列表状态并会为 a-1 重取最新记录：请求数会变
    expect(runsLoads).toBe(loadsBefore)
  })

  it('侧栏「自动化」是启用态路由链接', async () => {
    await mountView()
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/automations', name: 'automations', component: { template: '<div />' } }],
    })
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
    const link = navWrapper.findAllComponents(RouterLink).find((l) => l.props('to') === '/automations')
    expect(link).toBeDefined()
    expect(link!.text()).toContain('自动化')
    navWrapper.unmount()
  })
})

/** 主对话第二棒：一次性触发（once）与「结果回到对话」开关 */
describe('自动化页：once 触发与结果回到对话', () => {
  it('once 卡片：触发器显示「一次性：{时间}（只运行一次）」；跑完显示「已运行 · 已停用」', async () => {
    stub.on('GET', '/automations', () =>
      envelope({
        list: [
          automationDto({
            id: 'a-once',
            name: '明晚检查一次',
            trigger: { type: 'once', cron: null, run_at: '2026-11-30T10:00:00Z' },
            next_run_at: '2026-11-30T10:00:00Z',
            last_run_at: null,
          }),
          automationDto({
            id: 'a-once-done',
            name: '已经跑完的一次性',
            trigger: { type: 'once', cron: null, run_at: '2026-11-27T10:00:00Z' },
            enabled: false,
            next_run_at: null,
            last_run_at: '2026-11-27T10:00:00Z',
          }),
        ],
        total: 2,
        page: 1,
        page_size: 20,
      }),
    )
    stub.on('GET', '/automations/a-once/runs', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 10 }),
    )
    stub.on('GET', '/automations/a-once-done/runs', () =>
      envelope({
        list: [runDto({ automation_id: 'a-once-done', status: 'success', trigger_type: 'manual' })],
        total: 1,
        page: 1,
        page_size: 10,
      }),
    )
    const view = await mountView()
    const triggerLine = view.find('[data-testid="automation-trigger-a-once"]')
    expect(triggerLine.text()).toContain('一次性：')
    expect(triggerLine.text()).toContain('只运行一次')
    // 时间经 formatDateTime 按本机时区渲染：断言含日期数字而非具体串
    expect(triggerLine.text()).toContain('11')

    // 还没跑的一次性没有「已停用」徽标；跑完的（enabled=false 且有记录）有
    expect(view.find('[data-testid="automation-once-finished-a-once"]').exists()).toBe(false)
    expect(view.find('[data-testid="automation-once-finished-a-once-done"]').text()).toBe(
      '已运行 · 已停用',
    )
    // 跑完的状态徽标来自补查的最新记录
    expect(view.find('[data-testid="automation-last-run-status-a-once-done"]').text()).toBe('成功')
  })

  it('从对话里创建的自动化带「来自对话」标记；展开区开关显示收件会话并可 PATCH', async () => {
    // 会话清单 store 已记下主对话 ID：发回到它时显示「主对话」；
    // store 必须挂在挂载用的同一个 pinia 上（经 mountView 注入）
    const pinia = createPinia()
    setActivePinia(pinia)
    useConversationsStore().mainConversationId = 'conv-main'
    stub.on('GET', '/automations', () =>
      envelope({
        list: [automationDto({ conversation_id: 'conv-main', deliver_to_conversation: true })],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    stub.on('GET', '/automations/a-1/runs', () =>
      envelope({ list: [], total: 0, page: 1, page_size: 10 }),
    )
    const view = await mountView(true, pinia)
    expect(view.find('[data-testid="automation-from-conversation-a-1"]').text()).toBe('来自对话')

    await view.find('[data-testid="automation-expand-a-1"]').trigger('click')
    await flushPromises()
    const section = view.find('[data-testid="automation-deliver-a-1"]')
    expect(section.text()).toContain('结果回到对话')
    expect(section.text()).toContain('发回到：主对话')
    const link = view.find('[data-testid="automation-deliver-target-a-1"]')
    expect(link.attributes('href')).toBe('/c/conv-main')
    // 开关初始为开（aria-checked 在 DOM 上，与表单测试同一读取口径）
    const swEl = document.querySelector('[data-testid="automation-deliver-switch-a-1"]')
    expect(swEl?.getAttribute('aria-checked')).toBe('true')
    const sw = section.findComponent(Switch)

    // 关掉：PATCH 只带 deliver_to_conversation，成功后回写卡片
    stub.on('PATCH', '/automations/a-1', (call) => {
      expect(call.body).toEqual({ deliver_to_conversation: false })
      return envelope(automationDto({ conversation_id: 'conv-main', deliver_to_conversation: false }))
    })
    await sw.vm.$emit('update:checked', false)
    await flushPromises()
    expect(toast.success).toHaveBeenCalledWith('已关闭「结果回到对话」')
    expect(
      document
        .querySelector('[data-testid="automation-deliver-switch-a-1"]')
        ?.getAttribute('aria-checked'),
    ).toBe('false')
  })

  it('新建（只跑一次）：时间必填、过去时间被拦、未来时间提交 run_at；once 草稿预填', async () => {
    let createBody: unknown = null
    stub.on('POST', '/automations', (call) => {
      createBody = call.body
      return jsonResponse({ code: 0, message: '成功', data: automationDto({ id: 'a-new-once' }) }, 201)
    })
    stub.on('POST', '/automations/parse', () =>
      envelope({
        name: '明晚跑一次',
        trigger: { type: 'once', cron: null, run_at: '2026-11-29T12:00:00Z' },
        prompt: '检查一次',
        actions: [],
      }),
    )
    const view = await mountView()
    await openCreate(view)
    await fillRequiredFields(view, '跑一次')
    await clickBodyButton('automation-trigger-once')

    // 未填时间提交：前端先拦（不发请求）
    await clickBodyButton('automation-form-submit')
    expect(document.querySelector('[data-testid="automation-form-error"]')?.textContent).toContain(
      '只跑一次需要选择运行时间',
    )
    expect(createBody).toBeNull()

    // 过去的时间被拦
    setInput('automation-form-run-at', '2026-01-01T09:00')
    await clickBodyButton('automation-form-submit')
    expect(document.querySelector('[data-testid="automation-form-error"]')?.textContent).toContain(
      '必须晚于当前时刻',
    )
    expect(createBody).toBeNull()

    // 一句话起草返回 once 草稿：切到 once 形态并预填日期时间（覆盖手填路径后再验证预填）
    setInput('automation-draft-input', '明晚八点跑一次')
    await clickBodyButton('automation-draft-submit')
    await flushPromises()
    expect(
      document.querySelector('[data-testid="automation-trigger-once"]')?.getAttribute('aria-pressed'),
    ).toBe('true')
    const prefilled = inputOf('automation-form-run-at').value
    expect(prefilled).not.toBe('')
    expect(document.querySelector('[data-testid="automation-once-preview"]')?.textContent).toContain(
      '将运行于',
    )

    // 提交：trigger 带未来的 run_at（ISO 时刻与输入的本地图值一致）
    await clickBodyButton('automation-form-submit')
    await flushPromises()
    expect(createBody).not.toBeNull()
    const trigger = (createBody as { trigger: { type: string; run_at: string } }).trigger
    expect(trigger.type).toBe('once')
    expect(new Date(trigger.run_at).getTime()).toBe(new Date(prefilled).getTime())
    expect(toast.success).toHaveBeenCalledWith('自动化已创建')
  })
})
