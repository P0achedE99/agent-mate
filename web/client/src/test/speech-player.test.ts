import { describe, expect, it, vi } from 'vitest'
import {
  SPEECH_SAMPLE_RATE,
  SpeechPlayer,
  createWebAudioEngine,
  pcmBytesToFloat32,
  type SpeechAudioEngine,
} from '@/lib/audio/speech'

/**
 * 朗读播放队列（G4）：假引擎 + 合成桩（不真实调用合成接口）。
 * 重点口径：串行请求（上一段读完才发下一段）、失败即停并可重试、
 * 流式喂入只在成句时入队、停止中断在途请求。
 */

/** 假音频引擎：schedule 立即返回（模拟时间轴排队），由测试手动放行「播完」 */
class FakeEngine implements SpeechAudioEngine {
  scheduled: Float32Array[] = []
  resetCount = 0
  disposeCount = 0
  pauseCount = 0
  resumeCount = 0
  /** 在播的段数：schedule 排上就 +1，finishAll 视为全部播完 */
  private playing = 0
  private idleWaiters: Array<() => void> = []

  schedule(samples: Float32Array): Promise<void> {
    this.scheduled.push(samples)
    this.playing += 1
    return Promise.resolve()
  }

  /** 所有已排上的音频播完；没有在播的立即返回 */
  whenIdle(): Promise<void> {
    if (this.playing === 0) return Promise.resolve()
    return new Promise<void>((resolve) => {
      this.idleWaiters.push(resolve)
    })
  }

  /** 让所有已排队的音频立即「播完」并放行 idle 等待 */
  finishAll() {
    this.playing = 0
    for (const resolve of this.idleWaiters.splice(0)) resolve()
  }

  async pause() {
    this.pauseCount += 1
  }

  async resume() {
    this.resumeCount += 1
  }

  reset() {
    this.resetCount += 1
    this.finishAll()
  }

  dispose() {
    this.disposeCount += 1
    this.reset()
  }
}

/** 用一段 PCM 字节构造流式 Response（模拟服务端的分块音频流） */
function pcmResponse(chunks: Uint8Array[]): Response {
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(chunk)
      controller.close()
    },
  })
  return new Response(stream, {
    status: 200,
    headers: { 'Content-Type': 'audio/pcm', 'X-Audio-Format': 'pcm_s16le_24000_mono' },
  })
}

/**
 * 第 deferAt 块的排段结果由测试控制的引擎：模拟排段「延迟拒绝」——
 * 排段调用已受理，但拒绝在泵推进到后续句子之后才浮出水面。
 */
class DeferredScheduleEngine extends FakeEngine {
  private deferredReject: ((reason?: unknown) => void) | null = null
  constructor(private readonly deferAt: number) {
    super()
  }
  override schedule(samples: Float32Array): Promise<void> {
    const settled = super.schedule(samples)
    if (this.scheduled.length === this.deferAt) {
      return new Promise((_resolve, reject) => {
        this.deferredReject = reject
      })
    }
    return settled
  }
  rejectDeferred(): void {
    this.deferredReject?.(new Error('排段失败'))
  }
}

/** 单音节 PCM：n 个 16 位采样，采样值固定 */
function pcmBytes(sampleCount: number, value = 1000): Uint8Array {
  const bytes = new Uint8Array(sampleCount * 2)
  const view = new DataView(bytes.buffer)
  for (let i = 0; i < sampleCount; i += 1) view.setInt16(i * 2, value, true)
  return bytes
}

/** 单次响应桩：返回一段固定 PCM 流 */
function drainOnce(chunks: Uint8Array[]): () => Promise<Response> {
  return () => Promise.resolve(pcmResponse(chunks))
}

