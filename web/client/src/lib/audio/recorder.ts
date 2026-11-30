/**
 * 录音机：把底层音频设备推来的 Float32 采样整理成「不超过 120 秒的分段」，
 * 并编码成服务端接受的 16 kHz 单声道 PCM WAV。
 *
 * 底层设备可替换（注入 AudioDevice）——真实环境用 createMicrophoneDevice
 * （AudioWorklet / ScriptProcessor 采集），测试用直接喂采样数组的假设备；
 * 计时同样可注入（clock），且时长一律按采样数累计而非墙钟，不受定时器漂移影响。
 */
import { encodeWav, samplesDurationMs, TARGET_SAMPLE_RATE, type EncodeWavOptions } from './wav'
import { StreamingResampler } from './resample'
import {
  DEFAULT_SEGMENTER_OPTIONS,
  LEVEL_FRAME_MS,
  SegmentPlanner,
  type SegmenterOptions,
} from './segmenter'

/** 底层设备推来的一块采样：设备自身采样率（常见 48 kHz）下的单声道数据 */
export interface AudioChunk {
  samples: Float32Array
  sampleRate: number
}

/**
 * 可替换的音频源。start 后通过回调持续推采样；stop 后不再推送。
 * 设备故障（拒绝授权、无麦克风等）在 start 的 Promise 上以 Error 拒绝。
 */
export interface AudioDevice {
  start(onChunk: (chunk: AudioChunk) => void): Promise<void>
  stop(): Promise<void>
}

/** 计时器注入点：真实环境 Date.now，测试用可推进的假时钟 */
export interface RecorderClock {
  now(): number
}

/** 一段封口的录音：可直接上传的 WAV Blob 与按采样数累计的时长 */
export interface RecordedSegment {
  blob: Blob
  durationMs: number
}

export type RecorderStatus = 'idle' | 'requesting' | 'recording'

export interface RecorderTick {
  /** 本次录音累计时长（毫秒） */
  durationMs: number
  /** 当前段已录时长（毫秒） */
  segmentMs: number
  /** 已封口的段数（不含当前未封口段） */
  segmentCount: number
}

/** 契约上限：一篇速记 1–20 段，录满即自动停 */
export const MAX_SEGMENTS = 20

export interface VoiceRecorderOptions {
  device: AudioDevice
  clock?: RecorderClock
  /** 电平帧时长（毫秒），静音判定与波形刷新的粒度 */
  frameMs?: number
  /** 切段参数覆盖（阈值、静音时长、段上限、硬切宽限） */
  segmenter?: Partial<SegmenterOptions>
  /** 目标采样率（服务端要求 16 kHz） */
  sampleRate?: number
  onLevel?: (level: number) => void
  onTick?: (tick: RecorderTick) => void
  /** 满 120 秒自动切段时触发；segmentIndex 从 1 开始 */
  onAutoCut?: (info: { segmentIndex: number; segmentCount: number }) => void
  /** 录满 20 段（契约上限）触发；此后录音机自动停采，等待调用方 stop */
  onLimitReached?: () => void
  /** Blob 构造注入（测试断言字节用），缺省浏览器 Blob */
  makeBlob?: EncodeWavOptions['makeBlob']
}

/** 一帧帧电平的均方根（本地计算音量，供静音判定与实时波形） */
function frameRms(frame: Float32Array): number {
  let sum = 0
  for (let i = 0; i < frame.length; i += 1) sum += frame[i] * frame[i]
  return Math.sqrt(sum / Math.max(1, frame.length))
}

export class VoiceRecorder {
  private statusValue: RecorderStatus = 'idle'
  private readonly frameMs: number
  private readonly frameSamples: number
  private readonly sampleRate: number
  private readonly planner: SegmentPlanner
  private readonly clock: RecorderClock

  private readonly segments: { chunks: Float32Array[]; sampleCount: number }[] = []
  private readonly pending: { chunks: Float32Array[]; sampleCount: number }[] = []

  /** 电平分帧的半成品帧（采样数固定 frameSamples） */
  private frameCarry = new Float32Array(0)
  private frameCarryLen = 0
  /** 跨块有状态的重采样器（设备采样率与目标一致时不创建） */
  private resampler: StreamingResampler | null = null
  /** 录满 20 段后丢弃后续采样，等调用方 stop */
  private limitReached = false
  private startedAtValue: number | null = null
  /**
   * start 的代数：申请设备期间收到 stop（取消）时只递增计数不阻塞，
   * 落地的 start 发现代数变了就立即停掉刚打开的设备，麦克风不留挂着。
   */
  private startGeneration = 0

