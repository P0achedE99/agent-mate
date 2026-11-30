import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import en from '@/locales/en'
import AdminMonitorView from '@/views/AdminMonitorView.vue'
import { ApiError } from '@/api/client'
import type { AdminMonitorSnapshot } from '@/api/adminMonitor'
import router from '@/router'

/**
 * 运行监控页：五个分区与总览条的渲染口径（健康/不健康、Worker 掉线、队列缺失
 * 与死信、失败列表与空态、分区级 error / partial）、请求失败保留旧快照置灰、
 * 轮询启停（每 10 秒、页面隐藏停、回前台立即刷、卸载停、在途不叠加）、路由
 * 带 meta.admin。接口全部 mock，不连真实后端。
 */

vi.mock('@/api/adminMonitor', () => ({
  apiGetAdminMonitor: vi.fn(),
}))

import { apiGetAdminMonitor } from '@/api/adminMonitor'

/** 假时钟基准：2026-11-28 10:00:00Z。夹具时间都按相对它的差值来断言 */
const NOW = Date.UTC(2026, 10, 28, 10, 0, 0)

/** 基准快照：全绿（服务全健康、Worker 存活、队列无积压、无失败） */
function snapshot(over: Partial<AdminMonitorSnapshot> = {}): AdminMonitorSnapshot {
  return {
    collected_at: '2026-11-28T10:00:00Z',
    version: 'dev',
    services: {
      status: 'ok',
      error: null,
      items: [
        { name: 'database', healthy: true, latency_ms: 3, message: '' },
        { name: 'redis', healthy: true, latency_ms: 1, message: '' },
        { name: 'rabbitmq', healthy: true, latency_ms: 2, message: '' },
        { name: 'minio', healthy: true, latency_ms: 5, message: '' },
      ],
    },
    worker: {
      status: 'ok',
      error: null,
      stale_after_s: 30,
      instances: [
        {
          instance_id: 'w-1',
          hostname: 'dev-box',
          pid: 1234,
          started_at: '2026-11-28T08:00:00Z',
          last_heartbeat_at: '2026-11-28T09:59:50Z',
          version: 'dev',
        },
      ],
    },
    queues: {
      status: 'ok',
      error: null,
      items: [
        {
          name: 'agentmate.title',
          messages_ready: 0,
          consumers: 1,
          retry: 0,
          dead: 0,
          missing: false,
          error: null,
        },
      ],
    },
    generations: {
      status: 'ok',
      in_flight: 2,
      oldest_started_at: '2026-11-28T09:58:00Z',
      scope: 'instance',
    },
    recent_failures: { status: 'ok', error: null, window_hours: 24, items: [] },
    ...over,
  }
}

function queueItem(over: Record<string, unknown> = {}) {
  return {
    name: 'agentmate.summary',
    messages_ready: 4,
    consumers: 2,
    retry: 0,
    dead: 0,
    missing: false,
    error: null,
    ...over,
  }
}

function failureItem(over: Record<string, unknown> = {}) {
  return {
    source: 'image_job' as const,
    id: 'f-1',
    kind: '生图任务',
    user_id: '018f3a2b-7c1d-7c1d-8f2a-example000001',
    user_label: null,
    error_message: '上游渠道返回 429，重试 3 次后仍然失败，任务已进入死信队列等待人工处理',
    failed_at: '2026-11-28T09:59:30Z',
    ...over,
  }
}

let wrapper: VueWrapper | null = null

async function mountView(locale: 'zh-CN' | 'en' = 'zh-CN'): Promise<VueWrapper> {
  // 同一用例里二次挂载前先卸掉上一次：旧实例的 visibilitychange 监听会污染后续轮询断言
  wrapper?.unmount()
  const routerTest = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: '/', name: 'home', component: { template: '<div />' } }],
  })
  const i18n = createI18n({
    legacy: false,
    locale,
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN, en },
  })
  wrapper = mount(AdminMonitorView, {
    global: { plugins: [i18n, routerTest] },
  })
  await flushPromises()
  return wrapper
}

/** jsdom 的 visibilityState 是原型上的只读访问器：实例级覆盖 + 变量切换 */
let visibilityState: 'visible' | 'hidden' = 'visible'
Object.defineProperty(document, 'visibilityState', {
  configurable: true,
  get: () => visibilityState,
})