async function waitFor(condition: () => boolean, timeoutMs = 1000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (!condition()) {
    if (Date.now() > deadline) throw new Error('等待超时')
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
}

/** flush 微任务：让 pumpLoop 推进到下一个 await 点 */
async function micro() {
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
}

/**
 * 构造已解锁的播放器：手动朗读入口在真实页面里是点击回调（手势），
 * 这里除「手势门控」用例外都按已解锁构造
 */
function makePlayer(options: ConstructorParameters<typeof SpeechPlayer>[0]): SpeechPlayer {
  const player = new SpeechPlayer(options)
  player.unlock()
  return player
}

describe('pcmBytesToFloat32：16 位小端解码', () => {
  it('按 int16 归一化到 [-1, 1)，奇数字节丢尾', () => {
    expect(pcmBytesToFloat32(new Uint8Array([0, 0]))).toEqual(new Float32Array([0]))
    expect(pcmBytesToFloat32(new Uint8Array([0xff, 0x7f]))[0]).toBeCloseTo(32767 / 32768, 5)
    expect(pcmBytesToFloat32(new Uint8Array([0xfe, 0xff]))[0]).toBeCloseTo(-2 / 32768, 5)
    // 3 字节只解出 1 个采样
    expect(pcmBytesToFloat32(new Uint8Array([1, 0, 2])).length).toBe(1)
  })
})

describe('SpeechPlayer：整篇朗读', () => {
  it('多句串行：上一段的响应体读完（音频排上时间轴）才发下一段请求', async () => {
    const engine = new FakeEngine()
    // 用对象持有闭包赋值，绕开 TS 对「仅在回调内赋值」变量的 never 收窄
    const gate: { closeFirstStream: (() => void) | null } = { closeFirstStream: null }
    const synthesize = vi.fn(async (_text: string) => {
      // 第一句的响应体不结束（流不关闭）：模拟慢速合成流
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              gate.closeFirstStream = () => controller.close()
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => engine.scheduled.length > 0)
    // 第一句的音频已排上时间轴，但它的响应体还没读完：第二句不该发出（串行口径）
    expect(synthesize.mock.calls.length).toBe(1)
    gate.closeFirstStream?.()
    await waitFor(() => synthesize.mock.calls.length >= 3)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第二句。',
      '第三句。',
    ])
    // 播完全部 → idle：先等三段音频都排上时间轴，再放行「播完」
    await waitFor(() => engine.scheduled.length >= 3)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('合成失败即停：不再请求后续句子，onError 上报，剩余句子留在 retryFrom', async () => {
    const engine = new FakeEngine()
    const onError = vi.fn()
    const synthesize = vi.fn(async (text: string) => {
      if (text === '第二句。') throw new Error('合成渠道不可用')
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4, callbacks: { onError } })
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => player.status === 'error')
    expect(onError).toHaveBeenCalledTimes(1)
    // 失败后第三句不再请求
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual(['第一句。', '第二句。'])
    expect(player.retryFrom).toEqual(['第二句。', '第三句。'])
  })

  it('重试：从失败句开始重新入队并继续', async () => {
    const engine = new FakeEngine()
    let failNext = true
    const synthesize = vi.fn(async (_text: string) => {
      if (failNext) {
        failNext = false
        throw new Error('429')
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await waitFor(() => player.status === 'error')
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 3)
    await waitFor(() => engine.scheduled.length >= 2)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第一句。',
      '第二句。',
    ])
  })

  it('onSegmentStart 按 1 起序号上报每句开头', async () => {
    const engine = new FakeEngine()
    const onSegmentStart = vi.fn()
    const player = makePlayer({
      synthesize: drainOnce([pcmBytes(4)]),
      engine,
      chunkSamples: 4,
      callbacks: { onSegmentStart },
    })
    player.speak('甲。乙。')
    await waitFor(() => onSegmentStart.mock.calls.length >= 2)
    await waitFor(() => engine.scheduled.length >= 2)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    expect(onSegmentStart.mock.calls.map((call) => call[0].index)).toEqual([1, 2])
    expect(onSegmentStart.mock.calls.map((call) => call[0].text)).toEqual(['甲。', '乙。'])
  })

  it('stop：中断在途请求（signal aborted）、清队列、引擎复位并回到空闲', async () => {
    const engine = new FakeEngine()
    const observed: { signal: AbortSignal | null } = { signal: null }
    const synthesize = vi.fn((_text: string, signal: AbortSignal) => {
      observed.signal = signal
      // 永不完成的响应体：模拟慢流
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(pcmBytes(4))
          // 不 close，读第二块时挂起
        },
      })
      return Promise.resolve(new Response(stream))
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await micro()
    player.stop()
    expect(observed.signal?.aborted).toBe(true)
    expect(engine.resetCount).toBeGreaterThanOrEqual(1)
    expect(player.status).toBe('idle')
    expect(player.retryFrom).toEqual([])
    engine.finishAll()
  })
})

