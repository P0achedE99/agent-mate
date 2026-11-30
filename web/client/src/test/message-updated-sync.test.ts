import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import type { Conversation } from '@/api/conversations'
import type { SyncStreamEvent } from '@/api/sync'
import { onSyncMessageUpdated, useSyncStore } from '@/stores/sync'
import { useConversationsStore } from '@/stores/conversations'

/**
 * message.updated（服务端整条更新一条已有消息，生图/生视频完成后把文件挂回
 * 消息等）：真实 handleEvent 分发，验证订阅者收到的消息映射正确、会话列表
 * 新鲜度被刷新、形状不对的事件被忽略、订阅者异常逐个隔离。
 *
 * 注意：该事件的 openapi.yaml 契约尚未落地（schema.d.ts 的 SyncStreamEvent
 * 联合里还没有它），载荷按预计形状 { conversation_id, message } 防御性处理。
 */

vi.mock('vue-sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }))

function conversationOf(id: string, overrides: Partial<Conversation> = {}): Conversation {
  return {
    id,
    agentId: 'agent-1',
    agent: { id: 'agent-1', name: '内置助手', avatarFileId: null, avatarUrl: null, themeColor: null },
    title: `会话-${id}`,
    pinned: false,
    archived: false,
    folderId: null,
    variables: {},
    memoryEnabled: true,
    lastMessageAt: '2026-01-01T00:00:00Z',
    rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:00Z',
    ...overrides,
  }
}

/** 消息 DTO（snake_case，与契约一致）；生视频完成后视频文件挂回助手消息 */
function messageDto(overrides: Record<string, unknown> = {}) {
  return {
    id: 'a1',
    conversation_id: 'c-1',
    parent_message_id: 'u1',
    role: 'assistant',
    content: '视频生成好了',
    reasoning_content: null,
    tool_calls: [],
    citations: [],
    attachments: [
      {
        file_id: 'file-video-1',
        file_name: '生成的视频.mp4',
        mime_type: 'video/mp4',
        size_bytes: 2048,
      },
    ],
    status: 'completed',
    usage: null,
    model: 'deepseek-chat',
    error_message: null,
    rating: 'none',
    created_at: '2026-01-01T00:00:02Z',
    ...overrides,
  }
}

/** 经真实 handleEvent 分发一条 message.updated（契约未落地，事件形状先按预计声明） */
function emit(data: unknown) {
  useSyncStore().handleEvent({ event: 'message.updated', data } as unknown as SyncStreamEvent)
}

beforeEach(() => {
  setActivePinia(createPinia())
})

afterEach(() => {
  useSyncStore().stop()
  vi.restoreAllMocks()
})

describe('message.updated：整条更新一条已有消息', () => {
  it('订阅者收到映射后的消息（附件转驼峰），会话列表新鲜度同步刷新', () => {
    const conversations = useConversationsStore()
    conversations.items = [
      conversationOf('c-2', { lastMessageAt: '2026-01-01T00:00:01Z' }),
      conversationOf('c-1'),
    ]
    const received: unknown[] = []
    const unsubscribe = onSyncMessageUpdated((message) => received.push(message))

    emit({ conversation_id: 'c-1', message: messageDto() })

    expect(received).toHaveLength(1)
    const message = received[0] as import('@/api/conversations').ChatMessage
    expect(message.id).toBe('a1')
    expect(message.conversationId).toBe('c-1')
    expect(message.content).toBe('视频生成好了')
    expect(message.attachments).toHaveLength(1)
    expect(message.attachments[0]).toMatchObject({
      fileId: 'file-video-1',
      fileName: '生成的视频.mp4',
      mimeType: 'video/mp4',
    })
    // 列表缓存更新：被更新会话的「最后一条消息」时间刷新并重排到最前
    expect(conversations.items[0]!.id).toBe('c-1')
    expect(conversations.items[0]!.lastMessageAt).toBe('2026-01-01T00:00:02Z')
    unsubscribe()
  })

  it('形状不对的事件被忽略：不抛异常、订阅者不触发，后续正常事件照常处理', () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const received: unknown[] = []
    const unsubscribe = onSyncMessageUpdated((message) => received.push(message))

    expect(() => emit(undefined)).not.toThrow()
    expect(() => emit({ conversation_id: 'c-1' })).not.toThrow()
    expect(() => emit({ message: messageDto() })).not.toThrow()
    expect(() => emit({ conversation_id: 42, message: messageDto() })).not.toThrow()
    expect(received).toHaveLength(0)

    emit({ conversation_id: 'c-1', message: messageDto({ id: 'a2' }) })
    expect(received).toHaveLength(1)
    expect(warn).toHaveBeenCalled()
    unsubscribe()
  })

  it('某个订阅者抛异常只跳过它自己，后面的订阅者照常收到消息', () => {
    const received: unknown[] = []
    const unsubscribeBomb = onSyncMessageUpdated(() => {
      throw new Error('前排炸弹')
    })
    const unsubscribeNext = onSyncMessageUpdated((message) => received.push(message))

    expect(() => emit({ conversation_id: 'c-1', message: messageDto() })).not.toThrow()
    expect(received).toHaveLength(1)
    unsubscribeBomb()
    unsubscribeNext()
  })

  it('重复到达的更新（重连回放等）按替换语义幂等处理，不去重', () => {
    const conversations = useConversationsStore()
    conversations.items = [conversationOf('c-1')]
    const received: unknown[] = []
    const unsubscribe = onSyncMessageUpdated((message) => received.push(message))

    emit({ conversation_id: 'c-1', message: messageDto() })
    emit({ conversation_id: 'c-1', message: messageDto({ content: '视频生成好了（重发）' }) })

    expect(received).toHaveLength(2)
    expect((received[1] as import('@/api/conversations').ChatMessage).content).toBe(
      '视频生成好了（重发）',
    )
    unsubscribe()
  })
})
