import { describe, expect, it, vi } from 'vitest'
import {
  DEFAULT_SEGMENTER_OPTIONS,
  MAX_SEGMENTS,
  MicDeviceError,
  VoiceRecorder,
  type AudioChunk,
  type AudioDevice,
  type VoiceRecorderOptions,
} from '@/lib/audio'
import { WAV_HEADER_BYTES } from '@/lib/audio/wav'

/** 录音机（V1）：假设备喂采样 → 分段、时长、编码与错误传播 */

const FRAME_SAMPLES = 800 // 16 kHz × 50ms

/** 假麦克风设备：测试直接推采样块 */
class FakeMicDevice implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  started = false
  stopped = false
  startError: Error | null = null
  stopError: Error | null = null

  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
    if (this.startError) throw this.startError
    this.onChunk = onChunk
    this.started = true
  }

  async stop(): Promise<void> {
    if (this.stopError) throw this.stopError
    this.onChunk = null
    this.stopped = true
  }

  /** 推一块采样（缺省一块恰好一帧：50ms） */
  emit(samples: Float32Array = new Float32Array(FRAME_SAMPLES).fill(0.5), sampleRate = 16000): void {
    this.onChunk?.({ samples, sampleRate })
  }

  /** 推 n 帧响音（每帧一块） */
  emitLoudFrames(n: number, sampleRate = 16000): void {
    for (let i = 0; i < n; i += 1) this.emit(new Float32Array(FRAME_SAMPLES).fill(0.5), sampleRate)
  }

  /** 推 n 帧静音 */
  emitQuietFrames(n: number, sampleRate = 16000): void {
    for (let i = 0; i < n; i += 1) this.emit(new Float32Array(FRAME_SAMPLES), sampleRate)
  }
}

/** 小阈值切段参数：避免测试里真喂 120 秒采样 */
const FAST_SEGMENTER = {
  ...DEFAULT_SEGMENTER_OPTIONS,
  threshold: 0.1,
  silenceMs: 300,
  maxSegmentMs: 1000,
}

function makeRecorder(device: AudioDevice, overrides: Partial<VoiceRecorderOptions> = {}) {
  const onLevel = vi.fn()
  const onTick = vi.fn()
  const onAutoCut = vi.fn()
  const onLimitReached = vi.fn()
  const recorder = new VoiceRecorder({
    device,
    clock: { now: () => 1_700_000_000_000 },
    segmenter: FAST_SEGMENTER,
    onLevel,
    onTick,
    onAutoCut,
    onLimitReached,
    ...overrides,
  })
  return { recorder, onLevel, onTick, onAutoCut, onLimitReached }
}

