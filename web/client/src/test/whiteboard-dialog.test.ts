import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import WhiteboardDialog from '@/components/chat/WhiteboardDialog.vue'
import ChatInput from '@/components/chat/ChatInput.vue'
import { useAuthStore } from '@/stores/auth'
import type { UserProfile } from '@/api/auth'
import { exportWhiteboardFile } from '@/lib/chat/whiteboard'

/**
 * 手绘白板（S20）：弹层挂载级冒烟（打开 / 绘制 / 撤销重做快捷键 / 清空与
 * 取消的确认 / 加入对话触发导出）+ ChatInput 的入口与「加入后进入待发送
 * 列表」。导出与上传都打桩：canvas 的 2D 上下文与 toBlob jsdom 没有。
 */

vi.mock('@/lib/chat/whiteboard', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/lib/chat/whiteboard')>()
  return { ...actual, exportWhiteboardFile: vi.fn() }
})
vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn() }))
vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import { apiUploadFile } from '@/api/files'

const exportMock = vi.mocked(exportWhiteboardFile)
const uploadMock = vi.mocked(apiUploadFile)

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

const EXPORTED_FILE = new File([new Blob(['png'])], '手绘-20260101-1200.png', { type: 'image/png' })

const USER: UserProfile = {
  id: 'u1',
  email: 'u1@example.com',
  nickname: '用户一',
  avatarFileId: null,
  role: 'user',
  status: 'active',
  mustChangePassword: false,
  createdAt: '2026-01-01T00:00:00Z',
}

/** 弹层经 reka-ui 传送到 body，用 document 级查找 */
function q(selector: string): HTMLElement | null {
  return document.querySelector(selector)
}

function asButton(element: Element | null): HTMLButtonElement {
  if (!element) throw new Error('元素不存在')
  return element as HTMLButtonElement
}

/** 给画布一个非零尺寸并派发一笔（按下 → 移动 → 抬起） */
async function drawStroke(clientPoints: Array<[number, number]>) {
  const canvas = q('[data-testid="whiteboard-canvas"]') as HTMLCanvasElement | null
  if (!canvas) throw new Error('画布不存在')
  canvas.getBoundingClientRect = () =>
    ({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: 200,
      bottom: 100,
      width: 200,
      height: 100,
      toJSON: () => ({}),
    }) as DOMRect
  canvas.dispatchEvent(
    new MouseEvent('pointerdown', {
      bubbles: true,
      button: 0,
      clientX: clientPoints[0]![0],
      clientY: clientPoints[0]![1],
    }),
  )
  for (const [x, y] of clientPoints.slice(1)) {
    canvas.dispatchEvent(new MouseEvent('pointermove', { bubbles: true, clientX: x, clientY: y }))
  }
  canvas.dispatchEvent(new MouseEvent('pointerup', { bubbles: true, button: 0 }))
  await flushPromises()
}

async function mountOpenDialog() {
  const wrapper = mount(WhiteboardDialog, {
    props: { open: false },
    global: { plugins: [i18n] },
  })
  await wrapper.setProps({ open: true })
  await flushPromises()
  await nextTick()
  return wrapper
}

/** 确认弹层（丢弃 / 清空共用）：未打开时抛错，防断言静默落空 */
function confirmDialog() {
  const accept = q('[data-testid="whiteboard-confirm-accept"]')
  const cancel = q('[data-testid="whiteboard-confirm-cancel"]')
  if (!accept || !cancel) throw new Error('确认弹层未打开')
  return { accept: asButton(accept), cancel: asButton(cancel) }
}

/** 原生 confirm 间谍：全组件不许再走浏览器原生 confirm */
let confirmSpy: MockInstance<(message?: string) => boolean>

beforeEach(() => {
  document.body.innerHTML = ''
  // jsdom 没有canvas 2D 上下文：静默返回 null（组件已有空守卫），免得每笔画刷错误日志
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null)
  confirmSpy = vi.spyOn(window, 'confirm')
  exportMock.mockReset()
  exportMock.mockResolvedValue(EXPORTED_FILE)
  uploadMock.mockReset()
  uploadMock.mockResolvedValue({
    id: 'file-1',
    fileName: '手绘-20260101-1200.png',
    mimeType: 'image/png',
    sizeBytes: 1024,
    purpose: 'image' as const,
    createdAt: '2026-01-01T00:00:00Z',
    expiresAt: null,
    expired: false,
  })
})