  constructor(private readonly options: VoiceRecorderOptions) {
    this.frameMs = options.frameMs ?? LEVEL_FRAME_MS
    this.sampleRate = options.sampleRate ?? TARGET_SAMPLE_RATE
    this.frameSamples = Math.max(1, Math.round((this.sampleRate * this.frameMs) / 1000))
    this.planner = new SegmentPlanner(this.frameMs, {
      ...DEFAULT_SEGMENTER_OPTIONS,
      ...options.segmenter,
    })
    this.clock = options.clock ?? { now: () => Date.now() }
  }

  get status(): RecorderStatus {
    return this.statusValue
  }

  /** 录音开始时刻（注入时钟的读数）；未开始为 null */
  get startedAt(): number | null {
    return this.startedAtValue
  }

  /** 累计时长（毫秒），按封口段与当前段的采样数计算 */
  get durationMs(): number {
    const sealed = this.segments.reduce((sum, s) => sum + s.sampleCount, 0)
    const open = this.pending.reduce((sum, s) => sum + s.sampleCount, 0)
    return samplesDurationMs(sealed + open, this.sampleRate)
  }

  /** 已封口段数 */
  get segmentCount(): number {
    return this.segments.length
  }

  /** 申请设备并开始采集；设备拒绝（授权/占用）时错误原样抛给调用方 */
  async start(): Promise<void> {
    if (this.statusValue !== 'idle') throw new Error('录音已在进行中')
    this.reset()
    this.statusValue = 'requesting'
    const generation = ++this.startGeneration
    try {
      await this.options.device.start((chunk) => this.handleChunk(chunk))
    } catch (error) {
      this.statusValue = 'idle'
      throw error
    }
    if (generation !== this.startGeneration) {
      // 申请期间被 stop 取消：立即释放刚打开的设备，不进入录音态、不产出段
      this.statusValue = 'idle'
      await this.options.device.stop()
      return
    }
    this.statusValue = 'recording'
    this.startedAtValue = this.clock.now()
  }

  /** 停止采集并封口最后一段；返回全部段（可能为空——一帧都没录到） */
  async stop(): Promise<RecordedSegment[]> {
    if (this.statusValue === 'requesting') {
      // 申请设备期间的停止是「取消」：标记后立即返回空结果，设备由落地的
      // start 自己停掉（见 start 里的代数检查），调用方无须等待授权流程结束
      this.startGeneration += 1
      return []
    }
    if (this.statusValue !== 'recording') throw new Error('当前没有进行中的录音')
    // 先离开录音态再取段：此后设备余块不再进 handleChunk；段先定稿再停设备，
    // 设备释放失败不能把已录内容变成「没有录到内容」（调用方会按空段丢弃）
    this.statusValue = 'idle'
    this.flushResidual()
    this.sealSegment()
    const result = this.segments.map((segment) => ({
      blob: encodeWav(segment.chunks, {
        sampleRate: this.sampleRate,
        makeBlob: this.options.makeBlob,
      }),
      durationMs: samplesDurationMs(segment.sampleCount, this.sampleRate),
    }))
    this.reset()
    try {
      await this.options.device.stop()
    } catch {
      /* 释放失败已无从补救：段已定稿，吞掉异常保证录音照常交还调用方 */
    }
    return result
  }

  /** 丢弃内存中的录音状态（停止或放弃后回到可用初始态） */
  reset(): void {
    this.segments.length = 0
    this.pending.length = 0
    this.frameCarryLen = 0
    this.resampler = null
    this.limitReached = false
    this.startedAtValue = null
    this.planner.reset()
    if (this.statusValue === 'recording') this.statusValue = 'idle'
  }

  private handleChunk(chunk: AudioChunk): void {
    if (this.statusValue !== 'recording' || this.limitReached) return
    if (chunk.sampleRate === this.sampleRate) {
      this.consumeSamples(chunk.samples)
    } else {
      // 重采样必须跨块有状态：每块 128 采样的设备块逐块独立换算会丢小数余数
      if (!this.resampler || this.resampler.inputRate !== chunk.sampleRate) {
        this.resampler = new StreamingResampler(chunk.sampleRate, this.sampleRate)
      }
      this.consumeSamples(this.resampler.push(chunk.samples))
    }
    this.emitTick()
  }

