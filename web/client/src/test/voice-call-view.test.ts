import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, getActivePinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'
import type { ChatMessage } from '@/api/conversations'
import type { ChatStreamEvent } from '@/api/chat-stream'
import type { SyncStreamEvent } from '@/api/sync'

/**
 * 语音通话（G5 / W7）的视图接线与界面用例：
 * - 入口按钮（生成中禁用、权限被拒禁用、开流往返窗口禁用）；
 * - 完整一轮：聆听（推帧）→ 说完 → 识别 → 走对话页现有发送 → 思考 → 播报
 *   （字幕）→ 播完回聆听；
 * - 点击屏幕打断（停止生成 + 停止朗读 + 回聆听）；无在途流时的打断不得
 *   毒化下一次发送（下一句说话 / 结束通话后打字都照常应答）；
 * - 识别失败重试与连续失败自动结束；朗读失败先于生成收尾时收尾仍记账、
 *   重试播完后回聆听；
 * - 通话发送失败不回填旧消息；默认焦点在弹层根元素（空格 / 回车不打断
 *   不结束）、pagehide 结束通话、devicechange 重枚举与拔设备复位、
 *   通话结束后他机回答补接入；
 * - Esc 只关通话界面；切换会话自动结束；
 * - setSinkId 不可用时隐藏输出设备入口（jsdom 默认环境即不可用）。
 *
 * 语音接口不真实调用（按量计费）：识别、发送流、朗读管理、麦克风全部打桩。
 */

const h = vi.hoisted(() => {
  /** 共享假麦克风：视图经 createMicrophoneDevice 拿到它，测试直接推帧 */
  const device = {
    onChunk: null as ((chunk: { samples: Float32Array; sampleRate: number }) => void) | null,
    started: 0,
    stopped: 0,
    async start(onChunk: (chunk: { samples: Float32Array; sampleRate: number }) => void) {
      this.onChunk = onChunk
      this.started += 1
    },
    async stop() {
      this.onChunk = null
      this.stopped += 1
    },
    emitFrames(level: number, count: number) {
      for (let i = 0; i < count; i += 1) {
        const samples = new Float32Array(800) // 16 kHz × 50 ms
        if (level > 0) samples.fill(level)
        this.onChunk?.({ samples, sampleRate: 16000 })
      }
    },
  }
  class MicDeviceError extends Error {
    constructor(readonly reason: string) {
      super(`mic device error: ${reason}`)
      this.name = 'MicDeviceError'
    }
    get permissionDenied() {
      return this.reason === 'denied'
    }
  }
  return { device, MicDeviceError }
})

vi.mock('@/lib/audio', () => ({
  MicDeviceError: h.MicDeviceError,
  VoiceRecorder: class {
    constructor(public options: Record<string, unknown>) {}
  },
  createMicrophoneDevice: () => h.device,
}))

vi.mock('@/lib/audio/speech-playback', async () => {
  const { reactive } = await import('vue')
  const state = reactive({
    messageId: null as string | null,
    kind: null as 'message' | 'stream' | null,
    status: 'idle' as 'idle' | 'speaking' | 'paused' | 'error',
    segmentIndex: 0,
    error: null as unknown,
    retryable: false,
  })
  return {
    state,
    unlockSpeechAudio: vi.fn(),
    speakMessage: vi.fn(),
    startStreamFollow: vi.fn(),
    feedStream: vi.fn(),
    endStreamFollow: vi.fn(),
    pauseSpeech: vi.fn(),
    resumeSpeech: vi.fn(),
    retrySpeech: vi.fn(),
    // 与真实 stopAll 行为一致：停掉时清空 reactive 状态（空壳假体会让「失败态」
    // 在通话停掉失败会话后仍然成立，重试一进入播报态就被误判为再次失败）
    stopAll: vi.fn(() => {
      state.messageId = null
      state.kind = null
      state.status = 'idle'
      state.segmentIndex = 0
      state.error = null
      state.retryable = false
    }),
    useSpeechPlaybackState: () => state,
    configureSpeechPlayback: vi.fn(),
    resetSpeechPlaybackForTest: vi.fn(),
  }
})

vi.mock('@/api/voice', () => ({
  apiTranscribe: vi.fn(async () => ({ text: '帮我看天气', language: null, durationMs: 1200 })),
  apiListVoices: vi.fn(async () => []),
}))

vi.mock('@/api/conversations', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  apiGetConversation: vi.fn(),
  apiListMessages: vi.fn(),
  apiStopGeneration: vi.fn(),
  apiDeleteMessage: vi.fn(),
  apiRateMessage: vi.fn(),
  apiUpdateConversation: vi.fn(),
}))
vi.mock('@/api/agents', () => ({ apiListAgents: vi.fn(), apiGetAgent: vi.fn(), apiGenerateAgentAvatar: vi.fn() }))
vi.mock('@/api/chat-stream', () => ({ openChatStream: vi.fn(), openMessageJoinStream: vi.fn() }))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import {
  configureSpeechPlayback,
  endStreamFollow,
  feedStream,
  startStreamFollow,
  useSpeechPlaybackState,
} from '@/lib/audio/speech-playback'
import { apiGetConversation, apiListMessages, apiStopGeneration } from '@/api/conversations'
import { apiListAgents } from '@/api/agents'
import { apiTranscribe } from '@/api/voice'
import { openChatStream, openMessageJoinStream } from '@/api/chat-stream'
import { toast } from 'vue-sonner'
import { useSyncStore } from '@/stores/sync'
import { useAuthStore } from '@/stores/auth'
import ConversationView from '@/views/ConversationView.vue'