afterEach(() => {
  // 每个用例收尾统一兜一道：确认必须走弹层，不许碰原生 confirm
  expect(confirmSpy).not.toHaveBeenCalled()
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('白板弹层（挂载级冒烟）', () => {
  it('打开后渲染画布与工具栏；空白画布时「加入对话」禁用', async () => {
    await mountOpenDialog()
    expect(q('[data-testid="whiteboard-canvas"]')).not.toBeNull()
    expect(q('[data-testid="whiteboard-eraser"]')).not.toBeNull()
    expect(q('[data-testid="whiteboard-width"]')).not.toBeNull()
    expect(q('[data-testid="whiteboard-undo"]')).not.toBeNull()
    expect(q('[data-testid="whiteboard-redo"]')).not.toBeNull()
    expect(q('[data-testid="whiteboard-clear"]')).not.toBeNull()
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(true)
  })

  it('画一笔后「加入对话」可用；点击触发导出并向上提交 File，随后关闭', async () => {
    const wrapper = await mountOpenDialog()
    await drawStroke([
      [20, 20],
      [100, 50],
      [160, 80],
    ])
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(false)
    asButton(q('[data-testid="whiteboard-submit"]')).click()
    await flushPromises()
    expect(exportMock).toHaveBeenCalledTimes(1)
    const options = exportMock.mock.calls[0]![0]
    expect(options.strokes).toHaveLength(1)
    expect(options.strokes[0]!.points).toHaveLength(3)
    // 导出规格：底色不透明 + 画布 CSS 尺寸（导出尺寸换算在纯逻辑里测）
    expect(options.background).toBeTruthy()
    expect(options.cssWidth).toBeGreaterThan(0)
    expect(options.cssHeight).toBeGreaterThan(0)
    expect(wrapper.emitted('submit')).toEqual([[EXPORTED_FILE]])
    expect(wrapper.emitted('update:open')).toEqual([[false]])
  })

  it('Ctrl/Cmd+Z 撤销、Ctrl/Cmd+Shift+Z 重做，只在焦点位于弹层内时生效', async () => {
    await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    const undo = asButton(q('[data-testid="whiteboard-undo"]'))
    const redo = asButton(q('[data-testid="whiteboard-redo"]'))
    expect(undo.disabled).toBe(false)
    expect(redo.disabled).toBe(true)
    // 焦点在画布上（pointerdown 聚焦），事件从画布冒泡到弹层内容根
    const target = document.activeElement ?? q('[data-testid="whiteboard-canvas"]')!
    target.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'z', ctrlKey: true, bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(undo.disabled).toBe(true)
    expect(redo.disabled).toBe(false)
    target.dispatchEvent(
      new KeyboardEvent('keydown', {
        key: 'z',
        ctrlKey: true,
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      }),
    )
    await flushPromises()
    expect(undo.disabled).toBe(false)
    expect(redo.disabled).toBe(true)
    // 没有修饰键的 z 不触发
    target.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'z', bubbles: true, cancelable: true }),
    )
    await flushPromises()
    expect(undo.disabled).toBe(false)
  })

  it('清空要确认：继续画保留笔迹，清空后画布回到空白', async () => {
    await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    const clear = asButton(q('[data-testid="whiteboard-clear"]'))
    clear.click()
    await flushPromises()
    // 确认弹层出现（不再是浏览器原生 confirm），动作按钮是「清空」
    const { accept, cancel } = confirmDialog()
    expect(accept.textContent).toContain('清空')
    expect(cancel.textContent).toContain('继续画')
    // 继续画：画布保留
    cancel.click()
    await flushPromises()
    expect(q('[data-testid="whiteboard-confirm-accept"]')).toBeNull()
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(false)
    // 清空：确认后回到空白（撤销也随之不可用）
    clear.click()
    await flushPromises()
    confirmDialog().accept.click()
    await flushPromises()
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(true)
    expect(asButton(q('[data-testid="whiteboard-undo"]')).disabled).toBe(true)
  })

  it('取消时未加入的笔迹要确认丢弃；继续画不关闭，丢弃才关', async () => {
    const wrapper = await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    asButton(q('[data-testid="whiteboard-cancel"]')).click()
    await flushPromises()
    const { accept, cancel } = confirmDialog()
    expect(accept.textContent).toContain('丢弃')
    // 继续画：弹层保持打开、确认层收起
    cancel.click()
    await flushPromises()
    expect(wrapper.emitted('update:open')).toBeUndefined()
    expect(q('[data-testid="whiteboard-confirm-accept"]')).toBeNull()
    // 再取消并确认丢弃：关闭
    asButton(q('[data-testid="whiteboard-cancel"]')).click()
    await flushPromises()
    confirmDialog().accept.click()
    await flushPromises()
    expect(wrapper.emitted('update:open')).toEqual([[false]])
  })

  it('空白画布取消不弹确认直接关', async () => {
    const wrapper = await mountOpenDialog()
    asButton(q('[data-testid="whiteboard-cancel"]')).click()
    await flushPromises()
    expect(q('[data-testid="whiteboard-confirm-accept"]')).toBeNull()
    expect(wrapper.emitted('update:open')).toEqual([[false]])
  })

  it('Esc 走同一套关闭确认：继续画不关闭，丢弃后关闭', async () => {
    const wrapper = await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    const { cancel } = confirmDialog()
    cancel.click()
    await flushPromises()
    expect(wrapper.emitted('update:open')).toBeUndefined()
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await flushPromises()
    confirmDialog().accept.click()
    await flushPromises()
    expect(wrapper.emitted('update:open')).toEqual([[false]])
  })

  it('关闭后画布清空：再次打开是空白画布（重做栈一并清掉）', async () => {
    const wrapper = await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    asButton(q('[data-testid="whiteboard-cancel"]')).click()
    await flushPromises()
    confirmDialog().accept.click()
    await flushPromises()
    // 模拟父组件响应 update:open，真正走一遍 open true→false→true
    await wrapper.setProps({ open: false })
    await flushPromises()
    await wrapper.setProps({ open: true })
    await flushPromises()
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(true)
    expect(asButton(q('[data-testid="whiteboard-undo"]')).disabled).toBe(true)
  })

  it('导出失败时提示错误且不关闭弹层', async () => {
    const wrapper = await mountOpenDialog()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    exportMock.mockRejectedValue(new Error('canvas 不可用'))
    asButton(q('[data-testid="whiteboard-submit"]')).click()
    await flushPromises()
    expect(wrapper.emitted('submit')).toBeUndefined()
    expect(wrapper.emitted('update:open')).toBeUndefined()
    expect(asButton(q('[data-testid="whiteboard-submit"]')).disabled).toBe(false)
  })
})

