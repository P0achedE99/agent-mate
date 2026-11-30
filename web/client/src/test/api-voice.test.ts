import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { installFetchStub, envelope, errorEnvelope, jsonResponse, type FetchStub } from './helpers'
import { apiListVoices, apiSynthesizeSpeech, apiTranscribe } from '@/api/voice'

/** 语音接口封装（G3/G4）：multipart 识别、合成流不读体、音色映射 */
describe('api/voice', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'access-1', refreshToken: 'refresh-1' })
  })

  afterEach(() => {
    stub.restore()
  })

  it('识别：multipart 上传 file 字段，返回文字', async () => {
    stub.on('POST', '/voice/transcriptions', () =>
      envelope({ text: '识别结果文本', language: null, duration_ms: 1500 }),
    )
    const blob = new Blob(['fake-wav-bytes'], { type: 'audio/wav' })
    const result = await apiTranscribe(blob)
    expect(result).toEqual({ text: '识别结果文本', language: null, durationMs: 1500 })
    const call = stub.calls[0]
    expect(call.method).toBe('POST')
    expect(call.url.endsWith('/voice/transcriptions')).toBe(true)
    const body = call.body as FormData
    expect(body).toBeInstanceOf(FormData)
    expect(body.get('file')).toBeInstanceOf(Blob)
    // multipart 不手工设 Content-Type（边界由浏览器生成）
    expect(call.headers['Content-Type']).toBeUndefined()
  })

  it('合成：JSON 请求体带文本/音色/格式，返回未读体的原始 Response', async () => {
    stub.on('POST', '/voice/speech', () => {
      const stream = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new Uint8Array([1, 0, 2, 0]))
          controller.close()
        },
      })
      return new Response(stream, {
        status: 200,
        headers: { 'Content-Type': 'audio/pcm', 'X-Audio-Format': 'pcm_s16le_24000_mono' },
      })
    })
    const response = await apiSynthesizeSpeech({ text: '你好', voice: 'tide', format: 'pcm' })
    expect(response.ok).toBe(true)
    expect(response.headers.get('Content-Type')).toBe('audio/pcm')
    // body 未被消费：还能读到
    const bytes = await response.arrayBuffer()
    expect(bytes.byteLength).toBe(4)

    const call = stub.calls[0]
    expect(call.body).toEqual({ text: '你好', voice: 'tide', format: 'pcm' })
    expect(call.headers.Authorization).toBe('Bearer access-1')
  })

  it('合成：未指定音色时请求体不带 voice（服务端用渠道默认）；缺省格式 pcm；signal 透传给 fetch', async () => {
    stub.on('POST', '/voice/speech', () => new Response(new Uint8Array([0, 0])))
    const controller = new AbortController()
    await apiSynthesizeSpeech({ text: '默认参数' }, controller.signal)
    expect(stub.calls[0].body).toEqual({ text: '默认参数', format: 'pcm' })
    expect(stub.calls[0].signal).toBe(controller.signal)
  })

  it('合成：signal 中止时在途请求被中断', async () => {
    // fetch 桩不实现 abort 语义，这里模拟真实 fetch：signal 中止即 reject
    stub.on('POST', '/voice/speech', (call) =>
      new Promise((_resolve, reject) => {
        call.signal?.addEventListener('abort', () =>
          reject(new DOMException('The operation was aborted.', 'AbortError')),
        )
      }),
    )
    const controller = new AbortController()
    const pending = apiSynthesizeSpeech({ text: '你好' }, controller.signal)
    controller.abort()
    // 网络层把中断统一成可重试的 network_error：关键是在途请求确实被掐断
    await expect(pending).rejects.toMatchObject({ code: 'network_error' })
    expect(stub.calls[0].signal).toBe(controller.signal)
    expect(stub.calls[0].signal?.aborted).toBe(true)
  })

  it('识别：signal 可选透传给 fetch', async () => {
    stub.on('POST', '/voice/transcriptions', () =>
      envelope({ text: '结果', language: null, duration_ms: 100 }),
    )
    const controller = new AbortController()
    await apiTranscribe(new Blob(['x']), undefined, controller.signal)
    expect(stub.calls[0].signal).toBe(controller.signal)
  })

  it('合成 429：抛出带后端文案的 ApiError', async () => {
    stub.on('POST', '/voice/speech', () =>
      jsonResponse(errorEnvelope(10006, '请求太频繁了，请稍后再试'), 429),
    )
    await expect(apiSynthesizeSpeech({ text: '你好' })).rejects.toMatchObject({
      message: '请求太频繁了，请稍后再试',
      status: 429,
    })
  })

  it('音色清单：映射为驼峰模型', async () => {
    stub.on('GET', '/voice/voices', () =>
      envelope({
        voices: [
          { id: 'stella', name: '星遥', description: '温柔女声' },
          { id: 'tide', name: '潮汐' },
        ],
      }),
    )
    const voices = await apiListVoices()
    expect(voices).toEqual([
      { id: 'stella', name: '星遥', description: '温柔女声' },
      { id: 'tide', name: '潮汐', description: null },
    ])
    expect(stub.calls).toHaveLength(1)
  })
})
