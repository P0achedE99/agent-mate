import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { createPinia } from 'pinia'
import zhCN from '@/locales/zh-CN'
import ToolConfirmCard from '@/components/chat/ToolConfirmCard.vue'
import MessageItem from '@/components/chat/MessageItem.vue'
import type { ChatMessage, ToolCallRecord } from '@/api/conversations'
import { CONFIRM_WINDOW_MS, createStreamDraft, markConfirmsStopped } from '@/lib/chat/stream-state'
import { errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import { resetAttachmentUrlCache } from '@/lib/chat/attachment-url'

/**
 * 敏感操作确认卡与过程卡显示（confirm.required）：
 * 确认接口的路径与请求体、409/404 与其它失败的展示口径、倒计时与参数折叠、
 * 旁观只读；过程卡对内置/自定义/运行时工具的显示名与失败样式；助手消息里
 * 生成图片的渲染。fetch 一律走桩，不连真实后端。
 */

vi.mock('@/api/files', () => ({
  apiCreateFileUrl: vi.fn(async () => 'http://localhost/signed/gen.png'),
}))

function makeI18n() {
  return createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
}

function confirmCall(overrides: Partial<ToolCallRecord> = {}): ToolCallRecord {
  return {
    callId: 'call-9',
    toolName: 'web_search',
    arguments: { query: '天气' },
    success: null,
    resultSummary: null,
    confirm: {
      status: 'pending',
      approved: null,
      requestedAt: Date.now(),
      error: null,
      readonly: false,
    },
    ...overrides,
  }
}

const wrappers: ReturnType<typeof mount>[] = []

function track<T extends ReturnType<typeof mount>>(wrapper: T): T {
  wrappers.push(wrapper)
  return wrapper
}

beforeEach(() => {
  document.body.innerHTML = ''
  resetAttachmentUrlCache()
  // 待确认卡挂载时会滚进视口；jsdom 未实现 scrollIntoView，统一用桩记录调用
  Element.prototype.scrollIntoView = vi.fn()
})

afterEach(() => {
  for (const w of wrappers.splice(0)) w.unmount()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe('确认卡：待确认展示', () => {
  it('内置工具显示中文名，带风险提示、5:00 倒计时与参数 JSON', () => {
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: { call: confirmCall(), conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
    const text = wrapper.text()
    expect(text).toContain('联网搜索')
    expect(text).toContain('该操作被标记为敏感，执行前需要你确认')
    expect(wrapper.find('[data-testid="confirm-countdown"]').text()).toBe('剩余 5:00')
    // 参数是文本插值（pre 内的 JSON），不是渲染的 HTML
    expect(wrapper.find('[data-testid="confirm-args"]').text()).toContain('"query"')
  })

  it('自定义 / MCP 工具显示原始工具名（MCP 重名带 mcp_ 前缀）', () => {
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: {
          call: confirmCall({ toolName: 'mcp_deploy_bot', arguments: {} }),
          conversationId: 'c-1',
        },
        global: { plugins: [makeI18n()] },
      }),
    )
    expect(wrapper.text()).toContain('mcp_deploy_bot')
    // 无参数时不渲染参数块
    expect(wrapper.find('[data-testid="confirm-args"]').exists()).toBe(false)
  })

  it('长参数默认折叠，点开可看全文', async () => {
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: {
          call: confirmCall({ arguments: { body: 'x'.repeat(400) } }),
          conversationId: 'c-1',
        },
        global: { plugins: [makeI18n()] },
      }),
    )
    const toggle = wrapper.find('[data-testid="confirm-args-toggle"]')
    expect(toggle.text()).toBe('查看参数')
    expect(wrapper.find('[data-testid="confirm-args"]').classes()).toContain('max-h-8')
    await toggle.trigger('click')
    expect(wrapper.find('[data-testid="confirm-args-toggle"]').text()).toBe('收起参数')
    expect(wrapper.find('[data-testid="confirm-args"]').classes()).toContain('max-h-40')
  })

  it('倒计时到点显示已超时并收起按钮', () => {
    const call = confirmCall()
    call.confirm!.requestedAt = Date.now() - CONFIRM_WINDOW_MS - 1000
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: { call, conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
    expect(wrapper.find('[data-testid="confirm-expired"]').text()).toBe('已超时')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)
  })

  it('旁观只读：提示可能在其他设备回答，不出现按钮', () => {
    const call = confirmCall()
    call.confirm!.readonly = true
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: { call, conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
    expect(wrapper.find('[data-testid="confirm-readonly-hint"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)
  })
})

describe('确认卡：允许 / 拒绝与错误口径（fetch 桩）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  async function mountCard() {
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: { call: confirmCall(), conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
    await flushPromises()
    return wrapper
  }

  it('允许一次：POST 确认接口，请求体 { approve: true }，成功后进入已允许', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    expect(stub.calls).toHaveLength(1)
    expect(stub.calls[0]!.method).toBe('POST')
    expect(stub.calls[0]!.url).toBe('/api/v1/conversations/c-1/tool-calls/call-9/confirm')
    expect(stub.calls[0]!.body).toEqual({ approve: true })
    expect(wrapper.find('[data-testid="confirm-allowed"]').text()).toBe('已允许，等待执行结果')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)
  })

  it('拒绝：请求体 { approve: false }，成功后进入已拒绝', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="confirm-reject"]').trigger('click')
    await flushPromises()

    expect(stub.calls[0]!.body).toEqual({ approve: false })
    expect(wrapper.find('[data-testid="confirm-rejected"]').text()).toBe('已拒绝，等待结果')
  })

  it.each([409, 404] as const)('HTTP %i：显示「该确认已失效」并收起按钮', async (status) => {
    const code = status === 409 ? 11520 : 11521
    const message = status === 409 ? '该确认已回答过，不能重复回答' : '该确认已失效'
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(code, message), status),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="confirm-invalid"]').text()).toBe('该确认已失效')
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)
  })

  it('其它错误：显示后端中文说明，按钮保留可重试，重试成功进入已允许', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用，请稍后再试'), 500),
    )
    const wrapper = await mountCard()
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="confirm-error"]').text()).toBe('服务暂时不可用，请稍后再试')
    // 可重试：按钮仍在，再点一次换成功响应
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()
    expect(stub.calls).toHaveLength(2)
    expect(wrapper.find('[data-testid="confirm-allowed"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="confirm-error"]').exists()).toBe(false)
  })
})