describe('ChatInput 的手绘入口', () => {
  it('入口存在；「加入对话」后 PNG 走图片上传路径进入待发送列表，焦点回输入框', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const auth = useAuthStore()
    auth.user = { ...USER }
    auth.status = 'authed'
    const wrapper = mount(ChatInput, {
      props: { generating: false, draftKey: 'c-1' },
      global: { plugins: [pinia, i18n] },
      attachTo: document.body,
    })
    await flushPromises()

    const entry = wrapper.find('[data-testid="whiteboard-button"]')
    expect(entry.exists()).toBe(true)
    expect(entry.attributes('aria-label')).toBe('手绘')
    await entry.trigger('click')
    await flushPromises()
    await nextTick()

    const dialog = q('[data-testid="whiteboard-dialog"]')
    expect(dialog).not.toBeNull()
    await drawStroke([
      [10, 10],
      [80, 40],
    ])
    asButton(q('[data-testid="whiteboard-submit"]')).click()
    await flushPromises()

    // 导出产物按图片口径上传，chip 进入待发送列表
    expect(uploadMock).toHaveBeenCalledTimes(1)
    const [file, purpose] = uploadMock.mock.calls[0]!
    expect(purpose).toBe('image')
    expect(file.name).toBe('手绘-20260101-1200.png')
    const chip = q('[data-testid="image-chip"]')
    expect(chip?.getAttribute('data-status')).toBe('done')

    // 弹层关闭，焦点回到输入框
    expect(q('[data-testid="whiteboard-dialog"]')).toBeNull()
    const textarea = wrapper.find('textarea')
    expect(document.activeElement).toBe(textarea.element)
    wrapper.unmount()
  })
})
