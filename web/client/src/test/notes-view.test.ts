import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import NotesView from '@/views/NotesView.vue'
import { toast } from 'vue-sonner'

/**
 * 笔记页（M4）挂载级冒烟：列表与标签侧栏、标签筛选、搜索、新建（含标签输入
 * 约束）、编辑最小 patch、删除确认、来源会话跳转。全部走 fetch 桩。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

let stub: FetchStub
let wrapper: VueWrapper | null = null
let router: Router

function noteDto(over: Record<string, unknown> = {}) {
  return {
    id: 'n-1',
    title: '周报要点',
    content: '## 要点\n- 完成 A\n- 待办 B',
    tags: ['工作'],
    source: null,
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-02T00:00:00Z',
    ...over,
  }
}

function stubDefault() {
  stub.on('GET', '/notes/tags', () =>
    envelope({
      list: [
        { tag: '工作', note_count: 2 },
        { tag: '灵感', note_count: 1 },
      ],
      total: 2,
      page: 1,
      page_size: 2,
    }),
  )
  stub.on('GET', '/notes', () =>
    envelope({
      list: [
        noteDto(),
        noteDto({
          id: 'n-2',
          title: '产品灵感',
          content: '一个想法',
          tags: ['灵感'],
          source: { conversation_id: 'c-7', message_id: 'm-7' },
          updated_at: '2026-11-03T00:00:00Z',
        }),
      ],
      total: 2,
      page: 1,
      page_size: 20,
    }),
  )
}

async function mountView(): Promise<void> {
  router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/notes', name: 'notes', component: NotesView },
      { path: '/c/:id', name: 'conversation', component: { template: '<div class="conv-stub" />' } },
    ],
  })
  await router.push('/notes')
  const i18n = createI18n({
    legacy: false,
    locale: 'zh-CN',
    fallbackLocale: 'zh-CN',
    missingWarn: false,
    fallbackWarn: false,
    messages: { 'zh-CN': (await import('@/locales/zh-CN')).default },
  })
  wrapper = mount(NotesView, {
    attachTo: document.body,
    global: { plugins: [createPinia(), i18n, router] },
  })
  await flushPromises()
}

function bodyInput(testid: string): HTMLInputElement | HTMLTextAreaElement | null {
  return document.querySelector<HTMLInputElement | HTMLTextAreaElement>(
    `[data-testid="${testid}"]`,
  )
}

/** 弹层内容经 Teleport 挂在 body 上，断言一律走 document 而不是 wrapper.find */
function bodyExists(testid: string): boolean {
  return document.querySelector(`[data-testid="${testid}"]`) != null
}

function bodyText(testid: string): string {
  const el = document.querySelector(`[data-testid="${testid}"]`)
  if (!el) throw new Error(`找不到元素 ${testid}`)
  return el.textContent ?? ''
}

function setBodyInput(testid: string, value: string): void {
  const input = bodyInput(testid)
  if (!input) throw new Error(`找不到输入框 ${testid}`)
  input.value = value
  input.dispatchEvent(new Event('input', { bubbles: true }))
}

async function clickBody(selector: string): Promise<void> {
  const el = document.querySelector<HTMLButtonElement>(selector)
  if (!el) throw new Error(`找不到元素 ${selector}`)
  el.click()
  await flushPromises()
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  stubDefault()
  vi.mocked(toast.success).mockClear()
  vi.mocked(toast.error).mockClear()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  stub.restore()
  document.body.innerHTML = ''
})

