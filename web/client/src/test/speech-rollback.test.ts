import { describe, expect, it, vi } from 'vitest'
import { SPEECH_SAMPLE_RATE, SpeechPlayer, createWebAudioEngine } from '@/lib/audio/speech'

/**
 * 回滚按句子归属判定（真实引擎 + 假 AudioContext，不碰真实音频设备）。
 *
 * 背景：失败句取标记后，同句可能还有块挂在排段链条 / 上下文恢复等待里、
 * 没进时间轴；响应体中途断开时回滚必须按「句子令牌」判定——只掐令牌相同
 * 且未起播的块，上一句的块和已起播的半块都不能误伤；回滚之后才进 schedule
 * 的迟到块要凭令牌整块丢弃，重试才不会把同一块播两遍。
 */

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
  /** copyToChannel 存下的采样：用采样值区分块属于哪一句 */
  samples: Float32Array | null = null
  constructor(
    readonly numberOfChannels: number,
    readonly length: number,
    readonly sampleRate: number,
  ) {}
  get duration(): number {
    return this.length / this.sampleRate
  }
  copyToChannel(samples: Float32Array): void {
    this.samples = samples
  }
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

/** 每块 0.5 秒：时间刻度好算（首块 0.05 起） */
const CHUNK_SAMPLES = SPEECH_SAMPLE_RATE / 2

