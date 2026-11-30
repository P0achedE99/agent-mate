import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { createPinia, setActivePinia } from 'pinia'
import { RouterLink, createMemoryHistory, createRouter } from 'vue-router'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import VoiceNotesView from '@/views/VoiceNotesView.vue'
import NavList from '@/components/layout/NavList.vue'
import { Select } from '@/components/ui'
import appRouter from '@/router'
import type { AudioChunk, AudioDevice } from '@/lib/audio'

/** 口述速记列表页（V1）：三态、搜索、分页、录制入口与导航接线 */

const FRAME_SAMPLES = 800 // 16 kHz × 50ms

/** 假麦克风设备：给录音面板喂采样 */
class FakeMicDevice implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  stopped = false

  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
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

const zhMessages = (await import('@/locales/zh-CN')).default

function noteDto(over: Record<string, unknown> = {}) {
  return {
    id: 'vn-1',
    title: '周会记录',
    status: 'ready',
    error_message: null,
    segment_count: 2,
    duration_ms: 65000,
    text: '第一段内容\n第二段内容',
    refined_text: null,
    refine_status: 'none',
    refine_instruction: null,
    tags: ['工作', '待办'],
    audio_urls: [],
    created_at: '2026-03-01T08:00:00Z',
    updated_at: '2026-03-01T08:00:00Z',
    transcribed_at: '2026-03-01T08:01:00Z',
    ...over,
  }
}

function stubList(list: unknown[], total = list.length) {
  stub.on('GET', '/voice-notes', () => envelope({ list, total, page: 1, page_size: 20 }))
}

function makeAppRouter() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/voice-notes', name: 'voice-notes', component: VoiceNotesView },
      {
        path: '/voice-notes/:noteId',
        name: 'voice-note-detail',
        component: VoiceNotesView,
      },
      { path: '/', name: 'home', component: { template: '<div />' } },
    ],
  })
  router.push('/voice-notes')
  return router
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhMessages },
})

