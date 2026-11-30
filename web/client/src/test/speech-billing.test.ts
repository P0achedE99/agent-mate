import { describe, expect, it, vi } from 'vitest'
import { SpeechPlayer, createWebAudioEngine, type SpeechAudioEngine } from '@/lib/audio/speech'

/**
 * 计费红线（真实引擎 + 假 AudioContext，不调用按次计费的合成接口）：
 * 断言各场景下的合成调用序列——任何一条路径都不得对「合成已正常完成」的
 * 句子再合成一次。失败句（合成抛错 / 排段被拒、没有完整音频）允许重试。
 */

/** 只实现 createWebAudioEngine 用到的最小 AudioContext 表面 */
class FakeAudioBufferSourceNode {
  buffer: { duration: number } | null = null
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

function pcmBytes(sampleCount: number): Uint8Array {
  const bytes = new Uint8Array(sampleCount * 2)
  const view = new DataView(bytes.buffer)
  for (let i = 0; i < sampleCount; i += 1) view.setInt16(i * 2, 1000, true)
  return bytes
}

function pcmResponse(byteChunks: Uint8Array[]): Response {
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of byteChunks) controller.enqueue(chunk)
      controller.close()
    },
  })
  return new Response(stream)
}

/** 响应体先交付全部字节，之后一直挂着（由测试择机关闭），让该句保持在途 */
function heldResponse(byteChunks: Uint8Array[], onClose: (close: () => void) => void): Response {
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of byteChunks) controller.enqueue(chunk)
      onClose(() => controller.close())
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

describe('计费红线：合成调用序列（真实引擎 + 假 AudioContext）', () => {
  it('正常三句：每句恰好合成一次', async () => {
    const context = new FakeAudioContext()
    const engine = createWebAudioEngine(() => context as unknown as AudioContext)
    const synthesize = vi.fn(async (_text: string) => pcmResponse([pcmBytes(4)]))
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: 4 })
    player.unlock()
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => synthesize.mock.calls.length >= 3)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第二句。',
      '第三句。',
    ])
    player.dispose()
  })

  it('第二句失败后重试：只补失败句与剩余句，成功句不重合成', async () => {
    const context = new FakeAudioContext()
    const engine = createWebAudioEngine(() => context as unknown as AudioContext)
    const synthesize = vi.fn(async (text: string) => {
      if (text === '第二句。' && !synthesize.mock.calls.slice(0, -1).some((c) => c[0] === text)) {
        throw new Error('合成渠道不可用')
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: 4 })
    player.unlock()
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => player.status === 'error')
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 4)
    // 第二句的第一次合成抛错、没有产出音频，重试它是必要的；已合成成功的
    // 第一句绝不出现第二次
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第二句。', // 失败那次
      '第二句。', // 重试
      '第三句。',
    ])
    player.dispose()
  })

  it('排段延迟拒绝：在途句只合成一次，重试序列里没有句子合成两次', async () => {
    // 播放器对排段失败会记一条 console.error（预期路径）：测试里静音
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    const context = new FakeAudioContext()
    const base = createWebAudioEngine(() => context as unknown as AudioContext)
    // 第 2 次排段（第一句的第 2 块）延迟拒绝：拒绝时机由测试控制，
    // 保证它浮出水面时泵已推进到下一句的在途合成
    let rejectDeferred: ((error: unknown) => void) | null = null
    let scheduleCalls = 0
    const engine: SpeechAudioEngine = {
      ...base,
      schedule(samples, mark) {
        scheduleCalls += 1
        if (scheduleCalls === 2) {
          return new Promise((_resolve, reject) => {
            rejectDeferred = reject
          })
        }
        return base.schedule(samples, mark)
      },
    }
    let closeSecondStream: (() => void) | null = null
    const synthesize = vi.fn(async (text: string) => {
      if (text === '第一句。') return pcmResponse([pcmBytes(4), pcmBytes(4)])
      // 第二句的响应体挂着：拒绝浮出时它稳定保持在途
      if (text === '第二句。') {
        return heldResponse([pcmBytes(4)], (close) => {
          closeSecondStream = close
        })
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: 4 })
    player.unlock()
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => synthesize.mock.calls.length >= 2)
    rejectDeferred!(new Error('排段失败'))
    await waitFor(() => player.status === 'error')
    // 在途句（第二句）合成正常完成、音频照常排上时间轴：不进重试账本。
    // 修复前它在账本里，重试时被再合成一次（序列里第二句出现两次）
    expect(player.retryFrom).toEqual(['第一句。', '第三句。'])
    closeSecondStream!()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(player.retryFrom).toEqual(['第一句。', '第三句。'])
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 4)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次（排段被拒）
      '第二句。', // 在途那次：正常完成，只此一次
      '第一句。', // 重试
      '第三句。',
    ])
    player.dispose()
    errorSpy.mockRestore()
  })

  it('连续两次失败：每次都只重试失败句，成功句不重合成', async () => {
    const context = new FakeAudioContext()
    const engine = createWebAudioEngine(() => context as unknown as AudioContext)
    const synthesize = vi.fn(async (text: string) => {
      // 第二句前两次合成抛错（重试再失败一次），第三次成功。
      // mock.calls 在进入实现前已记入当前调用，所以阈值是 3
      if (text === '第二句。' && synthesize.mock.calls.filter((c) => c[0] === text).length < 3) {
        throw new Error('合成渠道不可用')
      }
      return pcmResponse([pcmBytes(4)])
    })
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: 4 })
    player.unlock()
    player.speak('第一句。第二句。第三句。')
    await waitFor(() => player.status === 'error')
    player.retry()
    await waitFor(() => player.status === 'error')
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 5)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第二句。', // 失败
      '第二句。', // 重试再失败
      '第二句。', // 重试成功
      '第三句。',
    ])
    player.dispose()
  })
})