function setPageVisible(visible: 'visible' | 'hidden'): void {
  visibilityState = visible
  document.dispatchEvent(new Event('visibilitychange'))
}

function monitorCalls(): number {
  return vi.mocked(apiGetAdminMonitor).mock.calls.length
}

beforeEach(() => {
  vi.useFakeTimers({
    now: NOW,
    toFake: ['Date', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval'],
  })
  vi.mocked(apiGetAdminMonitor).mockResolvedValue(snapshot())
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  visibilityState = 'visible'
  vi.useRealTimers()
  vi.clearAllMocks()
})

describe('运行监控页：渲染', () => {
  it('全绿快照：总览条「一切正常」，五个分区齐全', async () => {
    const view = await mountView()

    expect(monitorCalls()).toBe(1)
    expect(view.find('[data-testid="admin-monitor-overview-state"]').text()).toBe('一切正常')
    expect(view.text()).toContain('更新于')
    expect(view.text()).toContain('每 10 秒自动刷新')
    // 五个分区都在
    expect(view.find('[data-testid="admin-monitor-services"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-worker"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-queues"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-generations"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-failures"]').exists()).toBe(true)
    // 骨架已收起
    expect(view.find('[data-testid="admin-monitor-loading"]').exists()).toBe(false)
  })

  it('服务健康：健康卡片显示耗时，不健康显示红点与服务端说明', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        services: {
          status: 'degraded',
          error: null,
          items: [
            { name: 'database', healthy: true, latency_ms: 3, message: '' },
            { name: 'redis', healthy: true, latency_ms: 1, message: '' },
            { name: 'rabbitmq', healthy: false, latency_ms: 0, message: '连接超时' },
            { name: 'minio', healthy: true, latency_ms: 5, message: '' },
          ],
        },
      }),
    )
    const view = await mountView()

    const database = view.find('[data-testid="admin-monitor-service-database"]')
    expect(database.text()).toContain('数据库')
    expect(database.text()).toContain('3 ms')
    const rabbitmq = view.find('[data-testid="admin-monitor-service-rabbitmq"]')
    expect(rabbitmq.text()).toContain('消息队列')
    expect(rabbitmq.text()).toContain('连接超时')
    expect(rabbitmq.find('.bg-danger').exists()).toBe(true)
    expect(database.find('.bg-success').exists()).toBe(true)
    // 总览：1 个不健康服务
    expect(view.find('[data-testid="admin-monitor-overview-state"]').text()).toContain('有 1 处需要关注')
  })

  it('Worker：正常显示实例数与相对心跳；掉线给红徽标并计入总览', async () => {
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-worker-badge"]').text()).toBe('正常（1 个实例）')
    const row = view.find('[data-testid="admin-monitor-worker-w-1"]')
    expect(row.text()).toContain('dev-box')
    expect(row.text()).toContain('1234')
    // last_heartbeat 09:59:50Z，now 10:00:00Z → 10 秒前；悬浮有绝对时间
    expect(row.text()).toContain('10 秒前')
    expect(row.find('[title]').attributes('title')).toContain('2026')
    expect(view.text()).toContain('心跳超过 30 秒没有更新即视为已退出')

    // Worker 掉线：红徽标 + 总览计数 +1（与 1 个不健康服务合计 2 处）
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        services: {
          status: 'degraded',
          error: null,
          items: [{ name: 'database', healthy: false, latency_ms: 0, message: '连接失败' }],
        },
        worker: { status: 'down', error: null, stale_after_s: 30, instances: [] },
      }),
    )
    const next = await mountView()
    expect(next.find('[data-testid="admin-monitor-worker-badge"]').text()).toBe('没有存活的 Worker')
    expect(next.find('[data-testid="admin-monitor-overview-state"]').text()).toContain(
      '有 2 处需要关注',
    )
  })

  it('Worker 读不到心跳：黄徽标 + 错误说明；实例表不渲染', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        worker: {
          status: 'error',
          error: 'Redis 不可用，读不到心跳',
          stale_after_s: 30,
          instances: [],
        },
      }),
    )
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-worker-badge"]').text()).toBe('读不到心跳')
    expect(view.find('[data-testid="admin-monitor-worker-error"]').text()).toContain(
      'Redis 不可用，读不到心跳',
    )
    expect(view.find('[data-testid="admin-monitor-worker-table"]').exists()).toBe(false)
  })

  it('队列：中文名 + 英文原名小字；死信标红、重试标黄、缺失给徽标并计入总览', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        queues: {
          status: 'partial',
          error: 'agentmate.summary 取数失败',
          items: [
            queueItem({ name: 'agentmate.ingest', messages_ready: 7, consumers: 1, retry: 2, dead: 3 }),
            queueItem({ name: 'agentmate.agenttask', missing: true, messages_ready: 0, consumers: 0 }),
            queueItem({ name: 'agentmate.unknown', messages_ready: 1, consumers: 0 }),
          ],
        },
      }),
    )
    const view = await mountView()

    // partial 的说明在列表上方
    expect(view.find('[data-testid="admin-monitor-queues-partial"]').text()).toContain(
      'agentmate.summary 取数失败',
    )
    const ingest = view.find('[data-testid="admin-monitor-queue-agentmate.ingest"]')
    expect(ingest.text()).toContain('文档入库')
    expect(ingest.text()).toContain('agentmate.ingest')
    expect(ingest.text()).toContain('7')
    // 死信 3 标红、重试 2 标黄
    expect(ingest.html()).toContain('text-danger')
    expect(ingest.html()).toContain('text-warning')
    // 缺失徽标
    expect(view.find('[data-testid="admin-monitor-queue-agentmate.agenttask"]').text()).toContain(
      '缺失',
    )
    // 没映射到的队列原名直出
    expect(view.find('[data-testid="admin-monitor-queue-agentmate.unknown"]').text()).toContain(
      'agentmate.unknown',
    )
    // 总览：1 个有死信的队列（缺失不计入口径）
    expect(view.find('[data-testid="admin-monitor-overview-state"]').text()).toContain('有 1 处需要关注')
  })

  it('进行中的对话生成：大数字 + 最早开始于；没有在途显示 —', async () => {
    const view = await mountView()
    const generations = view.find('[data-testid="admin-monitor-generations"]')
    expect(generations.text()).toContain('2')
    expect(generations.text()).toContain('最早开始于')
    expect(generations.text()).toContain('只统计处理当前请求的这一台服务')

    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        generations: { status: 'ok', in_flight: 0, oldest_started_at: null, scope: 'instance' },
      }),
    )
    const idle = await mountView()
    expect(idle.find('[data-testid="admin-monitor-generations-oldest"]').text()).toContain('—')
  })

  it('失败列表：相对时间悬浮绝对时间、类别徽标、用户回退与展开全文', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        recent_failures: {
          status: 'ok',
          error: null,
          window_hours: 24,
          items: [
            failureItem(),
            failureItem({
              id: 'f-2',
              source: 'chat_message',
              kind: '对话生成',
              user_id: null,
              user_label: null,
              error_message: '模型返回内容被安全策略拦截',
              failed_at: '2026-11-28T09:00:00Z',
            }),
            failureItem({
              id: 'f-3',
              source: 'worker_job',
              // kind 故意与映射文案不同：断言徽标显示的是映射文案，而非回退
              // 到服务端的类别名
              kind: 'Job',
              user_id: null,
              user_label: null,
              error_message: '累计 3 次：下游依赖不可达',
              failed_at: '2026-11-28T09:30:00Z',
            }),
            failureItem({
              id: 'f-4',
              source: 'queue_consumer',
              kind: 'Consumer',
              user_id: null,
              user_label: null,
              error_message: '累计 2 次：毒消息处理失败',
              failed_at: '2026-11-28T09:40:00Z',
            }),
          ],
        },
      }),
    )
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-failures"]').text()).toContain('最近 24 小时失败')
    const first = view.find('[data-testid="admin-monitor-failure-f-1"]')
    // failed_at 09:59:30Z → 30 秒前；悬浮显示绝对时间
    expect(first.text()).toContain('30 秒前')
    expect(first.find('[title]').attributes('title')).toContain('2026')
    expect(first.text()).toContain('生图任务')
    // user_label 为 null：显示 user_id 前 8 位
    expect(first.text()).toContain('018f3a2b')
    // 原因默认一行截断
    const reason = view.find('[data-testid="admin-monitor-failure-reason-f-1"]')
    expect(reason.classes()).toContain('truncate')
    await reason.trigger('click')
    const expanded = view.find('[data-testid="admin-monitor-failure-reason-f-1"]')
    expect(expanded.classes()).toContain('whitespace-normal')
    expect(expanded.text()).toContain('已进入死信队列等待人工处理')

    // user_id 也为 null：显示 —；类别按 source 映射
    const second = view.find('[data-testid="admin-monitor-failure-f-2"]')
    expect(second.text()).toContain('对话生成')
    expect(second.text()).toContain('—')

    // Worker 来源的两类：徽标按 source 映射生效（显示映射文案而不是回退
    // 到服务端 kind），原因带生命周期累计次数
    const workerJob = view.find('[data-testid="admin-monitor-failure-f-3"]')
    expect(workerJob.text()).toContain('后台任务')
    expect(workerJob.text()).not.toContain('Job')
    expect(workerJob.text()).toContain('累计 3 次：下游依赖不可达')
    const queueConsumer = view.find('[data-testid="admin-monitor-failure-f-4"]')
    expect(queueConsumer.text()).toContain('队列消费')
    expect(queueConsumer.text()).not.toContain('Consumer')
    expect(queueConsumer.text()).toContain('累计 2 次：毒消息处理失败')
  })

  it('Worker 来源徽标的英文文案：worker_job / queue_consumer 两键成对生效', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        recent_failures: {
          status: 'ok',
          error: null,
          window_hours: 24,
          items: [
            failureItem({ id: 'f-3', source: 'worker_job', kind: 'Job', user_id: null, user_label: null, error_message: '累计 3 次：x', failed_at: '2026-11-28T09:30:00Z' }),
            failureItem({ id: 'f-4', source: 'queue_consumer', kind: 'Consumer', user_id: null, user_label: null, error_message: '累计 2 次：y', failed_at: '2026-11-28T09:40:00Z' }),
          ],
        },
      }),
    )
    const view = await mountView('en')

    expect(view.find('[data-testid="admin-monitor-failure-f-3"]').text()).toContain('Background job')
    expect(view.find('[data-testid="admin-monitor-failure-f-3"]').text()).not.toContain('Job')
    expect(view.find('[data-testid="admin-monitor-failure-f-4"]').text()).toContain('Queue consumer')
    expect(view.find('[data-testid="admin-monitor-failure-f-4"]').text()).not.toContain('Consumer')
  })

  it('失败空态：显示「最近 24 小时没有失败记录」', async () => {
    const view = await mountView()
    expect(view.find('[data-testid="admin-monitor-failures-empty"]').text()).toBe(
      '最近 24 小时没有失败记录',
    )
    expect(view.find('[data-testid="admin-monitor-failures-list"]').exists()).toBe(false)
  })

  it('分区级 error：整块显示错误说明，不渲染半套数据', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        services: { status: 'error', error: '探测没有完成：Redis 不可用', items: [] },
        worker: { status: 'ok', error: null, stale_after_s: 30, instances: [] },
        queues: { status: 'error', error: 'RabbitMQ 管理接口不可用', items: [] },
        generations: { status: 'error', in_flight: 0, oldest_started_at: null, scope: 'instance' },
        recent_failures: { status: 'error', error: '部分来源取数失败', window_hours: 24, items: [] },
      }),
    )
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-services-error"]').text()).toContain(
      '探测没有完成：Redis 不可用',
    )
    expect(view.find('[data-testid="admin-monitor-service-database"]').exists()).toBe(false)
    expect(view.find('[data-testid="admin-monitor-queues-error"]').text()).toContain(
      'RabbitMQ 管理接口不可用',
    )
    expect(view.find('[data-testid="admin-monitor-queues-table"]').exists()).toBe(false)
    expect(view.find('[data-testid="admin-monitor-generations-error"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-failures-error"]').text()).toContain(
      '部分来源取数失败',
    )
  })

  it('失败的 partial：说明出现在列表上方，取到的记录照常展示', async () => {
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(
      snapshot({
        recent_failures: {
          status: 'partial',
          error: '自动化运行记录暂时取不到',
          window_hours: 24,
          items: [failureItem()],
        },
      }),
    )
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-failures-partial"]').text()).toContain(
      '自动化运行记录暂时取不到',
    )
    expect(view.find('[data-testid="admin-monitor-failure-f-1"]').exists()).toBe(true)
  })
})