// ---- 回答结果回写确认态与停止生成的状态保持 ----

describe('确认卡：回答结果回写草稿确认态', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  async function mountCard(call: ToolCallRecord) {
    const wrapper = track(
      mount(ToolConfirmCard, {
        props: { call, conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
    await flushPromises()
    return wrapper
  }

  function draftWith(call: ToolCallRecord) {
    return { ...createStreamDraft(), toolCalls: [call] }
  }

  it('允许后确认态回写 answered+approved：markConfirmsStopped 不再把它翻成已停止', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const call = confirmCall()
    const wrapper = await mountCard(call)
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    // 回写进草稿里的确认态（同一对象引用）
    expect(call.confirm).toMatchObject({ status: 'answered', approved: true })

    // 模拟用户随后点停止生成：已回答的卡片保持「已允许」
    const stopped = markConfirmsStopped(draftWith(call))
    expect(stopped.toolCalls[0]?.confirm?.status).toBe('answered')
    await wrapper.setProps({ call: stopped.toolCalls[0]! })
    expect(wrapper.find('[data-testid="tool-confirm-card"]').attributes('data-confirm-status')).toBe(
      'allowed',
    )
    expect(wrapper.find('[data-testid="confirm-stopped"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="confirm-allowed"]').exists()).toBe(true)
  })

  it('拒绝后确认态回写 answered+approved=false，停止生成后仍是已拒绝', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () => new Response(null, { status: 204 }))
    const call = confirmCall()
    const wrapper = await mountCard(call)
    await wrapper.find('[data-testid="confirm-reject"]').trigger('click')
    await flushPromises()

    expect(call.confirm).toMatchObject({ status: 'answered', approved: false })
    const stopped = markConfirmsStopped(draftWith(call))
    expect(stopped.toolCalls[0]?.confirm?.status).toBe('answered')
    await wrapper.setProps({ call: stopped.toolCalls[0]! })
    expect(wrapper.find('[data-testid="confirm-rejected"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="confirm-stopped"]').exists()).toBe(false)
  })

  it('可重试失败把错误说明回写确认态，状态仍 pending 可重答', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(50000, '服务暂时不可用，请稍后再试'), 500),
    )
    const call = confirmCall()
    const wrapper = await mountCard(call)
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    expect(call.confirm).toMatchObject({
      status: 'pending',
      approved: null,
      error: '服务暂时不可用，请稍后再试',
    })
    expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(true)
  })

  it('409/404 失效也回写确认态，markConfirmsStopped 不动已失效记录', async () => {
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', () =>
      jsonResponse(errorEnvelope(11521, '该确认已失效'), 404),
    )
    const call = confirmCall()
    const wrapper = await mountCard(call)
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()

    expect(call.confirm?.status).toBe('invalid')
    expect(markConfirmsStopped(draftWith(call)).toolCalls[0]?.confirm?.status).toBe('invalid')
    expect(wrapper.find('[data-testid="confirm-invalid"]').exists()).toBe(true)
  })

  it('连点防重复：请求在途时按钮禁用，只发出一次请求', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    stub.on('POST', '/conversations/c-1/tool-calls/call-9/confirm', async () => {
      await gate
      return new Response(null, { status: 204 })
    })
    const call = confirmCall()
    const wrapper = await mountCard(call)

    // 第一击发出请求并在途挂起；第二击落在已禁用的允许按钮上：
    // @vue/test-utils 对 disabled 按钮不派发 click（与浏览器同款行为），
    // 拒绝按钮此刻也被禁用，防重复的最终断言是请求只发出一次
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="confirm-approve"]').trigger('click')
    expect(stub.calls).toHaveLength(1)
    expect(wrapper.find('[data-testid="confirm-approve"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="confirm-reject"]').attributes('disabled')).toBeDefined()

    release()
    await flushPromises()
    expect(stub.calls).toHaveLength(1)
    expect(wrapper.find('[data-testid="confirm-allowed"]').exists()).toBe(true)
  })
})

