import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter } from 'vue-router'
import zhCN from '@/locales/zh-CN'

/**
 * 语音输入（G3）：按住说话 → 松开上传识别 → 文字追加输入框。
 * 麦克风设备与识别接口全部打桩（不真实调用识别接口，按量计费）。
 */

const h = vi.hoisted(() => {
  class MicDeviceError extends Error {
    constructor(readonly reason: string) {
      super(`mic device error: ${reason}`)
      this.name = 'MicDeviceError'
    }
    get permissionDenied() {
      return this.reason === 'denied'
    }
  }
  class VoiceRecorder {
    static all: VoiceRecorder[] = []
    /** 下一次 start 抛出的错误（模拟权限被拒等），抛出后自动清掉 */
    static nextStartError: Error | null = null
    /** 慢启动门：设置后 start() 挂起直到该 Promise 落定（模拟权限弹窗） */
    static startGate: Promise<void> | null = null
    status = 'idle'
    stopError: Error | null = null
    /** stop 返回的段（测试按需改写） */
    segments: Array<{ blob: Blob; durationMs: number }> = [
      { blob: new Blob(['fake-wav'], { type: 'audio/wav' }), durationMs: 1500 },
    ]
    constructor(public options: Record<string, unknown>) {
      VoiceRecorder.all.push(this)
    }
    async start() {
      const error = VoiceRecorder.nextStartError
      if (error) {
        VoiceRecorder.nextStartError = null
        throw error
      }
      if (VoiceRecorder.startGate) await VoiceRecorder.startGate
      this.status = 'recording'
    }
    async stop() {
      if (this.stopError) throw this.stopError
      this.status = 'idle'
      return this.segments
    }
    reset() {
      this.status = 'idle'
    }
    emitLevel(level: number) {
      ;(this.options.onLevel as ((level: number) => void) | undefined)?.(level)
    }
    emitTick(durationMs: number) {
      ;(
        this.options.onTick as
          | ((tick: { durationMs: number; segmentMs: number; segmentCount: number }) => void)
          | undefined
      )?.({
        durationMs,
        segmentMs: durationMs,
        segmentCount: 0,
      })
    }
  }
  return { MicDeviceError, VoiceRecorder }
})

vi.mock('@/lib/audio', () => ({
  VoiceRecorder: h.VoiceRecorder,
  createMicrophoneDevice: () => ({ start: async () => undefined, stop: async () => undefined }),
  MicDeviceError: h.MicDeviceError,
}))
vi.mock('@/api/voice', () => ({
  apiTranscribe: vi.fn(async () => ({ text: '识别出的文字', language: null, durationMs: 1500 })),
  apiListVoices: vi.fn(async () => [
    { id: 'stella', name: '星遥', description: null },
    { id: 'tide', name: '潮汐', description: null },
  ]),
}))
vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
  Toaster: { template: '<div />' },
}))

import ChatInput from '@/components/chat/ChatInput.vue'
import { apiTranscribe } from '@/api/voice'
import { toast } from 'vue-sonner'
import { ApiError } from '@/api/client'
import { getSpeechVoice } from '@/lib/audio/speech-prefs'

/** 拿到最近一次创建的假录音机（类型来自桩，运行时是假类） */
function fakeRecorder(): InstanceType<typeof h.VoiceRecorder> {
  return h.VoiceRecorder.all[h.VoiceRecorder.all.length - 1] as InstanceType<typeof h.VoiceRecorder>
}

function mountInput() {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  return mount(ChatInput, {
    props: { generating: false },
    global: { plugins: [createPinia(), i18n] },
  })
}

/** 松开按住的麦克风：先推进时钟（超过点按阈值），再触发全局 pointerup */
async function releaseHold() {
  vi.advanceTimersByTime(400)
  window.dispatchEvent(new Event('pointerup'))
  await flushPromises()
}

