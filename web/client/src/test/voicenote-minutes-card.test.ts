import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { DOMWrapper, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { envelope, errorEnvelope, installFetchStub, jsonResponse, type FetchStub } from './helpers'
import VoiceNoteMinutesCard from '@/components/voicenote/VoiceNoteMinutesCard.vue'
import { Checkbox } from '@/components/ui'

/* 会议纪要卡片：生成（同步防重复点击，503 失败可重试）、展示（讨论要点 /
 * 决议 / 待办事项，「已建成待办」标记）、勾选建待办（请求体只带勾选，
 * 响应回写 todo_id）、编辑（PUT 整份提交）、重新生成与删除的确认。
 * 接口全程 mock。 */

let stub: FetchStub

const zhMessages = (await import('@/locales/zh-CN')).default

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhMessages },
})

function minutesDto(over: Record<string, unknown> = {}) {
  return {
    note_id: 'note-1',
    title: '周会纪要',
    summary: '讨论了排期与风险',
    topics: ['排期讨论', '风险同步'],
    decisions: ['下周三发版'],
    action_items: [
      { id: 'item-a', title: '写周报', owner: '小明', due_date: '2026-03-02T10:00:00Z', todo_id: 'todo-9' },
      { id: 'item-b', title: '约评审', owner: null, due_date: null, todo_id: null },
    ],
    source: 'auto',
    usage: null,
    created_at: '2026-03-01T08:00:00Z',
    updated_at: '2026-03-01T08:00:00Z',
    ...over,
  }
}

function todosData(overMinutes: Record<string, unknown> = {}) {
  return {
    results: [{ item_id: 'item-b', ok: true, todo_id: 'todo-new', reason: null }],
    minutes: minutesDto({
      action_items: [
        { id: 'item-a', title: '写周报', owner: '小明', due_date: '2026-03-02T10:00:00Z', todo_id: 'todo-9' },
        { id: 'item-b', title: '约评审', owner: null, due_date: null, todo_id: 'todo-new' },
      ],
      ...overMinutes,
    }),
  }
}

function mountCard(props: Record<string, unknown> = {}) {
  return mount(VoiceNoteMinutesCard, {
    props: { noteId: 'note-1', noteStatus: 'ready', hasMinutes: false, ...props },
    global: { plugins: [i18n] },
  })
}

/** 卡片本体不经 Portal，直接在 wrapper 里查；确认框经 Portal 在 body 上查 */
function bodyButton(testid: string): HTMLButtonElement | null {
  return document.querySelector<HTMLButtonElement>(`[data-testid="${testid}"]`)
}

async function setInput(wrapper: ReturnType<typeof mount>, testid: string, value: string) {
  await new DOMWrapper(wrapper.find(`[data-testid="${testid}"]`).element as HTMLInputElement).setValue(value)
}

beforeEach(() => {
  stub = installFetchStub()
})

afterEach(() => {
  stub.restore()
})

describe('生成', () => {
  it('无纪要：给生成入口；生成期间按钮转圈防重复点击；完成后展示并通知父级', async () => {
    let release!: () => void
    stub.on('POST', '/voice-notes/note-1/minutes/generate', () => {
      return new Promise((resolve) => {
        release = () => resolve(envelope({ minutes: minutesDto(), dropped_todo_links: 0 }))
      })
    })
    const wrapper = mountCard()
    await flushPromises()
    expect(wrapper.find('[data-testid="minutes-generate"]').exists()).toBe(true)

    await wrapper.find('[data-testid="minutes-generate"]').trigger('click')
    // 请求在途：按钮禁用（防重复点击），不再发第二次
    expect(wrapper.find('[data-testid="minutes-generate"]').attributes('disabled')).toBeDefined()
    await wrapper.find('[data-testid="minutes-generate"]').trigger('click')
    release()
    await flushPromises()

    const posts = stub.calls.filter((c) => c.url.endsWith('/minutes/generate'))
    expect(posts).toHaveLength(1)
    expect(wrapper.find('[data-testid="minutes-title"]').text()).toBe('周会纪要')
    expect(wrapper.find('[data-testid="minutes-topic-0"]').exists()).toBe(true)
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })

  it('生成失败（503/13309 可重试）：不落库，入口还在', async () => {
    stub.on('POST', '/voice-notes/note-1/minutes/generate', () =>
      jsonResponse(errorEnvelope(13309, '会议纪要生成暂时不可用，请稍后再试'), 503),
    )
    const wrapper = mountCard()
    await flushPromises()
    await wrapper.find('[data-testid="minutes-generate"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="minutes-generate"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="minutes-title"]').exists()).toBe(false)
    expect(wrapper.emitted('changed')).toBeUndefined()
    wrapper.unmount()
  })

  it('速记未就绪：生成禁用', async () => {
    const wrapper = mountCard({ noteStatus: 'transcribing' })
    await flushPromises()
    expect(wrapper.find('[data-testid="minutes-generate"]').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('有纪要（has_minutes）：挂载即拉取展示；来源标记', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    expect(stub.calls.some((c) => c.url.endsWith('/minutes'))).toBe(true)
    expect(wrapper.find('[data-testid="minutes-title"]').text()).toBe('周会纪要')
    expect(wrapper.find('[data-testid="minutes-summary"]').text()).toContain('排期')
    expect(wrapper.text()).toContain('AI 生成')
    wrapper.unmount()
  })
})

describe('建待办', () => {
  it('已建成待办的事项带标记且勾选框禁用；勾选其余后请求体只带勾选', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('POST', '/voice-notes/note-1/minutes/todos', () => envelope(todosData()))
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()

    // item-a 已建成：有标记、勾选框禁用
    expect(wrapper.find('[data-testid="minutes-item-built"]').exists()).toBe(true)
    const checkboxA = wrapper.findAllComponents(Checkbox)[0]
    expect(checkboxA.props('disabled')).toBe(true)

    // 勾选 item-b → 建为待办
    wrapper.findAllComponents(Checkbox)[1].vm.$emit('update:modelValue', true)
    await flushPromises()
    await wrapper.find('[data-testid="minutes-create-todos"]').trigger('click')
    await flushPromises()

    const post = stub.calls.find((c) => c.url.endsWith('/minutes/todos'))
    expect(post?.body).toEqual({ item_ids: ['item-b'] })
    // 响应里的 minutes 回写 todo_id → 两个事项都有「已建成待办」标记
    expect(wrapper.findAll('[data-testid="minutes-item-built"]')).toHaveLength(2)
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })

  it('不勾选 = 全部未建的事项（请求体省略）', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('POST', '/voice-notes/note-1/minutes/todos', () => envelope(todosData()))
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-create-todos"]').trigger('click')
    await flushPromises()
    const post = stub.calls.find((c) => c.url.endsWith('/minutes/todos'))
    expect(post?.body).toBeUndefined()
    wrapper.unmount()
  })

  it('部分失败：逐条原因显示在事项旁', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('POST', '/voice-notes/note-1/minutes/todos', () =>
      envelope({
        results: [{ item_id: 'item-b', ok: false, todo_id: null, reason: '待办创建失败' }],
        minutes: minutesDto(),
      }),
    )
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-create-todos"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="minutes-item-failure-item-b"]').text()).toContain('待办创建失败')
    wrapper.unmount()
  })
})

