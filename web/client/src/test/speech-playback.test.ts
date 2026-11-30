import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  configureSpeechPlayback,
  endStreamFollow,
  feedStream,
  pauseSpeech,
  resetSpeechPlaybackForTest,
  resumeSpeech,
  retrySpeech,
  speakMessage,
  startStreamFollow,
  stopAll,
  unlockSpeechAudio,
  useSpeechPlaybackState,
} from '@/lib/audio/speech-playback'
import {
  clearSpeechVoice,
  getSpeechVoice,
  isAutoReadEnabled,
  setAutoReadEnabled,
  setSpeechVoice,
} from '@/lib/audio/speech-prefs'
import { pcmBytesToFloat32, createWebAudioEngine } from '@/lib/audio/speech'
import type { SpeechAudioEngine } from '@/lib/audio/speech'
import { installFetchStub, type FetchStub } from './helpers'
import { resetApiClient } from '@/api/client'

/**
 * 朗读会话管理（全局单份播放）：手动朗读、边生成边朗读的开关口径、
 * 路由只对当前消息生效、停止与重试。
 */

class FakeEngine implements SpeechAudioEngine {
  scheduled: Float32Array[] = []
  playing = 0
  resetCount = 0
  disposeCount = 0
  private idleWaiters: Array<() => void> = []

  schedule(samples: Float32Array) {
    this.scheduled.push(samples)
    this.playing += 1
    return Promise.resolve()
  }

  whenIdle(): Promise<void> {
    if (this.playing === 0) return Promise.resolve()
    return new Promise<void>((resolve) => {
      this.idleWaiters.push(resolve)
    })
  }

  finishAll() {
    this.playing = 0
    for (const resolve of this.idleWaiters.splice(0)) resolve()
  }

  async pause() {}

  async resume() {}

  reset() {
    this.resetCount += 1
    this.finishAll()
  }

  dispose() {
    this.disposeCount += 1
    this.reset()
  }
}

function pcmResponse(sampleCount: number): Response {
  const bytes = new Uint8Array(sampleCount * 2)
  const view = new DataView(bytes.buffer)
  for (let i = 0; i < sampleCount; i += 1) view.setInt16(i * 2, 500, true)
  // 单块流：保证调度进时间轴的采样数可预期（Blob 响应体分块大小不定）
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(bytes)
      controller.close()
    },
  })
  return new Response(stream)
}