beforeEach(() => {
  h.VoiceRecorder.all.length = 0
  h.VoiceRecorder.startGate = null
  vi.mocked(apiTranscribe).mockClear()
  vi.mocked(apiTranscribe).mockImplementation(
    async () => ({ text: '识别出的文字', language: null, durationMs: 1500 }) as never,
  )
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

describe('语音输入：按住说话', () => {
  it('按住开始录音（面板有时长与音量条），松开上传识别并追加到输入框', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const textarea = wrapper.find('textarea')
    await textarea.setValue('已有内容')

    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    // 录音面板出现，带时长显示
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="voice-duration"]').text()).toMatch(/\d{2}:\d{2}/)
    fakeRecorder().emitLevel(0.2)
    fakeRecorder().emitTick(1200)
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-duration"]').text()).toBe('00:01')

    await releaseHold()
    expect(fakeRecorder().status).toBe('idle')
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiTranscribe).mock.calls[0][0]).toBeInstanceOf(Blob)
    // 识别文字追加到已有内容后，不清空
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe(
      '已有内容 识别出的文字',
    )
    // 识别完成面板消失
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('快速点按进入「点按开始/再点结束」模式：录音继续，第二次按下才结束', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const mic = wrapper.find('[data-testid="voice-input-button"]')
    await mic.trigger('pointerdown')
    await flushPromises()
    // 立刻松开（未超过点按阈值）：录音继续
    window.dispatchEvent(new Event('pointerup'))
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('再次点按结束')
    expect(apiTranscribe).not.toHaveBeenCalled()

    // 第二次按下：结束并上传
    await mic.trigger('pointerdown')
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })
})

describe('语音输入：边界与失败', () => {
  it('满 120 秒自动停止并识别（提示一次）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    fakeRecorder().emitTick(120_000)
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(toast.info).toHaveBeenCalledWith('录音达到时长上限，自动停止并开始识别')
    // onTick 继续来也不重复触发
    fakeRecorder().emitTick(121_000)
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
  })

  it('接近上限时提前自动停止（留出 1 秒余量，P2-5）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    // 118.5 秒还没到提前量，不停
    fakeRecorder().emitTick(118_500)
    await flushPromises()
    expect(apiTranscribe).not.toHaveBeenCalled()
    // 119 秒触发提前停止
    fakeRecorder().emitTick(119_000)
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(toast.info).toHaveBeenCalledWith('录音达到时长上限，自动停止并开始识别')
  })

  it('录音切段时逐段上传识别并拼接，不丢段（P2-5）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    const blobA = new Blob(['a'], { type: 'audio/wav' })
    const blobB = new Blob(['b'], { type: 'audio/wav' })
    fakeRecorder().segments = [
      { blob: blobA, durationMs: 60_000 },
      { blob: blobB, durationMs: 59_000 },
    ]
    vi.mocked(apiTranscribe)
      .mockImplementationOnce(async () => ({ text: '第一段', language: null, durationMs: 100 }) as never)
      .mockImplementationOnce(async () => ({ text: '第二段', language: null, durationMs: 100 }) as never)
    await releaseHold()
    // 两段都上传了
    expect(apiTranscribe).toHaveBeenCalledTimes(2)
    expect(vi.mocked(apiTranscribe).mock.calls[0][0]).toBe(blobA)
    expect(vi.mocked(apiTranscribe).mock.calls[1][0]).toBe(blobB)
    // 文字按顺序拼接追加
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('第一段 第二段')
  })

  it('录音过短提示重试，不发识别请求', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    fakeRecorder().segments = [{ blob: new Blob(['x']), durationMs: 100 }]
    await releaseHold()
    expect(apiTranscribe).not.toHaveBeenCalled()
    expect(toast.info).toHaveBeenCalledWith('没有录到内容，请再试一次')
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('权限被拒：给出拒绝原因与去设置的说明', async () => {
    const wrapper = mountInput()
    await flushPromises()
    // 下一次申请设备被拒
    h.VoiceRecorder.nextStartError = new h.MicDeviceError('denied')
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-error"]').text()).toContain('麦克风权限被拒绝')
    expect(wrapper.text()).toContain('请在浏览器的网站设置里允许使用麦克风')
    wrapper.unmount()
  })

  it('识别失败：保留已输入文字与录音，可重试成功后追加', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const textarea = wrapper.find('textarea')
    await textarea.setValue('原文保留')
    vi.mocked(apiTranscribe).mockRejectedValueOnce(
      new ApiError('请求太频繁了，请稍后再试', 429, '10006', true),
    )
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    await releaseHold()
    // 失败原因展示（后端文案），原文不清空
    expect(wrapper.find('[data-testid="voice-error"]').text()).toContain('请求太频繁')
    expect((textarea.element as HTMLTextAreaElement).value).toBe('原文保留')
    expect(wrapper.find('[data-testid="voice-retry"]').exists()).toBe(true)
    // 重试成功后追加
    await wrapper.find('[data-testid="voice-retry"]').trigger('click')
    await flushPromises()
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe(
      '原文保留 识别出的文字',
    )
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('识别失败后可放弃：面板关闭，不再追加', async () => {
    const wrapper = mountInput()
    await flushPromises()
    vi.mocked(apiTranscribe).mockRejectedValueOnce(new ApiError('网络中断', 0, 'network', true))
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    await releaseHold()
    await wrapper.find('[data-testid="voice-cancel"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('')
    // 放弃后再重试按钮不存在（重新按住才开始新录音）
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
  })

  it('卸载时丢弃进行中的录音', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    wrapper.unmount()
    expect(fakeRecorder().status).toBe('idle')
  })

  it('卸载时取消在途识别请求（AbortSignal 透传，P3）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    let releaseTranscribe!: () => void
    vi.mocked(apiTranscribe).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          releaseTranscribe = () => resolve({ text: '迟到', language: null, durationMs: 100 })
        }) as never,
    )
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    await releaseHold()
    // 识别在途（mock 挂起）：卸载应把 signal 置为 aborted
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    wrapper.unmount()
    expect(vi.mocked(apiTranscribe).mock.calls[0][2]?.aborted).toBe(true)
    // 落定后不再有二次状态回写（组件已卸载，避免告警噪音）
    releaseTranscribe()
    await flushPromises()
  })
})