describe('编辑与保存', () => {
  it('编辑进入可编辑形态；PUT 是整份提交（topics/decisions 整组替换）', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('PUT', '/voice-notes/note-1/minutes', () =>
      envelope(minutesDto({ title: '周会纪要（改）', source: 'manual' })),
    )
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-edit"]').trigger('click')

    await setInput(wrapper, 'minutes-edit-title', '周会纪要（改）')
    await setInput(wrapper, 'minutes-edit-topics', '排期讨论\n风险同步\n新议题')
    await wrapper.find('[data-testid="minutes-edit-save"]').trigger('submit')
    await flushPromises()

    const put = stub.calls.find((c) => c.method === 'PUT' && c.url.endsWith('/minutes'))
    expect(put?.body).toEqual({
      title: '周会纪要（改）',
      summary: '讨论了排期与风险',
      topics: ['排期讨论', '风险同步', '新议题'],
      decisions: ['下周三发版'],
      action_items: [
        // due_date 在编辑态转 datetime-local 值、保存时转回 ISO：同一时刻原样往返
        { id: 'item-a', title: '写周报', owner: '小明', due_date: '2026-03-02T10:00:00.000Z', todo_id: 'todo-9' },
        { id: 'item-b', title: '约评审', owner: null, due_date: null, todo_id: null },
      ],
    })
    expect(wrapper.find('[data-testid="minutes-title"]').text()).toBe('周会纪要（改）')
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })

  it('清空标题时本地拦截（不发 PUT）', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-edit"]').trigger('click')
    await setInput(wrapper, 'minutes-edit-title', '')
    await wrapper.find('form[data-testid="minutes-edit-form"]').trigger('submit')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'PUT')).toBe(false)
    expect(wrapper.find('[data-testid="minutes-edit-error"]').exists()).toBe(true)
    wrapper.unmount()
  })
})

describe('重新生成与删除', () => {
  it('重新生成：确认「会覆盖已编辑内容」后才调用 generate', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('POST', '/voice-notes/note-1/minutes/generate', () =>
      envelope({ minutes: minutesDto({ title: '重新生成的纪要' }), dropped_todo_links: 1 }),
    )
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-regenerate"]').trigger('click')
    await flushPromises()
    // 只弹确认，还没发请求
    expect(stub.calls.some((c) => c.url.endsWith('/minutes/generate'))).toBe(false)
    expect(bodyButton('minutes-regenerate-confirm')).not.toBeNull()
    expect(document.body.textContent).toContain('覆盖现有纪要')

    bodyButton('minutes-regenerate-confirm')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.url.endsWith('/minutes/generate'))).toBe(true)
    expect(wrapper.find('[data-testid="minutes-title"]').text()).toBe('重新生成的纪要')
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })

  it('删除：确认后 DELETE，回到生成入口并通知父级', async () => {
    stub.on('GET', '/voice-notes/note-1/minutes', () => envelope(minutesDto()))
    stub.on('DELETE', '/voice-notes/note-1/minutes', () => new Response(null, { status: 204 }))
    const wrapper = mountCard({ hasMinutes: true })
    await flushPromises()
    await wrapper.find('[data-testid="minutes-delete"]').trigger('click')
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'DELETE')).toBe(false)
    expect(bodyButton('minutes-delete-confirm')).not.toBeNull()

    bodyButton('minutes-delete-confirm')!.click()
    await flushPromises()
    expect(stub.calls.some((c) => c.method === 'DELETE' && c.url.endsWith('/minutes'))).toBe(true)
    expect(wrapper.find('[data-testid="minutes-generate"]').exists()).toBe(true)
    expect(wrapper.emitted('changed')).toHaveLength(1)
    wrapper.unmount()
  })
})