const CONV = {
  id: 'c-1',
  agentId: 'agent-1',
  agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null },
  title: '测试会话',
  pinned: false,
  archived: false,
  folderId: null,
  variables: {},
  memoryEnabled: true,
  lastMessageAt: null,
  rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
}

function userMsg(): ChatMessage {
  return {
    id: 'u1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user',
    content: '你好',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none',
    createdAt: '2026-01-01T00:00:01Z',
  }
}

function assistantMsg(): ChatMessage {
  return {
    id: 'a1',
    conversationId: 'c-1',
    parentMessageId: 'u1',
    role: 'assistant',
    content: '你好呀',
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
  }
}

function streamEvent(
  event: string,
  data: unknown,
  id?: string,
): [ChatStreamEvent, { event: string; data: string; id?: string }] {
  return [
    { event, data } as ChatStreamEvent,
    { event, data: JSON.stringify(data ?? ''), ...(id ? { id } : {}) },
  ]
}

async function mountView() {
  vi.mocked(apiGetConversation).mockResolvedValue(CONV as never)
  vi.mocked(apiListMessages).mockResolvedValue({
    list: [userMsg(), assistantMsg()],
    hasMore: false,
  } as never)
  vi.mocked(apiListAgents).mockResolvedValue({
    list: [],
    total: 0,
    page: 1,
    pageSize: 100,
  } as never)

  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/', name: 'home', component: { template: '<div />' } },
      { path: '/c/:id', name: 'conversation', component: ConversationView },
    ],
  })
  await router.push('/c/c-1')
  await router.isReady()

  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })

  const wrapper = mount(ConversationView, {
    global: { plugins: [createPinia(), i18n, router] },
    attachTo: document.body,
  })
  const deadline = Date.now() + 3000
  while (!wrapper.text().includes('你好呀') && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 25))
  }
  await flushPromises()
  return { wrapper, router }
}

/** 弹层经 Teleport 挂到 body：直接按 DOM 查询与点击 */
function q(selector: string): HTMLElement | null {
  return document.body.querySelector(selector)
}

async function click(selector: string): Promise<void> {
  q(selector)?.click()
  await flushPromises()
}

async function waitUntil(condition: () => boolean, timeout = 3000): Promise<void> {
  const deadline = Date.now() + timeout
  while (!condition() && Date.now() < deadline) {
    await new Promise((resolve) => setTimeout(resolve, 10))
    await flushPromises()
  }
  if (!condition()) {
    // 超时必须显式失败：静默返回会让后续断言在错误现场上空转
    throw new Error('waitUntil 超时：条件在时限内未成立')
  }
}

/** 打开通话并等到聆听态（麦克风已打开） */
async function openCall(): Promise<void> {
  await click('[data-testid="voice-call-button"]')
  expect(q('[data-testid="voice-call-overlay"]')).not.toBeNull()
  await waitUntil(() => h.device.onChunk !== null)
}

/** 说一句话（有效说话 0.5s + 静音窗 0.8s）并等到送出。电平交替：恒定电平的
 * 达标帧会被「严格平坦」判定当成恒定噪声丢弃（真实说话的达标帧天然有起伏） */
async function speakUtterance(): Promise<void> {
  for (let i = 0; i < 10; i += 1) {
    h.device.emitFrames(i % 2 === 0 ? 0.5 : 0.25, 1)
  }
  h.device.emitFrames(0, 16)
  await waitUntil(() => vi.mocked(apiTranscribe).mock.calls.length > 0)
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 30))
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  document.body.innerHTML = ''
  h.device.onChunk = null
  h.device.started = 0
  h.device.stopped = 0
  vi.clearAllMocks()
  vi.mocked(apiStopGeneration).mockResolvedValue(undefined as never)
})

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('通话入口', () => {
  it('输入栏旁有「通话」按钮，点击打开全屏弹层（role=dialog）并进入聆听态', async () => {
    const { wrapper } = await mountView()
    const entry = wrapper.find('[data-testid="voice-call-button"]')
    expect(entry.exists()).toBe(true)
    await entry.trigger('click')
    await flushPromises()
    const overlay = q('[data-testid="voice-call-overlay"]')
    expect(overlay).not.toBeNull()
    expect(overlay?.getAttribute('role')).toBe('dialog')
    await waitUntil(() => h.device.onChunk !== null)
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    // 进通话强制开启朗读跟随：configureSpeechPlayback 收到恒真的开关
    const forced = vi
      .mocked(configureSpeechPlayback)
      .mock.calls.map((call) => call[0])
      .find((overrides) => typeof overrides?.autoReadEnabled === 'function')
    expect(forced).toBeDefined()
    expect(forced!.autoReadEnabled!()).toBe(true)
    wrapper.unmount()
  })

  it('生成中入口禁用', async () => {
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      // 先等到 message.start（锁定生成中）再挂住：generating 才会变 true
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '2'),
      )
    })
    const { wrapper } = await mountView()
    await wrapper.find('textarea').setValue('占住生成')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    const entry = wrapper.find('[data-testid="voice-call-button"]')
    expect(entry.attributes('disabled')).toBeDefined()
    release()
    await flushPromises()
    wrapper.unmount()
  })

  it('开流往返窗口（已提交、message.start 未到）内入口也禁用', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    // 挂住开流且不投递 message.start：此刻 generating 仍为 false（往返窗口）
    vi.mocked(openChatStream).mockImplementationOnce(async () => {
      await gate
    })
    const { wrapper } = await mountView()
    await wrapper.find('textarea').setValue('占住开流')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await flushPromises()
    // 修复前入口只看 generating，窗口内可点进通话
    expect(wrapper.find('[data-testid="voice-call-button"]').attributes('disabled')).toBeDefined()
    release()
    await flushPromises()
    // 流结束后入口恢复可用
    expect(wrapper.find('[data-testid="voice-call-button"]').attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  it('麦克风权限被拒：入口禁用并说明', async () => {
    ;(navigator as unknown as { permissions: unknown }).permissions = {
      query: async () => ({ state: 'denied', onchange: null }),
    }
    const { wrapper } = await mountView()
    await flushPromises()
    const entry = wrapper.find('[data-testid="voice-call-button"]')
    expect(entry.attributes('disabled')).toBeDefined()
    expect(entry.attributes('title')).toContain('麦克风权限被拒绝')
    delete (navigator as unknown as { permissions?: unknown }).permissions
    wrapper.unmount()
  })
})

