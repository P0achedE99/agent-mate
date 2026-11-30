import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import AttachmentGrid from '@/components/chat/AttachmentGrid.vue'
import { handleShortcutEvent, type ShortcutActions } from '@/lib/shortcuts'
import { resetAttachmentUrlCache } from '@/lib/chat/attachment-url'
import { apiCreateFileUrl, apiDownloadFileContent } from '@/api/files'
import { ApiError } from '@/api/client'
import { toast } from 'vue-sonner'

/**
 * 消息图片附件（B1）的大图预览。重点回归 P1：预览开着时按 Esc 必须
 * 由 document 上的预览监听先拦截（preventDefault + stopPropagation），
 * 不能等 Vue 把对话框节点移掉后让 window 上的全局快捷键顺手停止生成。
 *
 * 视频附件（生视频产物）缩略图与图片同款交互：整格按钮 + 居中播放标识，
 * 点击进弹层播放（弹层里才有原生控件、不自动播放）；无地址（生成中 /
 * 签名失败）时显示「视频处理中」占位。
 *
 * 地址解析随附件列表变化：message.updated 整条替换消息后新出现的 fileId
 * 要自动补签（页面不刷新场景），已有 fileId 不重复请求，卸载后在途结果丢弃。
 *
 * 有效期（对话里的图片 / 视频只保留 7 天）：正常媒体悬停出现下载入口
 * （经鉴权接口取 Blob 再保存）；距过期不足 48 小时顶边居中显示「N 天后
 * 过期 / 24 小时内过期」徽标——不换行、不限宽，最小（96px）格子里也要
 * 无需悬停即可读全；已过期的显示占位，格子里只留「已过期」一行，完整
 * 保留期说明退到 title（悬停）与 sr-only（读屏）——不再签名、不渲染
 * img/video、点击不开弹层；下载失败（含 410 已过期）弹后端中文说明。
 */

vi.mock('@/api/files', () => ({
  apiCreateFileUrl: vi.fn(async () => 'http://localhost/signed/截图.png'),
  apiDownloadFileContent: vi.fn(async () => ({
    blob: new Blob(['media-data'], { type: 'image/png' }),
    filename: '截图.png',
  })),
}))

vi.mock('vue-sonner', () => ({
  toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() },
}))

const ATTACHMENT = {
  fileId: 'f-1',
  fileName: '截图.png',
  mimeType: 'image/png',
  sizeBytes: 1024,
  textStatus: null,
  pageCount: null,
  charCount: null,
  expiresAt: null,
  expired: false,
}

const VIDEO_ATTACHMENT = {
  fileId: 'v-1',
  fileName: '演示视频.mp4',
  mimeType: 'video/mp4',
  sizeBytes: 4096,
  textStatus: null,
  pageCount: null,
  charCount: null,
  expiresAt: null,
  expired: false,
}

const HOUR = 60 * 60 * 1000

async function mountGrid(attachments: unknown[] = [ATTACHMENT]) {
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': zhCN },
  })
  const wrapper = mount(AttachmentGrid, {
    props: { attachments: attachments as never },
    global: { plugins: [i18n] },
  })
  await flushPromises()
  return wrapper
}

/** 与布局壳一致的 window 级全局快捷键监听（生成中） */
function installWindowShortcuts(stopGeneration: ReturnType<typeof vi.fn>) {
  const actions: ShortcutActions = {
    isAuthenticated: () => true,
    isGenerating: () => true,
    isNavDrawerOpen: () => false,
    newChat: () => {},
    openCommandPalette: () => {},
    openAgentSwitcher: () => {},
    stopGeneration,
    openShortcutsHelp: () => {},
  }
  const listener = (event: KeyboardEvent) => handleShortcutEvent(event, actions)
  window.addEventListener('keydown', listener)
  return () => window.removeEventListener('keydown', listener)
}

/** 拦截 downloadBlob 的触发保存：记录每个下载用到的文件名 */
function stubAnchorDownload(): string[] {
  const clicks: string[] = []
  const click = HTMLAnchorElement.prototype.click
  HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
    clicks.push(this.download)
  }
  const revoke = URL.revokeObjectURL
  URL.revokeObjectURL = () => {}
  const create = URL.createObjectURL
  URL.createObjectURL = () => 'blob:mock'
  ;(stubAnchorDownload as unknown as { restore: () => void }).restore = () => {
    HTMLAnchorElement.prototype.click = click
    URL.revokeObjectURL = revoke
    URL.createObjectURL = create
  }
  return clicks
}

