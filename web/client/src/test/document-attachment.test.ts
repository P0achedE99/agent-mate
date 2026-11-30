import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import zhCN from '@/locales/zh-CN'
import ChatInput from '@/components/chat/ChatInput.vue'
import DocumentList from '@/components/chat/DocumentList.vue'
import CitationList from '@/components/chat/CitationList.vue'
import { useAuthStore } from '@/stores/auth'
import type { UserProfile } from '@/api/auth'
import { mapCitation, mapMessage, type ChatMessage, type Citation } from '@/api/conversations'
import {
  applyAttachmentStatus,
  applyStreamEvent,
  createStreamDraft,
  mergeAttachmentStatus,
} from '@/lib/chat/stream-state'
import type { ChatStreamEvent } from '@/api/chat-stream'
import {
  checkDocumentFile,
  documentExtensionOf,
  formatBytes,
  MAX_DOCUMENT_BYTES,
} from '@/lib/chat/document'
import { resetAttachmentUrlCache } from '@/lib/chat/attachment-url'

/**
 * 文档附件（对话页）：attachment.status 流式处理与收尾替换、Attachment 三个
 * 新字段的映射、文档卡片三态文案、扩展名 / 大小 / 数量本地预判、
 * 待发送文档 chip 与附件引用卡片 / 弹层。
 */

vi.mock('@/api/files', () => ({ apiUploadFile: vi.fn(), apiCreateFileUrl: vi.fn() }))
vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

import { apiUploadFile } from '@/api/files'
import { toast } from 'vue-sonner'

function ev(event: string, data?: unknown): ChatStreamEvent {
  return { event, data } as ChatStreamEvent
}

const i18n = createI18n({
  legacy: false,
  locale: 'zh-CN',
  fallbackLocale: 'zh-CN',
  missingWarn: false,
  fallbackWarn: false,
  messages: { 'zh-CN': zhCN },
})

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

async function mountInput() {
  const pinia = createPinia()
  setActivePinia(pinia)
  const auth = useAuthStore()
  auth.user = { ...USER }
  auth.status = 'authed'
  return mount(ChatInput, {
    props: { generating: false, draftKey: 'c-1' },
    global: { plugins: [pinia, i18n] },
  })
}

/** 第二个 file input 是文档入口（第一个是图片） */
function docInputOf(wrapper: ReturnType<typeof mount>) {
  const input = wrapper.findAll('input[type="file"]')[1]!
  const el = input.element as HTMLInputElement
  return {
    input,
    setFiles(files: File[]) {
      Object.defineProperty(el, 'files', { value: files, configurable: true })
    },
  }
}

function makeFile(name: string, size: number, type = ''): File {
  const file = new File(['x'], name, { type })
  Object.defineProperty(file, 'size', { value: size, configurable: true })
  return file
}

const fileMeta = {
  id: 'doc-file-1',
  fileName: '需求.pdf',
  mimeType: 'application/pdf',
  sizeBytes: 1024,
  purpose: 'document' as const,
  createdAt: '2026-01-01T00:00:00Z',
  expiresAt: null,
  expired: false,
}

beforeEach(() => {
  localStorage.clear()
  document.body.innerHTML = ''
  resetAttachmentUrlCache()
  vi.clearAllMocks()
})