describe('笔记页（M4）', () => {
  it('列表与标签侧栏：标题、正文前两行、标签、来源链接、标签计数', async () => {
    await mountView()
    expect(wrapper!.text()).toContain('周报要点')
    expect(wrapper!.text()).toContain('产品灵感')
    expect(wrapper!.text()).toContain('共 2 条')
    expect(wrapper!.find('[data-testid="note-tag-工作"]').text()).toContain('2')
    expect(wrapper!.find('[data-testid="note-tag-灵感"]').text()).toContain('1')
    // 带来源的笔记显示「来自对话」，无来源的不显示
    expect(wrapper!.find('[data-testid="note-source-n-2"]').exists()).toBe(true)
    expect(wrapper!.find('[data-testid="note-source-n-1"]').exists()).toBe(false)
  })

  it('标签筛选：点击标签后列表请求带 tag 参数', async () => {
    await mountView()
    stub.on('GET', '/notes', (call) => {
      const url = new URL(call.url, 'http://localhost')
      if (url.searchParams.get('tag') !== '工作') throw new Error('应带 tag=工作')
      return envelope({ list: [noteDto()], total: 1, page: 1, page_size: 20 })
    })
    await clickBody('[data-testid="note-tag-工作"]')
    const tagged = stub.calls.filter(
      (call) => call.url.includes('/notes?') && new URL(call.url, 'http://localhost').searchParams.get('tag') === '工作',
    )
    expect(tagged.length).toBeGreaterThan(0)
  })

  it('来源跳转：点击「来自对话」跳到原会话', async () => {
    await mountView()
    await clickBody('[data-testid="note-source-n-2"]')
    expect(router.currentRoute.value.path).toBe('/c/c-7')
  })

  it('新建：标题 + 正文 + 回车加标签，提交 POST /notes 带整组 tags', async () => {
    await mountView()
    stub.on('POST', '/notes', () => envelope(noteDto({ id: 'n-new', title: '新笔记', tags: ['工作', '重要'] })))
    await clickBody('[data-testid="notes-create"]')
    setBodyInput('note-form-title', '新笔记')
    setBodyInput('note-form-content', '正文内容')
    const tagInput = bodyInput('note-form-tag-input')!
    setBodyInput('note-form-tag-input', '工作')
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyExists('note-form-tag-工作')).toBe(true)
    // 第二个标签：回车添加
    setBodyInput('note-form-tag-input', '重要')
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyExists('note-form-tag-重要')).toBe(true)
    await clickBody('[data-testid="note-form-submit"]')
    const create = stub.calls.find((call) => call.method === 'POST' && call.url.includes('/notes'))
    expect(create!.body).toEqual({ title: '新笔记', content: '正文内容', tags: ['工作', '重要'] })
    expect(toast.success).toHaveBeenCalledWith('笔记已创建')
    // 弹层关闭
    expect(bodyExists('note-form')).toBe(false)
  })

  it('标签输入约束：超长与重复分别给出错误提示，且不加入列表', async () => {
    await mountView()
    stub.on('PATCH', '/notes/n-1', () => envelope(noteDto()))
    await clickBody('[data-testid="note-edit-n-1"]')
    // 编辑表单带着原笔记的标签「工作」：重复添加报重复
    const tagInput = bodyInput('note-form-tag-input')!
    setBodyInput('note-form-tag-input', '工作')
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyText('note-form-tag-error')).toBe('这个标签已经加过了')
    setBodyInput('note-form-tag-input', '啊'.repeat(21))
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyText('note-form-tag-error')).toBe('标签最长 20 字')
    expect(bodyExists(`note-form-tag-${'啊'.repeat(21)}`)).toBe(false)
    // 合法标签正常加入
    setBodyInput('note-form-tag-input', '重要')
    tagInput.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await flushPromises()
    expect(bodyExists('note-form-tag-error')).toBe(false)
    expect(bodyExists('note-form-tag-重要')).toBe(true)
    expect(bodyExists('note-form-tag-工作')).toBe(true)
  })

  it('编辑：只改标题时 PATCH 是最小 patch，且不带 tags（省略不变）', async () => {
    await mountView()
    stub.on('PATCH', '/notes/n-1', () => envelope(noteDto({ title: '新标题' })))
    await clickBody('[data-testid="note-edit-n-1"]')
    setBodyInput('note-form-title', '新标题')
    await clickBody('[data-testid="note-form-submit"]')
    const patch = stub.calls.find((call) => call.method === 'PATCH')
    expect(patch!.url).toContain('/notes/n-1')
    expect(patch!.body).toEqual({ title: '新标题' })
    expect(toast.success).toHaveBeenCalledWith('笔记已保存')
  })

  it('删除：二次确认后 DELETE 并从列表移除', async () => {
    await mountView()
    stub.on('DELETE', '/notes/n-1', () => envelope(null))
    await clickBody('[data-testid="note-delete-n-1"]')
    expect(wrapper!.find('[data-testid="note-item-n-1"]').exists()).toBe(true)
    await clickBody('[data-testid="notes-delete-confirm-button"]')
    expect(stub.calls.some((call) => call.method === 'DELETE' && call.url.includes('/notes/n-1'))).toBe(true)
    expect(wrapper!.find('[data-testid="note-item-n-1"]').exists()).toBe(false)
    expect(toast.success).toHaveBeenCalledWith('笔记已删除')
  })

  it('预览切换：正文 textarea 与 Markdown 预览二选一', async () => {
    await mountView()
    await clickBody('[data-testid="note-edit-n-1"]')
    expect(bodyInput('note-form-content')).not.toBeNull()
    await clickBody('[data-testid="note-form-mode-preview"]')
    expect(bodyExists('note-form-preview')).toBe(true)
    expect(bodyInput('note-form-content')).toBeNull()
    await clickBody('[data-testid="note-form-mode-edit"]')
    expect(bodyInput('note-form-content')).not.toBeNull()
  })
})