async function waitFor(condition: () => boolean, timeoutMs = 1000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (!condition()) {
    if (Date.now() > deadline) throw new Error('等待超时')
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
}

const engines: FakeEngine[] = []
const synthesize = vi.fn(async (_text: string, _signal: AbortSignal) => pcmResponse(16))

/** 注入测试引擎与合成桩（门控用例还原手势痕迹后需要重新注入） */
function setupOverrides() {
  configureSpeechPlayback({
    engineFactory: () => {
      const engine = new FakeEngine()
      engines.push(engine)
      return engine
    },
    synthesize: (text, signal) => synthesize(text, signal),
  })
}

beforeEach(() => {
  engines.length = 0
  synthesize.mockClear()
  localStorage.clear()
  setupOverrides()
  // 手动朗读入口在真实页面里是点击回调（手势）：测试里同步解锁
  unlockSpeechAudio()
})

afterEach(() => {
  resetSpeechPlaybackForTest()
})

describe('语音朗读偏好（speech-prefs）', () => {
  it('音色与开关落 localStorage；未存偏好 = null（跟随渠道），存过仍生效', () => {
    expect(getSpeechVoice()).toBeNull()
    expect(isAutoReadEnabled()).toBe(false)
    setSpeechVoice('tide')
    setAutoReadEnabled(true)
    expect(getSpeechVoice()).toBe('tide')
    expect(isAutoReadEnabled()).toBe(true)
    setSpeechVoice('stella')
    expect(getSpeechVoice()).toBe('stella')
    // 回到「跟随渠道」：移除个人偏好
    clearSpeechVoice()
    expect(getSpeechVoice()).toBeNull()
    expect(localStorage.getItem('am.speech.voice')).toBeNull()
    setAutoReadEnabled(false)
    expect(isAutoReadEnabled()).toBe(false)
    // 非法值视同未设置（跟随渠道）
    localStorage.setItem('am.speech.voice', 'nope')
    expect(getSpeechVoice()).toBeNull()
  })

  it('开关键名是连字符风格；旧蛇形键读一次迁移，写入只落新键', () => {
    localStorage.setItem('am.speech.auto_read', '1')
    expect(isAutoReadEnabled()).toBe(true)
    // 写入迁移：新键生效，旧键清掉
    setAutoReadEnabled(true)
    expect(localStorage.getItem('am.speech.auto-read')).toBe('1')
    expect(localStorage.getItem('am.speech.auto_read')).toBeNull()
    setAutoReadEnabled(false)
    expect(localStorage.getItem('am.speech.auto-read')).toBeNull()
    expect(isAutoReadEnabled()).toBe(false)
  })
})

describe('合成请求的音色下发（跟随渠道）', () => {
  /** 撤掉合成桩改走真实 apiSynthesizeSpeech，用 fetch 桩抓请求体验证音色字段 */
  function stubSpeechApi(): FetchStub {
    // 覆盖为 undefined：configureSpeechPlayback 是合并语义，可只撤 synthesize
    configureSpeechPlayback({ synthesize: undefined })
    const stub = installFetchStub()
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
    stub.on('POST', '/voice/speech', () => pcmResponse(16))
    return stub
  }

  it('未设置偏好（跟随渠道）时请求体不带 voice，由服务端选渠道默认音色', async () => {
    const stub = stubSpeechApi()
    try {
      speakMessage('m-1', '一句话。')
      await waitFor(() => engines[0]?.scheduled.length >= 1)
      expect(stub.calls[0].body).toEqual({ text: '一句话。', format: 'pcm' })
    } finally {
      resetApiClient()
    }
  })

  it('老用户已存的个人偏好仍生效：请求体带对应 voice', async () => {
    setSpeechVoice('tide')
    const stub = stubSpeechApi()
    try {
      speakMessage('m-1', '一句话。')
      await waitFor(() => engines[0]?.scheduled.length >= 1)
      expect(stub.calls[0].body).toEqual({ text: '一句话。', voice: 'tide', format: 'pcm' })
    } finally {
      resetApiClient()
    }
  })
})

describe('speakMessage：手动朗读', () => {
  it('开始朗读：会话状态指向该消息，句子送合成并排上时间轴', async () => {
    speakMessage('m-1', '第一句。第二句。')
    const state = useSpeechPlaybackState()
    expect(state.messageId).toBe('m-1')
    expect(state.kind).toBe('message')
    await waitFor(() => engines[0]?.scheduled.length >= 2)
    expect(synthesize).toHaveBeenCalledTimes(2)
    engines[0].finishAll()
    await waitFor(() => state.status === 'idle')
    // 自然播完：会话清空
    expect(state.messageId).toBeNull()
  })

  it('空文本不启动会话', () => {
    speakMessage('m-1', '   ')
    expect(useSpeechPlaybackState().messageId).toBeNull()
    expect(synthesize).not.toHaveBeenCalled()
  })

  it('再点另一条消息的朗读：旧会话停（引擎复位并释放），新会话接管', async () => {
    speakMessage('m-1', '第一句。')
    await waitFor(() => engines.length >= 1)
    speakMessage('m-2', '新的消息。')
    expect(engines[0].resetCount).toBeGreaterThanOrEqual(1)
    expect(engines[0].disposeCount).toBe(1)
    const state = useSpeechPlaybackState()
    expect(state.messageId).toBe('m-2')
    await waitFor(() => engines[1]?.scheduled.length >= 1)
  })

  it('失败：状态 error、可重试；重试从失败句继续', async () => {
    synthesize.mockImplementationOnce(async () => {
      throw new Error('请求太频繁')
    })
    speakMessage('m-1', '第一句。第二句。')
    const state = useSpeechPlaybackState()
    await waitFor(() => state.status === 'error')
    expect(state.messageId).toBe('m-1')
    expect(state.retryable).toBe(true)
    expect(state.error).toBeInstanceOf(Error)
    expect(synthesize).toHaveBeenCalledTimes(1)
    retrySpeech()
    await waitFor(() => engines[0].scheduled.length >= 2)
    expect(synthesize).toHaveBeenCalledTimes(3) // 失败 1 次 + 重试 2 句
    engines[0].finishAll()
    await waitFor(() => state.status === 'idle')
  })

  it('stopAll：引擎复位并释放，状态回到空闲', async () => {
    speakMessage('m-1', '第一句。')
    await waitFor(() => engines[0]?.scheduled.length >= 1)
    stopAll()
    expect(engines[0].resetCount).toBeGreaterThanOrEqual(1)
    expect(engines[0].disposeCount).toBe(1)
    const state = useSpeechPlaybackState()
    expect(state.messageId).toBeNull()
    expect(state.status).toBe('idle')
  })

  it('暂停 / 继续：状态切换，停止时释放', async () => {
    speakMessage('m-1', '第一句。')
    await waitFor(() => engines[0]?.scheduled.length >= 1)
    await pauseSpeech()
    expect(useSpeechPlaybackState().status).toBe('paused')
    await resumeSpeech()
    expect(useSpeechPlaybackState().status).toBe('speaking')
    stopAll()
    expect(useSpeechPlaybackState().status).toBe('idle')
  })

  it('自然播完后再解锁（开关 / 手势路径）：不新建 AudioContext（真实引擎 + 假 AudioContext）', async () => {
    // 只实现 createWebAudioEngine 用到的最小 AudioContext 表面
    class FakeAudioBufferSourceNode {
      buffer: { duration: number } | null = null
      onended: (() => void) | null = null
      start(): void {}
      stop(): void {}
      connect(): void {}
    }
    class FakeAudioBuffer {
      constructor(
        readonly numberOfChannels: number,
        readonly length: number,
        readonly sampleRate: number,
      ) {}
      get duration(): number {
        return this.length / this.sampleRate
      }
      copyToChannel(): void {}
    }
    class FakeAudioContext {
      currentTime = 0
      state: AudioContextState = 'suspended'
      destination = {}
      readonly sources: FakeAudioBufferSourceNode[] = []
      async resume() {
        this.state = 'running'
      }
      async suspend() {
        this.state = 'suspended'
      }
      async close() {
        this.state = 'closed'
      }
      createBuffer(channels: number, length: number, sampleRate: number) {
        return new FakeAudioBuffer(channels, length, sampleRate)
      }
      createBufferSource() {
        const source = new FakeAudioBufferSourceNode()
        this.sources.push(source)
        return source
      }
    }

    const contexts: FakeAudioContext[] = []
    configureSpeechPlayback({
      engineFactory: () => createWebAudioEngine(() => {
        const context = new FakeAudioContext()
        contexts.push(context)
        return context as unknown as AudioContext
      }),
      synthesize: (text, signal) => synthesize(text, signal),
    })
    speakMessage('m-1', '第一句。')
    await waitFor(() => contexts[0]?.sources.length >= 1)
    // 假源的 onended 不会自己触发：手动放行「播完」，让会话自然收尾
    for (const source of contexts[0].sources) source.onended?.()
    await waitFor(() => useSpeechPlaybackState().status === 'idle')
    expect(useSpeechPlaybackState().messageId).toBeNull()
    expect(contexts.length).toBe(1)
    expect(contexts[0].state).toBe('closed')
    // 收尾后用户点「自动朗读开关」/通话入口（unlockSpeechAudio）或页面兜底
    // 手势：不能经残留的 player 引用透传给已 dispose 的引擎——修复前会新建
    // 一个没人关闭的 running AudioContext（contexts.length 变 2）
    unlockSpeechAudio()
    document.dispatchEvent(new Event('pointerdown'))
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(contexts.length).toBe(1)
    expect(contexts[0].state).toBe('closed')
  })
})

describe('startStreamFollow：边生成边朗读', () => {
  it('开关关闭时不启动', () => {
    setAutoReadEnabled(false)
    startStreamFollow('m-1')
    expect(useSpeechPlaybackState().messageId).toBeNull()
    expect(synthesize).not.toHaveBeenCalled()
  })

  it('开关打开时启动，feed 成句才送合成，endStream 收残句', async () => {
    setAutoReadEnabled(true)
    startStreamFollow('m-9')
    const state = useSpeechPlaybackState()
    expect(state.messageId).toBe('m-9')
    expect(state.kind).toBe('stream')
    feedStream('m-9', '今天天气')
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(synthesize).not.toHaveBeenCalled()
    // 贴着末尾的终止符留给后续增量，再多喂一个字符整句才安全提交
    feedStream('m-9', '今天天气很好。请')
    await waitFor(() => synthesize.mock.calls.length >= 1)
    expect(synthesize.mock.calls[0][0]).toBe('今天天气很好。')
    endStreamFollow('m-9', '今天天气很好。请收好')
    await waitFor(() => synthesize.mock.calls.length >= 2)
    expect(synthesize.mock.calls[1][0]).toBe('请收好')
    engines[0].finishAll()
    await waitFor(() => state.status === 'idle')
    expect(state.messageId).toBeNull()
  })

  it('手动朗读占用时不劫持：跟随不启动', () => {
    setAutoReadEnabled(true)
    speakMessage('m-1', '正在听这条。')
    startStreamFollow('m-9')
    const state = useSpeechPlaybackState()
    expect(state.messageId).toBe('m-1')
    expect(state.kind).toBe('message')
    stopAll()
  })

  it('feed 只对当前跟随的消息生效：别的消息喂不进去', async () => {
    setAutoReadEnabled(true)
    startStreamFollow('m-9')
    feedStream('m-别的', '别人的句子。')
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(synthesize).not.toHaveBeenCalled()
    stopAll()
  })

  it('endStream 对别的消息是空操作', async () => {
    setAutoReadEnabled(true)
    startStreamFollow('m-9')
    endStreamFollow('m-别的', '别人的残句')
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(synthesize).not.toHaveBeenCalled()
    stopAll()
  })

  it('没有用户手势时不发起合成：首次点击解锁并移除兜底监听，痕迹保留（P2-6/P3）', async () => {
    // 还原手势痕迹，模拟「开关已开时打开一个别的设备正在生成的会话」
    resetSpeechPlaybackForTest()
    localStorage.clear()
    localStorage.setItem('am.speech.auto-read', '1')
    setupOverrides()
    startStreamFollow('m-1')
    feedStream('m-1', '第一句。第二句。')
    await new Promise((resolve) => setTimeout(resolve, 20))
    // 没有手势痕迹：句子已记账但额度没花
    expect(synthesize).not.toHaveBeenCalled()
    const removeSpy = vi.spyOn(document, 'removeEventListener')
    // 页面上第一次点击（document 捕获阶段兜底监听）即解锁
    document.dispatchEvent(new Event('pointerdown'))
    await waitFor(() => synthesize.mock.calls.length >= 1)
    // 首次手势后三个兜底监听各恰好摘掉一次，不再等后续点击
    expect(removeSpy).toHaveBeenCalledTimes(3)
    expect(removeSpy).toHaveBeenCalledWith('pointerdown', unlockSpeechAudio, true)
    expect(removeSpy).toHaveBeenCalledWith('pointerup', unlockSpeechAudio, true)
    expect(removeSpy).toHaveBeenCalledWith('keydown', unlockSpeechAudio, true)
    removeSpy.mockRestore()
    engines[0].finishAll()
    stopAll()
    // 解锁痕迹保留：后续会话不再门控——喂一句直接开始合成，不需要再派发手势
    startStreamFollow('m-2')
    feedStream('m-2', '第一句。请查收')
    await waitFor(() => synthesize.mock.calls.length >= 2)
    expect(synthesize.mock.calls[1][0]).toBe('第一句。')
    engines[1].finishAll()
    stopAll()
  })

  it('触摸的 pointerup 也是激活手势：能解锁并摘掉兜底监听（P3）', async () => {
    // 按 HTML 规范触摸的激活触发事件是 pointerup（pointerdown 只对鼠标算
    // 激活事件）：触屏上首次触摸必须能解锁
    resetSpeechPlaybackForTest()
    localStorage.clear()
    localStorage.setItem('am.speech.auto-read', '1')
    setupOverrides()
    startStreamFollow('m-1')
    feedStream('m-1', '第一句。第二句。')
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(synthesize).not.toHaveBeenCalled()
    document.dispatchEvent(new Event('pointerup'))
    await waitFor(() => synthesize.mock.calls.length >= 1)
    engines[0].finishAll()
    stopAll()
  })

  it('解锁要等引擎确认 running 才摘监听；确认失败后再次手势仍能解锁（P3）', async () => {
    class GatedEngine extends FakeEngine {
      running = false
      unlockCount = 0
      unlock(): void {
        this.unlockCount += 1
      }
      isRunning(): boolean {
        return this.running
      }
    }
    const gated = new GatedEngine()
    resetSpeechPlaybackForTest()
    localStorage.clear()
    localStorage.setItem('am.speech.auto-read', '1')
    configureSpeechPlayback({
      engineFactory: () => gated,
      synthesize: (text, signal) => synthesize(text, signal),
    })
    startStreamFollow('m-1')
    feedStream('m-1', '第一句。')
    const removeSpy = vi.spyOn(document, 'removeEventListener')
    // 首次手势：解锁送达引擎，但引擎未确认 running（resume 被拒的替身），
    // 监听不许摘
    document.dispatchEvent(new Event('pointerdown'))
    await new Promise((resolve) => setTimeout(resolve, 30))
    expect(gated.unlockCount).toBe(1)
    expect(removeSpy).not.toHaveBeenCalled()
    // 监听还在：再次手势仍会送达解锁（修复前首次手势就摘掉了，永远卡死）
    document.dispatchEvent(new Event('keydown'))
    expect(gated.unlockCount).toBe(2)
    expect(removeSpy).not.toHaveBeenCalled()
    // 引擎确认 running 后才摘（手势触发立即复查）
    gated.running = true
    document.dispatchEvent(new Event('pointerdown'))
    await waitFor(() => removeSpy.mock.calls.length >= 3)
    expect(removeSpy).toHaveBeenCalledTimes(3)
    expect(removeSpy).toHaveBeenCalledWith('pointerdown', unlockSpeechAudio, true)
    expect(removeSpy).toHaveBeenCalledWith('pointerup', unlockSpeechAudio, true)
    expect(removeSpy).toHaveBeenCalledWith('keydown', unlockSpeechAudio, true)
    removeSpy.mockRestore()
    gated.finishAll()
    stopAll()
  })

  it('无手势且流以空内容结束时立即收尾，不吞掉下一次跟随（P3）', async () => {
    resetSpeechPlaybackForTest()
    localStorage.clear()
    localStorage.setItem('am.speech.auto-read', '1')
    setupOverrides()
    startStreamFollow('m-1')
    endStreamFollow('m-1', '')
    const state = useSpeechPlaybackState()
    // 空内容的流不必等手势：会话立刻收尾（修复前泵在等解锁，会话挂着）
    await waitFor(() => state.messageId === null && state.status === 'idle')
    expect(engines[0].disposeCount).toBeGreaterThanOrEqual(1)
    // 会话清空后新的跟随不再被吞；全程无手势，喂入后照旧等首次手势解锁
    startStreamFollow('m-2')
    feedStream('m-2', '第一句。请收')
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(synthesize).not.toHaveBeenCalled()
    document.dispatchEvent(new Event('pointerdown'))
    await waitFor(() => synthesize.mock.calls.length >= 1)
    expect(synthesize.mock.calls[0][0]).toBe('第一句。')
    engines[1].finishAll()
    stopAll()
  })

  it('确认 running 的轮询在会话结束后停止，不再空转', async () => {
    class NeverRunningEngine extends FakeEngine {
      isRunningCalls = 0
      isRunning(): boolean {
        this.isRunningCalls += 1
        return false
      }
    }
    const neverRunning = new NeverRunningEngine()
    resetSpeechPlaybackForTest()
    localStorage.clear()
    localStorage.setItem('am.speech.auto-read', '1')
    configureSpeechPlayback({
      engineFactory: () => neverRunning,
      synthesize: (text, signal) => synthesize(text, signal),
    })
    startStreamFollow('m-1')
    feedStream('m-1', '第一句。')
    // 首次手势：引擎始终不确认 running，兜底监听保留并开始轮询
    document.dispatchEvent(new Event('pointerdown'))
    await new Promise((resolve) => setTimeout(resolve, 350))
    expect(neverRunning.isRunningCalls).toBeGreaterThanOrEqual(2)
    // 会话自然收尾（messageId 清空）后轮询必须停：引擎已无上下文时
    // isRunning 恒为 false，无上限的轮询会空转到下一次手势。
    // 贴末尾的终止符留给 endStream 收尾，句子此时才入队合成
    endStreamFollow('m-1', '第一句。')
    await waitFor(() => neverRunning.scheduled.length >= 1)
    neverRunning.finishAll()
    await waitFor(() => useSpeechPlaybackState().messageId === null)
    // 先跨过一个轮询周期（清掉收尾前挂在计时器上的一次复查）再取基线
    await new Promise((resolve) => setTimeout(resolve, 250))
    const callsAtEnd = neverRunning.isRunningCalls
    await new Promise((resolve) => setTimeout(resolve, 400))
    expect(neverRunning.isRunningCalls).toBe(callsAtEnd)
    stopAll()
  })
})

describe('pcm 请求参数', () => {
  it('合成走 pcm 裸流（由 api/voice 决定，这里验证样例解码），引擎拿到 Float32', async () => {
    speakMessage('m-1', '解码。')
    await waitFor(() => engines[0]?.scheduled.length >= 1)
    const scheduled = engines[0].scheduled[0]
    expect(scheduled).toBeInstanceOf(Float32Array)
    // pcmResponse(16) → 16 个采样，值 500/32768
    expect(scheduled.length).toBe(16)
    expect(scheduled[0]).toBeCloseTo(500 / 32768, 5)
    expect(pcmBytesToFloat32(new Uint8Array(4)).length).toBe(2)
  })

  it('播放层把中断 signal 一并传给合成请求：停止朗读时在途请求被中断', async () => {
    speakMessage('m-1', '解码。')
    await waitFor(() => engines[0]?.scheduled.length >= 1)
    // 请求参数：第二个参数是播放器的中断源（停止时 abort 透传到 fetch）
    expect(synthesize.mock.calls[0][1]).toBeInstanceOf(AbortSignal)
    stopAll()
    expect(synthesize.mock.calls[0][1].aborted).toBe(true)
  })
})