beforeEach(() => {
  document.body.innerHTML = ''
  resetAttachmentUrlCache()
  vi.mocked(apiCreateFileUrl).mockClear()
  vi.mocked(apiDownloadFileContent).mockClear()
  vi.mocked(toast.error).mockClear()
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('图片附件的大图预览（B1 + P1 回归）', () => {
  it('点缩略图打开预览，Esc 关闭；事件被拦截，window 上的全局处理器不停止生成', async () => {
    const wrapper = await mountGrid()
    await wrapper.find('button').trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull()

    const stopGeneration = vi.fn()
    const removeWindowListener = installWindowShortcuts(stopGeneration)
    try {
      // 真实时序（P3 缺口用例）：预览监听挂在 document，先于 window 上的全局
      // 快捷键执行——它关掉预览并拦截事件，window 只收到已消费的事件
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      await flushPromises()

      expect(document.body.querySelector('[role="dialog"]')).toBeNull()
      expect(event.defaultPrevented).toBe(true)
      // 全局处理器对「已被其他处理器消费」的事件直接让位：不会停止生成
      expect(stopGeneration).not.toHaveBeenCalled()
    } finally {
      removeWindowListener()
      wrapper.unmount()
    }
  })

  it('预览没开时 Esc 不拦截：全局快捷键按原规则处理（生成中即停止）', async () => {
    const wrapper = await mountGrid()
    const stopGeneration = vi.fn()
    const removeWindowListener = installWindowShortcuts(stopGeneration)
    try {
      const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
      document.dispatchEvent(event)
      await flushPromises()

      // 没有弹层时本组件不碰事件：Esc 按原规则停止生成（若组件误拦截，
      // 全局处理器会对 defaultPrevented 让位，这里就是 0 次）
      expect(stopGeneration).toHaveBeenCalledTimes(1)
    } finally {
      removeWindowListener()
      wrapper.unmount()
    }
  })

  it('点关闭按钮与点遮罩都能关掉预览', async () => {
    const wrapper = await mountGrid()
    await wrapper.find('button').trigger('click')
    const dialog = document.body.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()

    ;(dialog!.querySelector('button[aria-label="取消"]') as HTMLButtonElement).click()
    await flushPromises()
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()

    await wrapper.find('button').trigger('click')
    document.body.querySelector('[role="dialog"]')!.dispatchEvent(new MouseEvent('click'))
    await flushPromises()
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    wrapper.unmount()
  })
})

describe('视频附件（生视频产物）', () => {
  it('有地址时缩略图是整格按钮：无原生控件、preload=metadata、不自动播放，居中播放标识', async () => {
    const wrapper = await mountGrid([VIDEO_ATTACHMENT])
    const cell = wrapper.find('button[aria-label="查看视频 演示视频.mp4"]')
    expect(cell.exists()).toBe(true)
    const video = cell.find('video')
    expect(video.exists()).toBe(true)
    expect(video.attributes('src')).toBe('http://localhost/signed/截图.png')
    // 硬约束：缩略图内没有原生控件（96px 里播放条没法点），播放统一进弹层
    expect(video.attributes('controls')).toBeUndefined()
    expect(video.attributes('preload')).toBe('metadata')
    // 硬约束：缩略格里绝不自动播放
    expect(video.attributes('autoplay')).toBeUndefined()
    // 居中播放标识：半透明圆底 + 播放三角（Icon 组件的 svg 是 fill=none，此处不同）
    expect(cell.find('span.rounded-full').exists()).toBe(true)
    expect(cell.find('svg[fill="currentColor"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('点缩略图任意位置进弹层：弹层里是带控件、不自动播放的 video，Esc 关闭', async () => {
    const wrapper = await mountGrid([VIDEO_ATTACHMENT])
    const openButton = wrapper.find('button[aria-label="查看视频 演示视频.mp4"]')
    expect(openButton.exists()).toBe(true)
    await openButton.trigger('click')

    const dialog = document.body.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()
    const dialogVideo = dialog!.querySelector('video')
    expect(dialogVideo).not.toBeNull()
    expect(dialogVideo!.getAttribute('controls')).not.toBeNull()
    // 弹层不自动播放：是否出声由用户点播放决定（避开浏览器自动播放策略）
    expect(dialogVideo!.hasAttribute('autoplay')).toBe(false)

    const event = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true, bubbles: true })
    document.dispatchEvent(event)
    await flushPromises()
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    expect(event.defaultPrevented).toBe(true)
    // 弹层关闭后只剩缩略图预览，没有隐藏播放器
    expect(wrapper.find('video').exists()).toBe(true)
    wrapper.unmount()
  })

  it('图片与视频混排：两种格子都是按钮，图片走 img、视频走无控件 video', async () => {
    const wrapper = await mountGrid([ATTACHMENT, VIDEO_ATTACHMENT])
    expect(wrapper.find('img').exists()).toBe(true)
    expect(wrapper.find('video').exists()).toBe(true)
    expect(wrapper.find('button[aria-label="查看图片 截图.png"]').exists()).toBe(true)
    expect(wrapper.find('button[aria-label="查看视频 演示视频.mp4"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('没有地址时显示「视频处理中」占位：不渲染播放器与播放标识，点击不进弹层', async () => {
    vi.mocked(apiCreateFileUrl).mockRejectedValueOnce(new Error('签名失败'))
    const wrapper = await mountGrid([VIDEO_ATTACHMENT])
    expect(wrapper.find('video').exists()).toBe(false)
    expect(wrapper.text()).toContain('视频处理中')
    // 与图片占位同款：格子仍是按钮，但无地址可看，点击不开弹层
    const cell = wrapper.find('button[aria-label="查看视频 演示视频.mp4"]')
    expect(cell.exists()).toBe(true)
    expect(cell.find('span.rounded-full').exists()).toBe(false)
    await cell.trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    wrapper.unmount()
  })
})

describe('附件地址随列表变化补签（message.updated 整条替换消息）', () => {
  it('初始 1 个附件取 1 次；追加附件只为新 fileId 补取，已有得不重复取', async () => {
    const wrapper = await mountGrid([ATTACHMENT])
    expect(vi.mocked(apiCreateFileUrl).mock.calls.map((call) => call[0])).toEqual(['f-1'])

    // 模拟 message.updated：整条替换后多出一个视频附件（页面不刷新）
    await wrapper.setProps({ attachments: [ATTACHMENT, VIDEO_ATTACHMENT] as never })
    await flushPromises()

    expect(vi.mocked(apiCreateFileUrl).mock.calls.map((call) => call[0])).toEqual(['f-1', 'v-1'])
    // 新附件的地址就绪：格子不再停在「视频处理中」占位
    expect(wrapper.find('button[aria-label="查看视频 演示视频.mp4"] video').exists()).toBe(true)
    wrapper.unmount()
  })

  it('卸载后才 resolve 的签名结果不写入状态：无告警、无异常', async () => {
    let resolveUrl!: (url: string) => void
    vi.mocked(apiCreateFileUrl).mockImplementationOnce(
      () =>
        new Promise<string>((resolve) => {
          resolveUrl = resolve
        }),
    )
    const wrapper = await mountGrid([ATTACHMENT])
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    wrapper.unmount()

    // 卸载时签名还在途，随后才返回：结果必须被丢弃
    resolveUrl('http://localhost/signed/late.png')
    await flushPromises()

    expect(warnSpy).not.toHaveBeenCalled()
    expect(errorSpy).not.toHaveBeenCalled()
    warnSpy.mockRestore()
    errorSpy.mockRestore()
  })
})

describe('媒体下载（对话里的图片 / 视频只保留 7 天配套）', () => {
  it('地址就绪后缩略图角落有下载入口；点击经鉴权接口取 Blob，按解析出的文件名触发保存', async () => {
    const wrapper = await mountGrid([ATTACHMENT])
    const button = wrapper.find('[data-testid="media-download"]')
    expect(button.exists()).toBe(true)
    // 读屏名称带文件名（同屏多个下载入口可区分）
    expect(button.attributes('aria-label')).toBe('下载 截图.png')

    const clicks = stubAnchorDownload()
    try {
      await button.trigger('click')
      await flushPromises()
      // 鉴权接口取内容（fallback 用附件自带的文件名），下载用 Content-Disposition 解析出的名字
      expect(vi.mocked(apiDownloadFileContent)).toHaveBeenCalledWith('f-1', '截图.png')
      expect(clicks).toEqual(['截图.png'])
      // 失败提示不该误报
      expect(toast.error).not.toHaveBeenCalled()
    } finally {
      ;(stubAnchorDownload as unknown as { restore: () => void }).restore()
    }
    wrapper.unmount()
  })

  it('下载进行中有忙碌状态；其余下载入口置灰；在途不重复发起；完成后恢复', async () => {
    let resolveDownload!: (value: { blob: Blob; filename: string }) => void
    vi.mocked(apiDownloadFileContent).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveDownload = resolve
        }),
    )
    stubAnchorDownload()
    try {
      const wrapper = await mountGrid([ATTACHMENT, VIDEO_ATTACHMENT])
      let buttons = wrapper.findAll('[data-testid="media-download"]')
      expect(buttons).toHaveLength(2)
      await buttons[0]!.trigger('click')
      buttons = wrapper.findAll('[data-testid="media-download"]')
      // 发起方忙碌（aria-busy）；另一格的下载按钮置灰（disabled），不静默忽略
      expect(buttons[0]!.attributes('aria-busy')).toBe('true')
      expect(buttons[0]!.attributes('disabled')).toBeUndefined()
      expect(buttons[1]!.attributes('disabled')).toBeDefined()
      // 在途再点（同一格）：在途记账兜底，不重复发请求
      await buttons[0]!.trigger('click')
      expect(vi.mocked(apiDownloadFileContent)).toHaveBeenCalledTimes(1)

      resolveDownload({ blob: new Blob(['x']), filename: '截图.png' })
      await flushPromises()
      buttons = wrapper.findAll('[data-testid="media-download"]')
      expect(buttons[0]!.attributes('aria-busy')).not.toBe('true')
      expect(buttons[1]!.attributes('disabled')).toBeUndefined()
      wrapper.unmount()
    } finally {
      ;(stubAnchorDownload as unknown as { restore: () => void }).restore()
    }
  })

  it('下载失败：弹后端中文说明（ApiError message 可直接展示）', async () => {
    vi.mocked(apiDownloadFileContent).mockRejectedValueOnce(new Error('网络中断'))
    const wrapper = await mountGrid([ATTACHMENT])
    stubAnchorDownload()
    try {
      await wrapper.find('[data-testid="media-download"]').trigger('click')
      await flushPromises()
      expect(toast.error).toHaveBeenCalledWith('下载失败，请稍后重试')
    } finally {
      ;(stubAnchorDownload as unknown as { restore: () => void }).restore()
    }
    wrapper.unmount()
  })

  it('已过期再下载（410/11309）：弹服务端的中文说明，格子翻转为过期占位', async () => {
    vi.mocked(apiDownloadFileContent).mockRejectedValueOnce(
      new ApiError('文件已过期（对话里的图片和视频只保留 7 天）', 410, '11309'),
    )
    const wrapper = await mountGrid([ATTACHMENT])
    stubAnchorDownload()
    try {
      await wrapper.find('[data-testid="media-download"]').trigger('click')
      await flushPromises()
      expect(toast.error).toHaveBeenCalledWith('文件已过期（对话里的图片和视频只保留 7 天）')
      // 服务端确认过期：本地翻转状态（页面不刷新），下载入口随地址一起消失
      expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="media-download"]').exists()).toBe(false)
      expect(wrapper.find('img').exists()).toBe(false)
    } finally {
      ;(stubAnchorDownload as unknown as { restore: () => void }).restore()
    }
    wrapper.unmount()
  })

  it('弹层里也有下载入口：点击下载当前预览的文件', async () => {
    const wrapper = await mountGrid([ATTACHMENT])
    await wrapper.find('button[aria-label="查看图片 截图.png"]').trigger('click')
    const dialog = document.body.querySelector('[role="dialog"]')
    expect(dialog).not.toBeNull()
    const lightboxButton = dialog!.querySelector(
      '[data-testid="lightbox-download"]',
    ) as HTMLButtonElement
    expect(lightboxButton).not.toBeNull()

    const clicks = stubAnchorDownload()
    try {
      lightboxButton.click()
      await flushPromises()
      expect(vi.mocked(apiDownloadFileContent)).toHaveBeenCalledWith('f-1', '截图.png')
      expect(clicks).toEqual(['截图.png'])
      // 弹层下载按钮拦住了点击：预览不被误关
      expect(document.body.querySelector('[role="dialog"]')).not.toBeNull()
    } finally {
      ;(stubAnchorDownload as unknown as { restore: () => void }).restore()
    }
    wrapper.unmount()
  })
})