describe('通话一轮', () => {
  it('说完 → 识别 → 走现有发送 → 思考 → 播报字幕 → 播完回聆听', async () => {
    const playback = useSpeechPlaybackState()
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      // 模拟真实朗读会话的状态推进：start 记下消息、首段开播
      playback.messageId = 'a-new'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '今天晴，26 度。' }, '2'))
      playback.status = 'speaking'
      // 挂住流：让播报态可观察
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '3'),
      )
      playback.status = 'idle'
      playback.messageId = null
      playback.kind = null
    })
    const { wrapper } = await mountView()
    await openCall()
    await speakUtterance()
    // 用户句走对话页现有的发送管线（openChatStream 的 body.content）
    expect(vi.mocked(openChatStream)).toHaveBeenCalled()
    const call = vi.mocked(openChatStream).mock.calls[0][0]
    expect(call.body?.content).toBe('帮我看天气')
    // message.start 到达即启动朗读跟随；增量照常喂给朗读队列
    expect(vi.mocked(startStreamFollow)).toHaveBeenCalledWith('a-new')
    expect(vi.mocked(feedStream)).toHaveBeenCalledWith('a-new', expect.stringContaining('今天晴'))
    // 播报态字幕
    await waitUntil(
      () =>
        q('[data-testid="voice-call-caption-user"]')?.textContent?.includes('帮我看天气') === true,
    )
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('正在播报')
    expect(q('[data-testid="voice-call-caption-assistant"]')?.textContent).toContain('今天晴')
    // 生成收尾 + 朗读播完：回到聆听并重新开始录音
    release()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    expect(vi.mocked(endStreamFollow)).toHaveBeenCalledWith(
      'a-new',
      expect.stringContaining('今天晴'),
    )
    expect(h.device.started).toBe(2)
    wrapper.unmount()
  })

  it('点击屏幕打断：停止生成 + 停止朗读 + 回到聆听', async () => {
    const playback = useSpeechPlaybackState()
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      playback.messageId = 'a-new'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '慢慢说' }, '2'))
      playback.status = 'speaking'
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '3'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    await speakUtterance()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    // 基线：打断前 stopAll 已被 message.start 调过一次（先停旧朗读再跟随）
    const { stopAll } = await import('@/lib/audio/speech-playback')
    const stopGenBefore = vi.mocked(apiStopGeneration).mock.calls.length
    const stopAllBefore = vi.mocked(stopAll).mock.calls.length
    // 点击字幕区（弹层主体任意处）
    q('[data-testid="voice-call-captions"]')?.click()
    await flushPromises()
    // 打断必须真正触发停止：比较点击前后的调用次数（原恒真断言的修复，P2-10）。
    // stopAll 多一次来自 stop() 内部的「停止生成同时停止朗读」
    expect(vi.mocked(apiStopGeneration).mock.calls.length).toBe(stopGenBefore + 1)
    expect(vi.mocked(stopAll).mock.calls.length).toBe(stopAllBefore + 2)
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    // 旧流以 cancelled 收尾：会话保持在聆听，不重复重启麦克风
    const started = h.device.started
    release()
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    expect(h.device.started).toBe(started)
    wrapper.unmount()
  })

  it('识别失败给出提示，可重试；连续三次自动结束通话', async () => {
    vi.mocked(apiTranscribe).mockRejectedValue(new Error('识别服务限流'))
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => q('[data-testid="voice-call-failure"]') !== null)
    expect(q('[data-testid="voice-call-failure"]')?.textContent).toContain('识别')
    // 重试复用原录音再次识别（原用例这里靠 waitUntil 静默超时通过，P2-10 修复后改为
    // 断言真实调用次数）；「识别中」的按钮隐藏窗口只有一个微任务，不作为观察点
    await click('[data-testid="voice-call-retry"]')
    await waitUntil(() => vi.mocked(apiTranscribe).mock.calls.length >= 2)
    await waitUntil(() => q('[data-testid="voice-call-retry"]') !== null)
    await click('[data-testid="voice-call-retry"]')
    await waitUntil(() => vi.mocked(apiTranscribe).mock.calls.length >= 3)
    // 连续三次失败：弹层关闭 + 错误提示
    await waitUntil(() => q('[data-testid="voice-call-overlay"]') === null)
    expect(vi.mocked(toast.error)).toHaveBeenCalled()
    expect(h.device.stopped).toBeGreaterThan(0)
    wrapper.unmount()
  })

  it('Esc 只关闭通话界面，麦克风释放，朗读偏好还原', async () => {
    const { wrapper } = await mountView()
    await openCall()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    expect(h.device.stopped).toBeGreaterThan(0)
    // 结束通话还原用户的朗读偏好开关。带开关的调用恰两次：进通话强制
    // 一次、结束还原一次（弹层卸载时的 engineFactory 调用不含开关）
    const autoReadCalls = vi
      .mocked(configureSpeechPlayback)
      .mock.calls.map((call) => call[0])
      .filter((overrides) => typeof overrides?.autoReadEnabled === 'function')
    expect(autoReadCalls.length).toBe(2)
    expect(autoReadCalls[0]?.autoReadEnabled).not.toBe(autoReadCalls[1]?.autoReadEnabled)
    expect(autoReadCalls[0]?.autoReadEnabled?.()).toBe(true)
    wrapper.unmount()
  })

  it('全屏弹层有焦点管理：打开聚焦弹层根元素、Tab 圈定、关闭还给入口', async () => {
    const { wrapper } = await mountView()
    await click('[data-testid="voice-call-button"]')
    await waitUntil(() => q('[data-testid="voice-call-mute"]') !== null)
    // 打开即聚焦弹层根元素。不能是结束按钮：提示让用户按空格 / 回车打断，
    // 焦点在结束按钮上时这两个键会把它按下直接结束通话
    expect(document.activeElement?.getAttribute('data-testid')).toBe('voice-call-overlay')
    // Tab 从根元素进到第一个可聚焦元素；再 Tab 从最后一个（mute → end）循环回第一个
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true }))
    expect(document.activeElement?.getAttribute('data-testid')).toBe('voice-call-mute')
    // Esc 关闭后焦点回到输入栏旁的通话入口按钮
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    expect(document.activeElement?.getAttribute('data-testid')).toBe('voice-call-button')
    wrapper.unmount()
  })

  it('切换会话自动结束通话', async () => {
    const { wrapper, router } = await mountView()
    await openCall()
    const stopped = h.device.stopped
    await router.push('/c/c-2')
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    expect(h.device.stopped).toBeGreaterThan(stopped)
    wrapper.unmount()
  })
})

