import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import MessageItem from '@/components/chat/MessageItem.vue'
import { usePreferencesStore } from '@/stores/preferences'
import type { ChatMessage } from '@/api/conversations'

/**
 * 运行轨迹（调试模式）：入口按钮的可见性（debugMode 开关 / 角色 / 来源）、
 * 面板懒加载与按消息缓存（收起再展开不重复请求）、摘要 / 逐轮 / 工具调用 /
 * 上下文折叠区的渲染、404 与请求失败两态文案。偏好接口的映射与提交在
 * api-auth 与 chat-settings 覆盖。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

const TRACE_URL = '/api/v1/conversations/c-1/messages/a1/trace'

/** 后端 snake_case 形态的一次带工具调用的生成轨迹（两轮，第 1 轮调工具） */
function traceDto(overrides: Record<string, unknown> = {}) {
  return {
    message_id: 'a1',
    conversation_id: 'c-1',
    created_at: '2026-11-29T11:43:05+08:00',
    trace: {
      context: {
        system_prompt_segments: [
          { name: '智能体人设', chars: 273 },
          { name: '工具说明', chars: 223 },
        ],
        memories: [{ id: 'mem-1', type: 'profile', preview: '喜欢简洁的回复' }],
        knowledge_chunks: [
          {
            knowledge_base_id: 'kb-1',
            document_id: 'doc-1',
            chunk_id: 'chunk-1',
            score: 0.83,
            preview: '公司报销制度……',
          },
        ],
        skills: [{ id: null, name: '日报模板' }],
        history: {
          replayed_messages: 6,
          estimated_tokens: 800,
          trimmed_messages: 2,
          summary_used: true,
        },
        system_prompt: '你是助手，请简洁回答。',
        events: [{ name: 'context_trimmed', detail: '上下文超出预算，裁掉 2 条历史消息' }],
      },
      rounds: [
        {
          round: 1,
          model: 'deepseek-chat',
          input_tokens: 2000,
          output_tokens: 30,
          cost: null,
          duration_ms: 1200,
          finish_reason: 'tool_calls',
          tool_calls: [
            {
              call_id: 'call-1',
              tool_name: 'get_current_time',
              arguments: { timezone: 'Asia/Shanghai' },
              success: true,
              skipped: false,
              result: '当前时间：2026-11-29T11:43:00+08:00',
              result_truncated: false,
              duration_ms: 15,
            },
          ],
        },
        {
          round: 2,
          model: 'deepseek-chat',
          input_tokens: 3559,
          output_tokens: 69,
          cost: null,
          duration_ms: 2800,
          finish_reason: 'stop',
          tool_calls: [
            {
              call_id: 'call-2',
              tool_name: 'knowledge_search',
              arguments: { query: '报销' },
              success: false,
              skipped: true,
              result: '已达工具轮数上限，本次调用被跳过',
              result_truncated: false,
              duration_ms: 0,
            },
          ],
        },
      ],
      totals: {
        rounds: 2,
        max_rounds: 8,
        input_tokens: 5559,
        output_tokens: 99,
        cost: null,
        duration_ms: 4017,
        final_status: 'completed',
        error: null,
      },
      ...overrides,
    },
  }
}

function assistantMsg(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a1',
    conversationId: 'c-1',
    parentMessageId: 'u1',
    role: 'assistant',
    content: '现在是 2026 年 11 月 29 日上午 11:43。',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: 'deepseek-chat',
    errorMessage: null,
    rating: 'none',
    origin: 'chat',
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

function userMsg(): ChatMessage {
  return {
    id: 'u1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user',
    content: '现在几点了？',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    origin: 'chat',
    createdAt: '2026-01-01T00:00:01Z',
  }
}

async function mountItem(message: ChatMessage, debugMode: boolean): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div class="home-stub" />' } },
      { path: '/notes', name: 'notes', component: { template: '<div class="notes-stub" />' } },
    ],
  })
  await router.push('/')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  const pinia = createPinia()
  // 直接置定调试开关（loaded 置位，避免测试里再发 GET /auth/preferences）
  usePreferencesStore(pinia).setDebugMode(debugMode)
  wrapper = mount(MessageItem, {
    props: { message, streaming: false, conversationGenerating: false, branch: null },
    global: { plugins: [pinia, i18n, router] },
  })
  await flushPromises()
}

function traceCalls(): number {
  return stub.calls.filter((c) => c.url.endsWith('/trace')).length
}