describe('语音输入：指针状态机（P2-4）', () => {
  it('右键按下不开始录音', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown', { button: 2 })
    await flushPromises()
    expect(h.VoiceRecorder.all.length).toBe(0)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('按住左键录音时先松开右键不当成收尾，松开主键才结束', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    vi.advanceTimersByTime(400)
    // 多键手势：右键先松开（button=2）不算收尾，录音继续
    window.dispatchEvent(new MouseEvent('pointerup', { button: 2 }))
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    expect(apiTranscribe).not.toHaveBeenCalled()
    // 主键松开（button=0）：收尾上传
    window.dispatchEvent(new MouseEvent('pointerup', { button: 0 }))
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('按住录音中收到 pointercancel：当松手收尾并识别', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    window.dispatchEvent(new Event('pointercancel'))
    await flushPromises()
    expect(fakeRecorder().status).toBe('idle')
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('启动慢时快速点按：松手意图被记录，start 落定后立即收尾，不会无人按住却一直录', async () => {
    const wrapper = mountInput()
    await flushPromises()
    let releaseStart!: () => void
    h.VoiceRecorder.startGate = new Promise<void>((resolve) => {
      releaseStart = resolve
    })
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    // start 还在申请设备：录音机已创建但尚未 recording
    expect(fakeRecorder().status).toBe('idle')
    // 用户已经松手（监听在启动前就挂上了，不会漏接）
    window.dispatchEvent(new Event('pointerup'))
    await flushPromises()
    releaseStart()
    await flushPromises()
    // start 落定后立即收尾上传，不停留在「没人按住却一直录」
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(fakeRecorder().status).toBe('idle')
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('启动慢时收到 pointercancel 同样在 start 落定后收尾', async () => {
    const wrapper = mountInput()
    await flushPromises()
    let releaseStart!: () => void
    h.VoiceRecorder.startGate = new Promise<void>((resolve) => {
      releaseStart = resolve
    })
    await wrapper.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    window.dispatchEvent(new Event('pointercancel'))
    await flushPromises()
    releaseStart()
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(fakeRecorder().status).toBe('idle')
  })
})

// ---- 键盘切换（Enter / 空格）：点按切换语义 + repeat 守卫 ----

describe('语音输入：键盘切换（Enter / 空格）', () => {
  it('Enter 开始录音，再按 Enter 结束并识别', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const mic = wrapper.find('[data-testid="voice-input-button"]')
    await mic.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    await mic.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
  })

  it('按住不放的自动重复 keydown（repeat=true）不切换录音', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const mic = wrapper.find('[data-testid="voice-input-button"]')
    await mic.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    // 起录后按住不放：自动重复的 keydown 不能把刚起的录音立刻结束
    await mic.trigger('keydown', { key: 'Enter', repeat: true })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    expect(apiTranscribe).not.toHaveBeenCalled()
    // 正常按键（无 repeat）才结束
    await mic.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
  })

  it('空格同样以点按切换语义工作，repeat 事件被忽略', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const mic = wrapper.find('[data-testid="voice-input-button"]')
    await mic.trigger('keydown', { key: ' ' })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    await mic.trigger('keydown', { key: ' ', repeat: true })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    expect(apiTranscribe).not.toHaveBeenCalled()
    await mic.trigger('keydown', { key: ' ' })
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
  })

  it('键盘启动的录音也能用鼠标点按钮结束（点按语义统一）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    const mic = wrapper.find('[data-testid="voice-input-button"]')
    await mic.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    // 鼠标按下：结束并上传识别，而不是被忽略或重开一段录音
    await mic.trigger('pointerdown')
    await flushPromises()
    expect(apiTranscribe).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="voice-panel"]').exists()).toBe(false)
    // 收尾后回到空闲：再按住鼠标是新的一段录音
    await mic.trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    expect(h.VoiceRecorder.all.length).toBe(2)
    // 结束时仍在录音且挂着全局 pointerup 监听：显式卸载，别把监听漏给后续用例
    wrapper.unmount()
  })
})

