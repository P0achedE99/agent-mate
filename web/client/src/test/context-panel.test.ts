import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'

/* 会话更新与智能体详情打桩：面板只做协议转换，不发真实请求 */
vi.mock('@/api/conversations', () => ({
  apiUpdateConversation: vi.fn(),
}))
vi.mock('@/api/agents', () => ({
  apiGetAgent: vi.fn(async () => ({ id: 'agent-1', variables: [] })),
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

import { apiUpdateConversation } from '@/api/conversations'
import { toast } from 'vue-sonner'
import ContextPanelBody from '@/components/layout/ContextPanelBody.vue'
import { useChatContextStore } from '@/stores/chat-context'
import { ApiError } from '@/api/client'

/** 上下文面板的会话级记忆开关（E 节）：文案与语义一致——开关亮 = 使用记忆 */

function conversation(memoryEnabled: boolean, summary?: { hasSummary: boolean; count: number }) {
  return {
    id: 'c-1',
    agentId: 'agent-1',
    agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null, themeColor: null },
    title: '会话-1',
    pinned: false,
    archived: false,
    folderId: null,
    variables: {},
    memoryEnabled,
    lastMessageAt: null,
    rollingSummaryState: summary
      ? { hasSummary: summary.hasSummary, summarizedMessageCount: summary.count }
      : { hasSummary: false, summarizedMessageCount: 0 },
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
  }
}

async function mountPanel(memoryEnabled: boolean, summary?: { hasSummary: boolean; count: number }) {
  const pinia = createPinia()
  setActivePinia(pinia)
  const chatContext = useChatContextStore()
  chatContext.setConversation(conversation(memoryEnabled, summary))
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const wrapper = mount(ContextPanelBody, { global: { plugins: [pinia, i18n] } })
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  setActivePinia(createPinia())
})

afterEach(() => {
  vi.clearAllMocks()
})

describe('上下文面板：会话级记忆开关（E 节）', () => {
  it('标签与说明表达「使用记忆」，开关 checked 与 memoryEnabled 同向', async () => {
    const wrapper = await mountPanel(true)
    const section = wrapper.find('[data-testid="panel-memory-toggle"]')
    expect(section.text()).toContain('在本对话中使用记忆')
    expect(section.text()).toContain('关闭后这个对话不会把你说过的话记下来')

    const sw = section.findComponent({ name: 'Switch' })
    expect(sw.props('modelValue')).toBe(true)
    // 可访问名落在 reka-ui 开关的内层按钮上
    expect(section.find('[role="switch"]').attributes('aria-label')).toBe('在本对话中使用记忆')
  })

  it('关闭开关：请求体 memoryEnabled=false，提示「不再使用记忆」', async () => {
    vi.mocked(apiUpdateConversation).mockImplementation(
      async (_id: string, patch: { memoryEnabled?: boolean }) =>
        conversation(patch?.memoryEnabled ?? true) as never,
    )
    const wrapper = await mountPanel(true)
    await wrapper
      .find('[data-testid="panel-memory-toggle"]')
      .findComponent({ name: 'Switch' })
      .vm.$emit('update:checked', false)
    await flushPromises()

    expect(apiUpdateConversation).toHaveBeenCalledWith('c-1', { memoryEnabled: false })
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith(
      '本对话将不再使用记忆，也不会记录新的内容',
    )
    const chatContext = useChatContextStore()
    expect(chatContext.conversation?.memoryEnabled).toBe(false)
  })

  it('开启开关：请求体 memoryEnabled=true，提示「开始使用记忆」', async () => {
    vi.mocked(apiUpdateConversation).mockImplementation(
      async (_id: string, patch: { memoryEnabled?: boolean }) =>
        conversation(patch?.memoryEnabled ?? true) as never,
    )
    const wrapper = await mountPanel(false)
    await wrapper
      .find('[data-testid="panel-memory-toggle"]')
      .findComponent({ name: 'Switch' })
      .vm.$emit('update:checked', true)
    await flushPromises()

    expect(apiUpdateConversation).toHaveBeenCalledWith('c-1', { memoryEnabled: true })
    expect(vi.mocked(toast.success)).toHaveBeenCalledWith('本对话已开始使用记忆')
  })

  it('更新失败：原样展示后端中文说明', async () => {
    vi.mocked(apiUpdateConversation).mockRejectedValue(
      new ApiError('会话不存在或已被删除', 404, '10102'),
    )
    const wrapper = await mountPanel(true)
    await wrapper
      .find('[data-testid="panel-memory-toggle"]')
      .findComponent({ name: 'Switch' })
      .vm.$emit('update:checked', false)
    await flushPromises()

    expect(vi.mocked(toast.error)).toHaveBeenCalledWith('会话不存在或已被删除')
  })
})

describe('上下文面板：滚动摘要状态（M1）', () => {
  it('有摘要：会话信息区显示「较早的 N 条消息已压缩为摘要」', async () => {
    const wrapper = await mountPanel(true, { hasSummary: true, count: 12 })
    const note = wrapper.find('[data-testid="panel-summary-note"]')
    expect(note.exists()).toBe(true)
    expect(note.text()).toBe('较早的 12 条消息已压缩为摘要')
  })

  it('无摘要不显示该行；hasSummary 为假时即使有计数也不显示', async () => {
    const noSummary = await mountPanel(true)
    expect(noSummary.find('[data-testid="panel-summary-note"]').exists()).toBe(false)

    const flaggedFalse = await mountPanel(true, { hasSummary: false, count: 5 })
    expect(flaggedFalse.find('[data-testid="panel-summary-note"]').exists()).toBe(false)
  })
})
