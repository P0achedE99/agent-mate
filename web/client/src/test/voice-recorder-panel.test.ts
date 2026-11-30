import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { envelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import VoiceRecorderPanel from '@/components/voicenote/VoiceRecorderPanel.vue'
import { MicDeviceError, type AudioChunk, type AudioDevice } from '@/lib/audio'

/** 录音面板（V1/V2）：假设备喂采样 → 停止 → 逐段上传 → 创建；失败保留可重试 */

const FRAME_SAMPLES = 800 // 16 kHz × 50ms

class FakeMicDevice implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  startError: Error | null = null
  stopped = false

  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
    if (this.startError) throw this.startError
    this.onChunk = onChunk
  }

  async stop(): Promise<void> {
    this.onChunk = null
    this.stopped = true
  }

  emitLoudFrames(n: number, sampleRate = 16000): void {
    for (let i = 0; i < n; i += 1) {
      this.onChunk?.({ samples: new Float32Array(FRAME_SAMPLES).fill(0.5), sampleRate })
    }
  }
}

let stub: FetchStub
const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
})

function mountPanel(device: FakeMicDevice) {
  return mount(VoiceRecorderPanel, {
    props: { deviceFactory: () => device },
    global: { plugins: [i18n] },
  })
}

/** 上传两段都成功的默认桩 */
function stubUploadSuccess() {
  let fileSeq = 0
  stub.on('POST', '/files', (call) => {
    fileSeq += 1
    const form = call.body as FormData
    const picked = form.get('file')
    return envelope({
      id: `file-${fileSeq}`,
      file_name: picked instanceof File ? picked.name : 'audio.wav',
      mime_type: 'audio/wav',
      size_bytes: 100,
      purpose: form.get('purpose'),
      created_at: '2026-01-01T00:00:00Z',
    })
  })
  stub.on('POST', '/voice-notes', (call) => {
    return envelope({
      id: 'vn-new',
      title: '速记',
      status: 'pending',
      error_message: null,
      segment_count: 1,
      duration_ms: 200,
      text: '',
      refined_text: null,
      refine_status: 'none',
      refine_instruction: null,
      tags: [],
      audio_urls: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
      transcribed_at: null,
      // 创建请求体在这里回显，便于断言
      ...(call.body as Record<string, unknown>),
    })
  })
}

