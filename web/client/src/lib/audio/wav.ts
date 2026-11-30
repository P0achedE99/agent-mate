/**
 * 16 位 PCM WAV 编码（纯函数，无浏览器音频依赖，测试直接断言字节）。
 *
 * 服务端只接受 16 位 PCM WAV 或 Ogg Opus；浏览器 MediaRecorder 产出的
 * webm/ogg 容器不满足要求，因此这里把采集到的 Float32 采样亲手编码成
 * 16 kHz、16 位、单声道的 WAV。
 */

/** 服务端转写接口的采样率要求（16 kHz 单声道） */
export const TARGET_SAMPLE_RATE = 16000

/** 标准 44 字节 WAV 头（RIFF + fmt + data 三段描述） */
export const WAV_HEADER_BYTES = 44

/**
 * 把 Float32 采样编码成 16 位 PCM WAV Blob。
 *
 * - 采样值先夹到 [-1, 1] 再乘以 32767，防止溢出爆音；
 * - 支持一次传入多段采样（分段记录的缓冲），按顺序拼接，避免中间大拷贝；
 * - Blob 构造走注入的 makeBlob，jsdom 测试里也能验证头部字节。
 */
export interface EncodeWavOptions {
  sampleRate?: number
  /** 缺省用浏览器 Blob；测试注入记录字节用的假实现 */
  makeBlob?: (parts: BlobPart[], type: string) => Blob
}

export function encodeWav(samples: Float32Array | Float32Array[], options: EncodeWavOptions = {}): Blob {
  const sampleRate = options.sampleRate ?? TARGET_SAMPLE_RATE
  const chunks = Array.isArray(samples) ? samples : [samples]
  const totalSamples = chunks.reduce((sum, c) => sum + c.length, 0)
  const dataBytes = totalSamples * 2
  const buffer = new ArrayBuffer(WAV_HEADER_BYTES + dataBytes)
  const view = new DataView(buffer)

  writeWavHeader(view, sampleRate, 1, 16, dataBytes)

  let offset = WAV_HEADER_BYTES
  for (const chunk of chunks) {
    for (let i = 0; i < chunk.length; i += 1) {
      const clamped = Math.max(-1, Math.min(1, chunk[i]))
      // 四舍五入到最近整数：直接截断会有系统性负偏差（听感偏轻）
      view.setInt16(offset, Math.round(clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff), true)
      offset += 2
    }
  }

  const makeBlob = options.makeBlob ?? ((parts, type) => new Blob(parts, { type }))
  return makeBlob([buffer], 'audio/wav')
}

/** 写 44 字节 PCM WAV 头（小端）：RIFF/WAVE 标记、fmt 块与 data 块长度 */
export function writeWavHeader(
  view: DataView,
  sampleRate: number,
  channels: number,
  bitsPerSample: number,
  dataBytes: number,
): void {
  const blockAlign = (channels * bitsPerSample) / 8
  const byteRate = sampleRate * blockAlign
  const ascii = (at: number, text: string) => {
    for (let i = 0; i < text.length; i += 1) view.setUint8(at + i, text.charCodeAt(i))
  }
  ascii(0, 'RIFF')
  view.setUint32(4, 36 + dataBytes, true)
  ascii(8, 'WAVE')
  ascii(12, 'fmt ')
  view.setUint32(16, 16, true) // fmt 块长度（PCM 固定 16）
  view.setUint16(20, 1, true) // audioFormat：1 = 线性 PCM
  view.setUint16(22, channels, true)
  view.setUint32(24, sampleRate, true)
  view.setUint32(28, byteRate, true)
  view.setUint16(32, blockAlign, true)
  view.setUint16(34, bitsPerSample, true)
  ascii(36, 'data')
  view.setUint32(40, dataBytes, true)
}

/** 由 WAV 字节数反推时长（毫秒）；仅对本模块产出的单声道 16 位 WAV 有意义 */
export function wavDurationMs(byteLength: number, sampleRate = TARGET_SAMPLE_RATE): number {
  const dataBytes = Math.max(0, byteLength - WAV_HEADER_BYTES)
  return (dataBytes / 2 / sampleRate) * 1000
}

/** 由采样数换算时长（毫秒） */
export function samplesDurationMs(sampleCount: number, sampleRate = TARGET_SAMPLE_RATE): number {
  return (sampleCount / sampleRate) * 1000
}