/** 面板的内联 display（v-show 切换；jsdom 下 test-utils 的 isVisible 不可靠） */
function panelDisplay(): string {
  return (wrapper!.find('[data-testid="message-trace-panel"]').element as HTMLElement).style.display
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  vi.clearAllMocks()
})

describe('运行轨迹 · 入口按钮可见性', () => {
  it('debugMode 关闭时助手消息没有「运行轨迹」按钮', async () => {
    await mountItem(assistantMsg(), false)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(false)
  })

  it('debugMode 打开时助手消息有按钮；流式生成中不显示', async () => {
    await mountItem(assistantMsg(), true)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(true)

    wrapper!.unmount()
    await mountItem(assistantMsg(), true)
    await wrapper!.setProps({ streaming: true })
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(false)
  })

  it('用户消息、提醒（非 chat 来源）不显示按钮', async () => {
    await mountItem(userMsg(), true)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(false)

    wrapper!.unmount()
    await mountItem(assistantMsg({ origin: 'reminder' }), true)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(false)
  })

  it('失败 / 被停止的助手消息同样有入口', async () => {
    await mountItem(assistantMsg({ status: 'failed', content: '', errorMessage: '渠道超时' }), true)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(true)

    wrapper!.unmount()
    await mountItem(assistantMsg({ status: 'stopped' }), true)
    expect(wrapper!.find('[data-testid="message-trace-toggle"]').exists()).toBe(true)
  })
})