describe('SpeechPlayer：边生成边朗读喂入', () => {
  it('未成句的残句不入队，出现终止符才请求合成', async () => {
    const engine = new FakeEngine()
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('今天天气')
    await micro()
    expect(synthesize).not.toHaveBeenCalled()
    // 贴着待处理文本末尾的终止符留给后续增量（后面可能是「很好」也可能
    // 是「很坏」之外的其他字符），再多喂一个字符后整句才安全提交
    player.feed('今天天气很好。请收好')
    await waitFor(() => synthesize.mock.calls.length === 1)
    expect(synthesize.mock.calls[0][0]).toBe('今天天气很好。')
  })

  it('成句后的新增文本只切增量，不重复请求已消费的部分', async () => {
    const engine = new FakeEngine()
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('第一句。第二')
    await waitFor(() => synthesize.mock.calls.length === 1)
    player.feed('第一句。第二句很')
    player.feed('第一句。第二句很长。请')
    await waitFor(() => synthesize.mock.calls.length === 2)
    expect(synthesize.mock.calls[1][0]).toBe('第二句很长。')
  })

  it('endStream 把残句收尾，队列排空后回到 idle', async () => {
    const engine = new FakeEngine()
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('第一句。还有残句')
    await waitFor(() => synthesize.mock.calls.length === 1)
    player.endStream('第一句。还有残句没读完')
    await waitFor(() => synthesize.mock.calls.length === 2)
    expect(synthesize.mock.calls[1][0]).toBe('还有残句没读完')
    await waitFor(() => engine.scheduled.length >= 2)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('endStream 时没有任何剩余文本也正常收尾', async () => {
    const engine = new FakeEngine()
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('全部成句。')
    // 贴着待处理文本末尾的终止符留给 endStream 收尾，feed 本身不请求
    await new Promise((resolve) => setTimeout(resolve, 10))
    expect(synthesize).not.toHaveBeenCalled()
    player.endStream('全部成句。')
    await waitFor(() => synthesize.mock.calls.length === 1)
    expect(synthesize.mock.calls[0][0]).toBe('全部成句。')
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    expect(synthesize).toHaveBeenCalledTimes(1)
  })

  it('流式中的失败同样即停并上报错误', async () => {
    const engine = new FakeEngine()
    const onError = vi.fn()
    const synthesize = vi.fn(async (_text: string) => {
      throw new Error('网络中断')
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4, callbacks: { onError } })
    player.beginStream()
    player.feed('第一句。第二句。')
    await waitFor(() => player.status === 'error')
    expect(onError).toHaveBeenCalledTimes(1)
    expect(synthesize).toHaveBeenCalledTimes(1)
    engine.finishAll()
  })

  it('流式失败后 retry 从失败句续播，后续喂入继续记账', async () => {
    const engine = new FakeEngine()
    let failNext = true
    const synthesize = vi.fn(async (_text: string) => {
      if (failNext) {
        failNext = false
        throw new Error('429')
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    // 贴末尾的「第三句。」留给下一次 feed：失败时已提交的是前两句
    player.feed('第一句。第二句。第三句。')
    await waitFor(() => player.status === 'error')
    expect(player.retryFrom).toEqual(['第一句。', '第二句。'])
    // 生成还在推进：新成句继续喂入（第四句尚未成句，仍是残句）
    player.feed('第一句。第二句。第三句。第四句还在生成')
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 4)
    // 失败句续播在队首，失败期间新喂入的「第三句」排在续播句之后
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次
      '第一句。',
      '第二句。',
      '第三句。',
    ])
    player.endStream('第一句。第二句。第三句。第四句还在生成')
    // 收尾时残句（第四句）排在续播句之后读完
    await waitFor(() => synthesize.mock.calls.length >= 5)
    expect(synthesize.mock.calls[4][0]).toBe('第四句还在生成')
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    expect(synthesize).toHaveBeenCalledTimes(5)
  })

  it('流式失败后不重试、生成直接结束：endStream 自愈从失败句读完', async () => {
    const engine = new FakeEngine()
    let failNext = true
    const synthesize = vi.fn(async (_text: string) => {
      if (failNext) {
        failNext = false
        throw new Error('429')
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('第一句。结尾句。')
    await waitFor(() => player.status === 'error')
    player.endStream('第一句。结尾句。')
    await waitFor(() => synthesize.mock.calls.length >= 3)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次
      '第一句。',
      '结尾句。',
    ])
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })
})

describe('SpeechPlayer：合成限流与手势解锁', () => {
  /** 记录积压秒数的假引擎：播放进度由测试手动推进 */
  class HeadroomEngine extends FakeEngine {
    queuedSamples = 0
    override schedule(samples: Float32Array): Promise<void> {
      this.queuedSamples += samples.length
      return super.schedule(samples)
    }
    queuedSeconds(): number {
      return this.queuedSamples / SPEECH_SAMPLE_RATE
    }
  }

  it('时间轴积压超过阈值时暂缓取下一句，播放追上后再合成（P2-1）', async () => {
    const engine = new HeadroomEngine()
    // 每句 7 秒：两句排上时间轴后积压 14 秒 > 12 秒阈值
    const synthesize = vi.fn(async (_text: string) =>
      pcmResponse([pcmBytes(SPEECH_SAMPLE_RATE * 7)]),
    )
    const player = makePlayer({ synthesize, engine, chunkSamples: SPEECH_SAMPLE_RATE * 7 })
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => synthesize.mock.calls.length === 2)
    await new Promise((resolve) => setTimeout(resolve, 300))
    // 积压 14 秒超过阈值：第三句暂缓，额度没有提前花掉
    expect(synthesize.mock.calls.length).toBe(2)
    // 播放追上（积压清零）：第三句继续
    engine.queuedSamples = 0
    await waitFor(() => synthesize.mock.calls.length === 3)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('没有用户手势（unlock）时不发起合成，解锁后才开始（P2-6）', async () => {
    const engine = new FakeEngine()
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(synthesize).not.toHaveBeenCalled()
    // 解锁（用户在真实引擎上还会同步创建 AudioContext 并 resume）
    player.unlock()
    await waitFor(() => synthesize.mock.calls.length >= 1)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })
})

describe('SpeechPlayer：暂停期间的失败恢复与失败撤段', () => {
  it('暂停期间在途响应体断开：retry 清掉暂停标记并恢复播放（P2-2）', async () => {
    const engine = new FakeEngine()
    let breakStream: (() => void) | null = null
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              breakStream = () => controller.error(new Error('响应体中断'))
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await waitFor(() => engine.scheduled.length >= 1)
    await player.pause()
    breakStream!()
    await waitFor(() => player.status === 'error')
    // 重试恢复播放：暂停标记被清掉（引擎也恢复），第二句照常请求
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 2)
    expect(engine.resumeCount).toBeGreaterThanOrEqual(1)
    expect(player.status).toBe('speaking')
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('暂停期间失败后 endStream 自愈同样清掉暂停标记（P2-2）', async () => {
    const engine = new FakeEngine()
    let breakStream: (() => void) | null = null
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              breakStream = () => controller.error(new Error('响应体中断'))
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.beginStream()
    player.feed('第一句。还有残句')
    await waitFor(() => engine.scheduled.length >= 1)
    await player.pause()
    breakStream!()
    await waitFor(() => player.status === 'error')
    player.endStream('第一句。还有残句没读完')
    await waitFor(() => synthesize.mock.calls.length >= 2)
    expect(engine.resumeCount).toBeGreaterThanOrEqual(1)
    expect(player.status).toBe('speaking')
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('响应体中途断开：撤掉已排未播的段，重试不重复半句（P3）', async () => {
    class RollbackEngine extends FakeEngine {
      rollbackCount = 0
      markTimeline(): unknown {
        return { scheduled: this.scheduled.length }
      }
      rollbackTimeline(): void {
        this.rollbackCount += 1
      }
    }
    const engine = new RollbackEngine()
    let breakStream: (() => void) | null = null
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              // 排上两段后流从中间断开
              controller.enqueue(pcmBytes(4))
              controller.enqueue(pcmBytes(4))
              breakStream = () => controller.error(new Error('响应体中断'))
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    // 先让两段都排上时间轴，再让流从中间断开
    await waitFor(() => engine.scheduled.length >= 2)
    breakStream!()
    await waitFor(() => player.status === 'error')
    expect(engine.rollbackCount).toBe(1)
    // 失败句与剩余句子都进重试账本；重试只补合成这两句（计费红线）
    expect(player.retryFrom).toEqual(['第一句。', '第二句。'])
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 3)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次
      '第一句。',
      '第二句。',
    ])
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('排段延迟拒绝：在途句只合成一次，重试只补真正失败的句子（计费红线）', async () => {
    // 播放器对排段失败会记一条 console.error（预期路径）：测试里静音
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    // 第一句共 2 块，第 2 块延迟拒绝：失败浮出水面时泵已推进到第二句（在途）
    const engine = new DeferredScheduleEngine(2)
    let closeSecondStream: (() => void) | null = null
    const synthesize = vi.fn(async (text: string) => {
      if (text === '第一句。') return pcmResponse([pcmBytes(4), pcmBytes(4)])
      // 第二句的响应体挂着不结束：让「在途」状态稳定存在
      if (text === '第二句。' && synthesize.mock.calls.length === 2) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              closeSecondStream = () => controller.close()
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => engine.scheduled.length >= 2)
    engine.rejectDeferred()
    await waitFor(() => player.status === 'error')
    // 在途句（第二句）的请求已经发出、音频会照常排上时间轴播出来：不进重试
    // 账本——收进账本的话重试会对同一句话合成两次（计费红线）。修复前账本
    // 是 ['第一句。', '第二句。', '第三句。']，重试序列里第二句出现两次
    expect(player.retryFrom).toEqual(['第一句。', '第三句。'])
    // 在途响应体随后读完：泵在失败处退出，账本保持原样（修复前此时第二句被追加到末尾）
    closeSecondStream!()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(player.retryFrom).toEqual(['第一句。', '第三句。'])
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 4)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次（第 2 块排段被拒，合成本身没产出完整音频）
      '第二句。', // 在途那次：正常完成，不重合成
      '第一句。', // 重试只补失败句
      '第三句。',
    ])
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    errorSpy.mockRestore()
  })

  it('暂停中失败后 resume 不再回到 speaking：失败只能重试或 endStream 自愈', async () => {
    // 播放器对排段失败会记一条 console.error（预期路径）：测试里静音
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const engine = new DeferredScheduleEngine(1)
    // 第一句的响应体挂着不结束：排段失败浮出时泵一定还在第一句的在途合成里
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              // 不 close：保持第一句在途
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await waitFor(() => engine.scheduled.length >= 1)
    await player.pause()
    expect(player.status).toBe('paused')
    engine.rejectDeferred()
    await waitFor(() => player.status === 'error')
    // 失败句 + 队列剩余进账本；第二句还没合成过，重试时会补上
    expect(player.retryFrom).toEqual(['第一句。', '第二句。'])
    // 修复前：resume 把状态带成 speaking，但泵已在失败处退出，永远卡住
    await player.resume()
    expect(player.status).toBe('error')
    errorSpy.mockRestore()
  })

  it('真实引擎回滚重试：重试块排在仍在播的已起播块之后，时间轴不重叠（P2）', async () => {
    // 只实现 createWebAudioEngine 用到的最小 AudioContext 表面
    class FakeAudioBufferSourceNode {
      buffer: FakeAudioBuffer | null = null
      onended: (() => void) | null = null
      startedAt: number | null = null
      stopped = false
      start(when: number) {
        this.startedAt = when
      }
      stop() {
        this.stopped = true
      }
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

    const context = new FakeAudioContext()
    const engine = createWebAudioEngine(() => context as unknown as AudioContext)
    // 每块 0.5 秒：时间刻度好算（首块 0.05 起、0.55 止）
    const chunkSamples = SPEECH_SAMPLE_RATE / 2
    let breakStream: (() => void) | null = null
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              // 第一句排上两块后流从中间断开
              controller.enqueue(pcmBytes(chunkSamples))
              controller.enqueue(pcmBytes(chunkSamples))
              breakStream = () => controller.error(new Error('响应体中断'))
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(chunkSamples)])
    })
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples })
    player.unlock()
    player.speak('第一句。第二句。')
    const started = () => context.sources.filter((source) => source.startedAt !== null)
    await waitFor(() => started().length >= 2)
    // 时间推进过第一块的起点：第一块已在播（回滚保留），第二块还没起播（回滚掐掉）
    context.currentTime = 0.2
    breakStream!()
    await waitFor(() => player.status === 'error')
    player.retry()
    await waitFor(() => started().length >= 4)
    // 没被掐掉的源按起播顺序两两不重叠：重试块紧接第一块的结束时刻，
    // 而不是回到快照起点（已在过去）叠着播
    const kept = started()
      .filter((source) => !source.stopped)
      .sort((a, b) => a.startedAt! - b.startedAt!)
    expect(kept.length).toBe(3)
    for (let i = 1; i < kept.length; i += 1) {
      const prevEnd = kept[i - 1].startedAt! + kept[i - 1].buffer!.duration
      expect(prevEnd).toBeLessThanOrEqual(kept[i].startedAt! + 1e-6)
    }
    player.dispose()
  })

  it('时间轴排段失败：记一条错误并停止本次朗读，不再静默吞掉（P3）', async () => {
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const onError = vi.fn()
    const engine = new FakeEngine()
    engine.schedule = async () => {
      throw new Error('音频设备异常')
    }
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = makePlayer({ synthesize, engine, chunkSamples: 4, callbacks: { onError } })
    player.speak('第一句。第二句。')
    await waitFor(() => player.status === 'error')
    expect(onError).toHaveBeenCalledTimes(1)
    expect(errorSpy).toHaveBeenCalled()
    // 失败句与队列剩余都进了重试账本
    expect(player.retryFrom).toEqual(['第一句。', '第二句。'])
    errorSpy.mockRestore()
  })

  it('自然播完：AudioContext 被释放（引擎 dispose），不留闲置上下文（P3）', async () => {
    const engine = new FakeEngine()
    const player = makePlayer({ synthesize: drainOnce([pcmBytes(4)]), engine, chunkSamples: 4 })
    player.speak('第一句。')
    await waitFor(() => engine.scheduled.length >= 1)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    expect(engine.disposeCount).toBeGreaterThanOrEqual(1)
  })

  it('自然播完后再 unlock：不透传给已释放的引擎，不新建 AudioContext（真实引擎 + 假 AudioContext）', async () => {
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

    const context = new FakeAudioContext()
    let created = 0
    const engine = createWebAudioEngine(() => {
      created += 1
      return context as unknown as AudioContext
    })
    const player = new SpeechPlayer({
      synthesize: drainOnce([pcmBytes(4)]),
      engine,
      chunkSamples: 4,
    })
    player.unlock()
    player.speak('第一句。')
    await waitFor(() => context.sources.length >= 1)
    // 假源的 onended 不会自己触发：手动放行「播完」，让会话自然收尾
    for (const source of context.sources) source.onended?.()
    await waitFor(() => player.status === 'idle')
    expect(created).toBe(1)
    expect(context.state).toBe('closed')
    // 收尾后用户再点「自动朗读开关」/通话入口（都会走 unlock）：引擎已
    // dispose、上下文已置空，再透传会新建一个没人关闭的 running 上下文。
    // 修复前这里 created 变成 2，且新上下文一直 running 到下次会话或卸载
    player.unlock()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(created).toBe(1)
    expect(context.state).toBe('closed')
  })
})