async function mountView() {
  const router = makeAppRouter()
  await router.isReady()
  const wrapper = mount(VoiceNotesView, {
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
  return { wrapper, router }
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('口述速记列表（V1）', () => {
  it('加载中：骨架占位', async () => {
    stub.on('GET', '/voice-notes', () => new Promise(() => undefined)) // 挂起请求
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="voice-notes-loading"]').exists()).toBe(true)
  })

  it('加载失败：展示错误与重试，重试成功后渲染列表', async () => {
    stub.on('GET', '/voice-notes', () =>
      jsonResponse(errorEnvelope(50000, '服务开小差了'), 500),
    )
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="voice-notes-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('服务开小差了')

    stubList([noteDto()])
    await wrapper.find('[data-testid="voice-notes-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-notes-list"]').exists()).toBe(true)
  })

  it('空态：引导去录音', async () => {
    stubList([])
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="voice-notes-empty"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('还没有速记')
    expect(wrapper.text()).toContain('开始录音')
  })

  it('列表项：标题、状态、时长、创建时间与标签', async () => {
    stubList([
      noteDto(),
      noteDto({
        id: 'vn-2',
        title: '',
        status: 'transcribing',
        text: '正文第一行\n其余',
        duration_ms: 3600000,
        tags: [],
      }),
      noteDto({ id: 'vn-3', status: 'failed', error_message: '语音识别渠道不可用' }),
    ])
    const { wrapper } = await mountView()
    expect(wrapper.text()).toContain('周会记录')
    expect(wrapper.text()).toContain('已就绪')
    expect(wrapper.text()).toContain('01:05') // 65 秒
    expect(wrapper.text()).toContain('#工作')
    // 空标题回落正文首行
    expect(wrapper.text()).toContain('正文第一行')
    expect(wrapper.text()).toContain('转写中')
    // 失败项展示原因
    expect(wrapper.text()).toContain('语音识别渠道不可用')
    // 时长满一小时 h:mm:ss
    expect(wrapper.text()).toContain('1:00:00')
  })

  it('搜索框 300 毫秒防抖后带 q 请求，长度上限 100', async () => {
    stubList([])
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="voice-notes-search"]').attributes('maxlength')).toBe('100')
    stub.calls.length = 0

    await wrapper.find('[data-testid="voice-notes-search"]').setValue('周会')
    expect(stub.calls).toHaveLength(0) // 防抖窗口内不发请求
    await new Promise((resolve) => setTimeout(resolve, 350))
    await flushPromises()
    expect(stub.calls).toHaveLength(1)
    expect(stub.calls[0].url).toContain('q=%E5%91%A8%E4%BC%9A')
  })

  it('翻页：请求带 page 参数，服务端返回页码回写当前页', async () => {
    // 分页桩：按请求里的 page 回显，模拟真实分页
    stub.on('GET', '/voice-notes', (call) => {
      const page = new URL(call.url, 'http://localhost').searchParams.get('page') ?? '1'
      return envelope({ list: [noteDto({ id: `vn-p${page}` })], total: 45, page: Number(page), page_size: 20 })
    })
    const { wrapper } = await mountView()
    stub.calls.length = 0

    // 翻页
    await wrapper.find('[data-testid="voice-notes-next"]').trigger('click')
    await flushPromises()
    expect(stub.calls.at(-1)?.url).toContain('page=2')

    // 上一页回到第 1 页
    await wrapper.find('[data-testid="voice-notes-prev"]').trigger('click')
    await flushPromises()
    expect(stub.calls.at(-1)?.url).toContain('page=1')
  })

  it('点击列表项进入详情路由', async () => {
    stubList([noteDto()])
    const { wrapper, router } = await mountView()
    await wrapper.find(`[data-testid="voice-note-item-vn-1"]`).trigger('click')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes/vn-1')
  })

  it('录制成功创建：进入新速记的详情路由（真实面板 + 假设备）', async () => {
    stubList([noteDto()])
    let fileSeq = 0
    stub.on('POST', '/files', () => {
      fileSeq += 1
      return envelope({
        id: `file-${fileSeq}`,
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      })
    })
    stub.on('POST', '/voice-notes', () =>
      envelope(noteDto({ id: 'vn-new', status: 'pending', text: '' })),
    )
    const device = new FakeMicDevice()
    const router = makeAppRouter()
    await router.isReady()
    const wrapper = mount(VoiceNotesView, {
      props: { deviceFactory: () => device },
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()

    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(4)
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    expect(router.currentRoute.value.path).toBe('/voice-notes/vn-new')
    const createCall = stub.calls.find((c) => c.url.endsWith('/voice-notes'))
    expect(createCall?.body).toEqual({ segments: [{ file_id: 'file-1', duration_ms: 200 }] })
  })

  it('详情模式按 noteId 渲染详情组件；返回列表（重挂载）后重拉数据', async () => {
    const router = makeAppRouter()
    router.push('/voice-notes/vn-1')
    await router.isReady()
    // 详情接口桩
    stub.on('GET', '/voice-notes/vn-1', () => envelope(noteDto({ status: 'transcribing' })))
    const wrapper = mount(VoiceNotesView, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-note-detail"]').exists()).toBe(true)

    // 返回列表：AppLayout 的 RouterView 按 path 作 key，列表/详情互切是整组件
    // 重挂载——生产路径没有「同实例切模式」，这里用卸载 + 重挂载模拟，
    // 数据由 onMounted 重拉（本视图不再监听路由变化）
    stubList([noteDto({ id: 'vn-fresh' })])
    await wrapper.find('[data-testid="detail-back"]').trigger('click')
    await flushPromises()
    wrapper.unmount()
    const remounted = mount(VoiceNotesView, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes')
    expect(remounted.find('[data-testid="voice-note-item-vn-fresh"]').exists()).toBe(true)
    remounted.unmount()
  })
})

describe('录音中的离开守卫', () => {
  it('录音中导航离开：拦下并弹确认；取消留在本页，确认放弃后放行并释放麦克风', async () => {
    stubList([noteDto()])
    const device = new FakeMicDevice()
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        // 经路由 props 注入假设备（RouterView 不会透传挂载参数）
        {
          path: '/voice-notes',
          name: 'voice-notes',
          component: VoiceNotesView,
          props: { deviceFactory: () => device },
        },
        { path: '/voice-notes/:noteId', name: 'voice-note-detail', component: VoiceNotesView },
        { path: '/', name: 'home', component: { template: '<div />' } },
      ],
    })
    router.push('/voice-notes')
    await router.isReady()
    // 经真实 RouterView 渲染，面板里的 onBeforeRouteLeave 才会注册
    const wrapper = mount({ template: '<RouterView />' }, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(2)

    // 点侧栏导航离开：守卫拦下，弹放弃确认
    await router.push('/')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes')
    expect(document.body.textContent).toContain('放弃这段录音')

    // 取消：留在本页、继续录音
    await [...document.querySelectorAll('button')]
      .find((b) => b.textContent?.trim() === '取消')!
      .click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes')

    // 再离开并确认放弃：导航放行，麦克风释放
    await router.push('/')
    await flushPromises()
    await [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'record-discard-confirm',
    )!.click()
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/')
    expect(device.stopped).toBe(true)
    wrapper.unmount()
  })

  // P1 回归：创建成功会自动跳转详情路由，面板的离开守卫此前按「还有未提交
  // 录音」把这次跳转拦下，弹「放弃这段录音」挡住进详情页。守卫只在经真实
  // RouterView 渲染时才注册，所以必须经 RouterView 挂载才能覆盖这条路径
  it('创建成功自动跳转详情：离开守卫不再拦下，不弹放弃确认（经真实 RouterView）', async () => {
    stubList([noteDto()])
    stub.on('POST', '/files', () =>
      envelope({
        id: 'file-1',
        file_name: 'a.wav',
        mime_type: 'audio/wav',
        size_bytes: 100,
        purpose: 'audio',
        created_at: '2026-01-01T00:00:00Z',
      }),
    )
    stub.on('POST', '/voice-notes', () =>
      envelope(noteDto({ id: 'vn-new', status: 'pending', text: '' })),
    )
    const device = new FakeMicDevice()
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/voice-notes',
          name: 'voice-notes',
          component: VoiceNotesView,
          props: { deviceFactory: () => device },
        },
        { path: '/voice-notes/:noteId', name: 'voice-note-detail', component: VoiceNotesView },
        { path: '/', name: 'home', component: { template: '<div />' } },
      ],
    })
    router.push('/voice-notes')
    await router.isReady()
    const wrapper = mount({ template: '<RouterView />' }, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()

    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(4)
    await wrapper.find('[data-testid="record-stop"]').trigger('click')
    await flushPromises()

    // 创建成功 → 自动进入详情路由；不弹「放弃这段录音」确认框
    expect(router.currentRoute.value.path).toBe('/voice-notes/vn-new')
    expect(document.body.textContent).not.toContain('放弃这段录音')
    expect(stub.calls.some((c) => c.method === 'POST' && c.url.endsWith('/voice-notes'))).toBe(true)
    wrapper.unmount()
  })

  // P3 回归：确认放弃后放行的导航失败时，申请中的 start 落地不得把面板写回
  // 「录音中」（停止按钮点了无效）；且新一轮录音后守卫必须重新生效
  it('确认放弃后放行失败：面板回到初始态、取消中的 start 落地不写回录音态；再次离开仍受守卫保护', async () => {
    stubList([noteDto()])
    const device = new FakeMicDevice()
    // start 卡在授权窗口，模拟取消落地与确认放弃并发
    let releaseStart!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseStart = resolve
    })
    device.start = async (onChunk) => {
      await gate
      device.onChunk = onChunk
    }
    const router = createRouter({
      history: createMemoryHistory(),
      routes: [
        {
          path: '/voice-notes',
          name: 'voice-notes',
          component: VoiceNotesView,
          props: { deviceFactory: () => device },
        },
        { path: '/voice-notes/:noteId', name: 'voice-note-detail', component: VoiceNotesView },
        { path: '/', name: 'home', component: { template: '<div />' } },
      ],
    })
    // 第一次放行的导航被目标路由拦截（模拟放行失败）
    let blockOnce = true
    router.beforeEach((to) => {
      if (to.path === '/' && blockOnce) {
        blockOnce = false
        return false
      }
    })
    router.push('/voice-notes')
    await router.isReady()
    const wrapper = mount({ template: '<RouterView />' }, {
      global: { plugins: [createPinia(), i18n, router] },
    })
    await flushPromises()

    await wrapper.find('[data-testid="record-start"]').trigger('click')
    // start 仍在授权窗口：离开 → 守卫拦下 → 确认放弃（取消录音并放行）
    await router.push('/')
    await flushPromises()
    await [...document.querySelectorAll('button')].find(
      (b) => b.getAttribute('data-testid') === 'record-discard-confirm',
    )!.click()
    await flushPromises()

    // 放行失败：留在列表页，面板已回到初始态
    expect(router.currentRoute.value.path).toBe('/voice-notes')
    expect(wrapper.find('[data-testid="record-start"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="record-stop"]').exists()).toBe(false)

    // 授权落地（这次 start 已被取消）：不得把面板写回「录音中」
    releaseStart()
    await flushPromises()
    expect(device.stopped).toBe(true)
    expect(wrapper.find('[data-testid="record-stop"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="record-start"]').exists()).toBe(true)

    // 再次录音后离开：守卫仍要拦（放行标记不能残留到新一轮录音）
    await wrapper.find('[data-testid="record-start"]').trigger('click')
    await flushPromises()
    device.emitLoudFrames(2)
    await router.push('/')
    await flushPromises()
    expect(router.currentRoute.value.path).toBe('/voice-notes')
    expect(document.body.textContent).toContain('放弃这段录音')
    wrapper.unmount()
  })
})

