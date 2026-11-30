import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import VoiceNoteDetail from '@/components/voicenote/VoiceNoteDetail.vue'
import { renderMarkdown } from '@/lib/chat/markdown'
import { toast } from 'vue-sonner'

/** 速记详情（V3）：轮询、回听、整理、编辑、重试、删除、复制 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub

const zhMessages = (await import('@/locales/zh-CN')).default

function noteDto(over: Record<string, unknown> = {}) {
  return {
    id: 'vn-1',
    title: '周会记录',
    status: 'ready',
    error_message: null,
    segment_count: 2,
    duration_ms: 65000,
    text: '第一段转写内容\n第二段转写内容',
    refined_text: null,
    refine_status: 'none',
    refine_instruction: null,
    tags: ['工作'],
    audio_urls: ['http://minio/seg-0?sig=1', 'http://minio/seg-1?sig=2'],
    created_at: '2026-03-01T08:00:00Z',
    updated_at: '2026-03-01T08:00:00Z',
    transcribed_at: '2026-03-01T08:01:00Z',
    ...over,
  }
}

function readyNote(over: Record<string, unknown> = {}) {
  return noteDto({ status: 'ready', ...over })
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhMessages },
})

function detailGets(): { url: string; method: string }[] {
  return stub.calls.filter((c) => c.method === 'GET' && c.url.includes('/voice-notes/vn-1'))
}

async function mountDetail() {
  const wrapper = mount(VoiceNoteDetail, {
    props: { noteId: 'vn-1', pollIntervalMs: 3000 },
    global: { plugins: [createPinia(), i18n] },
  })
  await flushPromises()
  return wrapper
}

function setDialogInput(selector: string, value: string) {
  const input = document.body.querySelector<HTMLInputElement>(selector)
  if (!input) throw new Error(`找不到输入框：${selector}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

async function clickBodyButton(testId: string) {
  const button = [...document.querySelectorAll('button')].find(
    (b) => b.getAttribute('data-testid') === testId,
  )
  if (!button) throw new Error(`找不到按钮：${testId}`)
  button.click()
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stub.on('GET', '/voice-notes/vn-1', () => envelope(readyNote()))
  vi.mocked(toast.success).mockClear()
  vi.mocked(toast.error).mockClear()
  vi.mocked(toast.info).mockClear()
})

afterEach(() => {
  stub.restore()
  vi.useRealTimers()
})

describe('速记详情：状态轮询（V3）', () => {
  it('非终态每 3 秒轮询，到终态停止', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'transcribing' })))
    const wrapper = await mountDetail()
    expect(detailGets()).toHaveLength(1)

    await vi.advanceTimersByTimeAsync(3000)
    expect(detailGets()).toHaveLength(2)
    await vi.advanceTimersByTimeAsync(3000)
    expect(detailGets()).toHaveLength(3)

    // 第三次轮询拉到就绪：到终态停止
    stub.on('GET', '/voice-notes/vn-1', () => envelope(readyNote()))
    await vi.advanceTimersByTimeAsync(3000)
    expect(detailGets()).toHaveLength(4)
    await vi.advanceTimersByTimeAsync(9000)
    expect(detailGets()).toHaveLength(4)
    expect(wrapper.find('[data-testid="full-text"]').text()).toContain('第一段转写内容')
  })

  it('转写中显示逐段占位与进度提示；离开页面（卸载）停止轮询', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'pending' })))
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="segment-text-0"]').text()).toContain('转写中')
    expect(wrapper.find('[data-testid="text-loading"]').exists()).toBe(true)

    const base = detailGets().length
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(9000)
    expect(detailGets().length).toBe(base)
  })

  it('失败态：展示失败原因与重试，重试后恢复轮询', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    // 挂载时是失败态
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(noteDto({ status: 'failed', error_message: '语音识别渠道不可用' })),
    )
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="detail-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('语音识别渠道不可用')

    // 重试受理；之后的刷新拉到转写中 → 恢复轮询
    stub.on('POST', '/voice-notes/vn-1/retry', () =>
      envelope(noteDto({ status: 'transcribing', error_message: null })),
    )
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'transcribing' })))
    await wrapper.find('[data-testid="detail-retry"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.url.endsWith('/voice-notes/vn-1/retry'))).toBe(true)

    // retry 后 refreshAndPoll：转写中 → 3 秒后再拉一次
    const base = detailGets().length
    await vi.advanceTimersByTimeAsync(3000)
    expect(detailGets().length).toBe(base + 1)
  })

  // 轮询失败保留旧数据继续展示，但要给一条「正在重试」的提示；
  // 连续失败只提示一次，恢复成功后重新计数
  it('轮询连续失败：保留旧数据并提示刷新失败；连续失败只提示一次，恢复后重新计数', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'transcribing' })))
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="text-loading"]').exists()).toBe(true)

    // 轮询失败：旧数据保留（转写占位还在），给一条提示
    stub.on('GET', '/voice-notes/vn-1', () =>
      jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500),
    )
    await vi.advanceTimersByTimeAsync(3000)
    expect(toast.error).toHaveBeenCalledWith('刷新失败，正在重试')
    expect(wrapper.find('[data-testid="text-loading"]').exists()).toBe(true)

    // 连续失败：不再重复提示
    await vi.advanceTimersByTimeAsync(3000)
    await vi.advanceTimersByTimeAsync(3000)
    expect(toast.error).toHaveBeenCalledTimes(1)

    // 恢复成功后再次失败：重新计数，又给一条提示
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'transcribing' })))
    await vi.advanceTimersByTimeAsync(3000)
    expect(toast.error).toHaveBeenCalledTimes(1)
    stub.on('GET', '/voice-notes/vn-1', () =>
      jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500),
    )
    await vi.advanceTimersByTimeAsync(3000)
    expect(toast.error).toHaveBeenCalledTimes(2)
  })
})

describe('速记详情：回听对照（V3）', () => {
  it('首次加载失败（非 404）：展示错误与重试而不是白屏，重试成功后渲染详情', async () => {
    stub.on('GET', '/voice-notes/vn-1', () =>
      jsonResponse({ code: 50000, message: '服务开小差了', data: null }, 500),
    )
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="detail-load-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('服务开小差了')

    stub.on('GET', '/voice-notes/vn-1', () => envelope(readyNote()))
    await wrapper.find('[data-testid="detail-load-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="detail-load-error"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="detail-header"]').exists()).toBe(true)
  })

  it('逐段渲染播放按钮与对照文字（全文按换行拆分）', async () => {
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="segment-row-0"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="segment-row-1"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="segment-text-0"]').text()).toContain('第一段转写内容')
    expect(wrapper.find('[data-testid="segment-text-1"]').text()).toContain('第二段转写内容')
    expect(wrapper.find('[data-testid="segment-play-0"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('01:05')
  })

  it('点击回听：共享 audio 元素载入对应预签名地址并播放', async () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue()
    const pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {})
    const wrapper = await mountDetail()

    await wrapper.find('[data-testid="segment-play-1"]').trigger('click')
    const audio = wrapper.find('[data-testid="detail-audio"]').element as HTMLAudioElement
    expect(audio.src).toContain('seg-1')
    expect(play).toHaveBeenCalled()

    // 再点一次停止回听
    await wrapper.find('[data-testid="segment-play-1"]').trigger('click')
    expect(pause).toHaveBeenCalled()
    play.mockRestore()
    pause.mockRestore()
  })

  it('回听地址临近过期：先重拉详情换新地址再播放', async () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue()
    // 连 Date 一起假：让「地址已过去 9.5 分钟」真实生效
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date'] })
    // 初始加载在 0 时刻；回听发生在 9.5 分钟后（名义 10 分钟有效期）
    const wrapper = await mountDetail()
    const before = detailGets().length
    await vi.advanceTimersByTimeAsync(9.5 * 60 * 1000)
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(readyNote({ audio_urls: ['http://minio/seg-0?sig=fresh', 'http://minio/seg-1?sig=fresh2'] })),
    )
    await wrapper.find('[data-testid="segment-play-0"]').trigger('click')
    await flushPromises()
    expect(detailGets().length).toBe(before + 1) // 先刷新详情
    const audio = wrapper.find('[data-testid="detail-audio"]').element as HTMLAudioElement
    expect(audio.src).toContain('sig=fresh') // 用的是新地址
    play.mockRestore()
  })

  // 语音纳入 7 天保留期：服务端对过期录音把回听地址置 null（预签名返回
  // 410/11309），前端按过期占位渲染并禁用播放入口；纪要文本照常可读
  it('某段回听地址为 null：显示过期占位，播放按钮禁用，全文照常可读', async () => {
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(readyNote({ audio_urls: [null, null] })),
    )
    const wrapper = await mountDetail()
    const expired = wrapper.find('[data-testid="segment-expired-0"]')
    expect(expired.exists()).toBe(true)
    expect(expired.text()).toContain('录音已过期（语音只保留 7 天）')
    const play = wrapper.find('[data-testid="segment-play-0"]')
    expect(play.exists()).toBe(true)
    expect(play.attributes('disabled')).toBeDefined()
    // 纪要文本不受回听过期影响
    expect(wrapper.find('[data-testid="full-text"]').text()).toContain('第一段转写内容')
    expect(wrapper.find('[data-testid="copy-full-text"]').exists()).toBe(true)
  })

  // 播放失败要保持未播放态，不能把按钮留在「停止回听」；自动播放策略拦截
  // 不是文件失效，走 toast 提示且不误标过期（这里 mock vue-sonner 断言提示给出）
  it('回听被自动播放策略拦截：不进入播放态、给出失败提示，不误标过期', async () => {
    const play = vi
      .spyOn(HTMLMediaElement.prototype, 'play')
      .mockRejectedValue(new DOMException('denied', 'NotAllowedError'))
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="segment-play-0"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="segment-play-0"]').text()).not.toContain('停止回听')
    expect(wrapper.find('[data-testid="segment-play-0"]').text()).toContain('回听')
    expect(toast.error).toHaveBeenCalledWith('回听播放失败，请稍后再试')
    expect(wrapper.find('[data-testid="segment-expired-0"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="segment-play-0"]').attributes('disabled')).toBeUndefined()
    play.mockRestore()
  })

  // 资源不可用（预签名地址被服务端 410 拒绝、解码失败等）：按过期占位处理，
  // 禁用该段播放入口、不再反复重试，也不再给「请稍后再试」的误导性提示
  it('回听资源不可用（播放返回非权限错误）：转为过期占位并禁用播放，不再重试', async () => {
    const play = vi
      .spyOn(HTMLMediaElement.prototype, 'play')
      .mockRejectedValue(new DOMException('broken', 'NotSupportedError'))
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="segment-play-0"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="segment-expired-0"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="segment-expired-0"]').text()).toContain('录音已过期')
    expect(wrapper.find('[data-testid="segment-play-0"]').attributes('disabled')).toBeDefined()
    expect(toast.error).not.toHaveBeenCalled()
    play.mockRestore()
  })

  // 播放中途预签名地址被服务端判过期（媒体 error 事件）：该段即时转为过期占位
  it('audio 元素 error 事件：该段转为过期占位并复位回听状态', async () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue()
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="segment-play-0"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="segment-play-0"]').text()).toContain('停止回听')

    await wrapper.find('[data-testid="detail-audio"]').trigger('error')
    expect(wrapper.find('[data-testid="segment-play-0"]').text()).not.toContain('停止回听')
    expect(wrapper.find('[data-testid="segment-expired-0"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="segment-play-0"]').attributes('disabled')).toBeDefined()
    play.mockRestore()
  })
})

describe('速记详情：全文复制与编辑（V3）', () => {
  it('复制全文：写入剪贴板并提示', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    })
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="copy-full-text"]').trigger('click')
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith('第一段转写内容\n第二段转写内容')
  })

  it('编辑标题与标签：PATCH 只带 title 与 tags，保存后详情更新', async () => {
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="detail-edit"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('编辑标题与标签')

    setDialogInput('#voice-note-edit-title', '新的标题')
    setDialogInput('#voice-note-edit-tags', '工作, 待办, 工作')
    await flushPromises()

    stub.on('PATCH', '/voice-notes/vn-1', () =>
      envelope(readyNote({ title: '新的标题', tags: ['工作', '待办'] })),
    )
    await clickBodyButton('edit-save')

    const patch = stub.calls.find((c) => c.method === 'PATCH')
    expect(patch?.body).toEqual({ title: '新的标题', tags: ['工作', '待办'] })
    expect(wrapper.find('[data-testid="detail-title"]').text()).toContain('新的标题')
  })

  it('标题清空允许保存（展示回落正文首行）：PATCH 只带改动的 title', async () => {
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="detail-edit"]').trigger('click')
    await flushPromises()
    setDialogInput('#voice-note-edit-title', '   ')
    await flushPromises()
    stub.on('PATCH', '/voice-notes/vn-1', () => envelope(readyNote({ title: '' })))
    await clickBodyButton('edit-save')

    const patch = stub.calls.find((c) => c.method === 'PATCH')
    expect(patch?.body).toEqual({ title: '' }) // tags 没改就不带
    // 空标题回落正文首行展示
    expect(wrapper.find('[data-testid="detail-title"]').text()).toContain('第一段转写内容')
  })

  it('编辑没有任何改动时保存：不发 PATCH，直接关闭弹窗', async () => {
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="detail-edit"]').trigger('click')
    await flushPromises()
    await clickBodyButton('edit-save')
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
    expect(document.body.textContent).not.toContain('编辑标题与标签')
  })

  it('超过 20 个标签：本地校验提示，不发请求', async () => {
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="detail-edit"]').trigger('click')
    await flushPromises()
    const tags = Array.from({ length: 21 }, (_, i) => `标签${i + 1}`).join(', ')
    setDialogInput('#voice-note-edit-tags', tags)
    await flushPromises()
    await clickBodyButton('edit-save')
    expect(document.body.textContent).toContain('标签最多 20 个')
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
  })

  it('单个标签超 30 字：本地校验提示，不发请求', async () => {
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="detail-edit"]').trigger('click')
    await flushPromises()
    setDialogInput('#voice-note-edit-tags', `${'长'.repeat(31)}, 常规`)
    await flushPromises()
    await clickBodyButton('edit-save')
    expect(document.body.textContent).toContain('单个标签不能超过 30 字')
    expect(stub.calls.some((c) => c.method === 'PATCH')).toBe(false)
  })
})

describe('速记详情：交给助手整理（V3）', () => {
  it('提交处理要求：带 instruction 请求，受理后轮询到结果', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const wrapper = await mountDetail()

    // 提交受理回 pending；提交后的刷新拉到 processing → 恢复轮询
    stub.on('POST', '/voice-notes/vn-1/refine', () =>
      envelope(readyNote({ refine_status: 'pending', refine_instruction: '总结成三句话要点' })),
    )
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(readyNote({ refine_status: 'processing', refine_instruction: '总结成三句话要点' })),
    )
    await wrapper.find('[data-testid="refine-instruction"]').setValue('总结成三句话要点')
    await wrapper.find('[data-testid="refine-submit"]').trigger('click')
    await flushPromises()

    const refineCall = stub.calls.find((c) => c.url.endsWith('/voice-notes/vn-1/refine'))
    expect(refineCall?.method).toBe('POST')
    expect(refineCall?.body).toEqual({ instruction: '总结成三句话要点' })
    expect(wrapper.find('[data-testid="refine-processing"]').exists()).toBe(true)

    // 处理中继续轮询
    const base = detailGets().length
    await vi.advanceTimersByTimeAsync(3000)
    expect(detailGets().length).toBe(base + 1)

    // 完成：展示整理结果并停止轮询
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(
        readyNote({
          refine_status: 'ready',
          refined_text: '一、二、三。',
          refine_instruction: '总结成三句话要点',
        }),
      ),
    )
    await vi.advanceTimersByTimeAsync(3000)
    // 整理结果的展示：内容与 Markdown 渲染断言在「按 Markdown 渲染」用例里做
    // （渲染器内有动态 import，假时钟下不落地，这里只钉住轮询到终态并出结果块）
    expect(wrapper.find('[data-testid="refined-text"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="detail-refine-status"]').text()).toBe('已整理')
    const settled = detailGets().length
    await vi.advanceTimersByTimeAsync(9000)
    expect(detailGets().length).toBe(settled)
  })

  it('处理要求留空提交：请求体不带 instruction 字段', async () => {
    stub.on('POST', '/voice-notes/vn-1/refine', () =>
      envelope(readyNote({ refine_status: 'pending' })),
    )
    const wrapper = await mountDetail()
    await wrapper.find('[data-testid="refine-submit"]').trigger('click')
    await flushPromises()
    const refineCall = stub.calls.find((c) => c.url.endsWith('/voice-notes/vn-1/refine'))
    expect(refineCall?.body).toBeUndefined()
  })

  it('整理失败态：提示可重新提交', async () => {
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(readyNote({ refine_status: 'failed', refined_text: null })),
    )
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="refine-failed"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="refine-submit"]').exists()).toBe(true)
  })

  it('整理结果按 Markdown 渲染（复用对话页渲染组件）', async () => {
    // 渲染管线（markdown-it/DOMPurify）走动态 import，首次加载落在宏任务队列，
    // flushPromises 等不到它：先预热一次把加载器缓存住，组件内的渲染链就只剩
    // 微任务，挂载后 DOM 确定可用
    await renderMarkdown('预热')
    stub.on('GET', '/voice-notes/vn-1', () =>
      envelope(
        readyNote({ refine_status: 'ready', refined_text: '## 要点\n\n- **第一**条内容' }),
      ),
    )
    const wrapper = await mountDetail()
    const refined = wrapper.find('[data-testid="refined-text"]')
    expect(refined.find('h2').exists()).toBe(true)
    expect(refined.find('strong').exists()).toBe(true)
    expect(refined.find('li').exists()).toBe(true)
    expect(refined.text()).toContain('要点')
    expect(refined.text()).toContain('第一')
  })
})

describe('速记详情：删除（V3）', () => {
  it('删除需二次确认：确认后 DELETE 并向父级发 deleted', async () => {
    stub.on('DELETE', '/voice-notes/vn-1', () => new Response(null, { status: 204 }))
    const wrapper = await mountDetail()

    await wrapper.find('[data-testid="detail-delete"]').trigger('click')
    await flushPromises()
    expect(document.body.textContent).toContain('删除这篇速记')
    expect(stub.calls.some((c) => c.method === 'DELETE')).toBe(false)

    await clickBodyButton('delete-confirm')
    expect(stub.calls.some((c) => c.method === 'DELETE')).toBe(true)
    expect(wrapper.emitted('deleted')).toHaveLength(1)
  })

  it('速记不存在：展示缺失态', async () => {
    stub.on('GET', '/voice-notes/vn-1', () =>
      jsonResponse({ code: 40400, message: '不存在', data: null }, 404),
    )
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="detail-not-found"]').exists()).toBe(true)
    expect(wrapper.emitted('deleted')).toBeUndefined()
  })
})

describe('速记详情：文字速记（source=text）', () => {
  function textNote(over: Record<string, unknown> = {}) {
    return readyNote({
      source: 'text',
      segment_count: 0,
      duration_ms: 0,
      audio_urls: [],
      text: '粘贴的一段会议记录正文',
      ...over,
    })
  }

  it('显示「文字」来源徽标；没有回听对照区块，只看全文', async () => {
    stub.on('GET', '/voice-notes/vn-1', () => envelope(textNote()))
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="detail-source"]').text()).toBe('文字')
    // 录音相关区块不出现：逐段回听、时长、段数
    expect(wrapper.find('[data-testid="detail-segments"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="detail-duration"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('段录音')
    // 全文照常展示与复制
    expect(wrapper.find('[data-testid="full-text"]').text()).toContain('粘贴的一段会议记录正文')
    expect(wrapper.find('[data-testid="copy-full-text"]').exists()).toBe(true)
  })

  it('录音速记不出现「文字」徽标，回听区块照常', async () => {
    const wrapper = await mountDetail()
    expect(wrapper.find('[data-testid="detail-source"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="detail-segments"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="detail-duration"]').exists()).toBe(true)
  })

  it('文字速记也能交给助手整理（与录音速记同路径）', async () => {
    stub.on('GET', '/voice-notes/vn-1', () => envelope(textNote()))
    const wrapper = await mountDetail()
    // 提交受理回 pending；提交后的刷新拉到 processing → 恢复轮询
    stub.on('POST', '/voice-notes/vn-1/refine', () => envelope(textNote({ refine_status: 'pending' })))
    stub.on('GET', '/voice-notes/vn-1', () => envelope(textNote({ refine_status: 'processing' })))
    await wrapper.find('[data-testid="refine-submit"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.endsWith('/refine'))).toBe(true)
    expect(wrapper.find('[data-testid="refine-processing"]').exists()).toBe(true)
  })
})
