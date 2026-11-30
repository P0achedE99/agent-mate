/**
 * 线性插值重采样（纯函数 + 跨块有状态的流式重采样器）。
 *
 * 麦克风上下文的采样率由硬件决定（常见 44.1k / 48k），服务端只收 16 kHz；
 * 在主线程按块重采样，不依赖 OfflineAudioContext（那要整段缓存）。
 */

/** 把一次性给全的采样重采样到目标采样率；采样率相同则原样返回拷贝 */
export function resampleLinear(
  input: Float32Array,
  inputRate: number,
  outputRate: number,
): Float32Array {
  if (!Number.isFinite(inputRate) || !Number.isFinite(outputRate) || inputRate <= 0 || outputRate <= 0) {
    throw new Error(`不合法的采样率：${inputRate} → ${outputRate}`)
  }
  if (inputRate === outputRate) return new Float32Array(input)
  const ratio = inputRate / outputRate
  const outputLength = Math.max(0, Math.floor(input.length / ratio))
  const output = new Float32Array(outputLength)
  for (let i = 0; i < outputLength; i += 1) {
    const position = i * ratio
    const left = Math.floor(position)
    const right = Math.min(left + 1, input.length - 1)
    const t = position - left
    output[i] = input[left] * (1 - t) + input[right] * t
  }
  return output
}

/**
 * 跨块有状态的流式重采样器。
 *
 * 逐块调 resampleLinear 会把每块的小数余数丢掉：AudioWorklet 每块固定 128
 * 采样，48 kHz 下每块只出 floor(128/3)=42 个输出，块间相位不连续，等效输
 * 出率约 15.75 kHz 而 WAV 头仍声明 16 kHz（10 秒录成 9.8 秒）。这里保留跨
 * 块的输入尾部与小数相位：第 k 个输出始终取自整条输入流的 k×ratio 位置，
 * 总输出数与「整段一次性重采样再向上取整」一致。末尾不足一个插值区间的输
 * 出由 flush() 按「保持最后输入值」补齐。
 */
export class StreamingResampler {
  readonly inputRate: number
  readonly outputRate: number
  private readonly ratio: number
  /** 输入缓冲（可能带尾部余量）：bufferBase 是 buffer[0] 在整条输入流里的绝对序号 */
  private buffer = new Float32Array(0)
  private bufferBase = 0
  /** 已产出的输出采样数；下一个输出的输入位置 = produced × ratio */
  private produced = 0

  constructor(inputRate: number, outputRate: number) {
    if (
      !Number.isFinite(inputRate) ||
      !Number.isFinite(outputRate) ||
      inputRate <= 0 ||
      outputRate <= 0
    ) {
      throw new Error(`不合法的采样率：${inputRate} → ${outputRate}`)
    }
    this.inputRate = inputRate
    this.outputRate = outputRate
    this.ratio = inputRate / outputRate
  }

  /** 喂入一块输入采样，返回本次能定稿的全部输出采样（无产出时返回空数组） */
  push(input: Float32Array): Float32Array {
    if (input.length === 0) return new Float32Array(0)
    const merged = new Float32Array(this.buffer.length + input.length)
    merged.set(this.buffer)
    merged.set(input, this.buffer.length)
    this.buffer = merged
    return this.drain(false)
  }

  /** 输入流结束：把最后一个插值区间内还欠着的输出按保持末值补齐 */
  flush(): Float32Array {
    return this.drain(true)
  }

  /** 产出所有已可定稿的输出；flush 时允许最后一个输出没有右邻（保持末值） */
  private drain(flush: boolean): Float32Array {
    const end = this.bufferBase + this.buffer.length // 已收到的输入总数（不含）
    let count = 0
    while (true) {
      const left = Math.floor((this.produced + count) * this.ratio)
      if (left + 1 < end || (flush && left < end)) count += 1
      else break
    }
    if (count === 0) return new Float32Array(0)
    const out = new Float32Array(count)
    for (let i = 0; i < count; i += 1) {
      const k = this.produced + i
      const position = k * this.ratio
      const leftAbs = Math.floor(position)
      const left = leftAbs - this.bufferBase
      const t = position - leftAbs
      // flush 补齐时右邻越界：插值退化为保持最后输入值（t 已接近 1，误差可忽略）
      const a = this.buffer[left]
      const b = left + 1 < this.buffer.length ? this.buffer[left + 1] : a
      out[i] = a * (1 - t) + b * t
    }
    this.produced += count
    this.compact()
    return out
  }

  /** 丢掉不再被后续输出引用的输入前缀，缓冲只保留当前插值区间 */
  private compact(): void {
    const drop = Math.max(0, Math.floor(this.produced * this.ratio) - this.bufferBase)
    if (drop === 0) return
    if (drop >= this.buffer.length) {
      this.bufferBase += this.buffer.length
      this.buffer = new Float32Array(0)
      return
    }
    this.buffer.copyWithin(0, drop, this.buffer.length)
    this.buffer = this.buffer.subarray(0, this.buffer.length - drop)
    this.bufferBase += drop
  }
}
