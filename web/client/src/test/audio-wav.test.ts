import { describe, expect, it } from 'vitest'
import {
  encodeWav,
  samplesDurationMs,
  TARGET_SAMPLE_RATE,
  WAV_HEADER_BYTES,
  wavDurationMs,
} from '@/lib/audio/wav'
import { resampleLinear } from '@/lib/audio/resample'

/** WAV 编码（V1）：头部字段、时长与字节数 */

/**
 * jsdom 的 Blob 没有 arrayBuffer()：借 encodeWav 的 makeBlob 注入直接拿到
 * 底层 ArrayBuffer，同时保留默认构造路径对 blob.size/type 的断言。
 */
function encodeToView(samples: Float32Array | Float32Array[], sampleRate = TARGET_SAMPLE_RATE) {
  const buffers: ArrayBuffer[] = []
  const blob = encodeWav(samples, {
    sampleRate,
    makeBlob: (parts) => {
      buffers.push(parts[0] as ArrayBuffer)
      return new Blob([])
    },
  })
  return { blob, view: new DataView(buffers[0]) }
}

describe('encodeWav：16 位 PCM 单声道 WAV 头与数据', () => {
  it('写标准 44 字节头：RIFF/WAVE/fmt（PCM=1）/data 与各长度字段', () => {
    const samples = new Float32Array(100)
    const { blob, view } = encodeToView(samples)

    const ascii = (at: number, len: number) =>
      String.fromCharCode(...new Uint8Array(view.buffer, at, len))
    expect(ascii(0, 4)).toBe('RIFF')
    expect(ascii(8, 4)).toBe('WAVE')
    expect(ascii(12, 4)).toBe('fmt ')
    expect(ascii(36, 4)).toBe('data')

    expect(view.getUint32(4, true)).toBe(36 + 200) // RIFF 块长 = 36 + 数据字节数
    expect(view.getUint32(16, true)).toBe(16) // fmt 块长
    expect(view.getUint16(20, true)).toBe(1) // 线性 PCM
    expect(view.getUint16(22, true)).toBe(1) // 单声道
    expect(view.getUint32(24, true)).toBe(16000) // 采样率
    expect(view.getUint32(28, true)).toBe(32000) // 字节率 = 16000*2
    expect(view.getUint16(32, true)).toBe(2) // 块对齐
    expect(view.getUint16(34, true)).toBe(16) // 位深
    expect(view.getUint32(40, true)).toBe(200) // data 字节数 = 100 采样 * 2
    // 默认 Blob 构造（不经注入）也输出相同大小与类型
    const plain = encodeWav(samples, { sampleRate: TARGET_SAMPLE_RATE })
    expect(plain.size).toBe(WAV_HEADER_BYTES + 200)
    expect(plain.type).toBe('audio/wav')
    expect(blob.size).toBe(0) // 注入路径返回了占位 Blob
  })

  it('采样值按 16 位有符号写出并夹到 [-1,1]', () => {
    const { view } = encodeToView(new Float32Array([0.5, -0.5, 2, -2, 0]))
    expect(view.getInt16(44, true)).toBe(16384) // 0.5 * 32767 = 16383.5，四舍五入取 16384
    expect(view.getInt16(46, true)).toBe(-16384) // -0.5 * 32768
    expect(view.getInt16(48, true)).toBe(32767) // 上溢夹到正满幅
    expect(view.getInt16(50, true)).toBe(-32768) // 下溢夹到负满幅
    expect(view.getInt16(52, true)).toBe(0)
  })

  it('多段采样按顺序拼接（分段缓冲不丢数据）', () => {
    const a = new Float32Array([0.1, 0.2])
    const b = new Float32Array([0.3, 0.4, 0.5])
    const { view } = encodeToView([a, b])
    expect(view.getUint32(40, true)).toBe(10) // 5 采样 × 2 字节
    expect(view.getInt16(44, true)).toBe(Math.round(0.1 * 0x7fff))
    expect(view.getInt16(46, true)).toBe(Math.round(0.2 * 0x7fff))
    // 第二段从 44+4 偏移开始
    expect(view.getInt16(48, true)).toBe(Math.round(0.3 * 0x7fff))
  })

  it('时长换算：采样数与字节数两个方向', () => {
    expect(samplesDurationMs(16000)).toBe(1000) // 16 kHz 下 16000 采样 = 1 秒
    expect(wavDurationMs(WAV_HEADER_BYTES + 32000)).toBe(1000) // 32000 字节 = 1 秒
    expect(wavDurationMs(WAV_HEADER_BYTES)).toBe(0) // 空数据
  })
})

describe('resampleLinear：任意采样率 → 16 kHz', () => {
  it('同采样率时原样返回（拷贝）', () => {
    const input = new Float32Array([0.1, 0.2, 0.3])
    const output = resampleLinear(input, 16000, 16000)
    expect(output).not.toBe(input)
    expect([...output]).toEqual([...input])
  })

  it('48k → 16k 三取一：输出长度 = 输入/3，端点采样对齐', () => {
    const input = new Float32Array(480).map((_, i) => i / 480)
    const output = resampleLinear(input, 48000, 16000)
    expect(output.length).toBe(160)
    expect(output[0]).toBeCloseTo(0, 5)
    expect(output[1]).toBeCloseTo(3 / 480, 5) // 步长 3，线性插值取整点
    expect(output[159]).toBeCloseTo(477 / 480, 5)
  })

  it('输出长度为 0 的空输入不抛错；非法采样率抛错', () => {
    expect(resampleLinear(new Float32Array(0), 48000, 16000).length).toBe(0)
    expect(() => resampleLinear(new Float32Array(4), 0, 16000)).toThrow()
  })
})