// ---- 离开守卫：录音中导航离开需要确认（路由守卫） ----

/** 带 RouterView 的挂载：路由守卫（onBeforeRouteLeave）依赖 matched route record */
async function mountWithRouter() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      // 路由 props 补上必填的 generating：ChatInput 作路由组件挂载不再产生 Vue 告警
      { path: '/', name: 'home', component: ChatInput, props: { generating: false } },
      { path: '/away', name: 'away', component: { template: '<div class="away-page" />' } },
    ],
  })
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const root = mount({ template: '<RouterView />' }, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await router.push('/')
  await router.isReady()
  await flushPromises()
  return { root, router }
}

describe('语音输入：离开守卫', () => {
  it('录音中导航离开先确认：取消拦截、确认放行', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { root, router } = await mountWithRouter()
    await root.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    // 用户取消：留在原地，录音不丢
    await router.push('/away')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/')
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    // 用户确认离开：放行（录音随卸载释放）
    confirmSpy.mockReturnValue(true)
    await router.push('/away')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/away')
    root.unmount()
  })

  it('没有录音进行时不拦截导航', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { root, router } = await mountWithRouter()
    await router.push('/away')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/away')
    expect(confirmSpy).not.toHaveBeenCalled()
    root.unmount()
  })
})

/** 带 /c/:id 会话路由的挂载：切会话是同一条路由记录的参数变化（走 update 守卫） */
async function mountWithConversationRoute() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      // 路由 props 静态对象补上必填的 generating：ChatInput 作为路由组件挂载
      // 时不缺 prop，不再产生 Vue 告警（P3 测试卫生）
      { path: '/c/:id', name: 'conversation', component: ChatInput, props: { generating: false } },
      { path: '/away', name: 'away', component: { template: '<div class="away-page" />' } },
    ],
  })
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const root = mount(
    { template: '<RouterView />' },
    { global: { plugins: [createPinia(), i18n, router] } },
  )
  await router.push('/c/c-1')
  await router.isReady()
  await flushPromises()
  return { root, router }
}