// ---- 倒计时（fake timers）：超时收起、定时器清理、回前台即时刷新 ----

describe('确认卡：倒计时与 visibilitychange', () => {
  function mountCard(call: ToolCallRecord) {
    return track(
      mount(ToolConfirmCard, {
        props: { call, conversationId: 'c-1' },
        global: { plugins: [makeI18n()] },
      }),
    )
  }

  it('定时器推进到超时后收起按钮；卸载清理定时器', async () => {
    vi.useFakeTimers()
    // 间谍要包在 fake timers 之上，才能记录到组件拿到的定时器句柄
    const setIntervalSpy = vi.spyOn(globalThis, 'setInterval')
    const clearIntervalSpy = vi.spyOn(globalThis, 'clearInterval')
    try {
      const wrapper = mountCard(confirmCall())
      expect(wrapper.find('[data-testid="confirm-countdown"]').text()).toBe('剩余 5:00')

      vi.advanceTimersByTime(CONFIRM_WINDOW_MS + 1000)
      await nextTick()
      expect(wrapper.find('[data-testid="confirm-expired"]').text()).toBe('已超时')
      expect(wrapper.find('[data-testid="confirm-approve"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="confirm-reject"]').exists()).toBe(false)

      const timer = setIntervalSpy.mock.results[0]!.value
      wrapper.unmount()
      expect(clearIntervalSpy).toHaveBeenCalledWith(timer)
    } finally {
      vi.useRealTimers()
    }
  })

  it('回到前台立即刷新剩余时间（后台定时器被节流也不多显示）', async () => {
    vi.useFakeTimers()
    try {
      const wrapper = mountCard(confirmCall())
      expect(wrapper.find('[data-testid="confirm-countdown"]').text()).toBe('剩余 5:00')

      // 模拟后台节流：系统时间前进了 45 秒，但 1 秒定时器一直没跑
      vi.setSystemTime(Date.now() + 45_000)
      expect(wrapper.find('[data-testid="confirm-countdown"]').text()).toBe('剩余 5:00')

      // 回到前台：visibilitychange 立即刷新，不需要等下一次定时器
      vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
      document.dispatchEvent(new Event('visibilitychange'))
      await nextTick()
      expect(wrapper.find('[data-testid="confirm-countdown"]').text()).toBe('剩余 4:15')
    } finally {
      vi.useRealTimers()
    }
  })

  it('卸载时移除 visibilitychange 监听', () => {
    const addSpy = vi.spyOn(document, 'addEventListener')
    const removeSpy = vi.spyOn(document, 'removeEventListener')
    const wrapper = mountCard(confirmCall())

    const registration = addSpy.mock.calls.find(([type]) => type === 'visibilitychange')
    expect(registration).toBeDefined()
    const handler = registration![1]
    wrapper.unmount()
    expect(removeSpy).toHaveBeenCalledWith('visibilitychange', handler)
  })

  it('待确认卡挂载时滚进视口（block: nearest）；只读旁观卡不滚', () => {
    const scrollSpy = Element.prototype.scrollIntoView as unknown as ReturnType<typeof vi.fn>
    mountCard(confirmCall())
    expect(scrollSpy).toHaveBeenCalledWith({ block: 'nearest' })

    scrollSpy.mockClear()
    const readonlyCall = confirmCall()
    readonlyCall.confirm!.readonly = true
    mountCard(readonlyCall)
    expect(scrollSpy).not.toHaveBeenCalled()
  })
})