describe('审查修复回归（视图接线）', () => {
  it('思考早期（message.start 前）打断：到达后不启动跟随并中止该流', async () => {
    let releaseStart!: () => void
    const startGate = new Promise<void>((resolve) => (releaseStart = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      await startGate
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '2'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('思考中') === true,
    )

    // message.start 未到（generating 仍为 false）：点击打断只记下意图
    q('[data-testid="voice-call-overlay"]')?.click()
    await flushPromises()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    expect(vi.mocked(startStreamFollow)).not.toHaveBeenCalled()
    expect(vi.mocked(apiStopGeneration)).not.toHaveBeenCalled()
    const started = h.device.started

    // start 随后到达：不补启动跟随，改走「通知服务端收尾 + 中止本地流」
    releaseStart()
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(vi.mocked(startStreamFollow)).not.toHaveBeenCalled()
    expect(vi.mocked(apiStopGeneration)).toHaveBeenCalledTimes(1)
    // 会话保持聆听，麦克风不因这次收尾再重启
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    expect(h.device.started).toBe(started)
    wrapper.unmount()
  })

  it('往返窗口内打断：旧流晚到的 start 被中止，重试后的新流正常', async () => {
    vi.mocked(apiTranscribe)
      .mockImplementationOnce(async () => ({ text: '第一句', language: null, durationMs: 1200 }))
      .mockImplementationOnce(async () => ({ text: '第二句', language: null, durationMs: 1200 }))
    let releaseFirst!: () => void
    const firstGate = new Promise<void>((resolve) => (releaseFirst = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      // 第一轮流挂住：message.start 一直没到（开流往返窗口，generating 为 false）
      await firstGate
      options.onEvent(...streamEvent('message.start', { message_id: 'a-old', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.delta', { delta: '被打断的回答' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-old', finish_reason: 'cancelled' }, '3'),
      )
    })
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-2', model: 'm' }, '4'))
      options.onEvent(...streamEvent('message.delta', { delta: '第二句回答' }, '5'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-2', finish_reason: 'stop' }, '6'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    // 说第一句：发送进入开流往返窗口
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('思考中') === true,
    )
    // 窗口内点屏幕打断：只记打断意图（与在途流控制器绑定），不发停止请求
    q('[data-testid="voice-call-overlay"]')?.click()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    const stopCallsBefore = vi.mocked(apiStopGeneration).mock.calls.length
    // 说第二句：旧流仍在途，发送被拒绝（会话给出可重试的失败，不计失败）
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => q('[data-testid="voice-call-failure"]') !== null)
    // 旧流的 start 晚到：命中打断意图，中止该流并通知服务端收尾；回答不渲染
    releaseFirst()
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(vi.mocked(apiStopGeneration)).toHaveBeenCalledTimes(stopCallsBefore + 1)
    expect(vi.mocked(startStreamFollow)).not.toHaveBeenCalledWith('a-old')
    expect(wrapper.text()).not.toContain('被打断的回答')
    // 重试第二句：旧流已终结（控制器清掉），新流正常开跑并渲染
    await click('[data-testid="voice-call-retry"]')
    await waitUntil(() => wrapper.text().includes('第二句回答'))
    expect(vi.mocked(startStreamFollow)).toHaveBeenCalledWith('a-2')
    wrapper.unmount()
  })

  it('通话来源的发送不设草稿待清标记：窗口期切走不丢打字草稿', async () => {
    localStorage.clear()
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async () => {
      // 第一轮流挂住：通话发送停在开流往返窗口
      await gate
    })
    const { wrapper } = await mountView()
    let unmounted = false
    try {
      // 草稿按「用户 + 会话」落盘：给登录态一个用户
      const auth = useAuthStore(getActivePinia()!)
      auth.user = {
        id: 'u-1',
        email: 'u-1@test.dev',
        nickname: '测试用户',
        avatarFileId: null,
        role: 'user',
        status: 'active',
        mustChangePassword: false,
        createdAt: '2026-01-01T00:00:00Z',
      }
      // 打字草稿（防抖 300ms 落盘）
      await wrapper.find('textarea').setValue('未发送的草稿')
      await new Promise((resolve) => setTimeout(resolve, 400))
      expect(localStorage.getItem('am.draft.u-1.c-1')).not.toBeNull()
      await openCall()
      h.device.emitFrames(0.5, 5)
      h.device.emitFrames(0.25, 5)
      h.device.emitFrames(0, 16)
      await waitUntil(() => vi.mocked(openChatStream).mock.calls.length >= 1)
      // 通话发送处于窗口期时切换会话（视图卸载）：打字草稿必须保留。
      // 修复前通话来源也设置 draftPendingClear，卸载即把草稿按「用户 + 会话」清掉
      wrapper.unmount()
      unmounted = true
      expect(localStorage.getItem('am.draft.u-1.c-1')).not.toBeNull()
    } finally {
      release()
      await flushPromises()
      // 失败路径也要卸载：挂着的视图会吞掉后续用例的同步事件（用例间隔离）
      if (!unmounted) wrapper.unmount()
    }
  })

  it('申请麦克风期间结束：取消路径释放设备，不进入聆听态', async () => {
    const originalStart = h.device.start
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    h.device.start = async function (onChunk) {
      await gate
      return originalStart.call(h.device, onChunk)
    }
    try {
      const { wrapper } = await mountView()
      await click('[data-testid="voice-call-button"]')
      expect(q('[data-testid="voice-call-overlay"]')).not.toBeNull()
      // 还在申请阶段就结束通话
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
      await flushPromises()
      expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
      release()
      await flushPromises()
      await new Promise((resolve) => setTimeout(resolve, 30))
      await flushPromises()
      // 落地的 start 按取消路径立即关掉设备，麦克风不留热态
      expect(h.device.onChunk).toBeNull()
      expect(h.device.stopped).toBeGreaterThan(0)
      wrapper.unmount()
    } finally {
      h.device.start = originalStart
    }
  })

  it('识别在途时结束：不发送识别文字，识别请求被中止，signal 透传', async () => {
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    const signals: Array<AbortSignal | undefined> = []
    vi.mocked(apiTranscribe).mockImplementationOnce(async (_blob, _language, signal) => {
      signals.push(signal)
      await gate
      return { text: '帮我看天气', language: null, durationMs: 1200 }
    })
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在识别') === true,
    )

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    release()
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(vi.mocked(openChatStream)).not.toHaveBeenCalled()
    expect(signals[0]?.aborted).toBe(true)
    wrapper.unmount()
  })

  it('静音再取消静音：静音前的半句计数被清掉，纯静音不送识别', async () => {
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    await click('[data-testid="voice-call-mute"]')
    await waitUntil(() => h.device.stopped > 0)
    await click('[data-testid="voice-call-mute"]') // 取消静音
    await waitUntil(() => h.device.started >= 2)
    // ≥18 帧：开麦保护 2 帧不参与分类、静音窗要 16 帧——只推 16 帧到不了静音窗，
    // 回退 clearTurnCounters 仍会过，用例被架空
    h.device.emitFrames(0, 30)
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(vi.mocked(apiTranscribe)).not.toHaveBeenCalled()
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    wrapper.unmount()
  })

  it('静音期间禁用重试上一句', async () => {
    vi.mocked(apiTranscribe).mockRejectedValueOnce(new Error('识别服务限流'))
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => q('[data-testid="voice-call-retry"]') !== null)
    await click('[data-testid="voice-call-mute"]')
    await waitUntil(() => h.device.stopped > 0)
    expect(q('[data-testid="voice-call-retry"]')).toBeNull()
    // 取消静音后重试入口恢复
    await click('[data-testid="voice-call-mute"]')
    await waitUntil(() => h.device.started >= 2)
    expect(q('[data-testid="voice-call-retry"]')).not.toBeNull()
    wrapper.unmount()
  })

  it('朗读失败后重试：以通话自己的播报态整段重新朗读', async () => {
    // 前一个用例的持续识别拒绝会泄漏 mock 实现：本用例显式覆盖为成功
    vi.mocked(apiTranscribe).mockImplementation(async () => ({
      text: '帮我看天气',
      language: null,
      durationMs: 1200,
    }))
    const playback = useSpeechPlaybackState()
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      playback.messageId = 'a-new'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '今天晴，26 度。' }, '2'))
      playback.status = 'speaking'
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '3'),
      )
      playback.status = 'idle'
      playback.messageId = null
      playback.kind = null
    })
    const { wrapper } = await mountView()
    await openCall()
    await speakUtterance()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )

    // 朗读失败（429 等）：提示 + 停掉失败会话 + 回聆听
    playback.status = 'error'
    await waitUntil(() => q('[data-testid="voice-call-failure"]') !== null)
    expect(q('[data-testid="voice-call-failure"]')?.textContent).toContain('朗读')

    // 重试：会话进入自己的播报态，整段重新朗读（不是残会话续播）
    await click('[data-testid="voice-call-retry"]')
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    const { speakMessage } = await import('@/lib/audio/speech-playback')
    expect(vi.mocked(speakMessage)).toHaveBeenCalledWith('a-new', expect.stringContaining('今天晴'))

    // 重新朗读播完 + 流收尾：回聆听
    release()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    wrapper.unmount()
  })

  it('朗读失败先于生成收尾：增量跟到完整正文，失败、收尾、重试、播完后回聆听', async () => {
    vi.mocked(apiTranscribe).mockImplementation(async () => ({
      text: '帮我看天气',
      language: null,
      durationMs: 1200,
    }))
    const playback = useSpeechPlaybackState()
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      playback.messageId = 'a-new'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '今天晴，' }, '2'))
      playback.status = 'speaking'
      await done
      // 合成失败后回答才写完：第二批增量与收尾都在聆听态到达
      options.onEvent(...streamEvent('message.delta', { delta: '26 度。' }, '3'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'stop' }, '4'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    await speakUtterance()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )

    // 合成失败（429 / 断网）：提示 + 回聆听
    playback.status = 'error'
    await waitUntil(() => q('[data-testid="voice-call-failure"]') !== null)
    expect(q('[data-testid="voice-call-failure"]')?.textContent).toContain('朗读')

    // 回答写完：字幕跟到完整正文（修复前增量被丢弃、字幕冻结在失败那一刻）
    release()
    await waitUntil(
      () =>
        q('[data-testid="voice-call-caption-assistant"]')?.textContent?.includes('26 度') === true,
    )
    // 收尾事件在聆听态到达：只记账不改状态（界面保持聆听）
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')

    // 重试上一句：以通话自己的播报态整段重读（模拟重试后的朗读已起播）
    playback.messageId = 'a-new'
    playback.kind = 'stream'
    playback.status = 'speaking'
    await click('[data-testid="voice-call-retry"]')
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    const { speakMessage } = await import('@/lib/audio/speech-playback')
    expect(vi.mocked(speakMessage)).toHaveBeenCalledWith('a-new', expect.stringContaining('26 度'))

    // 播完：回到聆听（修复前 streamDone 为假，播完后卡在播报态、麦克风不开）
    playback.status = 'idle'
    playback.messageId = null
    playback.kind = null
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    expect(h.device.started).toBeGreaterThanOrEqual(3)
    wrapper.unmount()
  })

  it('通话发送失败不把之前打字发过的旧消息回填输入框', async () => {
    // 第一次：打字发送并成功
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-typed', model: 'm' }, '1'))
      options.onEvent(...streamEvent('message.delta', { delta: '打字的回答' }, '2'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-typed', finish_reason: 'stop' }, '3'),
      )
    })
    const { wrapper } = await mountView()
    await wrapper.find('textarea').setValue('第一条打字消息')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await waitUntil(() => wrapper.text().includes('打字的回答'))
    // 进入通话说一句，这一轮开流失败
    vi.mocked(openChatStream).mockRejectedValueOnce(new Error('network down'))
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => vi.mocked(openChatStream).mock.calls.length >= 2)
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    // 通话结束后输入框为空（修复前回填的是「第一条打字消息」，回车即重发）
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('')
    wrapper.unmount()
  })

  it('回答播报中打断（无在途流）：下一句正常得到回答，用户消息不被撤回', async () => {
    vi.mocked(apiTranscribe)
      .mockImplementationOnce(async () => ({ text: '第一句', language: null, durationMs: 1200 }))
      .mockImplementationOnce(async () => ({ text: '第二句', language: null, durationMs: 1200 }))
    const playback = useSpeechPlaybackState()
    let releaseFirst!: () => void
    const firstDone = new Promise<void>((resolve) => (releaseFirst = resolve))
    let firstEnded = false
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-1', model: 'm' }, '1'))
      playback.messageId = 'a-1'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '第一句回答' }, '2'))
      playback.status = 'speaking'
      await firstDone
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-1', finish_reason: 'stop' }, '3'),
      )
      // 故意不把朗读状态置回空闲：模拟「回答生成完、朗读还在播」
      firstEnded = true
    })
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-2', model: 'm' }, '4'))
      options.onEvent(...streamEvent('message.delta', { delta: '第二句回答' }, '5'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-2', finish_reason: 'stop' }, '6'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    // 第一轮流彻底结束（generating 已为 false），朗读仍在播
    releaseFirst()
    await waitUntil(() => firstEnded === true)
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    // 点屏幕打断：此刻没有任何在途流可停。修复前这里会置毒化标记
    q('[data-testid="voice-call-overlay"]')?.click()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    // 说下一句：识别、发送、回答全程正常
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => vi.mocked(openChatStream).mock.calls.length >= 2)
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    // 第二轮回答照常启动跟随并渲染（修复前 message.start 被丢弃、流被中止）
    expect(vi.mocked(startStreamFollow)).toHaveBeenCalledWith('a-2')
    expect(wrapper.text()).toContain('第二句回答')
    // 乐观用户消息没有被撤回
    expect(wrapper.text()).toContain('第二句')
    wrapper.unmount()
  })

  it('同样打断后按 Esc 结束通话，再打字发送不被吞', async () => {
    vi.mocked(apiTranscribe).mockImplementationOnce(async () => ({
      text: '第一句',
      language: null,
      durationMs: 1200,
    }))
    const playback = useSpeechPlaybackState()
    let releaseFirst!: () => void
    const firstDone = new Promise<void>((resolve) => (releaseFirst = resolve))
    let firstEnded = false
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-1', model: 'm' }, '1'))
      playback.messageId = 'a-1'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '第一句回答' }, '2'))
      playback.status = 'speaking'
      await firstDone
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-1', finish_reason: 'stop' }, '3'),
      )
      firstEnded = true
    })
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-typed', model: 'm' }, '4'))
      options.onEvent(...streamEvent('message.delta', { delta: '打字的回答' }, '5'))
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-typed', finish_reason: 'stop' }, '6'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    releaseFirst()
    await waitUntil(() => firstEnded === true)
    await flushPromises()
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    // 打断（无在途流）→ Esc 结束通话
    q('[data-testid="voice-call-overlay"]')?.click()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('聆听中') === true,
    )
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    // 打字发送：正常得到回答（修复前被通话残留的打断标记静默吞掉）
    await wrapper.find('textarea').setValue('打字消息')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    await waitUntil(() => wrapper.text().includes('打字的回答'))
    expect(vi.mocked(startStreamFollow)).toHaveBeenCalledWith('a-typed')
    expect(wrapper.text()).toContain('打字消息')
    wrapper.unmount()
  })

  it('打开时默认焦点在弹层根元素：空格 / 回车不会误结束通话，播报中可打断', async () => {
    const playback = useSpeechPlaybackState()
    let release!: () => void
    const done = new Promise<void>((resolve) => (release = resolve))
    vi.mocked(openChatStream).mockImplementationOnce(async (options) => {
      options.onEvent(...streamEvent('message.start', { message_id: 'a-new', model: 'm' }, '1'))
      playback.messageId = 'a-new'
      playback.kind = 'stream'
      options.onEvent(...streamEvent('message.delta', { delta: '慢慢说' }, '2'))
      playback.status = 'speaking'
      await done
      options.onEvent(
        ...streamEvent('message.done', { message_id: 'a-new', finish_reason: 'cancelled' }, '3'),
      )
    })
    const { wrapper } = await mountView()
    await openCall()
    // 默认焦点不在结束按钮上（提示中的空格 / 回车打断才不会「按下」它结束通话）
    expect(document.activeElement?.getAttribute('data-testid')).toBe('voice-call-overlay')
    const overlay = q('[data-testid="voice-call-overlay"]')!
    // 聆听态按空格 / 回车：既不打断也不结束
    overlay.dispatchEvent(new KeyboardEvent('keydown', { key: ' ', bubbles: true }))
    overlay.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).not.toBeNull()
    expect(h.device.stopped).toBe(0)
    // 播报态按空格：等同点击屏幕打断
    await speakUtterance()
    await waitUntil(
      () => q('[data-testid="voice-call-status"]')?.textContent?.includes('正在播报') === true,
    )
    overlay.dispatchEvent(new KeyboardEvent('keydown', { key: ' ', bubbles: true }))
    await flushPromises()
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    expect(vi.mocked(apiStopGeneration)).toHaveBeenCalledTimes(1)
    release()
    await flushPromises()
    wrapper.unmount()
  })

  it('pagehide 结束通话：释放麦克风并关闭弹层', async () => {
    const { wrapper } = await mountView()
    await openCall()
    window.dispatchEvent(new Event('pagehide'))
    await flushPromises()
    expect(q('[data-testid="voice-call-overlay"]')).toBeNull()
    expect(h.device.stopped).toBeGreaterThan(0)
    wrapper.unmount()
  })

  it('devicechange 重新枚举输出设备；所选设备被拔掉后选择复位为默认', async () => {
    class FakeAudioContext {
      state = 'running'
    }
    ;(FakeAudioContext.prototype as unknown as { setSinkId: () => Promise<void> }).setSinkId =
      async () => undefined
    vi.stubGlobal('AudioContext', FakeAudioContext)
    let devices: Array<{ kind: string; deviceId: string; label: string }> = [
      { kind: 'audiooutput', deviceId: 'default', label: '默认' },
      { kind: 'audiooutput', deviceId: 'spk-2', label: '扬声器' },
    ]
    const mediaDevices = new EventTarget() as EventTarget & {
      enumerateDevices: () => Promise<typeof devices>
    }
    mediaDevices.enumerateDevices = async () => devices
    ;(navigator as unknown as { mediaDevices: unknown }).mediaDevices = mediaDevices
    try {
      const { wrapper } = await mountView()
      await openCall()
      await waitUntil(() => q('[data-testid="voice-call-output"]') !== null)
      // 插入新设备：devicechange 后重新枚举，新设备出现在下拉里
      devices = [...devices, { kind: 'audiooutput', deviceId: 'spk-3', label: '新耳机' }]
      mediaDevices.dispatchEvent(new Event('devicechange'))
      await waitUntil(
        () => q('[data-testid="voice-call-output"]')?.textContent?.includes('新耳机') === true,
      )
      // 选中扬声器后它被拔掉：选择复位为系统默认
      const select = q('[data-testid="voice-call-output"]') as HTMLSelectElement
      select.value = 'spk-2'
      select.dispatchEvent(new Event('change'))
      await flushPromises()
      expect(select.value).toBe('spk-2')
      devices = [{ kind: 'audiooutput', deviceId: 'default', label: '默认' }]
      mediaDevices.dispatchEvent(new Event('devicechange'))
      await waitUntil(
        () => (q('[data-testid="voice-call-output"]') as HTMLSelectElement).value === '',
      )
      wrapper.unmount()
    } finally {
      vi.unstubAllGlobals()
      delete (navigator as unknown as { mediaDevices?: unknown }).mediaDevices
    }
  })

  it('通话期间出现的他机回答先不接入，通话结束后补接入', async () => {
    const { wrapper } = await mountView()
    await openCall()
    // 他机生成中的回答经同步通道到达
    const syncMessage = {
      event: 'message.created',
      data: {
        message: {
          id: 'a-sync',
          conversation_id: 'c-1',
          parent_message_id: 'u1',
          role: 'assistant',
          content: '他机的回答',
          status: 'generating',
          created_at: '2026-01-01T00:00:03Z',
        },
      },
    } as unknown as SyncStreamEvent
    useSyncStore().handleEvent(syncMessage)
    await flushPromises()
    // 通话期间不旁观接入（两条生成会抢同一条朗读会话）
    expect(vi.mocked(openMessageJoinStream)).not.toHaveBeenCalled()
    // Esc 结束通话后：仍在生成的回答随即补接入
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await waitUntil(() =>
      vi.mocked(openMessageJoinStream).mock.calls.some((call) => call[0]?.messageId === 'a-sync'),
    )
    wrapper.unmount()
  })
})

