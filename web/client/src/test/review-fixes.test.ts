import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { envelope, installFetchStub, type FetchStub } from './helpers'
import { useAuthStore } from '@/stores/auth'
import { useSyncStore } from '@/stores/sync'
import { useConversationsStore } from '@/stores/conversations'

let stub: FetchStub

function userEnvelope() {
  return envelope({
    id: 'u-1',
    email: 'user@example.com',
    nickname: '小明',
    avatar_file_id: null,
    role: 'user',
    status: 'active',
    created_at: '2026-01-01T00:00:00Z',
  })
}

function loginStub() {
  stub.on('POST', '/auth/login', () =>
    envelope({
      token: {
        access_token: 'access-1',
        refresh_token: null,
        token_type: 'Bearer',
        access_token_expires_in: 7200,
        refresh_token_expires_in: 2592000,
      },
      user: {
        id: 'u-1',
        email: 'user@example.com',
        nickname: '小明',
        avatar_file_id: null,
        role: 'user',
        status: 'active',
        created_at: '2026-01-01T00:00:00Z',
      },
    }),
  )
}

beforeEach(() => {
  setActivePinia(createPinia())
  stub = installFetchStub()
  localStorage.clear()
})

afterEach(() => stub.restore())

describe('P1-2 device.revoked 处理（本机被下线）', () => {
  it('被下线的是本机：登录态被重置为游客，令牌清空', async () => {
    loginStub()
    stub.on('GET', '/auth/devices', () =>
      envelope({
        list: [
          {
            id: 'd-1',
            device_name: 'Chrome 130 · Windows',
            platform: 'web',
            is_current: true,
            last_active_at: '2026-01-01T00:00:00Z',
            expires_at: '2026-01-31T00:00:00Z',
            created_at: '2026-01-01T00:00:00Z',
          },
        ],
        total: 1,
        page: 1,
        page_size: 20,
      }),
    )
    stub.on('GET', '/users/me', () => userEnvelope())
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    // 登录后异步补记本机设备 ID（is_current 的那台），等它落定再发事件
    await flushPromises()
    expect(auth.isAuthenticated).toBe(true)

    const sync = useSyncStore()
    sync.handleEvent({
      event: 'device.revoked',
      data: { device_id: 'd-1', revoked_at: '2026-01-01T00:00:00Z' },
    } as never)
    await flushPromises()

    expect(auth.status).toBe('guest')
    expect(auth.user).toBeNull()
    expect(stub.getTokens().accessToken).toBeNull()
  })
})

describe('P1-1 登出导航', () => {
  it('登出后进入游客态', async () => {
    loginStub()
    stub.on('POST', '/auth/logout', () => envelope(null))
    const auth = useAuthStore()
    await auth.login({ email: 'a@b.c', password: 'password-8', deviceName: 'x', platform: 'web' })
    await auth.logout()
    expect(auth.status).toBe('guest')
    expect(stub.getTokens().accessToken).toBeNull()
  })
})

describe('P1-6 / P2-7 会话列表排序与总数', () => {
  function conv(id: string, over: Record<string, unknown> = {}) {
    return {
      id,
      agentId: 'agent-1',
      agent: { id: 'agent-1', name: '助手', avatarFileId: null, avatarUrl: null, themeColor: null },
      title: id,
      pinned: false,
      archived: false,
      folderId: null,
      variables: {},
      memoryEnabled: true,
      lastMessageAt: null,
      rollingSummaryState: { hasSummary: false, summarizedMessageCount: 0 },
      createdAt: '2026-01-01T00:00:00Z',
      updatedAt: '2026-01-01T00:00:00Z',
      ...over,
    }
  }

  it('未置顶会话按最近消息时间倒序重排（不再追加到末尾）', () => {
    const store = useConversationsStore()
    store.items = [
      conv('c-1', { lastMessageAt: '2026-01-01T10:00:00Z' }),
      conv('c-2', { lastMessageAt: '2026-01-01T09:00:00Z' }),
    ]
    store.total = 2
    // 当前会话 c-2 每轮生成结束都会推 conversation.updated（updatedAt 更新）
    store.applyConversation(
      conv('c-2', { lastMessageAt: '2026-01-01T11:00:00Z', updatedAt: '2026-01-01T11:00:00Z' }),
    )
    expect(store.items.map((c) => c.id)).toEqual(['c-2', 'c-1'])
    expect(store.total).toBe(2)
  })

  it('置顶会话保持在最前', () => {
    const store = useConversationsStore()
    store.items = [conv('c-1'), conv('c-pin', { pinned: true })]
    store.total = 2
    store.applyConversation(conv('c-1', { updatedAt: '2026-01-02T00:00:00Z' }))
    expect(store.items.map((c) => c.id)).toEqual(['c-pin', 'c-1'])
  })

  it('不在当前列表里的同步更新不插入、不改总数', () => {
    const store = useConversationsStore()
    store.items = [conv('c-1')]
    store.total = 5 // 还有后续页
    store.applyConversation(conv('c-99', { updatedAt: '2026-01-02T00:00:00Z' }))
    expect(store.items).toHaveLength(1)
    expect(store.total).toBe(5)
  })

  it('loadMore 按 ID 去重合并', async () => {
    stub.on('GET', '/conversations', (call) => {
      const url = new URL(call.url, 'http://localhost')
      const page = Number(url.searchParams.get('page') ?? 1)
      const list =
        page === 1
          ? [conv('c-1'), conv('c-1b', { updatedAt: '2026-01-01T09:00:00Z' })]
          : [conv('c-3', { updatedAt: '2026-01-03T00:00:00Z' })]
      return envelope({ list, total: 4, page, page_size: 20 })
    })
    const store = useConversationsStore()
    await store.fetch()
    // 本地在第一页末尾插入了一条新会话（模拟新建），使页码与本地条目错位
    store.items = [...store.items, conv('c-local', { updatedAt: '2026-01-02T00:00:00Z' })]
    await store.loadMore()
    const ids = store.items.map((c) => c.id)
    expect(new Set(ids).size).toBe(ids.length)
    expect(ids).toContain('c-3')
  })
})