describe('运行监控页：请求失败与恢复', () => {
  it('轮询失败：错误条 + 重试，旧快照保留、置灰并标注可能过期', async () => {
    const view = await mountView()
    expect(view.find('[data-testid="admin-monitor-service-database"]').exists()).toBe(true)

    vi.mocked(apiGetAdminMonitor).mockRejectedValue(new ApiError('网络连接中断', 0, 'network_error'))
    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()

    expect(view.find('[data-testid="admin-monitor-error"]').text()).toContain('网络连接中断')
    expect(view.find('[data-testid="admin-monitor-retry"]').exists()).toBe(true)
    // 旧快照还在，只是置灰并标注
    expect(view.find('[data-testid="admin-monitor-service-database"]').exists()).toBe(true)
    expect(view.find('[data-testid="admin-monitor-stale"]').text()).toBe('数据可能已过期')

    // 恢复：重试成功后错误条与过期标注消失
    vi.mocked(apiGetAdminMonitor).mockResolvedValue(snapshot())
    await view.find('[data-testid="admin-monitor-retry"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="admin-monitor-error"]').exists()).toBe(false)
    expect(view.find('[data-testid="admin-monitor-stale"]').exists()).toBe(false)
  })

  it('首次加载失败：不空屏，错误条 + 重试可用，重试成功后渲染', async () => {
    vi.mocked(apiGetAdminMonitor).mockRejectedValue(
      new ApiError('需要管理员权限', 403, '11111'),
    )
    const view = await mountView()

    expect(view.find('[data-testid="admin-monitor-loading"]').exists()).toBe(false)
    expect(view.find('[data-testid="admin-monitor-error"]').text()).toContain('需要管理员权限')
    expect(view.find('[data-testid="admin-monitor-retry"]').exists()).toBe(true)

    vi.mocked(apiGetAdminMonitor).mockResolvedValue(snapshot())
    await view.find('[data-testid="admin-monitor-retry"]').trigger('click')
    await flushPromises()
    expect(view.find('[data-testid="admin-monitor-service-database"]').exists()).toBe(true)
  })
})

