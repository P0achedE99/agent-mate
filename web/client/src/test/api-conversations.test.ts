import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { installFetchStub, envelope, errorEnvelope, jsonResponse, type FetchStub } from './helpers'

import {
  apiBatchDeleteConversations,
  apiCreateConversation,
  apiCreateFolder,
  apiDeleteFolder,
  apiDeleteMessage,
  apiExportConversationWord,
  apiGetConversation,
  apiListConversations,
  apiListFolders,
  apiListMessages,
  apiRateMessage,
  apiRenameFolder,
  apiStopGeneration,
  apiUpdateConversation,
} from '@/api/conversations'

/** 消息 DTO（snake_case，与契约一致） */
function messageDto(id: string, parentMessageId: string | null, createdAt: string) {
  return {
    id,
    conversation_id: 'c-1',
    parent_message_id: parentMessageId,
    role: 'assistant',
    content: `内容-${id}`,
    reasoning_content: null,
    tool_calls: [],
    citations: [],
    attachments: [],
    status: 'completed',
    usage: null,
    model: 'deepseek-chat',
    error_message: null,
    rating: 'none',
    created_at: createdAt,
  }
}

function conversationDto(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    agent_id: 'agent-1',
    agent: { id: 'agent-1', name: '内置助手', avatar_file_id: null },
    title: `会话-${id}`,
    pinned: false,
    archived: false,
    folder_id: null,
    last_message_at: null,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

describe('会话接口层', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  it('列表：search / pinned / archived / folder_id / 分页参数进查询串', async () => {
    stub.on('GET', '/conversations', () =>
      envelope({ list: [conversationDto('c-1')], total: 1, page: 1, page_size: 20 }),
    )
    await apiListConversations({
      search: '周报',
      pinned: true,
      archived: false,
      folderId: 'f-9',
      page: 2,
      pageSize: 20,
    })
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('GET')
    const url = new URL(call.url, 'http://localhost')
    expect(url.pathname).toBe('/api/v1/conversations')
    expect(url.searchParams.get('search')).toBe('周报')
    expect(url.searchParams.get('pinned')).toBe('true')
    expect(url.searchParams.get('archived')).toBe('false')
    expect(url.searchParams.get('folder_id')).toBe('f-9')
    expect(url.searchParams.get('page')).toBe('2')
    expect(url.searchParams.get('page_size')).toBe('20')
    expect(call.headers.Authorization).toBe('Bearer unit-test-secret')
  })

  it('新建：POST /conversations，请求体 agent_id（E2 前置动作）', async () => {
    stub.on('POST', '/conversations', () => envelope(conversationDto('c-2')))
    const created = await apiCreateConversation({ agentId: 'agent-1' })
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('POST')
    expect(call.url.endsWith('/api/v1/conversations')).toBe(true)
    expect(call.body).toEqual({ agent_id: 'agent-1' })
    expect(created.id).toBe('c-2')
    expect(created.folderId).toBeNull()
  })

  it('修改：PATCH 携带 title / pinned / archived / folder_id（E3）/ agent_id（E4）', async () => {
    stub.on('PATCH', '/conversations/c-1', () =>
      envelope(conversationDto('c-1', { folder_id: 'f-1' })),
    )
    await apiUpdateConversation('c-1', {
      title: '新标题',
      pinned: true,
      archived: false,
      folderId: 'f-1',
      agentId: 'agent-2',
    })
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('PATCH')
    expect(call.url.endsWith('/api/v1/conversations/c-1')).toBe(true)
    expect(call.body).toEqual({
      title: '新标题',
      pinned: true,
      archived: false,
      folder_id: 'f-1',
      agent_id: 'agent-2',
    })
  })

  it('E3：folder_id 传 null 表示移出文件夹，请求体里显式带 null', async () => {
    stub.on('PATCH', '/conversations/c-1', () => envelope(conversationDto('c-1')))
    await apiUpdateConversation('c-1', { folderId: null })
    expect(stub.calls.at(-1)!.body).toEqual({ folder_id: null })
  })

  it('E2：批量删除 POST /conversations/batch-delete，请求体 {ids}，返回 {deleted, skipped}', async () => {
    stub.on('POST', '/conversations/batch-delete', () => envelope({ deleted: 3, skipped: 1 }))
    const result = await apiBatchDeleteConversations(['c-1', 'c-2', 'c-3'])
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('POST')
    expect(call.url.endsWith('/api/v1/conversations/batch-delete')).toBe(true)
    expect(call.body).toEqual({ ids: ['c-1', 'c-2', 'c-3'] })
    expect(result).toEqual({ deleted: 3, skipped: 1 })
  })

  it('详情：GET /conversations/{id}', async () => {
    stub.on('GET', '/conversations/c-7', () => envelope(conversationDto('c-7')))
    const detail = await apiGetConversation('c-7')
    expect(stub.calls.at(-1)!.url.endsWith('/api/v1/conversations/c-7')).toBe(true)
    expect(detail.id).toBe('c-7')
  })

  it('DTO 映射：agent.theme_color 有值 / null / 缺省（旧快照）都落到 themeColor', async () => {
    const themed = { id: 'agent-1', name: '内置助手', avatar_file_id: null, avatar_url: null, theme_color: '#34d399' }
    const colorless = { ...themed, theme_color: null }
    const legacy = { id: 'agent-1', name: '内置助手', avatar_file_id: null, avatar_url: null }
    stub.on('GET', '/conversations/c-themed', () =>
      envelope(conversationDto('c-themed', { agent: themed })),
    )
    expect((await apiGetConversation('c-themed')).agent.themeColor).toBe('#34d399')

    stub.on('GET', '/conversations/c-null', () =>
      envelope(conversationDto('c-null', { agent: colorless })),
    )
    expect((await apiGetConversation('c-null')).agent.themeColor).toBeNull()

    stub.on('GET', '/conversations/c-legacy', () =>
      envelope(conversationDto('c-legacy', { agent: legacy })),
    )
    expect((await apiGetConversation('c-legacy')).agent.themeColor).toBeNull()
  })

  it('消息历史：before_id + limit 游标；倒序页转成时间正序', async () => {
    stub.on('GET', '/conversations/c-1/messages', () =>
      envelope({
        list: [
          messageDto('m3', 'm2', '2026-01-01T00:00:03Z'),
          messageDto('m2', 'm1', '2026-01-01T00:00:02Z'),
        ],
        has_more: true,
      }),
    )
    const page = await apiListMessages('c-1', { beforeId: 'm3', limit: 30 })
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('GET')
    const url = new URL(call.url, 'http://localhost')
    expect(url.pathname).toBe('/api/v1/conversations/c-1/messages')
    expect(url.searchParams.get('before_id')).toBe('m3')
    expect(url.searchParams.get('limit')).toBe('30')
    // 接口最新在前，客户端翻成正序
    expect(page.list.map((m) => m.id)).toEqual(['m2', 'm3'])
    expect(page.hasMore).toBe(true)
  })

  it('停止：POST /conversations/{id}/stop，message_id 可省略', async () => {
    stub.on('POST', '/conversations/c-1/stop', () => envelope(null))
    await apiStopGeneration('c-1')
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('POST')
    expect(call.url.endsWith('/api/v1/conversations/c-1/stop')).toBe(true)
    expect(call.body).toBeUndefined()
  })

  it('E1：删除消息 DELETE /messages/{messageId}', async () => {
    stub.on('DELETE', '/messages/m-9', () => envelope(null))
    await apiDeleteMessage('m-9')
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('DELETE')
    expect(call.url.endsWith('/api/v1/messages/m-9')).toBe(true)
  })

  it('E6：反馈 PUT /messages/{id}/feedback，rating=none 撤销', async () => {
    stub.on('PUT', '/messages/m-9/feedback', () => envelope(null))
    await apiRateMessage('m-9', 'none')
    const call = stub.calls.at(-1)!
    expect(call.method).toBe('PUT')
    expect(call.url.endsWith('/api/v1/messages/m-9/feedback')).toBe(true)
    expect(call.body).toEqual({ rating: 'none' })
  })

  it('E6：消息对象带 rating 字段（缺省 none）', async () => {
    stub.on('GET', '/conversations/c-1/messages', () =>
      envelope({
        list: [{ ...messageDto('m1', null, '2026-01-01T00:00:01Z'), rating: 'like', role: 'user' }],
        has_more: false,
      }),
    )
    const page = await apiListMessages('c-1')
    expect(page.list[0]!.rating).toBe('like')
  })
})