describe('到期提醒与过期占位（保留 7 天）', () => {
  it('距过期不足 48 小时：角落徽标「1 天后过期」，完整时间并入读屏描述并提示「请及时下载保存」', async () => {
    const soon = {
      ...ATTACHMENT,
      fileId: 'soon-1',
      expiresAt: new Date(Date.now() + 25 * HOUR).toISOString(),
    }
    const wrapper = await mountGrid([soon])
    const badge = wrapper.find('[data-testid="media-expiry-badge"]')
    expect(badge.exists()).toBe(true)
    expect(badge.text()).toBe('1 天后过期')
    // 回归：徽标曾被不存在的 text-10 档回退 14px 并被限宽截断成「1 天后…」；
    // 现在必须不换行、不省略，最小格子里无需悬停即可读全
    expect(badge.classes()).toContain('whitespace-nowrap')
    expect(badge.classes()).not.toContain('truncate')
    const tooltip = badge.attributes('title') ?? ''
    expect(tooltip).toContain('请及时下载保存')
    expect(tooltip).toContain('过期')
    // 完整过期时间只有悬停能看：读屏经打开按钮的 aria-label 拿到同一句
    const openButton = wrapper.find('button')
    expect(openButton.attributes('aria-label')).toContain('查看图片')
    expect(openButton.attributes('aria-label')).toContain('请及时下载保存')
    // 徽标不挤占缩略图：格子仍可点开预览
    await openButton.trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull()
    wrapper.unmount()
  })

  it('不足 24 小时显示「24 小时内过期」（不区分日历上的明天）；超出窗口或无有效期（旧快照）不显示徽标', async () => {
    const today = {
      ...ATTACHMENT,
      fileId: 'today-1',
      expiresAt: new Date(Date.now() + 12 * HOUR).toISOString(),
    }
    const far = {
      ...VIDEO_ATTACHMENT,
      fileId: 'far-1',
      expiresAt: new Date(Date.now() + 6 * 24 * HOUR).toISOString(),
    }
    const wrapper = await mountGrid([today, far, ATTACHMENT])
    const badges = wrapper.findAll('[data-testid="media-expiry-badge"]')
    expect(badges).toHaveLength(1)
    expect(badges[0]!.text()).toBe('24 小时内过期')
    // 「24 小时内过期」是最长徽标文案，正是此前被截断的那句：不许再省略
    expect(badges[0]!.classes()).toContain('whitespace-nowrap')
    expect(badges[0]!.classes()).not.toContain('truncate')
    wrapper.unmount()
  })

  it('已过期图片：占位「图片已过期」+ 保留期说明，不渲染 img、不签名、无下载入口、点击不开弹层', async () => {
    const expired = { ...ATTACHMENT, fileId: 'expired-img', expired: true }
    const wrapper = await mountGrid([expired])
    const placeholder = wrapper.find('[data-testid="media-expired"]')
    expect(placeholder.exists()).toBe(true)
    expect(placeholder.text()).toContain('图片已过期')
    // 96px 格子里保留期说明不再可见（会挤成三四行）：退到 title（悬停）
    // 与 sr-only（读屏），DOM 里仍要有完整这句
    expect(placeholder.attributes('title')).toBe('对话里的图片、视频、语音与文档附件只保留 7 天')
    expect(placeholder.find('.sr-only').text()).toBe('对话里的图片、视频、语音与文档附件只保留 7 天')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('[data-testid="media-download"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="media-expiry-badge"]').exists()).toBe(false)
    // 服务器已清理：不再浪费一次必然失败的签名请求
    expect(apiCreateFileUrl).not.toHaveBeenCalled()
    await placeholder.trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    wrapper.unmount()
  })

  it('已过期视频：占位「视频已过期」，不渲染 video、不签名、点击不开弹层', async () => {
    const expired = { ...VIDEO_ATTACHMENT, fileId: 'expired-vid', expired: true }
    const wrapper = await mountGrid([expired])
    const placeholder = wrapper.find('[data-testid="media-expired"]')
    expect(placeholder.exists()).toBe(true)
    expect(placeholder.text()).toContain('视频已过期')
    expect(wrapper.find('video').exists()).toBe(false)
    expect(apiCreateFileUrl).not.toHaveBeenCalled()
    await placeholder.trigger('click')
    expect(document.body.querySelector('[role="dialog"]')).toBeNull()
    wrapper.unmount()
  })

  it('过期占位与正常附件混排：只有过期的格子变占位，正常格子照常查看与下载', async () => {
    const expired = { ...ATTACHMENT, fileId: 'expired-img', expired: true }
    const wrapper = await mountGrid([expired, ATTACHMENT])
    expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(true)
    expect(wrapper.find('img').exists()).toBe(true)
    expect(wrapper.find('[data-testid="media-download"]').exists()).toBe(true)
    // 混排时正常附件仍照常签名：只为没过期的那一个签、且只签一次
    expect(vi.mocked(apiCreateFileUrl)).toHaveBeenCalledTimes(1)
    expect(vi.mocked(apiCreateFileUrl)).toHaveBeenCalledWith('f-1', 3600)
    wrapper.unmount()
  })

  it('预签名返回 410/11309（快照未标 expired）：以服务端为准翻转为过期占位，并不再重复请求', async () => {
    vi.mocked(apiCreateFileUrl).mockRejectedValue(
      new ApiError('文件已过期（对话里的图片和视频只保留 7 天）', 410, '11309'),
    )
    const wrapper = await mountGrid([ATTACHMENT])
    const placeholder = wrapper.find('[data-testid="media-expired"]')
    expect(placeholder.exists()).toBe(true)
    expect(placeholder.text()).toContain('图片已过期')
    expect(wrapper.find('img').exists()).toBe(false)
    expect(wrapper.find('[data-testid="media-download"]').exists()).toBe(false)
    expect(vi.mocked(apiCreateFileUrl)).toHaveBeenCalledTimes(1)

    // message.updated 整条替换（页面不刷新）也不对同一文件再发必然 410 的请求
    await wrapper.setProps({ attachments: [{ ...ATTACHMENT }] as never })
    await flushPromises()
    expect(vi.mocked(apiCreateFileUrl)).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('其它签名失败不翻转过期态：视频仍显示「处理中」占位', async () => {
    vi.mocked(apiCreateFileUrl).mockRejectedValue(new Error('签名失败'))
    const wrapper = await mountGrid([VIDEO_ATTACHMENT])
    expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('视频处理中')
    wrapper.unmount()
  })

  it('页面开着跨过到期时刻：低频心跳把徽标格子翻转为过期占位', async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
      const soon = {
        ...ATTACHMENT,
        fileId: 'tick-2',
        expiresAt: new Date(Date.now() + 30_000).toISOString(),
      }
      const wrapper = await mountGrid([soon])
      expect(wrapper.find('[data-testid="media-expiry-badge"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(false)

      // 一分钟后心跳重算：过期时刻已过 → 占位替换徽标
      vi.setSystemTime(new Date(Date.now() + 60_000))
      vi.advanceTimersByTime(60_000)
      await flushPromises()
      expect(wrapper.find('[data-testid="media-expired"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="media-expiry-badge"]').exists()).toBe(false)
      expect(wrapper.find('img').exists()).toBe(false)
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('页面开着跨过 48 小时提醒窗口：低频心跳让徽标出现', async () => {
    vi.useFakeTimers()
    try {
      vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
      // 窗口外 30 秒：此刻不提醒
      const later = {
        ...ATTACHMENT,
        fileId: 'tick-1',
        expiresAt: new Date(Date.now() + 48 * HOUR + 30_000).toISOString(),
      }
      const wrapper = await mountGrid([later])
      expect(wrapper.find('[data-testid="media-expiry-badge"]').exists()).toBe(false)

      // 一分钟后进入窗口（剩 47 小时 59 分）→「1 天后过期」
      vi.setSystemTime(new Date(Date.now() + 60_000))
      vi.advanceTimersByTime(60_000)
      await flushPromises()
      const badge = wrapper.find('[data-testid="media-expiry-badge"]')
      expect(badge.exists()).toBe(true)
      expect(badge.text()).toBe('1 天后过期')
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })
})