describe('导航与命令面板接线', () => {
  it('路由表：/voice-notes 列表与 /voice-notes/:noteId 详情，均需登录', () => {
    const list = appRouter.resolve({ name: 'voice-notes' })
    expect(list.matched.length).toBeGreaterThan(0)
    expect(list.matched.some((r) => r.meta.requiresAuth)).toBe(true)
    const detail = appRouter.resolve({ name: 'voice-note-detail', params: { noteId: 'vn-9' } })
    expect(detail.path).toBe('/voice-notes/vn-9')
    expect(detail.matched.some((r) => r.meta.requiresAuth)).toBe(true)
  })

  it('侧栏 voiceNotes 项：可点击的路由链接指向 /voice-notes，不再是禁用占位', async () => {
    const router = makeAppRouter()
    await router.isReady()
    const wrapper = mount(NavList, {
      props: { variant: 'drawer' },
      global: {
        plugins: [createPinia(), i18n, router],
        stubs: { ConversationSidebar: true },
      },
    })
    await flushPromises()
    const link = wrapper
      .findAllComponents(RouterLink)
      .find((l) => l.props('to') === '/voice-notes')
    expect(link).toBeDefined()
    expect(link!.props('to')).toBe('/voice-notes')
    // 禁用占位按钮里不应再出现口述速记
    const disabledButtons = wrapper.findAll('button[disabled]')
    expect(disabledButtons.some((b) => b.text().includes('口述速记'))).toBe(false)
  })
})