  /** 把一块（目标采样率的）采样按帧切分归档；录满上限后同块剩余帧不再处理 */
  private consumeSamples(samples: Float32Array): void {
    if (!samples.length) return
    if (!this.frameCarry.length) this.frameCarry = new Float32Array(this.frameSamples)
    let offset = 0
    while (offset < samples.length) {
      const take = Math.min(this.frameSamples - this.frameCarryLen, samples.length - offset)
      this.frameCarry.set(samples.subarray(offset, offset + take), this.frameCarryLen)
      this.frameCarryLen += take
      offset += take
      if (this.frameCarryLen === this.frameSamples) {
        this.handleFrame(this.frameCarry)
        this.frameCarryLen = 0
        if (this.limitReached) return
      }
    }
  }

  /**
   * 停止前的收尾：先吐出流式重采样器里不足一个输出间隔的余量，再把不足
   * 一帧的尾采样补零封帧——直接丢弃会截短录音（丢尾音且时长与实际不符）。
   */
  private flushResidual(): void {
    if (this.limitReached) return
    const tail = this.resampler?.flush()
    if (tail?.length) this.consumeSamples(tail)
    if (this.frameCarryLen === 0) return
    if (!this.frameCarry.length) this.frameCarry = new Float32Array(this.frameSamples)
    this.frameCarry.fill(0, this.frameCarryLen)
    this.handleFrame(this.frameCarry)
    this.frameCarryLen = 0
  }

  /** 处理一帧：先归档到当前段，再计算电平并问切段规划器 */
  private handleFrame(frame: Float32Array): void {
    const level = frameRms(frame)
    this.options.onLevel?.(level)
    const current = this.currentSegment()
    current.chunks.push(new Float32Array(frame))
    current.sampleCount += frame.length
    const cut = this.planner.push(level)
    if (cut.cut) this.sealSegment(cut.framesInCutSegment)
  }

  /**
   * 封口当前段。满上限触发时 framesInCutSegment 可能小于段内帧数
   * （封口点在段内最近的静音处）：头部封为一段，剩余帧滚入下一段；
   * 停止封口（framesInCutSegment 省略）时整段封口。规划器在返回切段时
   * 已自行把尾部帧计入下一段上限，这里不再动它。录满契约上限的段数后
   * 停采，等调用方 stop 提交。
   */
  private sealSegment(framesInCutSegment?: number): void {
    // 到契约上限后不再封口：任何路径（含 stop 的收尾封口）都不得封出
    // 第 21 段，也不得二次触发 onLimitReached（面板会按上限重复自动停）
    if (this.segments.length >= MAX_SEGMENTS) return
    const current = this.currentSegment()
    const frames = Math.round(current.sampleCount / this.frameSamples)
    if (current.sampleCount === 0) return
    // 最后一段不做段内回切，直接整段封在上限处：回切会把尾部帧滚入待封口
    // 缓冲，stop 收尾把它封成第 21 段并二次触发上限回调，整篇录音卡死在上传中
    const cutBack =
      framesInCutSegment !== undefined &&
      framesInCutSegment < frames &&
      this.segments.length + 1 < MAX_SEGMENTS
    if (!cutBack) {
      // 整段封口
      this.segments.push(current)
      this.pending.length = 0
    } else {
      // 在段内静音点封口：尾部帧留在待封口缓冲，成为下一段的开头
      const head = current.chunks.slice(0, framesInCutSegment)
      const tail = current.chunks.slice(framesInCutSegment)
      this.segments.push({ chunks: head, sampleCount: head.length * this.frameSamples })
      this.pending.length = 0
      this.pending.push({ chunks: tail, sampleCount: tail.length * this.frameSamples })
    }
    const segmentCount = this.segments.length
    // 停止时的整段封口不算「自动切段」，不触发提示
    if (framesInCutSegment !== undefined) {
      this.options.onAutoCut?.({ segmentIndex: segmentCount, segmentCount })
    }
    if (segmentCount >= MAX_SEGMENTS) {
      this.limitReached = true
      this.options.onLimitReached?.()
    }
  }

  /** 当前未封口段（pending 里那一条；封口后清空待下一帧重建） */
  private currentSegment(): { chunks: Float32Array[]; sampleCount: number } {
    let segment = this.pending[0]
    if (!segment) {
      segment = { chunks: [], sampleCount: 0 }
      this.pending.push(segment)
    }
    return segment
  }

  private emitTick(): void {
    // segmentMs 从当前段缓冲计算而非规划器计数：段内静音回切后两者才会一致
    const current = this.currentSegment()
    this.options.onTick?.({
      durationMs: this.durationMs,
      segmentMs: samplesDurationMs(current.sampleCount, this.sampleRate),
      segmentCount: this.segments.length,
    })
  }
}