// ---- 过程卡显示与助手消息图片（MessageItem） ----

function assistantMessage(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id: 'a-1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'assistant',
    content: '这是结果',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: 'deepseek-chat',
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

describe('过程卡显示与助手消息图片（MessageItem）', () => {
  function mountItem(message: ChatMessage) {
    return track(
      mount(MessageItem, {
        props: { message, streaming: false, conversationGenerating: false, branch: null },
        global: { plugins: [createPinia(), makeI18n()] },
      }),
    )
  }

  it('待确认调用只在确认卡展示，普通过程行不再重复；自定义工具显示原名', async () => {
    const message = assistantMessage({
      toolCalls: [
        confirmCall({
          callId: 'c-1',
          toolName: 'read_attachment',
          arguments: { file_id: 'f-9' },
        }),
        confirmCall({
          callId: 'c-2',
          toolName: 'deploy_bot',
          arguments: {},
          success: true,
          resultSummary: '部署完成',
          confirm: undefined,
        }),
      ],
    })
    const wrapper = mountItem(message)
    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="tool-confirm-card"]').text()).toContain('读取附件')
    // 过程行只包含已出结果的调用；摘要默认折叠，展开后可见
    const trail = wrapper.find('[data-testid="tool-trail"]')
    expect(trail.exists()).toBe(true)
    expect(trail.text()).toContain('deploy_bot')
    expect(trail.text()).not.toContain('读取附件')
    await trail.find('button').trigger('click')
    expect(trail.text()).toContain('部署完成')
  })

  it('tool.result 后确认态清除：卡片收起，过程行显示拒绝摘要原文', async () => {
    const message = assistantMessage({
      toolCalls: [
        confirmCall({
          toolName: 'read_attachment',
          success: false,
          resultSummary: '用户拒绝了本次操作',
          confirm: undefined,
        }),
      ],
    })
    const wrapper = mountItem(message)
    expect(wrapper.find('[data-testid="tool-confirm-card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('读取附件')
    // 拒绝/超时摘要在过程行展开后原样显示
    await wrapper.find('[data-testid="tool-trail"] button').trigger('click')
    expect(wrapper.text()).toContain('用户拒绝了本次操作')
  })

  it('generate_image 显示「生成图片」；失败结果用失败样式', () => {
    const message = assistantMessage({
      toolCalls: [
        confirmCall({
          toolName: 'generate_image',
          arguments: { prompt: '猫' },
          success: true,
          resultSummary: '已生成 1 张图片',
          confirm: undefined,
        }),
        confirmCall({
          callId: 'call-bad',
          toolName: 'web_search',
          success: false,
          resultSummary: '搜索超时',
          confirm: undefined,
        }),
      ],
    })
    const wrapper = mountItem(message)
    expect(wrapper.text()).toContain('生成图片')
    const dangerIcons = wrapper
      .find('[data-testid="tool-trail"]')
      .findAll('.text-danger')
    expect(dangerIcons.length).toBeGreaterThan(0)
  })

  it('助手消息 attachments 里的图片用 AttachmentGrid 渲染（点击可预览）', async () => {
    const message = assistantMessage({
      attachments: [
        {
          fileId: 'img-1',
          fileName: 'gen.png',
          mimeType: 'image/png',
          sizeBytes: null,
          textStatus: null,
          pageCount: null,
          charCount: null,
          expiresAt: null,
          expired: false,
        },
      ],
    })
    const wrapper = mountItem(message)
    await flushPromises()
    const thumb = wrapper.find('button[aria-label="查看图片 gen.png"]')
    expect(thumb.exists()).toBe(true)
    expect(wrapper.find('img[alt="gen.png"]').exists()).toBe(true)
    // 点击打开大图预览（复用 AttachmentGrid，不改它）
    await thumb.trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull()
  })
})