/** 弹层经 Teleport 挂在 body 上：输入与按钮一律用 document 查 */
function setBodyInput(testid: string, value: string): void {
  const input = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    `[data-testid="${testid}"]`,
  )
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

async function clickBodyButton(testid: string): Promise<void> {
  await flushPromises()
  const button = document.body.querySelector<HTMLButtonElement>(`[data-testid="${testid}"]`)
  if (!button) throw new Error(`找不到按钮 ${testid}`)
  button.click()
  await flushPromises()
}

describe('文字速记（source=text）', () => {
  it('列表项显示「文字」来源徽标；文字速记不显示时长，录音速记照旧', async () => {
    stubList([
      noteDto({
        id: 'vn-text',
        source: 'text',
        segment_count: 0,
        duration_ms: 0,
        text: '粘贴的正文',
        // 创建时间避开整分（否则会误中 00:00 的断言）
        created_at: '2026-03-01T08:05:30Z',
        updated_at: '2026-03-01T08:05:30Z',
      }),
      noteDto(),
    ])
    const { wrapper } = await mountView()
    expect(wrapper.find('[data-testid="voice-note-source-vn-text"]').text()).toBe('文字')
    // 文字速记没有时长概念：右侧只有创建时间，没有时长行
    expect(wrapper.find('[data-testid="voice-note-item-vn-text"]').text()).not.toContain('00:00')
    // 录音速记不标来源徽标，时长照常
    expect(wrapper.find('[data-testid="voice-note-source-vn-1"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="voice-note-item-vn-1"]').text()).toContain('01:05')
  })

  it('来源筛选：对当前页本地过滤，筛完没有命中给独立提示，可切回全部', async () => {
    stubList([noteDto()])
    const { wrapper } = await mountView()
    const selects = wrapper.findAllComponents(Select)
    expect(selects.length).toBe(2) // 状态 + 来源

    // 文字：录音速记被滤掉，本页没有文字速记 → 独立的空提示（不是「还没有速记」）
    await selects[1]!.vm.$emit('update:modelValue', 'text')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-notes-source-empty"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="voice-note-item-vn-1"]').exists()).toBe(false)

    // 录音：命中
    await selects[1]!.vm.$emit('update:modelValue', 'audio')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-note-item-vn-1"]').exists()).toBe(true)

    // 全部：恢复
    await selects[1]!.vm.$emit('update:modelValue', 'all')
    await flushPromises()
    expect(wrapper.find('[data-testid="voice-note-item-vn-1"]').exists()).toBe(true)
  })

  it('写文字速记：弹层填写后 POST /voice-notes/from-text，成功进详情', async () => {
    stubList([])
    stub.on('POST', '/voice-notes/from-text', (call) => {
      expect(call.body).toEqual({ text: '记一下周三开会', title: '周三例会', tags: ['工作'] })
      return envelope(
        noteDto({
          id: 'vn-text-new',
          status: 'ready',
          source: 'text',
          title: '周三例会',
          text: '记一下周三开会',
          tags: ['工作'],
          segment_count: 0,
          duration_ms: 0,
          audio_urls: [],
        }),
      )
    })
    const { wrapper, router } = await mountView()
    await wrapper.find('[data-testid="text-note-open"]').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('[data-testid="text-note-form"]')).not.toBeNull()

    // 正文为空时前端先拦：不发请求
    await clickBodyButton('text-note-submit')
    expect(document.body.querySelector('[data-testid="text-note-error"]')).not.toBeNull()
    expect(stub.calls.some((c) => c.url.endsWith('/voice-notes/from-text'))).toBe(false)

    setBodyInput('text-note-title', '周三例会')
    setBodyInput('text-note-text', '记一下周三开会')
    setBodyInput('text-note-tags', '工作')
    await clickBodyButton('text-note-submit')
    expect(stub.calls.some((c) => c.url.endsWith('/voice-notes/from-text'))).toBe(true)
    expect(router.currentRoute.value.path).toBe('/voice-notes/vn-text-new')
  })

  it('写文字速记：后端 422 的中文说明经 toast 展示，弹层不关、输入不丢', async () => {
    stubList([])
    stub.on('POST', '/voice-notes/from-text', () =>
      jsonResponse(errorEnvelope(13307, '文字速记的正文不能为空，且不能超过 4000 字'), 422),
    )
    const { wrapper } = await mountView()
    await wrapper.find('[data-testid="text-note-open"]').trigger('click')
    await flushPromises()
    setBodyInput('text-note-text', '正常正文')
    await clickBodyButton('text-note-submit')
    // 请求已发出且失败：弹层保持打开（错误经 toast 展示），正文还在输入框里
    expect(stub.calls.some((c) => c.url.endsWith('/voice-notes/from-text'))).toBe(true)
    expect(document.body.querySelector('[data-testid="text-note-form"]')).not.toBeNull()
    const textarea = document.body.querySelector<HTMLTextAreaElement>('[data-testid="text-note-text"]')
    expect(textarea?.value).toBe('正常正文')
  })
})
