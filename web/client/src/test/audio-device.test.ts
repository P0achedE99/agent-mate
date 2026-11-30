import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createMicrophoneDevice, MicDeviceError, type AudioChunk } from '@/lib/audio'

/**
 * 真实麦克风设备层（注入假 AudioContext / getUserMedia，不开真设备）：
 * AudioWorklet 接线、ScriptProcessor 兜底、错误归类与释放顺序。
 */

/** 带连接记录的假音频节点（connect 目标可追踪、disconnect 可断言） */
class FakeNode {
  readonly connections: FakeNode[] = []
  disconnected = false
  /** ScriptProcessor 兜底路径会在节点上注册的回调 */
  onaudioprocess: ((e: { inputBuffer: { getChannelData(n: number): Float32Array } }) => void) | null =
    null
  constructor(readonly kind: string) {}
  connect(dest: FakeNode): FakeNode {
    this.connections.push(dest)
    return dest
  }
  disconnect(): void {
    this.disconnected = true
    this.connections.length = 0
  }
}

/** 假 AudioContext 的形状（不必满足完整 AudioContext 接口，设备层只用这些成员） */
interface FakeAudioContext {
  sampleRate: number
  state: string
  destination: FakeNode
  resume: () => Promise<void>
  close: () => Promise<void>
  createMediaStreamSource: () => FakeNode
  createGain: () => FakeNode & { gain: { value: number } }
  createScriptProcessor?: () => FakeNode
  audioWorklet?: { addModule: (url: string) => Promise<void> }
}

/** 可配置的假 AudioContext：记录节点接线，供接线与释放顺序断言 */
function makeFakeContext(options: { audioWorklet?: boolean; scriptProcessor?: boolean } = {}) {
  const destination = new FakeNode('destination')
  const source = new FakeNode('source')
  const gains: FakeNode[] = []
  const processors: FakeNode[] = []
  const context: FakeAudioContext = {
    sampleRate: 48000,
    state: 'running',
    destination,
    resume: vi.fn(async () => undefined),
    close: vi.fn(async () => undefined),
    createMediaStreamSource: vi.fn(() => source),
    // 设备层会写 sink.gain.value = 0：假节点带一个可写的 gain 参数
    createGain: vi.fn(() => {
      const node = Object.assign(new FakeNode('gain'), { gain: { value: 1 } })
      gains.push(node)
      return node
    }),
  }
  if (options.audioWorklet) {
    context.audioWorklet = { addModule: vi.fn(async () => undefined) }
  }
  if (options.scriptProcessor) {
    context.createScriptProcessor = vi.fn(() => {
      const node = new FakeNode('processor')
      processors.push(node)
      return node
    })
  }
  return { context, source, destination, gains, processors }
}

class FakeTrack {
  stopped = false
  stop(): void {
    this.stopped = true
  }
}

class FakeStream {
  constructor(readonly track: FakeTrack) {}
  getTracks(): FakeTrack[] {
    return [this.track]
  }
}

/** 假 AudioWorkletNode：记录连接，测试经 port.onmessage 推采样 */
class FakeWorkletNode {
  static instances: FakeWorkletNode[] = []
  disconnected = false
  port: { onmessage: ((event: { data: unknown }) => void) | null } = { onmessage: null }
  constructor() {
    FakeWorkletNode.instances.push(this)
  }
  connect(): void {}
  disconnect(): void {
    this.disconnected = true
  }
}

/** 构造 getUserMedia 注入点：记录调用，可按需拒绝 */
function fakeGetUserMedia(impl: () => Promise<FakeStream>) {
  return vi.fn(async () => impl()) as unknown as typeof navigator.mediaDevices.getUserMedia
}

let track: FakeTrack

beforeEach(() => {
  track = new FakeTrack()
  FakeWorkletNode.instances = []
  vi.stubGlobal('AudioWorkletNode', FakeWorkletNode)
  URL.createObjectURL = vi.fn(() => 'blob:fake-worklet')
  URL.revokeObjectURL = vi.fn()
})

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('麦克风设备：AudioWorklet 主通路', () => {
  it('接线：source → worklet → 0 增益 sink → destination，经 port.onmessage 推采样', async () => {
    const { context, source, destination, gains } = makeFakeContext({ audioWorklet: true })
    const device = createMicrophoneDevice({
      audioContextFactory: () => context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () => new FakeStream(track)),
    })
    const chunks: AudioChunk[] = []
    await device.start((chunk) => chunks.push(chunk))

    const worklet = FakeWorkletNode.instances[0]
    expect(worklet).toBeDefined()
    // source 直连 worklet；0 增益 sink 接到 destination（采集通路不出声）
    expect(source.connections).toEqual([worklet])
    expect(gains[0].connections).toEqual([destination])

    worklet.port.onmessage?.({ data: new Float32Array(128).fill(0.4) })
    expect(chunks).toHaveLength(1)
    expect(chunks[0].sampleRate).toBe(48000)
    expect(chunks[0].samples[0]).toBeCloseTo(0.4, 5)

    await device.stop()
  })

  it('stop：节点断开 → 轨道停止 → 关闭上下文 → 回收 worklet URL', async () => {
    const { context, source } = makeFakeContext({ audioWorklet: true })
    const device = createMicrophoneDevice({
      audioContextFactory: () => context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () => new FakeStream(track)),
    })
    await device.start(() => undefined)
    const worklet = FakeWorkletNode.instances[0]
    await device.stop()

    expect(worklet.disconnected).toBe(true)
    expect(source.connections).toHaveLength(0)
    expect(track.stopped).toBe(true)
    expect(context.close).toHaveBeenCalledTimes(1)
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:fake-worklet')
  })
})

