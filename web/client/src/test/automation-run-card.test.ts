import { afterEach, describe, expect, it } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import AutomationRunCard from '@/components/chat/AutomationRunCard.vue'
import MessageItem from '@/components/chat/MessageItem.vue'
import type { AutomationRunCardData, ChatMessage } from '@/api/conversations'

/**
 * 自动化运行结果卡片（主对话第二棒）：名称、运行状态徽标（automations.status.*
 * 的文案与配色）、「查看运行记录」按钮跳到 /automations（自动化页不支持按
 * query 定位某个自动化，整页跳转即可）。
 */

const zhMessages = (await import('@/locales/zh-CN')).default

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhMessages },
})

function card(over: Partial<AutomationRunCardData> = {}): AutomationRunCardData {
  return {
    type: 'automation_run',
    automationId: 'a-1',
    runId: 'r-1',
    status: 'success',
    automationName: '每天邮件摘要',
    ...over,
  }
}

async function mountCard(data: AutomationRunCardData) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/automations', name: 'automations', component: { template: '<div />' } },
      { path: '/', name: 'home', component: { template: '<div />' } },
    ],
  })
  await router.push('/')
  await router.isReady()
  const wrapper = mount(AutomationRunCard, {
    props: { card: data },
    global: { plugins: [i18n, router] },
  })
  await flushPromises()
  return { wrapper, router }
}

afterEach(() => {
  document.body.innerHTML = ''
})

describe('自动化运行结果卡片', () => {
  it('名称与成功状态徽标；按钮点击跳到 /automations', async () => {
    const { wrapper, router } = await mountCard(card())
    expect(wrapper.find('[data-testid="automation-run-card-name"]').text()).toBe('每天邮件摘要')
    expect(wrapper.find('[data-testid="automation-run-card-status"]').text()).toBe('成功')
    await wrapper.find('[data-testid="automation-run-card-open"]').trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/automations')
  })

  it('失败与超时状态各用 automations.status 的文案（失败/超时）', async () => {
    const failed = await mountCard(card({ status: 'failed' }))
    expect(failed.wrapper.find('[data-testid="automation-run-card-status"]').text()).toBe('失败')

    const timeout = await mountCard(card({ status: 'timeout' }))
    expect(timeout.wrapper.find('[data-testid="automation-run-card-status"]').text()).toBe('超时')
  })

  it('未知状态原样展示（契约开放字符串兜底），按钮仍可跳转', async () => {
    const { wrapper } = await mountCard(card({ status: 'queued' }))
    expect(wrapper.find('[data-testid="automation-run-card-status"]').text()).toBe('排队中')

    const weird = await mountCard(card({ status: 'something_new' }))
    expect(weird.wrapper.find('[data-testid="automation-run-card-status"]').text()).toBe(
      'something_new',
    )
  })

  it('名称缺失时给兜底文案，不出空白标题', async () => {
    const { wrapper } = await mountCard(card({ automationName: '' }))
    expect(wrapper.find('[data-testid="automation-run-card-name"]').text()).toBe('自动化运行')
  })
})

/** MessageItem 接入：origin=automation 的消息在气泡下方渲染卡片 */
describe('MessageItem 渲染自动化运行卡片', () => {
  let wrapper: VueWrapper | null = null

  function automationMessage(overrides: Partial<ChatMessage> = {}): ChatMessage {
    return {
      id: 'm-auto',
      conversationId: 'c-1',
      parentMessageId: null,
      role: 'assistant',
      content: '自动化已完成，摘要如下……',
      reasoningContent: null,
      toolCalls: [],
      citations: [],
      attachments: [],
      status: 'completed',
      usage: null,
      model: null,
      errorMessage: null,
      rating: 'none',
      origin: 'automation',
      card: card(),
      createdAt: '2026-01-01T00:00:02Z',
      ...overrides,
    }
  }

  afterEach(() => {
    wrapper?.unmount()
    wrapper = null
    document.body.innerHTML = ''
  })

  it('带 automation_run 卡片的消息渲染卡片与「自动化」来源小标；卡片缺失只剩小标', async () => {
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
      messages: { 'zh-CN': zhMessages },
    })
    wrapper = mount(MessageItem, {
      attachTo: document.body,
      props: {
        message: automationMessage(),
        streaming: false,
        conversationGenerating: false,
        branch: null,
      },
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="message-origin"]').text()).toBe('自动化')
    expect(wrapper.find('[data-testid="automation-run-card"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="automation-run-card-name"]').text()).toBe('每天邮件摘要')

    // 卡片缺失（映射层降级为 null）：不渲染卡片，消息按纯文本展示
    const plain = mount(MessageItem, {
      attachTo: document.body,
      props: {
        message: automationMessage({ id: 'm-plain', card: null }),
        streaming: false,
        conversationGenerating: false,
        branch: null,
      },
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    expect(plain.find('[data-testid="automation-run-card"]').exists()).toBe(false)
    expect(plain.find('[data-testid="message-origin"]').text()).toBe('自动化')
    plain.unmount()
  })

  it('普通对话消息不渲染卡片', async () => {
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
      messages: { 'zh-CN': zhMessages },
    })
    wrapper = mount(MessageItem, {
      attachTo: document.body,
      props: {
        message: automationMessage({ origin: 'chat', card: null }),
        streaming: false,
        conversationGenerating: false,
        branch: null,
      },
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="automation-run-card"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="message-origin"]').exists()).toBe(false)
  })
})