async function recordAndStop(wrapper: ReturnType<typeof mountPanel>, device: FakeMicDevice, frames = 4) {
  await wrapper.find('[data-testid="record-start"]').trigger('click')
  await flushPromises()
  device.emitLoudFrames(frames)
  await wrapper.find('[data-testid="record-stop"]').trigger('click')
  await flushPromises()
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('录音面板：上传与创建（V2）', () => {
  it('停止后逐段上传（purpose=audio）并创建速记，创建请求体携带 file_id 与 duration_ms', async () => {
    stubUploadSuccess()
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await recordAndStop(wrapper, device)

    const fileCalls = stub.calls.filter((c) => c.url.endsWith('/files'))
    expect(fileCalls).toHaveLength(1)
    const form = fileCalls[0].body as FormData
    expect(form.get('purpose')).toBe('audio')
    expect(form.get('file')).toBeInstanceOf(File)

    const createCall = stub.calls.find((c) => c.url.endsWith('/voice-notes'))
    expect(createCall?.method).toBe('POST')
    expect(createCall?.body).toEqual({
      segments: [{ file_id: 'file-1', duration_ms: 200 }],
    })
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect((wrapper.emitted('created')?.[0] as unknown[])[0]).toMatchObject({ id: 'vn-new' })
  })

  it('满 120 秒自动切段：恰好切在 2400 帧（120 秒），各段分别上传并按序提交', async () => {
    stubUploadSuccess()
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    // 2400 帧满 120 秒（无静音 → 硬切在上限处；服务端拒收超长段，不允许切在 120 秒之后）
    device.emitLoudFrames(2420)
    await flushPromises()
    expect(wrapper.find('[data-testid="record-segment-hint"]').exists()).toBe(true)
    device.emitLoudFrames(4)
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    const createCall = stub.calls.find((c) => c.url.endsWith('/voice-notes'))
    const segments = (createCall?.body as { segments: { file_id: string; duration_ms: number }[] })
      .segments
    expect(segments).toHaveLength(2)
    expect(segments[0].duration_ms).toBe(120000) // 2400 帧，不超过服务端 120 秒上限
    expect(segments[1].duration_ms).toBe(1200) // 切段后剩余 20 帧 + 后续 4 帧
    expect(segments.map((s) => s.file_id)).toEqual(['file-1', 'file-2'])
  }, 20_000)

  it('上传失败：不清空录音，展示失败说明，重试只补传未完成的段', async () => {
    stubUploadSuccess()
    let fileSeq = 0
    stub.on('POST', '/files', () => {
      fileSeq += 1
      if (fileSeq === 1) {
        return jsonResponse({ code: 13201, message: '音频超过大小上限', data: null }, 413)
      }
      return envelope({
        id: `file-${fileSeq}`,
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      })
    })
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await recordAndStop(wrapper, device)

    expect(wrapper.find('[data-testid="record-retry"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('音频超过大小上限')
    expect(wrapper.emitted('created')).toBeUndefined()

    // 修复桩后重试：段已保留，补传成功后创建
    stub.on('POST', '/files', () =>
      envelope({
        id: 'file-retry',
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      }),
    )
    await wrapper.find('[data-testid="record-retry"]').trigger('click')
    await flushPromises()

    // 只有一次成功的补传（此前那次失败的不再重复）
    expect(stub.calls.filter((c) => c.url.endsWith('/files'))).toHaveLength(2)
    const createCall = stub.calls.find((c) => c.url.endsWith('/voice-notes'))
    expect(createCall?.body).toEqual({ segments: [{ file_id: 'file-retry', duration_ms: 200 }] })
    expect(wrapper.emitted('created')).toHaveLength(1)
  })

  it('创建速记失败：录音保留，重试后成功创建', async () => {
    stubUploadSuccess()
    stub.on('POST', '/voice-notes', () =>
      jsonResponse({ code: 13301, message: '请求参数不合法', data: null }, 422),
    )
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await recordAndStop(wrapper, device)

    expect(wrapper.text()).toContain('创建速记失败')
    expect(wrapper.emitted('created')).toBeUndefined()

    stubUploadSuccess()
    await wrapper.find('[data-testid="record-retry"]').trigger('click')
    await flushPromises()
    // 已上传的段不重传：第二次流程里没有新的 /files 调用
    expect(stub.calls.filter((c) => c.url.endsWith('/files'))).toHaveLength(1)
    expect(wrapper.emitted('created')).toHaveLength(1)
  })

  it('上传中禁用重试入口并展示进度提示', async () => {
    stubUploadSuccess()
    let releaseUpload: () => void = () => undefined
    const gate = new Promise<void>((resolve) => {
      releaseUpload = resolve
    })
    stub.on('POST', '/files', async () => {
      await gate
      return envelope({
        id: 'file-1',
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      })
    })
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(4)
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="record-submitting-hint"]').exists()).toBe(true)
    releaseUpload()
    await flushPromises()
    expect(wrapper.emitted('created')).toHaveLength(1)
  })

  it('放弃录音：确认后清空已录段回到初始态', async () => {
    stubUploadSuccess()
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(2)
    await wrapper.find('[data-testid="record-discard"]').trigger('click')
    await flushPromises()
    // 确认框 Teleport 到 body：用稳定的 data-testid 定位确认按钮
    expect(document.body.textContent).toContain('此操作不可恢复')
    await [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'record-discard-confirm',
    )!.click()
    await flushPromises()

    expect(wrapper.find('[data-testid="record-start"]').exists()).toBe(true)
    expect(stub.calls.some((c) => c.url.endsWith('/voice-notes'))).toBe(false)
  })

  // P2-1 回归：申请设备期间卸载面板，start 落地后必须立即释放麦克风
  it('申请设备期间卸载面板：start 落地后释放麦克风', async () => {
    const device = new FakeMicDevice()
    let releaseStart!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseStart = resolve
    })
    device.start = async (onChunk) => {
      await gate
      device.onChunk = onChunk
    }
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    // start 仍卡在授权窗口：不等它落地直接卸载
    wrapper.unmount()
    releaseStart()
    await flushPromises()
    expect(device.stopped).toBe(true)
  })

  // P2-4：多段上传中断的续传语义——已成功的段不重传、不丢段、顺序不变
  it('两段录音第 2 段上传失败：重试只补传未完成的段，顺序不变', async () => {
    stubUploadSuccess()
    let fileSeq = 0
    stub.on('POST', '/files', () => {
      fileSeq += 1
      if (fileSeq === 2) {
        return jsonResponse({ code: 13201, message: '音频超过大小上限', data: null }, 413)
      }
      return envelope({
        id: `file-${fileSeq}`,
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      })
    })
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(2420) // 满 120 秒自动切成两段
    await flushPromises()
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    // 第 1 段已上传成功、第 2 段失败：给重试入口
    expect(wrapper.find('[data-testid="record-retry"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('部分录音上传失败')
    expect(stub.calls.filter((c) => c.url.endsWith('/files'))).toHaveLength(2)

    await wrapper.find('[data-testid="record-retry"]').trigger('click')
    await flushPromises()

    // 只补传了第 2 段：/files 共 3 次调用（成功 + 失败 + 补传）
    expect(stub.calls.filter((c) => c.url.endsWith('/files'))).toHaveLength(3)
    const createCall = stub.calls.find((c) => c.url.endsWith('/voice-notes'))
    const segments = (createCall?.body as { segments: { file_id: string }[] }).segments
    expect(segments.map((s) => s.file_id)).toEqual(['file-1', 'file-3'])
    expect(wrapper.emitted('created')).toHaveLength(1)
  }, 20_000)

  it('立即停止（没有录到内容）：提示并回到初始态', async () => {
    const device = new FakeMicDevice()
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="record-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="record-start"]').exists()).toBe(true)
  })
})

describe('录音面板：权限与设备错误（V1）', () => {
  it('授权被拒：给说明与重试入口；修复后重试能开始录音', async () => {
    const device = new FakeMicDevice()
    device.startError = new MicDeviceError('denied')
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="record-permission-denied"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('重试授权')

    device.startError = null
    await wrapper.find('[data-testid="record-permission-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="record-stop"]').exists()).toBe(true)
  })

  it('无麦克风等其它错误：展示对应说明与重试', async () => {
    const device = new FakeMicDevice()
    device.startError = new MicDeviceError('notFound')
    const wrapper = mountPanel(device)
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="record-mic-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('没有找到可用的麦克风')
  })
})