describe('麦克风设备：ScriptProcessor 兜底', () => {
  it('addModule 失败时退回 ScriptProcessor，onaudioprocess 推采样', async () => {
    const { context, source, processors } = makeFakeContext({
      audioWorklet: true,
      scriptProcessor: true,
    })
    context.audioWorklet!.addModule = vi.fn(async () => {
      throw new Error('worklet unavailable')
    })
    const device = createMicrophoneDevice({
      audioContextFactory: () => context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () => new FakeStream(track)),
    })
    const chunks: AudioChunk[] = []
    await device.start((chunk) => chunks.push(chunk))

    // worklet 半成品被清理，兜底节点接进了通路（source → processor）
    expect(context.createScriptProcessor).toHaveBeenCalledTimes(1)
    expect(FakeWorkletNode.instances).toHaveLength(0)
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:fake-worklet')
    expect(source.connections).toContain(processors[0])

    processorOf(context).onaudioprocess?.({
      inputBuffer: { getChannelData: () => new Float32Array(4096).fill(0.2) },
    })
    expect(chunks).toHaveLength(1)
    expect(chunks[0].samples.length).toBe(4096)

    await device.stop()
  })
})

describe('麦克风设备：stop/start 竞态（release 代数守卫）', () => {
  // P3 回归：release 在 await context.close() 期间可能有新的 start 装好下一组
  // 资源；旧收尾若在 await 之后无条件清空闭包变量，会把新引用清掉（新轨道
  // 无法停止、新 context 无法关闭，麦克风失控）
  it('旧 stop 的异步收尾不清掉重新 start 装好的资源：新轨道不停、新 context 不关', async () => {
    const first = makeFakeContext({ audioWorklet: true })
    const second = makeFakeContext({ audioWorklet: true })
    const trackA = new FakeTrack()
    const trackB = new FakeTrack()
    // 第一组收尾卡在 context.close 上，留出与重新 start 并发的窗口
    let releaseClose!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseClose = resolve
    })
    first.context.close = vi.fn(async () => {
      await gate
    })
    let mediaCount = 0
    let contextCount = 0
    const contexts = [first, second]
    const device = createMicrophoneDevice({
      audioContextFactory: () => contexts[contextCount++].context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () =>
        mediaCount++ === 0 ? new FakeStream(trackA) : new FakeStream(trackB),
      ),
    })

    await device.start(() => undefined)
    const stopping = device.stop() // 同步捕获第一组引用，然后挂在 close 上
    await device.start(() => undefined) // 旧收尾未完成时重新 start
    releaseClose()
    await stopping

    // 旧收尾只处理旧一代：新 context 不被关、新轨道不被停
    expect(first.context.close).toHaveBeenCalledTimes(1)
    expect(second.context.close).not.toHaveBeenCalled()
    expect(trackB.stopped).toBe(false)

    // 新一代资源仍可正常释放
    await device.stop()
    expect(trackB.stopped).toBe(true)
    expect(second.context.close).toHaveBeenCalledTimes(1)
  })
})

/** 取 start 时创建的 ScriptProcessor（带已注册的 onaudioprocess） */
function processorOf(context: FakeAudioContext): FakeNode {
  const mock = context.createScriptProcessor as unknown as { mock: { results: { value: FakeNode }[] } }
  return mock.mock.results[0].value
}

describe('麦克风设备：错误归类', () => {
  it.each([
    ['NotAllowedError', 'denied'],
    ['SecurityError', 'denied'],
    ['NotFoundError', 'notFound'],
    ['OverconstrainedError', 'notFound'],
    ['NotReadableError', 'busy'],
    ['AbortError', 'unknown'],
  ])('getUserMedia 抛 %s 归类为 %s', async (name, reason) => {
    const { context } = makeFakeContext({ audioWorklet: true })
    const boom = Object.assign(new Error('boom'), { name })
    const device = createMicrophoneDevice({
      audioContextFactory: () => context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () => {
        throw boom
      }),
    })
    const error = await device.start(() => undefined).catch((e) => e)
    expect(error).toBeInstanceOf(MicDeviceError)
    expect(error.reason).toBe(reason)
    expect(error.permissionDenied).toBe(reason === 'denied')
  })

  it('环境既无 worklet 也无 ScriptProcessor：报 unsupported 且自己释放已开的轨道', async () => {
    const { context } = makeFakeContext() // 两类采集节点都不可用
    const device = createMicrophoneDevice({
      audioContextFactory: () => context as unknown as AudioContext,
      getUserMedia: fakeGetUserMedia(async () => new FakeStream(track)),
    })
    await expect(device.start(() => undefined)).rejects.toMatchObject({ reason: 'unsupported' })
    // P2-1：失败路径必须自己停轨道，麦克风不能一直开着
    expect(track.stopped).toBe(true)
    expect(context.close).toHaveBeenCalledTimes(1)
  })
})