function pcmBytes(sampleCount: number, value: number): Uint8Array {
  const bytes = new Uint8Array(sampleCount * 2)
  const view = new DataView(bytes.buffer)
  for (let i = 0; i < sampleCount; i += 1) view.setInt16(i * 2, value, true)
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

/** 正常交付全部字节后由测试择机从中间弄断的响应（模拟断流） */
function breakingResponse(
  byteChunks: Uint8Array[],
  onReady: (breakStream: () => void) => void,
): Response {
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of byteChunks) controller.enqueue(chunk)
      onReady(() => controller.error(new Error('响应体中断')))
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

/** 采样值还原成 int16（pcmBytes 写入的标记值），用来识别块属于哪一句 */
function sampleValue(source: FakeAudioBufferSourceNode): number {
  return Math.round(source.buffer!.samples![0] * 32768)
}

/**
 * 场景装置：第一句全部块「一次到齐」（单个字节分块含全部采样，排段任务
 * 全部挂上链条），第二句排上首块后中途断流。返回现场供断言。
 */
async function brokenSecondSentence(prevBytes: Uint8Array[]) {
  const context = new FakeAudioContext()
  const engine = createWebAudioEngine(() => context as unknown as AudioContext)
  const gate: { breakStream: (() => void) | null } = { breakStream: null }
  const synthesize = vi.fn(async (text: string) => {
    if (text === '第一句。') return pcmResponse(prevBytes)
    if (text === '第二句。') {
      return breakingResponse([pcmBytes(CHUNK_SAMPLES, 2000)], (breakStream) => {
        gate.breakStream = breakStream
      })
    }
    return pcmResponse([pcmBytes(CHUNK_SAMPLES, 3000)])
  })
  const player = new SpeechPlayer({ synthesize, engine, chunkSamples: CHUNK_SAMPLES })
  player.unlock()
  player.speak('第一句。第二句。')
  const started = () => context.sources.filter((source) => source.startedAt !== null)
  // 第一句的全部块 + 第二句首块都起排后才弄断：回滚确实有事可做
  const prevChunks = Math.ceil(
    prevBytes.reduce((total, bytes) => total + bytes.length / 2, 0) / CHUNK_SAMPLES,
  )
  await waitFor(() => started().length >= prevChunks + 1)
  // 时间推进过第一句首块的起点：上一句只有首块在播，尾块都未起播（修复前正是它们被掐）
  context.currentTime = 0.2
  gate.breakStream!()
  await waitFor(() => player.status === 'error')
  return { context, synthesize, player, started, prevChunks }
}

describe('失败回滚按句子归属判定（真实引擎 + 假 AudioContext）', () => {
  it.each([
    {
      name: '上一句 3 块一次到齐',
      bytes: 3 * CHUNK_SAMPLES * 2,
    },
    {
      name: '上一句一次读入含 2.5 块的字节',
      bytes: Math.floor(2.5 * CHUNK_SAMPLES) * 2,
    },
    {
      name: '上一句 5 块一次到齐',
      bytes: 5 * CHUNK_SAMPLES * 2,
    },
  ])('$name，第二句中途断流回滚：上一句的块一个都不被掐掉', async ({ bytes }) => {
    const { context, synthesize, player, started, prevChunks } = await brokenSecondSentence([
      pcmBytes(bytes / 2, 1000),
    ])
    const stoppedValues = context.sources.filter((source) => source.stopped).map(sampleValue)
    // 只掐第二句自己的首块（值 2000），上一句的尾块（值 1000）全部完好：
    // 修复前它们不在标记快照里，被当成「标记之后、未起播」掐掉
    expect(stoppedValues).toEqual([2000])
    expect(
      context.sources
        .filter((source) => sampleValue(source) === 1000)
        .every((source) => !source.stopped),
    ).toBe(true)
    // 计费红线：只重合成失败的那一句，上一句不重合成
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 3)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。',
      '第二句。',
      '第二句。',
    ])
    // 重试块落在时间轴后再做不重叠断言：上一句全部块 + 第二句首块（被掐但
    // 已 start）+ 重试块都到位，否则断言时重试块可能还没排上，结果看时序
    await waitFor(() => started().length >= prevChunks + 2)
    // 重试块排在仍在播的保留块之后，时间轴不重叠
    const kept = started()
      .filter((source) => !source.stopped)
      .sort((a, b) => a.startedAt! - b.startedAt!)
    expect(kept.length).toBe(context.sources.length - 1)
    for (let i = 1; i < kept.length; i += 1) {
      const prevEnd = kept[i - 1].startedAt! + kept[i - 1].buffer!.duration
      expect(prevEnd).toBeLessThanOrEqual(kept[i].startedAt! + 1e-6)
    }
    player.dispose()
  })

  it('排段还挂在上下文恢复等待里时回滚：迟到的块整块丢弃，重试只播一份', async () => {
    // 恢复等待可控的假上下文：resume 返回挂起的 Promise，测试择机放行，
    // 借此把排段任务钉在「await resume()」窗口里
    class GatedResumeContext extends FakeAudioContext {
      pendingResumes: Array<() => void> = []
      override async resume() {
        if (this.state === 'running') return
        await new Promise<void>((resolve) => {
          this.pendingResumes.push(resolve)
        })
        this.state = 'running'
      }
      flushResumes() {
        for (const resolve of this.pendingResumes.splice(0)) resolve()
      }
    }

    const context = new GatedResumeContext()
    const engine = createWebAudioEngine(() => context as unknown as AudioContext)
    const gate: { breakStream: (() => void) | null } = { breakStream: null }
    const synthesize = vi.fn(async (text: string) => {
      if (text === '第一句。') {
        // 只有第一次合成从中间断流；重试给完整响应，泵才能继续读第二句
        if (synthesize.mock.calls.length === 1) {
          return breakingResponse([pcmBytes(CHUNK_SAMPLES, 1000), pcmBytes(CHUNK_SAMPLES, 1000)], (breakStream) => {
            gate.breakStream = breakStream
          })
        }
        return pcmResponse([pcmBytes(CHUNK_SAMPLES, 1000), pcmBytes(CHUNK_SAMPLES, 1000)])
      }
      return pcmResponse([pcmBytes(CHUNK_SAMPLES, 2000)])
    })
    const player = new SpeechPlayer({ synthesize, engine, chunkSamples: CHUNK_SAMPLES })
    player.unlock()
    // unlock 的 resume 也是挂起的：此刻 pending 里有 unlock 与首块排段两条
    player.speak('第一句。第二句。')
    // 第一句首块的排段任务已进入上下文恢复等待（unlock 的那条 + 首块的那条）
    await waitFor(() => context.pendingResumes.length >= 2)
    // 趁首块还挂在恢复等待里、尾块还挂在排段链条里，从响应体中间弄断流：
    // 回滚先于这两块进时间轴发生
    gate.breakStream!()
    await waitFor(() => player.status === 'error')
    // 放行恢复：首块在恢复等待之后必须凭令牌复查被丢弃，尾块在排段入口
    // 被丢弃——修复前首块照常落进时间轴，重试又排一份（多播一块）
    context.flushResumes()
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(context.sources.filter((source) => sampleValue(source) === 1000).length).toBe(0)
    // 重试：第一句重新合成（两个块各排一份）；第二句照常，没有多余块
    player.retry()
    await waitFor(() => synthesize.mock.calls.length >= 3)
    await waitFor(() => context.sources.filter((source) => sampleValue(source) === 1000).length >= 2)
    await new Promise((resolve) => setTimeout(resolve, 20))
    expect(context.sources.filter((source) => sampleValue(source) === 1000).length).toBe(2)
    expect(context.sources.filter((source) => sampleValue(source) === 2000).length).toBe(1)
    expect(synthesize.mock.calls.map((call) => call[0])).toEqual([
      '第一句。', // 失败那次
      '第一句。', // 重试
      '第二句。',
    ])
    player.dispose()
  })
})