describe('SpeechPlayer：暂停与继续', () => {
  it('pause 挂起引擎并进入 paused；resume 恢复为 speaking', async () => {
    const engine = new FakeEngine()
    const player = makePlayer({ synthesize: drainOnce([pcmBytes(4)]), engine, chunkSamples: 4 })
    player.speak('第一句。')
    await waitFor(() => engine.scheduled.length >= 1)
    await player.pause()
    expect(engine.pauseCount).toBe(1)
    expect(player.status).toBe('paused')
    await player.resume()
    expect(engine.resumeCount).toBe(1)
    expect(player.status).toBe('speaking')
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })

  it('空闲（播完）后暂停是空操作，不会把状态带偏', async () => {
    const engine = new FakeEngine()
    const player = makePlayer({ synthesize: drainOnce([pcmBytes(4)]), engine, chunkSamples: 4 })
    player.speak('第一句。')
    await waitFor(() => engine.scheduled.length >= 1)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
    await player.pause()
    expect(player.status).toBe('idle')
    expect(engine.pauseCount).toBe(0)
  })

  it('暂停期间不发起下一段请求（先于下一句请求前拦住）', async () => {
    const engine = new FakeEngine()
    // 第一句的响应体先不结束：暂停落在在途流的中间，时序确定
    let closeFirstStream: (() => void) | null = null
    const synthesize = vi.fn(async (_text: string) => {
      if (synthesize.mock.calls.length === 1) {
        return new Response(
          new ReadableStream<Uint8Array>({
            start(controller) {
              controller.enqueue(pcmBytes(4))
              closeFirstStream = () => controller.close()
            },
          }),
        )
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = makePlayer({ synthesize, engine, chunkSamples: 4 })
    player.speak('第一句。第二句。')
    await waitFor(() => synthesize.mock.calls.length === 1)
    await player.pause()
    // 第一句的音频播完、在途响应体也结束：暂停中仍不发第二句的请求
    engine.finishAll()
    closeFirstStream!()
    await micro()
    expect(synthesize.mock.calls.length).toBe(1)
    await player.resume()
    await waitFor(() => synthesize.mock.calls.length === 2)
    engine.finishAll()
    await waitFor(() => player.status === 'idle')
  })
})