describe('输出设备入口', () => {
  it('setSinkId 不可用时隐藏入口并说明（jsdom 默认环境）', async () => {
    const { wrapper } = await mountView()
    await openCall()
    await flushPromises()
    expect(q('[data-testid="voice-call-output"]')).toBeNull()
    expect(q('[data-testid="voice-call-overlay"]')?.textContent).toContain('不支持切换输出设备')
    wrapper.unmount()
  })

  it('setSinkId 可用时展示输出设备下拉', async () => {
    class FakeAudioContext {
      // 能力探测按 AudioContext.prototype.setSinkId 判定
    }
    ;(FakeAudioContext.prototype as unknown as { setSinkId: () => Promise<void> }).setSinkId =
      async () => undefined
    vi.stubGlobal('AudioContext', FakeAudioContext)
    ;(navigator as unknown as { mediaDevices: unknown }).mediaDevices = {
      enumerateDevices: async () => [
        { kind: 'audiooutput', deviceId: 'default', label: '默认' },
        { kind: 'audiooutput', deviceId: 'spk-2', label: '扬声器' },
        { kind: 'audioinput', deviceId: 'mic-1', label: '麦克风' },
      ],
    }
    const { wrapper } = await mountView()
    try {
      await openCall()
      await flushPromises()
      const select = q('[data-testid="voice-call-output"]') as HTMLSelectElement | null
      expect(select).not.toBeNull()
      expect(select?.textContent).toContain('扬声器')
    } finally {
      vi.unstubAllGlobals()
      delete (navigator as unknown as { mediaDevices?: unknown }).mediaDevices
      wrapper.unmount()
    }
  })
})

