/**
 * 静音切段规划器（纯逻辑，可独立测试）。
 *
 * 规则（与任务口径一致，且受服务端约束）：
 * - 一段录音最长 120 秒（语音识别接口的单段上限，超长会被服务端拒绝）；
 * - 段内若出现过「振幅低于阈值持续 ≥ 0.6 秒」的静音，满上限时优先回切到
 *   段内最近一次静音结束处（保证说话不被从中间切断，且每段 ≤ 120 秒）；
 * - 段内没有静音点时，就在满 120 秒处硬切。
 *
 * 电平以固定时长的帧为单位喂入（帧时长 frameMs），规划器只看帧序列，
 * 不关心音频本体——因此给定振幅序列就能确定分段点，测试无需真实设备。
 */

export interface SegmenterOptions {
  /** 振幅（帧 RMS）低于该值视为静音 */
  threshold: number
  /** 持续低于阈值多久才算静音（毫秒） */
  silenceMs: number
  /** 单段时长上限（毫秒），切段点不会晚于该位置 */
  maxSegmentMs: number
  /**
   * 回切静音点的回看窗口（毫秒）：满上限时只接受「距上限不早于该值」的
   * 静音点。没有下界时，段开头的老静音会把上限前的十秒新内容全部划入
   * 下一段、封出一段近乎纯静音的段。
   */
  silenceLookbackMs: number
}

export const DEFAULT_SEGMENTER_OPTIONS: SegmenterOptions = {
  threshold: 0.015,
  silenceMs: 600,
  maxSegmentMs: 120_000,
  silenceLookbackMs: 15_000,
}

/** 电平帧时长（毫秒）：与录音机按采样数分帧的粒度一致 */
export const LEVEL_FRAME_MS = 50

/** push 的返回：cut=true 表示当前段应封口；framesInCutSegment 是封口段包含的帧数 */
export interface SegmentCut {
  cut: boolean
  framesInCutSegment: number
}

/**
 * 流式切段规划器：逐帧 push 电平，满上限时给出切段点。
 * 切段后内部计数归零，继续下一段的统计。
 */
export class SegmentPlanner {
  private framesInSegment = 0
  private silenceRunFrames = 0
  /** 最近一次 ≥ silenceMs 静音结束时的段内帧序（1 起）；无则 null */
  private lastSilenceEndFrame: number | null = null

  constructor(
    private readonly frameMs: number,
    private readonly options: SegmenterOptions = DEFAULT_SEGMENTER_OPTIONS,
  ) {}

  /** 喂入一帧振幅；满上限的帧返回切段指令（段内最近静音处或上限处） */
  push(level: number): SegmentCut {
    this.framesInSegment += 1
    if (level < this.options.threshold) {
      this.silenceRunFrames += 1
      if (this.silenceRunFrames * this.frameMs >= this.options.silenceMs) {
        this.lastSilenceEndFrame = this.framesInSegment
      }
    } else {
      this.silenceRunFrames = 0
    }

    // 到上限必须切段（服务端拒收超长段）：优先段内最近静音点，否则硬切在上限处。
    // 静音点只在回看窗口内有效（见 silenceLookbackMs）；段内回切时，静音点
    // 之后的尾部帧自动计入下一段的上限（保持每段 ≤ 上限）
    if (this.framesInSegment * this.frameMs >= this.options.maxSegmentMs) {
      const silenceEnd = this.lastSilenceEndFrame
      const lookbackFrames = Math.round(this.options.silenceLookbackMs / this.frameMs)
      const framesInCutSegment =
        silenceEnd !== null && this.framesInSegment - silenceEnd <= lookbackFrames
          ? silenceEnd
          : this.framesInSegment
      this.framesInSegment -= framesInCutSegment
      this.silenceRunFrames = 0
      this.lastSilenceEndFrame = null
      return { cut: true, framesInCutSegment }
    }
    return { cut: false, framesInCutSegment: 0 }
  }

  /** 当前段已累计的时长（毫秒），供展示与测试 */
  get currentSegmentMs(): number {
    return this.framesInSegment * this.frameMs
  }

  reset(): void {
    this.framesInSegment = 0
    this.silenceRunFrames = 0
    this.lastSilenceEndFrame = null
  }
}

/**
 * 纯函数入口：给定电平序列（每个值代表一帧），返回每段的结束帧序号
 * （0 起）。切段由「满上限」触发，但封口位置优先落在段内最近的静音结束帧。
 * 测试与可视化调试用它，运行时用 SegmentPlanner。
 */
export function computeCutPoints(
  levels: number[],
  options: SegmenterOptions = DEFAULT_SEGMENTER_OPTIONS,
  frameMs = LEVEL_FRAME_MS,
): number[] {
  const framesPerSegment = Math.max(1, Math.round(options.maxSegmentMs / frameMs))
  const planner = new SegmentPlanner(frameMs, options)
  const cuts: number[] = []
  levels.forEach((level, index) => {
    const result = planner.push(level)
    if (result.cut) {
      // 封口段尾帧（0 起）= 触发帧 - (上限帧数 - 封口段帧数)；整段封口时即触发帧
      cuts.push(index - framesPerSegment + result.framesInCutSegment)
    }
  })
  return cuts
}
