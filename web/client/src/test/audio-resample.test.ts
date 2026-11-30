import { describe, expect, it } from 'vitest'
import { resampleLinear, StreamingResampler } from '@/lib/audio/resample'

/** 流式线性重采样：跨块有状态，输出与整段一次性换算一致（P1 回归） */

describe('StreamingResampler', () => {
  it('与一次性重采样同源：任意分块的总输出数一致，且逐样本相等（块边界不重复、不丢采样）', () => {
    const total = 48_000
    const input = new Float32Array(total)
    for (let i = 0; i < total; i += 1) input[i] = Math.sin(i / 100)
    const whole = resampleLinear(input, 48_000, 16_000)

    for (const chunkSize of [1, 7, 128, 4096]) {
      const resampler = new StreamingResampler(48_000, 16_000)
      const pieces: Float32Array[] = []
      for (let i = 0; i < total; i += chunkSize) {
        pieces.push(resampler.push(input.subarray(i, Math.min(i + chunkSize, total))))
      }
      pieces.push(resampler.flush())
      const streamed = new Float32Array(pieces.reduce((sum, piece) => sum + piece.length, 0))
      let offset = 0
      for (const piece of pieces) {
        streamed.set(piece, offset)
        offset += piece.length
      }
      // 数量一致：块边界既不重复输出也不丢采样
      expect(streamed).toHaveLength(whole.length)
      // 逐样本一致：第 k 个输出始终取自整条输入流的 k×ratio 位置，与分块无关
      for (let k = 0; k < whole.length; k += 1) {
        expect(streamed[k]).toBeCloseTo(whole[k], 6)
      }
    }
  })

  it('48kHz 按 128 采样分块喂 10 秒：输出 160000±1 采样', () => {
    const resampler = new StreamingResampler(48_000, 16_000)
    let count = 0
    for (let i = 0; i < 480_000; i += 128) {
      count += resampler.push(new Float32Array(Math.min(128, 480_000 - i))).length
    }
    count += resampler.flush().length
    expect(Math.abs(count - 160_000)).toBeLessThanOrEqual(1)
  })

  it('44.1kHz 按 128 采样分块喂 10 秒：输出 160000±1 采样', () => {
    const resampler = new StreamingResampler(44_100, 16_000)
    let count = 0
    for (let i = 0; i < 441_000; i += 128) {
      count += resampler.push(new Float32Array(Math.min(128, 441_000 - i))).length
    }
    count += resampler.flush().length
    expect(Math.abs(count - 160_000)).toBeLessThanOrEqual(1)
  })

  it('flush 按「保持末值」补齐最后一个插值区间', () => {
    // 3 个输入 @44.1k：ratio=2.75625，第 2 个输出落在 2.756 处，右邻不存在 → push 停，
    // flush 补齐并保持末值
    const resampler = new StreamingResampler(44_100, 16_000)
    const out1 = resampler.push(new Float32Array([0.1, 0.2, 0.3]))
    expect(out1).toHaveLength(1)
    expect(out1[0]).toBeCloseTo(0.1, 5)
    const out2 = resampler.flush()
    expect(out2).toHaveLength(1)
    expect(out2[0]).toBeCloseTo(0.3, 5) // 无右邻时保持末值
  })

  it('非法采样率报错', () => {
    expect(() => new StreamingResampler(0, 16_000)).toThrow()
    expect(() => new StreamingResampler(48_000, Number.NaN)).toThrow()
  })
})