describe('麦克风灵敏度', () => {
  it('通话中切换灵敏度：偏好写回 localStorage，低档下 0.05 的电平不再送识别', async () => {
    localStorage.clear()
    const { wrapper } = await mountView()
    await openCall()
    const select = q('[data-testid="voice-call-sensitivity"]') as HTMLSelectElement | null
    expect(select).not.toBeNull()
    expect(select!.value).toBe('medium')
    // 弹层里切换档位：写回偏好，会话阈值对后续帧立即生效（不重开麦克风）
    select!.value = 'low'
    select!.dispatchEvent(new Event('change'))
    await flushPromises()
    expect(localStorage.getItem('am.call.mic-sensitivity')).toBe('low')
    // 0.05 低于低档阈值（0.08）：整段静音帧，不封段不识别
    h.device.emitFrames(0.05, 20)
    h.device.emitFrames(0, 16)
    await new Promise((resolve) => setTimeout(resolve, 30))
    await flushPromises()
    expect(vi.mocked(apiTranscribe)).not.toHaveBeenCalled()
    expect(q('[data-testid="voice-call-status"]')?.textContent).toContain('聆听中')
    wrapper.unmount()
  })

  it('灵敏度偏好跨通话保留：新一通通话的档位选择反映已保存的值', async () => {
    localStorage.clear()
    localStorage.setItem('am.call.mic-sensitivity', 'low')
    const { wrapper } = await mountView()
    await openCall()
    const select = q('[data-testid="voice-call-sensitivity"]') as HTMLSelectElement | null
    expect(select).not.toBeNull()
    expect(select!.value).toBe('low')
    // 低档下说完一句话：0.5 高于阈值，照常识别（会话与弹层用的是同一档位）
    h.device.emitFrames(0.5, 5)
    h.device.emitFrames(0.25, 5)
    h.device.emitFrames(0, 16)
    await waitUntil(() => vi.mocked(apiTranscribe).mock.calls.length > 0)
    wrapper.unmount()
  })

  it('已是低档时的环境声提示换成「换环境 / 靠近麦克风」文案', async () => {
    localStorage.clear()
    localStorage.setItem('am.call.mic-sensitivity', 'low')
    const { wrapper } = await mountView()
    try {
      await openCall()
      // 0.1 的恒定噪声高于低档阈值（0.08）：20 秒上限判稳定噪声丢弃并提示。
      // 档位已是最低，「请调低灵敏度」不成立，换成换环境 / 靠近麦克风的指引
      h.device.emitFrames(0.1, 410)
      await waitUntil(() =>
        vi
          .mocked(toast.info)
          .mock.calls.some((call) => String(call[0]).includes('没能分辨出你的声音')),
      )
    } finally {
      localStorage.clear()
      wrapper.unmount()
    }
  })

  it('已是低档时的上限截断提示不带「调低灵敏度」的说法（文案不写死 20 秒）', async () => {
    localStorage.clear()
    localStorage.setItem('am.call.mic-sensitivity', 'low')
    const { wrapper } = await mountView()
    try {
      await openCall()
      // 0.3 与 0.12 两段电平（都高于低档阈值 0.08）：整段起伏足够，20 秒上限
      // 按长句截断送出，弹「上限截断送出」提示。档位已是最低，
      // 改用换环境 / 靠近麦克风的指引
      h.device.emitFrames(0.3, 205)
      h.device.emitFrames(0.12, 205)
      await waitUntil(() =>
        vi
          .mocked(toast.info)
          .mock.calls.some((call) => String(call[0]).includes('换个更安静的环境')),
      )
      const capHint = vi
        .mocked(toast.info)
        .mock.calls.map((call) => String(call[0]))
        .find((text) => text.includes('上限送出'))
      expect(capHint).toBeDefined()
      expect(capHint).not.toContain('调低')
      expect(capHint).not.toContain('20 秒')
    } finally {
      localStorage.clear()
      wrapper.unmount()
    }
  })
})