describe('运行监控页：轮询控制', () => {
  it('页面可见时每 10 秒请求一次', async () => {
    await mountView()
    expect(monitorCalls()).toBe(1)

    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()
    expect(monitorCalls()).toBe(2)

    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()
    expect(monitorCalls()).toBe(3)
  })

  it('页面隐藏即停，回前台立即刷一次并恢复轮询', async () => {
    await mountView()
    const callsAfterLoad = monitorCalls()

    setPageVisible('hidden')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(monitorCalls()).toBe(callsAfterLoad)

    setPageVisible('visible')
    await flushPromises()
    // 回前台立即补一次
    expect(monitorCalls()).toBe(callsAfterLoad + 1)
    // 轮询恢复：再走 10 秒又一轮
    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()
    expect(monitorCalls()).toBe(callsAfterLoad + 2)
  })

  it('卸载后定时器被清理，不再发请求', async () => {
    const view = await mountView()
    const callsAfterLoad = monitorCalls()
    view.unmount()
    wrapper = null

    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(monitorCalls()).toBe(callsAfterLoad)
  })

  it('上一轮未返回时不叠加新请求', async () => {
    let resolveFirst!: (value: AdminMonitorSnapshot) => void
    vi.mocked(apiGetAdminMonitor).mockImplementationOnce(
      () =>
        new Promise<AdminMonitorSnapshot>((resolve) => {
          resolveFirst = resolve
        }),
    )
    await mountView()
    expect(monitorCalls()).toBe(1)

    // 三轮周期都在途：不叠加
    await vi.advanceTimersByTimeAsync(30_000)
    await flushPromises()
    expect(monitorCalls()).toBe(1)

    resolveFirst(snapshot())
    await flushPromises()
    // 释放后的下一个周期恢复正常
    await vi.advanceTimersByTimeAsync(10_000)
    await flushPromises()
    expect(monitorCalls()).toBe(2)
  })
})

describe('运行监控页：路由与入口', () => {
  it('路由 /admin/monitor 带 meta.admin（由全局守卫拦非管理员）', () => {
    const record = router.getRoutes().find((r) => r.name === 'admin-monitor')
    expect(record).toBeDefined()
    expect(record?.meta.admin).toBe(true)
  })
})