describe('文件夹接口层（E3）', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  const folderDto = (id: string, name: string) => ({
    id,
    name,
    conversation_count: 2,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  })

  it('GET /folders → data.list，不分页', async () => {
    stub.on('GET', '/folders', () => envelope({ list: [folderDto('f-1', '工作')] }))
    const folders = await apiListFolders()
    expect(stub.calls.at(-1)!.url.endsWith('/api/v1/folders')).toBe(true)
    expect(folders).toHaveLength(1)
    expect(folders[0]).toMatchObject({ id: 'f-1', name: '工作', conversation_count: 2 })
  })

  it('POST /folders，请求体 {name}，重名 409 透传中文 message', async () => {
    stub.on('POST', '/folders', () => envelope(folderDto('f-2', '生活')))
    const created = await apiCreateFolder('生活')
    expect(stub.calls.at(-1)!.body).toEqual({ name: '生活' })
    expect(created.id).toBe('f-2')

    stub.fetchMock.mockImplementationOnce(async () =>
      jsonResponse(errorEnvelope(40901, '同名文件夹已存在'), 409),
    )
    await expect(apiCreateFolder('生活')).rejects.toMatchObject({
      status: 409,
      message: '同名文件夹已存在',
    })
  })

  it('PATCH /folders/{id} 与 DELETE /folders/{id}', async () => {
    stub.on('PATCH', '/folders/f-1', () => envelope(folderDto('f-1', '工作改名')))
    stub.on('DELETE', '/folders/f-1', () => envelope(null))

    const renamed = await apiRenameFolder('f-1', '工作改名')
    const renameCall = stub.calls.at(-1)!
    expect(renameCall.method).toBe('PATCH')
    expect(renameCall.url.endsWith('/api/v1/folders/f-1')).toBe(true)
    expect(renameCall.body).toEqual({ name: '工作改名' })
    expect(renamed.name).toBe('工作改名')

    await apiDeleteFolder('f-1')
    const deleteCall = stub.calls.at(-1)!
    expect(deleteCall.method).toBe('DELETE')
    expect(deleteCall.url.endsWith('/api/v1/folders/f-1')).toBe(true)
  })
})