afterEach(() => {
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

// ---- Attachment 新字段映射 ----

describe('Attachment 三个新字段与 Citation.fileId 的映射', () => {
  const baseMessageDto = {
    id: 'm1',
    conversation_id: 'c-1',
    parent_message_id: null,
    role: 'user' as const,
    content: '正文',
    reasoning_content: null,
    tool_calls: [],
    citations: [],
    status: 'completed' as const,
    usage: null,
    model: null,
    error_message: null,
    origin: 'chat' as const,
    card: null,
    created_at: '2026-01-01T00:00:00Z',
  }

  it('文档附件：text_status / page_count / char_count 带入客户端模型', () => {
    const dto = {
      ...baseMessageDto,
      attachments: [
        {
          file_id: 'f-1',
          file_name: '需求.pdf',
          mime_type: 'application/pdf',
          size_bytes: 2048,
          text_status: 'ready' as const,
          page_count: 3,
          char_count: 1200,
          expires_at: null,
          expired: false,
        },
      ],
    }
    const message = mapMessage(dto)
    expect(message.attachments[0]).toEqual({
      fileId: 'f-1',
      fileName: '需求.pdf',
      mimeType: 'application/pdf',
      sizeBytes: 2048,
      textStatus: 'ready',
      pageCount: 3,
      charCount: 1200,
      expiresAt: null,
      expired: false,
    })
  })

  it('图片附件（缺提取三字段）：三个字段按 null 处理', () => {
    const dto = {
      ...baseMessageDto,
      attachments: [
        { file_id: 'f-2', file_name: '截图.png', mime_type: 'image/png', expires_at: null, expired: false },
      ],
    }
    const attachment = mapMessage(dto).attachments[0]!
    expect(attachment.textStatus).toBeNull()
    expect(attachment.pageCount).toBeNull()
    expect(attachment.charCount).toBeNull()
  })

  it('有效期字段（图片 / 视频保留 7 天）：expires_at / expired 映射，文档附件为 null', () => {
    const dto = {
      ...baseMessageDto,
      attachments: [
        {
          file_id: 'f-3',
          file_name: '生成图.png',
          mime_type: 'image/png',
          expires_at: '2026-01-08T00:00:00Z',
          expired: false,
        },
        {
          file_id: 'f-4',
          file_name: '过期视频.mp4',
          mime_type: 'video/mp4',
          expires_at: '2026-01-02T00:00:00Z',
          expired: true,
        },
        { file_id: 'f-5', file_name: '年报.pdf', mime_type: 'application/pdf', expires_at: null, expired: false },
      ],
    }
    const [image, expired, doc] = mapMessage(dto).attachments
    expect(image?.expiresAt).toBe('2026-01-08T00:00:00Z')
    expect(image?.expired).toBe(false)
    expect(expired?.expiresAt).toBe('2026-01-02T00:00:00Z')
    expect(expired?.expired).toBe(true)
    // 文档附件恒无有效期：expiresAt 为 null、expired 为 false（旧快照缺字段时映射层兜底同值）
    expect(doc?.expiresAt).toBeNull()
    expect(doc?.expired).toBe(false)
  })

  it('Citation：file_id 存在时映射为 fileId，缺失（联网引用）时为 null', () => {
    const dto: Parameters<typeof mapCitation>[0] = { title: '年报.pdf', file_id: 'f-9' }
    expect(mapCitation(dto).fileId).toBe('f-9')
    expect(mapCitation({ title: '网页', url: 'https://a.example' }).fileId).toBeNull()
  })
})

// ---- attachment.status 流式处理与收尾替换 ----

describe('attachment.status 的流式处理（stream-state）', () => {
  it('事件解析：message_id + snake_case 字段转驼峰记入草稿', () => {
    let draft = createStreamDraft()
    draft = applyStreamEvent(draft, ev('message.start', { message_id: 'a-1', model: 'm' }))
    draft = applyStreamEvent(
      draft,
      ev('attachment.status', {
        message_id: 'u-1',
        attachments: [
          { file_id: 'f-1', text_status: 'ready', page_count: 3, char_count: 1200 },
          { file_id: 'f-2', text_status: 'failed', page_count: 0, char_count: 0 },
        ],
      }),
    )
    expect(draft.attachmentStatus).toEqual({
      messageId: 'u-1',
      attachments: [
        { fileId: 'f-1', textStatus: 'ready', pageCount: 3, charCount: 1200 },
        { fileId: 'f-2', textStatus: 'failed', pageCount: 0, charCount: 0 },
      ],
    })
    // 提取结果不影响助手草稿正文
    expect(draft.content).toBe('')
  })

  it('data 缺失或 message_id 非字符串：安全忽略', () => {
    const before = applyStreamEvent(createStreamDraft(), ev('message.start', { message_id: 'a' }))
    expect(applyStreamEvent(before, ev('attachment.status'))).toEqual(before)
    expect(applyStreamEvent(before, ev('attachment.status', { attachments: [] }))).toEqual(before)
  })

  it('applyAttachmentStatus 按 file_id 写回，提取失败（failed）同样写入', () => {
    const message: ChatMessage = {
      id: 'u-1',
      conversationId: 'c-1',
      parentMessageId: null,
      role: 'user',
      content: '',
      reasoningContent: null,
      toolCalls: [],
      citations: [],
      attachments: [
        {
          fileId: 'f-1',
          fileName: '需求.pdf',
          mimeType: 'application/pdf',
          sizeBytes: 10,
          textStatus: null,
          pageCount: null,
          charCount: null,
          expiresAt: null,
          expired: false,
        },
        {
          fileId: 'img-1',
          fileName: '截图.png',
          mimeType: 'image/png',
          sizeBytes: 10,
          textStatus: null,
          pageCount: null,
          charCount: null,
          expiresAt: null,
          expired: false,
        },
      ],
      status: 'completed',
      usage: null,
      model: null,
      errorMessage: null,
      rating: 'none',
      createdAt: '2026-01-01T00:00:00Z',
    }
    const next = applyAttachmentStatus(message, {
      messageId: 'u-1',
      attachments: [
        { fileId: 'f-1', textStatus: 'ready', pageCount: 5, charCount: 900 },
        { fileId: 'missing', textStatus: 'failed', pageCount: 0, charCount: 0 },
      ],
    })
    expect(next.attachments[0]).toMatchObject({ textStatus: 'ready', pageCount: 5, charCount: 900 })
    // 图片与未命中的附件不动
    expect(next.attachments[1]).toEqual(message.attachments[1])
  })
})

describe('收尾替换：落库消息与本地提取结果的合并', () => {
  const attachment = (textStatus: 'ready' | 'failed' | null) => ({
    fileId: 'f-1',
    fileName: '需求.pdf',
    mimeType: 'application/pdf',
    sizeBytes: 10,
    textStatus,
    pageCount: textStatus === null ? null : 3,
    charCount: textStatus === null ? null : 1200,
    expiresAt: null,
    expired: false,
  })
  const base = {
    id: 'u-1',
    conversationId: 'c-1',
    parentMessageId: null,
    role: 'user' as const,
    content: '',
    reasoningContent: null,
    toolCalls: [],
    citations: [],
    attachments: [] as ReturnType<typeof attachment>[],
    status: 'completed' as const,
    usage: null,
    model: null,
    errorMessage: null,
    rating: 'none' as const,
    createdAt: '2026-01-01T00:00:00Z',
  }

  it('落库快照（提取未写回，text_status 空）晚于事件到达：保留本地结果', () => {
    const local = { ...base, attachments: [attachment('ready')] }
    const incoming = { ...base, attachments: [attachment(null)] }
    expect(mergeAttachmentStatus(incoming, local).attachments[0]?.textStatus).toBe('ready')
  })

  it('落库快照带状态（刷新后重拉）：以落库为准', () => {
    const incoming = { ...base, attachments: [attachment('failed')] }
    const local = { ...base, attachments: [attachment(null)] }
    const merged = mergeAttachmentStatus(incoming, local).attachments[0]!
    expect(merged.textStatus).toBe('failed')
    expect(merged.pageCount).toBe(3)
  })

  it('无本地状态或附件对不上号：原样返回落库消息', () => {
    const incoming = { ...base, attachments: [attachment(null)] }
    expect(mergeAttachmentStatus(incoming, undefined)).toBe(incoming)
    const local = { ...base, id: 'u-2', attachments: [] }
    expect(mergeAttachmentStatus(incoming, local).attachments[0]?.textStatus).toBeNull()
  })
})

// ---- 文档卡片三态 ----

describe('消息文档卡片三态文案', () => {
  const attachment = (textStatus: 'ready' | 'failed' | null, pageCount: number | null = null) => ({
    fileId: 'f-1',
    fileName: '需求.pdf',
    mimeType: 'application/pdf',
    sizeBytes: 2048,
    textStatus,
    pageCount,
    charCount: null,
    expiresAt: null,
    expired: false,
  })

  async function mountList(attachments: ReturnType<typeof attachment>[]) {
    const wrapper = mount(DocumentList, {
      props: { attachments },
      global: { plugins: [i18n] },
    })
    await flushPromises()
    return wrapper
  }

  it('读取中（text_status 尚未写回）', async () => {
    const wrapper = await mountList([attachment(null)])
    const card = wrapper.find('[data-testid="document-card"]')
    expect(card.attributes('data-status')).toBe('pending')
    expect(card.find('[data-testid="document-card-status"]').text()).toBe('2.0 KB · 读取中')
    wrapper.unmount()
  })

  it('已读取 · N 页', async () => {
    const wrapper = await mountList([attachment('ready', 3)])
    const card = wrapper.find('[data-testid="document-card"]')
    expect(card.attributes('data-status')).toBe('ready')
    expect(card.find('[data-testid="document-card-status"]').text()).toBe('2.0 KB · 已读取 · 3 页')
    wrapper.unmount()
  })

  it('无法读取（failed 用危险色语义的 data-status）', async () => {
    const wrapper = await mountList([attachment('failed', 0)])
    const card = wrapper.find('[data-testid="document-card"]')
    expect(card.attributes('data-status')).toBe('failed')
    expect(card.find('[data-testid="document-card-status"]').text()).toContain('无法读取')
    wrapper.unmount()
  })
})

// ---- 本地预判 ----

describe('文档本地预判（扩展名 / 大小）', () => {
  it('扩展名白名单：八类支持，大小写不敏感，旧版 Office 与无扩展名拒绝', () => {
    expect(documentExtensionOf('年报.PDF')).toBe('pdf')
    for (const ext of ['pdf', 'docx', 'xlsx', 'pptx', 'txt', 'md', 'html', 'csv']) {
      expect(checkDocumentFile({ name: `f.${ext}`, size: 1 })).toBe('ok')
    }
    expect(checkDocumentFile({ name: 'f.doc', size: 1 })).toBe('unsupported')
    expect(checkDocumentFile({ name: 'f.xls', size: 1 })).toBe('unsupported')
    expect(checkDocumentFile({ name: 'f.exe', size: 1 })).toBe('unsupported')
    expect(checkDocumentFile({ name: 'noext', size: 1 })).toBe('unsupported')
  })

  it('超过 20 MB 拒绝；formatBytes 分级展示', () => {
    expect(checkDocumentFile({ name: 'f.pdf', size: MAX_DOCUMENT_BYTES })).toBe('ok')
    expect(checkDocumentFile({ name: 'f.pdf', size: MAX_DOCUMENT_BYTES + 1 })).toBe('tooLarge')
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(2048)).toBe('2.0 KB')
    expect(formatBytes(3 * 1024 * 1024)).toBe('3.0 MB')
    expect(formatBytes(null)).toBe('')
  })
})

// ---- ChatInput：文档 chip 与数量上限 ----

describe('ChatInput 文档附件（上传 / 预判 / 重试）', () => {
  it('支持的文档按 purpose=document 上传，chip 显示文件名与大小', async () => {
    vi.mocked(apiUploadFile).mockResolvedValue(fileMeta)
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([makeFile('需求.pdf', 2048, 'application/pdf')])
    await doc.input.trigger('change')
    await flushPromises()

    expect(vi.mocked(apiUploadFile)).toHaveBeenCalledTimes(1)
    const [file, purpose] = vi.mocked(apiUploadFile).mock.calls[0]!
    expect(purpose).toBe('document')
    expect(file.name).toBe('需求.pdf')

    const chip = wrapper.find('[data-testid="document-chip"]')
    expect(chip.exists()).toBe(true)
    expect(chip.attributes('data-status')).toBe('done')
    expect(chip.text()).toContain('需求.pdf')
    expect(chip.text()).toContain('2.0 KB')
    wrapper.unmount()
  })

  it('不支持的扩展名（旧版 .doc）：按 11517 口径提示，不发请求', async () => {
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([makeFile('旧文档.doc', 100)])
    await doc.input.trigger('change')
    await flushPromises()

    expect(vi.mocked(apiUploadFile)).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="document-chip"]').exists()).toBe(false)
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith(zhCN.chat.documentUnsupported)
    wrapper.unmount()
  })

  it('超过 20 MB：本地直接提示，不发请求', async () => {
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([makeFile('大文件.pdf', MAX_DOCUMENT_BYTES + 1)])
    await doc.input.trigger('change')
    await flushPromises()

    expect(vi.mocked(apiUploadFile)).not.toHaveBeenCalled()
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith(zhCN.chat.documentTooLarge)
    wrapper.unmount()
  })

  it('第 4 个文档被拒（每条消息 3 个），前 3 个照常上传', async () => {
    vi.mocked(apiUploadFile).mockResolvedValue(fileMeta)
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([
      makeFile('一.pdf', 10),
      makeFile('二.docx', 10),
      makeFile('三.txt', 10),
    ])
    await doc.input.trigger('change')
    await flushPromises()
    doc.setFiles([makeFile('四.md', 10)])
    await doc.input.trigger('change')
    await flushPromises()

    expect(vi.mocked(apiUploadFile)).toHaveBeenCalledTimes(3)
    expect(wrapper.findAll('[data-testid="document-chip"]')).toHaveLength(3)
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith(
      zhCN.chat.documentLimit.replace('{max}', '3'),
    )
    wrapper.unmount()
  })

  it('上传失败：chip 进入 error 并可原地重试；重试成功回到 done', async () => {
    vi.mocked(apiUploadFile)
      .mockRejectedValueOnce(new Error('网络中断'))
      .mockResolvedValueOnce(fileMeta)
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([makeFile('需求.pdf', 2048)])
    await doc.input.trigger('change')
    await flushPromises()

    const chip = wrapper.find('[data-testid="document-chip"]')
    expect(chip.attributes('data-status')).toBe('error')
    expect(vi.mocked(toast.error)).toHaveBeenCalledWith(zhCN.chat.documentUploadFailed)

    await wrapper.find('[data-testid="attachment-retry"]').trigger('click')
    await flushPromises()
    expect(vi.mocked(apiUploadFile)).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="document-chip"]').attributes('data-status')).toBe('done')
    expect(wrapper.find('[data-testid="attachment-retry"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('文档随消息一起发送（attachment_ids 含文档文件 ID）', async () => {
    vi.mocked(apiUploadFile).mockResolvedValue(fileMeta)
    const wrapper = await mountInput()
    const doc = docInputOf(wrapper)
    doc.setFiles([makeFile('需求.pdf', 2048)])
    await doc.input.trigger('change')
    await flushPromises()

    await wrapper.find('textarea').setValue('看下这份文档')
    await wrapper.find('[data-testid="send-button"]').trigger('click')
    expect(wrapper.emitted('send')).toHaveLength(1)
    const payload = wrapper.emitted('send')![0]![0] as {
      attachmentIds: string[]
      attachments: Array<{ fileId: string; fileName: string; sizeBytes: number | null }>
    }
    expect(payload.attachmentIds).toEqual(['doc-file-1'])
    expect(payload.attachments[0]).toMatchObject({ fileId: 'doc-file-1', fileName: '需求.pdf' })
    wrapper.unmount()
  })
})

// ---- 附件引用卡片与弹层 ----

describe('附件引用卡片与原文弹层', () => {
  const fileCitation: Citation = {
    title: '年报.pdf',
    url: null,
    snippet: '第一行片段\n第二行片段',
    pageNumber: 3,
    documentId: null,
    chunkId: null,
    knowledgeBaseId: null,
    fileId: 'f-9',
  }

  const mountedWrappers: ReturnType<typeof mount>[] = []

  async function mountList(citations: Citation[]) {
    const wrapper = mount(CitationList, {
      props: { citations },
      global: { plugins: [i18n] },
    })
    mountedWrappers.push(wrapper)
    await flushPromises()
    return wrapper
  }

  afterEach(() => {
    for (const w of mountedWrappers.splice(0)) w.unmount()
    document.body.innerHTML = ''
  })

  it('文件名 · 第 N 页 + 片段首行（不显示后续行），点卡片打开弹层', async () => {
    const wrapper = await mountList([fileCitation])
    const card = wrapper.find('[data-testid="citation-card"]')
    expect(card.text()).toContain('年报.pdf')
    expect(card.text()).toContain('第 3 页')
    expect(card.text()).toContain('第一行片段')
    expect(card.text()).not.toContain('第二行片段')

    await card.trigger('click')
    const dialog = document.body.querySelector('[data-testid="citation-dialog"]')
    expect(dialog).not.toBeNull()
    expect(document.body.querySelector('[data-testid="citation-snippet"]')?.textContent).toContain(
      '第二行片段',
    )
    // 弹层直接展示完整片段，附件引用没有「查看上下文」入口
    expect(document.body.querySelector('[data-testid="citation-context-button"]')).toBeNull()
    // 点关闭按钮收起
    ;(
      document.body.querySelector<HTMLButtonElement>('[data-testid="citation-dialog-close"]')!
    ).click()
    await flushPromises()
    expect(document.body.querySelector('[data-testid="citation-dialog"]')).toBeNull()
    wrapper.unmount()
  })

  it('fileId 为空的联网引用不受影响（仍走链接分支）', async () => {
    const wrapper = await mountList([{ ...fileCitation, fileId: null, url: 'https://a.example' }])
    expect(wrapper.find('a[data-testid="citation-card"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