describe('VoiceRecorder：采集与分段', () => {
  it('start/stop 走设备生命周期，状态与开始时刻（注入时钟）正确', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    expect(recorder.status).toBe('idle')
    expect(recorder.startedAt).toBeNull()

    await recorder.start()
    expect(device.started).toBe(true)
    expect(recorder.status).toBe('recording')
    expect(recorder.startedAt).toBe(1_700_000_000_000)

    device.emitLoudFrames(4)
    expect(recorder.durationMs).toBe(200)

    const segments = await recorder.stop()
    expect(device.stopped).toBe(true)
    expect(recorder.status).toBe('idle')
    expect(segments).toHaveLength(1)
    expect(segments[0].durationMs).toBe(200)
  })

  it('重复 start 或未录音时 stop 报错', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await expect(recorder.stop()).rejects.toThrow()
    await recorder.start()
    await expect(recorder.start()).rejects.toThrow()
    await recorder.stop()
  })

  it('未录到任何采样时返回空段列表', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await recorder.start()
    const segments = await recorder.stop()
    expect(segments).toHaveLength(0)
  })

  it('设备采样率 48k 时重采样到 16k：时长与字节数按目标率计算', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await recorder.start()
    // 48000 采样 @48kHz = 1 秒 → 重采样后 16000 采样
    device.emit(new Float32Array(48000).fill(0.4), 48000)
    expect(recorder.durationMs).toBeCloseTo(1000, 0)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(1)
    // 16000 采样 × 2 字节 + 44 头（重采样长度向下取整差 1 帧内）
    expect(segments[0].blob.size).toBeGreaterThan(WAV_HEADER_BYTES)
    expect(segments[0].durationMs).toBeGreaterThan(950)
    expect(segments[0].durationMs).toBeLessThan(1050)
  })

  // P1 回归：AudioWorklet 每块固定 128 采样，重采样必须跨块保留小数余数，
  // 否则 48 kHz 下每块 floor(128/3)=42 个输出，等效采样率约 15.75 kHz，
  // 与 WAV 头声明的 16 kHz 不符（10 秒录音只有 9.8 秒长）
  it('48kHz 按 128 采样分块喂 10 秒：输出 160000±1 采样（跨块余数不丢）', async () => {
    const device = new FakeMicDevice()
    // 上限放大，避免 10 秒切段干扰计数
    const { recorder } = makeRecorder(device, {
      segmenter: { ...FAST_SEGMENTER, maxSegmentMs: 20_000 },
    })
    await recorder.start()
    const total = 48_000 * 10
    for (let i = 0; i < total; i += 128) {
      device.emit(new Float32Array(Math.min(128, total - i)).fill(0.3), 48_000)
    }
    const segments = await recorder.stop()
    const samples = segments.reduce((sum, s) => sum + (s.blob.size - WAV_HEADER_BYTES) / 2, 0)
    expect(Math.abs(samples - 160_000)).toBeLessThanOrEqual(1)
    expect(segments.reduce((sum, s) => sum + s.durationMs, 0)).toBe(10_000)
  })

  it('44.1kHz 按 128 采样分块喂 10 秒：输出 160000±1 采样', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device, {
      segmenter: { ...FAST_SEGMENTER, maxSegmentMs: 20_000 },
    })
    await recorder.start()
    const total = 44_100 * 10
    for (let i = 0; i < total; i += 128) {
      device.emit(new Float32Array(Math.min(128, total - i)).fill(0.3), 44_100)
    }
    const segments = await recorder.stop()
    const samples = segments.reduce((sum, s) => sum + (s.blob.size - WAV_HEADER_BYTES) / 2, 0)
    expect(Math.abs(samples - 160_000)).toBeLessThanOrEqual(1)
  })

  it('满上限回切段内静音：头段封在静音处，尾部帧滚入下一段', async () => {
    const device = new FakeMicDevice()
    const { recorder, onAutoCut } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(6)
    device.emitQuietFrames(10) // 静音延续到第 16 帧
    device.emitLoudFrames(8) // 第 20 帧到上限 → 回切第 16 帧
    expect(recorder.segmentCount).toBe(1)
    expect(onAutoCut).toHaveBeenCalledWith({ segmentIndex: 1, segmentCount: 1 })

    device.emitLoudFrames(16) // 尾部 4 帧 + 16 帧 = 20 帧 → 第二段整段封口；剩 4 帧停时封口
    expect(recorder.segmentCount).toBe(2)

    const segments = await recorder.stop()
    expect(segments).toHaveLength(3)
    expect(segments[0].durationMs).toBe(800) // 16 帧
    expect(segments[0].blob.size).toBe(WAV_HEADER_BYTES + 16 * FRAME_SAMPLES * 2)
    expect(segments[1].durationMs).toBe(1000) // 20 帧（含滚入的尾部 4 帧）
    expect(segments[2].durationMs).toBe(200) // 停止时封口的最后 4 帧
  })

  it('无静音点时硬切在满上限处', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(20)
    expect(recorder.segmentCount).toBe(1)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(1)
    expect(segments[0].durationMs).toBe(1000)
    expect(segments[0].blob.size).toBe(WAV_HEADER_BYTES + 20 * FRAME_SAMPLES * 2)
  })

  it('onLevel/onTick 按帧触发：电平与累计时长递增', async () => {
    const device = new FakeMicDevice()
    const { recorder, onLevel, onTick } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(3)
    expect(onLevel).toHaveBeenCalledTimes(3)
    expect(onLevel).toHaveBeenCalledWith(expect.closeTo(0.5, 1))
    expect(onTick).toHaveBeenCalledTimes(3)
    expect(onTick.mock.lastCall?.[0].durationMs).toBe(150)
    expect(onTick.mock.lastCall?.[0].segmentCount).toBe(0)
    expect(recorder.durationMs).toBe(150)
    await recorder.stop()
  })

  it('设备拒绝授权：错误原样抛出且状态回到 idle', async () => {
    const device = new FakeMicDevice()
    device.startError = new MicDeviceError('denied')
    const { recorder } = makeRecorder(device)
    await expect(recorder.start()).rejects.toBe(device.startError)
    expect(recorder.status).toBe('idle')
  })

  it(`录满 ${MAX_SEGMENTS} 段触发 onLimitReached 并停采，后续采样被丢弃`, async () => {
    const device = new FakeMicDevice()
    const { recorder, onLimitReached } = makeRecorder(device)
    await recorder.start()
    // 每满 20 帧（1000ms）硬切一段；重复 20 次录满上限
    for (let s = 0; s < MAX_SEGMENTS; s += 1) {
      device.emitLoudFrames(20)
    }
    expect(onLimitReached).toHaveBeenCalledTimes(1)
    expect(recorder.segmentCount).toBe(MAX_SEGMENTS)
    const before = recorder.durationMs
    device.emitLoudFrames(10) // 停采后的采样应被丢弃
    expect(recorder.durationMs).toBe(before)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(MAX_SEGMENTS)
    expect(segments[0].durationMs).toBe(1000)
  })

  // P2 回归：第 20 段满上限时若段内有停顿，旧实现回切到静音点、尾部帧留在
  // 待封口缓冲，stop 收尾把它们封成第 21 段并二次触发 onLimitReached——面板
  // 会把 21 段全部上传然后被创建守卫静默跳过，整篇卡死在上传中。最后一段
  // 必须放弃回切、直接硬切在上限处
  it(`第 ${MAX_SEGMENTS} 段尾部有停顿：不回切、硬切在上限处，onLimitReached 恰好一次且返回 ${MAX_SEGMENTS} 段`, async () => {
    const device = new FakeMicDevice()
    const { recorder, onLimitReached } = makeRecorder(device)
    await recorder.start()
    // 前 19 段整段硬切
    for (let s = 0; s < MAX_SEGMENTS - 1; s += 1) {
      device.emitLoudFrames(20)
    }
    expect(recorder.segmentCount).toBe(MAX_SEGMENTS - 1)
    // 第 20 段：响音制造段内静音点（静音 6 帧 ≥ 300ms），再补响音越过上限触发切段
    device.emitLoudFrames(12)
    device.emitQuietFrames(6) // 静音点落在第 18 帧处
    device.emitLoudFrames(4) // 越过 20 帧上限 → 旧实现会回切第 18 帧留 2 帧在待封口缓冲
    expect(onLimitReached).toHaveBeenCalledTimes(1)
    expect(recorder.segmentCount).toBe(MAX_SEGMENTS)
    const durationBefore = recorder.durationMs
    device.emitLoudFrames(10) // 停采后的采样应被丢弃
    expect(recorder.durationMs).toBe(durationBefore)

    const segments = await recorder.stop()
    expect(segments).toHaveLength(MAX_SEGMENTS)
    // onLimitReached 不因 stop 收尾再次触发
    expect(onLimitReached).toHaveBeenCalledTimes(1)
    // 最后一段是硬切的完整 20 帧，而不是回切后的 18 帧 + 待封口尾巴
    expect(segments[MAX_SEGMENTS - 1].durationMs).toBe(1000)
  })

  // P3 回归：设备停止失败（如 AudioContext close 报错）不能让 stop 整体失败——
  // 调用方会把拒绝当作「没有录到内容」，把整篇已录内容丢掉
  it('设备 stop 抛错：已录段照常返回，不丢内容', async () => {
    const device = new FakeMicDevice()
    device.stopError = new Error('close failed')
    const { recorder } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(4)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(1)
    expect(segments[0].durationMs).toBe(200)
  })

  it('reset 清空段与状态，可重新开始', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(4)
    recorder.reset()
    expect(recorder.durationMs).toBe(0)
    expect(recorder.segmentCount).toBe(0)
    await recorder.start()
    device.emitLoudFrames(2)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(1)
    expect(segments[0].durationMs).toBe(100)
  })

  // P2-1 回归：申请设备期间 stop 是「取消」，设备由落地的 start 立即停掉，
  // 不能等授权通过后把麦克风一直挂着
  it('申请设备期间 stop：取消录音，start 落地后立即释放设备', async () => {
    const device = new FakeMicDevice()
    let releaseStart!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseStart = resolve
    })
    device.start = async (onChunk) => {
      await gate
      device.onChunk = onChunk
      device.started = true
    }
    const { recorder } = makeRecorder(device)
    const starting = recorder.start()
    // start 还卡在授权窗口：stop 应标记取消并立即返回空结果，不抛错
    const stopping = recorder.stop()
    releaseStart()
    await starting
    expect(await stopping).toHaveLength(0)
    expect(device.stopped).toBe(true)
    expect(recorder.status).toBe('idle')
    expect(recorder.durationMs).toBe(0)
  })

  it('停止时不足一帧的尾采样补零封帧，不丢尾音', async () => {
    const device = new FakeMicDevice()
    const { recorder } = makeRecorder(device)
    await recorder.start()
    device.emitLoudFrames(2)
    device.emit(new Float32Array(FRAME_SAMPLES / 2).fill(0.5)) // 半帧
    const segments = await recorder.stop()
    expect(segments).toHaveLength(1)
    // 2.5 帧 → 补零封成 3 帧，时长与字节数一致
    expect(segments[0].durationMs).toBe(150)
    expect(segments[0].blob.size).toBe(WAV_HEADER_BYTES + 3 * FRAME_SAMPLES * 2)
  })

  it('录满 20 段发生在同一块采样中途：剩余帧被丢弃，不会封出第 21 段', async () => {
    const device = new FakeMicDevice()
    const { recorder, onLimitReached } = makeRecorder(device)
    await recorder.start()
    // 每块 3 帧：第 20 段的上限（第 400 帧）落在某块中间
    for (let i = 0; i < 200; i += 1) {
      device.emit(new Float32Array(FRAME_SAMPLES * 3).fill(0.5))
      if (recorder.segmentCount >= MAX_SEGMENTS) break
    }
    expect(onLimitReached).toHaveBeenCalledTimes(1)
    expect(recorder.segmentCount).toBe(MAX_SEGMENTS)
    const durationBefore = recorder.durationMs
    device.emitLoudFrames(10) // 停采后的采样应被丢弃，不滚入新的待封口段
    expect(recorder.durationMs).toBe(durationBefore)
    const segments = await recorder.stop()
    expect(segments).toHaveLength(MAX_SEGMENTS)
    expect(segments[MAX_SEGMENTS - 1].durationMs).toBe(1000)
  })
})