/** 消息卡片映射（主动消息 T1/T6 + 主对话第二棒的自动化运行结果卡片） */
describe('消息卡片映射', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
  })

  afterEach(() => {
    stub.restore()
  })

  it('automation_run 卡片映射成驼峰；主键缺失或未知 type 降级为 null（纯文本展示）', async () => {
    stub.on('GET', '/conversations/c-1/messages', () =>
      envelope({
        list: [
          messageDto('m-run', null, '2026-01-01T00:00:01Z'),
          messageDto('m-broken', null, '2026-01-01T00:00:02Z'),
          messageDto('m-unknown', null, '2026-01-01T00:00:03Z'),
          messageDto('m-plain', null, '2026-01-01T00:00:04Z'),
        ].map((dto, index) => {
          if (index === 0) {
            return {
              ...dto,
              origin: 'automation',
              card: {
                type: 'automation_run',
                automation_id: 'a-9',
                run_id: 'r-9',
                status: 'success',
                automation_name: '每天邮件摘要',
              },
            }
          }
          if (index === 1) {
            return { ...dto, origin: 'automation', card: { type: 'automation_run', run_id: 'r-9' } }
          }
          if (index === 2) return { ...dto, card: { type: 'hologram' } }
          return dto
        }),
        has_more: false,
      }),
    )
    const page = await apiListMessages('c-1', {})
    // 接口层按时间正序返回（映射层 reverse 过）：m-plain, m-unknown, m-broken, m-run
    const run = page.list[3]!
    expect(run.card).toEqual({
      type: 'automation_run',
      automationId: 'a-9',
      runId: 'r-9',
      status: 'success',
      automationName: '每天邮件摘要',
    })
    // 主键缺失 → null；未知 type → null；普通消息无卡片
    expect(page.list[2]!.card).toBeNull()
    expect(page.list[1]!.card).toBeNull()
    expect(page.list[0]!.card).toBeNull()
  })
})

describe('导出 Word 接口', () => {
  let stub: FetchStub

  beforeEach(() => {
    stub = installFetchStub()
    stub.setTokens({ accessToken: 'unit-test-secret', refreshToken: 'unit-test-refresh' })
  })

  afterEach(() => {
    stub.restore()
  })

  it('GET /conversations/{id}/export?format=docx，按 filename* 命名并触发下载', async () => {
    const blob = new Blob(['PK\x03\x04'], {
      type: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
    })
    const clicks: string[] = []
    const click = HTMLAnchorElement.prototype.click
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      clicks.push(this.download)
    }
    const revoke = URL.revokeObjectURL
    URL.revokeObjectURL = () => {}
    const create = URL.createObjectURL
    URL.createObjectURL = () => 'blob:mock'
    try {
      stub.on('GET', '/conversations/c-1/export', () =>
        new Response(blob, {
          status: 200,
          headers: {
            'Content-Type': 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
            // 服务端格式：ASCII 兜底 filename + RFC 5987 filename*（中文标题）
            'Content-Disposition':
              'attachment; filename="conversation-export.docx"; filename*=UTF-8\'\'%E5%91%A8%E6%8A%A5.docx',
          },
        }),
      )
      const name = await apiExportConversationWord({ id: 'c-1', title: '周报' })
      expect(name).toBe('周报.docx')
      const call = stub.calls.at(-1)!
      expect(call.method).toBe('GET')
      const url = new URL(call.url, 'http://localhost')
      expect(url.pathname).toBe('/api/v1/conversations/c-1/export')
      expect(url.searchParams.get('format')).toBe('docx')
      expect(clicks).toEqual(['周报.docx'])
    } finally {
      HTMLAnchorElement.prototype.click = click
      URL.revokeObjectURL = revoke
      URL.createObjectURL = create
    }
  })

  it('失败：带出统一响应壳里的中文说明（别人的会话 404）', async () => {
    stub.on('GET', '/conversations/c-other/export', () =>
      jsonResponse(errorEnvelope(10004, '资源不存在'), 404),
    )
    await expect(
      apiExportConversationWord({ id: 'c-other', title: 'x' }),
    ).rejects.toThrow('资源不存在')
  })
})