describe('语音输入：离开守卫（切会话）', () => {
  it('录音中切到另一个会话（路由参数变化）同样触发确认：取消拦截、确认放行', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { root, router } = await mountWithConversationRoute()
    await root.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    expect(fakeRecorder().status).toBe('recording')
    // /c/c-1 → /c/c-2 是同一条路由记录的参数变化：leave 守卫不触发，
    // 只有 update 守卫能拦住（否则旧实例卸载时录音被静默丢弃）
    await router.push('/c/c-2')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.path).toBe('/c/c-1')
    // 确认后放行
    confirmSpy.mockReturnValue(true)
    await router.push('/c/c-2')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/c/c-2')
    root.unmount()
  })

  it('识别失败待重试（录音还在手上）时切会话同样拦截', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    vi.mocked(apiTranscribe).mockRejectedValueOnce(new ApiError('网络中断', 0, 'network', true))
    const { root, router } = await mountWithConversationRoute()
    await root.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    vi.advanceTimersByTime(400)
    window.dispatchEvent(new Event('pointerup'))
    await flushPromises()
    // 识别失败：面板给出重试按钮，分段还在手上
    expect(root.find('[data-testid="voice-retry"]').exists()).toBe(true)
    await router.push('/c/c-2')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.path).toBe('/c/c-1')
    root.unmount()
  })

  it('同一会话内仅 query 变化（fullPath 变了）同样触发确认（P3）', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { root, router } = await mountWithConversationRoute()
    await root.find('[data-testid="voice-input-button"]').trigger('pointerdown')
    await flushPromises()
    // AppLayout 用 fullPath 作视图 key：同会话内 query/hash 变化也会重挂载视图、
    // 卸载本组件并静默丢掉录音，守卫必须按 fullPath 比较并弹确认
    await router.push({ path: '/c/c-1', query: { x: '1' } })
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.fullPath).toBe('/c/c-1')
    // 确认后放行（视图重挂载，录音随卸载释放）
    confirmSpy.mockReturnValue(true)
    await router.push({ path: '/c/c-1', query: { x: '1' } })
    await flushPromises()
    expect(router.currentRoute.value.fullPath).toBe('/c/c-1?x=1')
    root.unmount()
  })
})

/** DropdownMenu 内容经 Portal 挂到 body，从 document 上查 */
function bodyButton(selector: string): HTMLButtonElement | null {
  return document.querySelector<HTMLButtonElement>(selector)
}

describe('语音设置菜单（W7）', () => {
  it('打开菜单懒加载音色清单，选择后落 localStorage', async () => {
    const { apiListVoices } = (await import('@/api/voice')) as typeof import('@/api/voice')
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="speech-settings-button"]').trigger('click')
    await flushPromises()
    expect(apiListVoices).toHaveBeenCalledTimes(1)
    const tide = bodyButton('[data-testid="speech-voice-tide"]')
    expect(bodyButton('[data-testid="speech-voice-stella"]')).not.toBeNull()
    expect(tide).not.toBeNull()
    tide!.click()
    await flushPromises()
    expect(localStorage.getItem('am.speech.voice')).toBe('tide')
  })

  it('「跟随渠道（默认）」菜单项存在：选择后清除已存的个人偏好，之后合成不带音色', async () => {
    // 模拟老用户已存偏好
    localStorage.setItem('am.speech.voice', 'tide')
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="speech-settings-button"]').trigger('click')
    await flushPromises()

    const follow = bodyButton('[data-testid="speech-voice-follow"]')
    expect(follow).not.toBeNull()
    expect(follow?.textContent).toContain('跟随渠道（默认）')
    expect(follow?.textContent).toContain('没配置时用星遥')
    follow!.click()
    await flushPromises()

    // 回到「跟随渠道」：偏好键被移除（getSpeechVoice() 为 null，合成请求不再带 voice）
    expect(localStorage.getItem('am.speech.voice')).toBeNull()
    expect(getSpeechVoice()).toBeNull()
    wrapper.unmount()
  })

  it('边生成边朗读开关切换并持久化（规范的菜单项复选框写法）', async () => {
    const wrapper = mountInput()
    await flushPromises()
    await wrapper.find('[data-testid="speech-settings-button"]').trigger('click')
    await flushPromises()
    expect(localStorage.getItem('am.speech.auto-read')).toBeNull()
    expect(bodyButton('[data-testid="speech-auto-read"]')?.getAttribute('role')).toBe(
      'menuitemcheckbox',
    )
    bodyButton('[data-testid="speech-auto-read"]')?.click()
    await flushPromises()
    expect(localStorage.getItem('am.speech.auto-read')).toBe('1')
    // 状态变化后重新查询（浮层重渲染，旧节点引用不反映最新状态）
    expect(bodyButton('[data-testid="speech-auto-read"]')?.getAttribute('data-state')).toBe(
      'checked',
    )
    expect(localStorage.getItem('am.speech.auto_read')).toBeNull()
    bodyButton('[data-testid="speech-auto-read"]')?.click()
    await flushPromises()
    expect(localStorage.getItem('am.speech.auto-read')).toBeNull()
  })
})