describe('运行轨迹 · 面板渲染', () => {
  beforeEach(() => {
    stub.on('GET', TRACE_URL, () => envelope(traceDto()))
  })

  it('点开才请求：请求正确的 URL 并渲染摘要、轮次与工具调用', async () => {
    await mountItem(assistantMsg(), true)
    // 未点开时不发请求
    expect(traceCalls()).toBe(0)

    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()

    expect(traceCalls()).toBe(1)
    expect(stub.calls[0]).toMatchObject({ url: TRACE_URL, method: 'GET' })

    // 摘要：结果徽标 + 「N 轮 · 输入 X · 输出 Y tokens · 耗时 Z 秒」
    expect(wrapper!.find('[data-testid="trace-status-badge"]').text()).toBe('完成')
    const stats = wrapper!.find('[data-testid="trace-summary-stats"]').text()
    expect(stats).toContain('2 轮')
    expect(stats).toContain('5559')
    expect(stats).toContain('99')
    expect(stats).toContain('4.0 秒')

    // 逐轮：轮次、模型、结束原因、tokens
    expect(wrapper!.find('[data-testid="trace-round-1"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="trace-round-2"]').exists()).toBe(true)
    expect(wrapper!.text()).toContain('第 1 轮')
    expect(wrapper!.text()).toContain('deepseek-chat')
    expect(wrapper!.find('[data-testid="trace-finish-1"]').text()).toBe('调用工具')
    expect(wrapper!.find('[data-testid="trace-finish-2"]').text()).toBe('生成回复')
    expect(wrapper!.text()).toContain('输入 3559 · 输出 69')

    // 工具调用：中文名映射（agents.tool.get_current_time）、成功徽标、耗时
    expect(wrapper!.find('[data-testid="trace-tool-call-1"]').exists()).toBe(true)
    expect(wrapper!.text()).toContain('当前时间')
    expect(wrapper!.find('[data-testid="trace-tool-status-call-1"]').text()).toBe('成功')
    expect(wrapper!.text()).toContain('15 ms')
    // 被跳过的调用标「未执行」
    expect(wrapper!.find('[data-testid="trace-tool-status-call-2"]').text()).toBe('未执行')

    // 结果预格式化展示（默认限高），入参默认折叠
    expect(wrapper!.text()).toContain('当前时间：2026-11-29T11:43:00+08:00')
    expect(wrapper!.find('[data-testid="trace-args-call-1"]').exists()).toBe(false)
    await wrapper!.find('[data-testid="trace-args-toggle-call-1"]').trigger('click')
    const args = wrapper!.find('[data-testid="trace-args-call-1"]').text()
    expect(args).toContain('"timezone"')
    expect(args).toContain('"Asia/Shanghai"')
  })

  it('上下文折叠区：默认收起，展开后展示分段 / 历史 / 事件 / 记忆 / 知识 / 技能 / 系统提示词', async () => {
    await mountItem(assistantMsg(), true)
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()

    expect(wrapper!.find('[data-testid="trace-context-toggle"]').attributes('aria-expanded')).toBe(
      'false',
    )
    expect(wrapper!.find('[data-testid="trace-context"]').exists()).toBe(false)

    await wrapper!.find('[data-testid="trace-context-toggle"]').trigger('click')
    expect(wrapper!.find('[data-testid="trace-context"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="trace-context-toggle"]').attributes('aria-expanded')).toBe(
      'true',
    )

    // 分段占比：名称 + 字符数
    expect(wrapper!.text()).toContain('智能体人设')
    expect(wrapper!.text()).toContain('273 字符')
    // 历史回放统计（含摘要）
    expect(wrapper!.text()).toContain('回放 6 条 · 约 800 tokens · 裁掉 2 条')
    expect(wrapper!.text()).toContain('已用摘要')
    // 诊断事件
    expect(wrapper!.text()).toContain('上下文超出预算，裁掉 2 条历史消息')
    // 注入的记忆与命中的知识分块（带相似度）、技能包
    expect(wrapper!.text()).toContain('喜欢简洁的回复')
    expect(wrapper!.text()).toContain('相似度 0.83')
    expect(wrapper!.text()).toContain('日报模板')

    // 最终系统提示词：默认折叠，展开显示全文
    expect(wrapper!.find('[data-testid="trace-sysprompt"]').exists()).toBe(false)
    await wrapper!.find('[data-testid="trace-sysprompt-toggle"]').trigger('click')
    expect(wrapper!.find('[data-testid="trace-sysprompt"]').text()).toContain(
      '你是助手，请简洁回答。',
    )
  })

  it('收起再展开不重复请求（按消息缓存）', async () => {
    await mountItem(assistantMsg(), true)
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()
    expect(traceCalls()).toBe(1)
    expect(panelDisplay()).toBe('')

    // 收起：面板隐藏但实例保留（缓存不丢）
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    expect(panelDisplay()).toBe('none')

    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()
    expect(panelDisplay()).toBe('')
    // 缓存生效：仍然只有第一次的那一次请求
    expect(traceCalls()).toBe(1)
  })

  it('404（生成时调试没打开 / 未记录）：展示「没有运行轨迹」文案', async () => {
    stub.on('GET', TRACE_URL, () =>
      jsonResponse(errorEnvelope(404, '运行轨迹不存在'), 404),
    )
    await mountItem(assistantMsg(), true)
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()

    expect(wrapper!.find('[data-testid="trace-not-found"]').text()).toBe(
      '这条消息没有运行轨迹：生成时调试模式没有打开',
    )
    expect(wrapper!.find('[data-testid="trace-summary"]').exists()).toBe(false)
  })

  it('请求失败：展示失败文案与重试，重试成功后正常渲染', async () => {
    stub.on('GET', TRACE_URL, () => jsonResponse(errorEnvelope(500, '服务暂时不可用'), 500))
    await mountItem(assistantMsg(), true)
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()

    expect(wrapper!.find('[data-testid="trace-error"]').text()).toContain('运行轨迹加载失败')

    stub.on('GET', TRACE_URL, () => envelope(traceDto()))
    const retry = wrapper!.find('[data-testid="trace-error"] button')
    await retry.trigger('click')
    await flushPromises()
    expect(wrapper!.find('[data-testid="trace-status-badge"]').text()).toBe('完成')
  })

  it('失败与停止的生成：徽标与失败原因对应展示', async () => {
    stub.on(
      'GET',
      TRACE_URL,
      () =>
        envelope(
          traceDto({
            totals: {
              rounds: 1,
              max_rounds: 8,
              input_tokens: 1200,
              output_tokens: 5,
              cost: null,
              duration_ms: 900,
              final_status: 'failed',
              error: '渠道请求超时',
            },
            rounds: [
              {
                round: 1,
                model: 'deepseek-chat',
                input_tokens: 1200,
                output_tokens: 5,
                cost: null,
                duration_ms: 900,
                finish_reason: 'error',
                tool_calls: [],
              },
            ],
          }),
        ),
    )
    await mountItem(assistantMsg({ status: 'failed', content: '', errorMessage: '渠道超时' }), true)
    await wrapper!.find('[data-testid="message-trace-toggle"]').trigger('click')
    await flushPromises()

    expect(wrapper!.find('[data-testid="trace-status-badge"]').text()).toBe('失败')
    expect(wrapper!.find('[data-testid="trace-totals-error"]').text()).toContain('渠道请求超时')
    expect(wrapper!.find('[data-testid="trace-finish-1"]').text()).toBe('出错')
  })
})
