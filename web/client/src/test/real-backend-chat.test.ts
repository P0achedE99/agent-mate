import { afterEach, afterAll, beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { configureApiClient, clearTokens, getAccessToken } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { apiListAgents } from '@/api/agents'
import {
  apiBatchDeleteConversations,
  apiCreateConversation,
  apiCreateFolder,
  apiDeleteConversation,
  apiDeleteFolder,
  apiDeleteMessage,
  apiGetConversation,
  apiListConversations,
  apiListFolders,
  apiListMessages,
  apiRateMessage,
  apiRenameFolder,
  apiStopGeneration,
  apiUpdateConversation,
  type ChatMessage,
  type Conversation,
} from '@/api/conversations'
import { openChatStream, type ChatStreamEvent, type SendMessageBody } from '@/api/chat-stream'
import { createSyncChannel } from '@/api/sync'
import { branchInfoOf, buildMessageTree } from '@/lib/chat/message-tree'
import {
  applyStreamEvent,
  createStreamDraft,
  draftStatus,
  type StreamDraft,
} from '@/lib/chat/stream-state'

/**
 * 真实后端联调（C 组）。
 *
 * - 未设置环境变量时整体跳过，不影响 CI：
 *   AGENTMATE_REAL_BASE_URL / AGENTMATE_REAL_EMAIL / AGENTMATE_REAL_PASSWORD
 * - 凭据只经环境变量传入，不写入任何文件、夹具或日志。
 * - 直连 BASE_URL，不走开发服务器代理。
 * - 走真实接口层与纯函数（api/conversations、api/chat-stream、api/sync、
 *   lib/chat/message-tree、lib/chat/stream-state），按顺序覆盖 9 组场景。
 * - 提示词都很短，节省 token；唯一的例外是停止测试需要长输出。
 */

const BASE_URL = process.env.AGENTMATE_REAL_BASE_URL
const EMAIL = process.env.AGENTMATE_REAL_EMAIL
const PASSWORD = process.env.AGENTMATE_REAL_PASSWORD
const ENABLED = Boolean(BASE_URL && EMAIL && PASSWORD)

/** 跨用例共享的顺序状态（vitest 同文件按序执行） */
const ctx: {
  conversation: Conversation | null
  userMsg1: string
  asstMsg1: string
  answer1: string
  userMsg2: string
  asstMsg2: string
  stoppedAsst: string
  regeneratedAsst: string
  editedUser: string
  editedReply: string
  folderId: string | null
  extraConversationIds: string[]
  folderNames: string[]
} = {
  conversation: null,
  userMsg1: '',
  asstMsg1: '',
  answer1: '',
  userMsg2: '',
  asstMsg2: '',
  stoppedAsst: '',
  regeneratedAsst: '',
  editedUser: '',
  editedReply: '',
  folderId: null,
  extraConversationIds: [],
  folderNames: [],
}

/** 读取会话全部历史（翻完所有页，时间正序） */
async function readAllMessages(conversationId: string): Promise<ChatMessage[]> {
  const all: ChatMessage[] = []
  let beforeId: string | undefined
  for (;;) {
    const page = await apiListMessages(conversationId, { beforeId, limit: 50 })
    all.push(...page.list)
    if (!page.hasMore || page.list.length === 0) break
    beforeId = page.list[0]!.id // 本页最旧的一条
  }
  return all
}

/** 打开一次流并读到结束；返回按序事件与归并后的草稿 */
async function streamOnce(
  conversationId: string,
  options: { body?: SendMessageBody; regenerateMessageId?: string } = {},
): Promise<{ events: ChatStreamEvent[]; draft: StreamDraft }> {
  let draft = createStreamDraft()
  const events: ChatStreamEvent[] = []
  await openChatStream({
    conversationId,
    body: options.body,
    regenerateMessageId: options.regenerateMessageId,
    onEvent: (event) => {
      if (event.event !== 'ping') events.push(event)
      draft = applyStreamEvent(draft, event)
    },
  })
  return { events, draft }
}

async function waitFor(predicate: () => boolean, timeoutMs = 15000, stepMs = 200): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (!predicate()) {
    if (Date.now() > deadline) throw new Error('等待超时')
    await new Promise((resolve) => setTimeout(resolve, stepMs))
  }
}

describe.skipIf(!ENABLED)('真实后端联调', () => {
  const TIMEOUT = 240_000

  beforeEach(() => {
    setActivePinia(createPinia())
    // 环境变量给的是服务根地址；客户端的 baseUrl 需要带 /api/v1 前缀
    configureApiClient({ baseUrl: `${BASE_URL}/api/v1` })
  })

  afterEach(() => {
    // 每步结束不清理登录态；全流程共用一次登录
  })

  afterAll(async () => {
    // 兜底清理：即便中途失败也不在库里留会话/文件夹
    if (!ENABLED) return
    try {
      if (ctx.conversation) await apiDeleteConversation(ctx.conversation.id)
    } catch {
      /* 已删除则忽略 */
    }
    for (const id of ctx.extraConversationIds) {
      try {
        await apiDeleteConversation(id)
      } catch {
        /* 忽略 */
      }
    }
    for (const name of ctx.folderNames) {
      try {
        const list = await apiListFolders()
        const folder = list.find((f) => f.name === name)
        if (folder) await apiDeleteFolder(folder.id)
      } catch {
        /* 忽略 */
      }
    }
    clearTokens()
  })

  it(
    '1. 登录 → 建会话 → 发送流式：事件顺序、正文与落库一致、done 后历史已完成',
    async () => {
      // 登录
      const auth = useAuthStore()
      await auth.login({
        email: EMAIL!,
        password: PASSWORD!,
        deviceName: 'vitest-real-backend',
        platform: 'web',
      })
      expect(auth.isAuthenticated).toBe(true)
      expect(getAccessToken()).not.toBeNull()

      // 选一个智能体（优先内置）
      const agents = await apiListAgents({ page: 1, pageSize: 100 })
      expect(agents.list.length).toBeGreaterThan(0)
      const agent = agents.list.find((a) => a.isBuiltin) ?? agents.list[0]!

      // 建会话
      ctx.conversation = await apiCreateConversation({ agentId: agent.id })
      expect(ctx.conversation.id).toBeTruthy()

      // 发送（空会话不带 parent_message_id）
      const { events, draft } = await streamOnce(ctx.conversation.id, {
        body: { content: '请只回复：一' },
      })

      // 事件顺序：start 开头、delta 至少一条、done 收尾
      expect(events[0]?.event).toBe('message.start')
      expect(events.some((e) => e.event === 'message.delta')).toBe(true)
      expect(events.at(-1)?.event).toBe('message.done')
      expect(draft.finishReason).toBe('stop')
      expect(draftStatus(draft)).toBe('completed')
      expect(draft.content.length).toBeGreaterThan(0)

      // done 后立刻读历史：消息已是最终状态，正文与流拼接一致
      const history = await readAllMessages(ctx.conversation.id)
      const assistant = history.find((m) => m.id === draft.messageId)
      expect(assistant).toBeTruthy()
      expect(assistant!.status).toBe('completed')
      expect(assistant!.content).toBe(draft.content)
      const user = history.find((m) => m.role === 'user' && m.content === '请只回复：一')
      expect(user).toBeTruthy()
      expect(user!.parentMessageId).toBeNull()
      ctx.userMsg1 = user!.id
      ctx.asstMsg1 = assistant!.id
      ctx.answer1 = draft.content
    },
    TIMEOUT,
  )

  it(
    '2. 上一条刚结束立刻发第二条：不被 409 拒绝，回答记得上文',
    async () => {
      expect(ctx.conversation).toBeTruthy()
      const { draft } = await streamOnce(ctx.conversation!.id, {
        body: {
          content: '我上一条消息让你只回复什么字？只输出那个字。',
          parent_message_id: ctx.asstMsg1,
        },
      })
      expect(draftStatus(draft)).toBe('completed')
      expect(draft.content).toContain('一')
      expect(draft.messageId).not.toBe(ctx.asstMsg1)

      const history = await readAllMessages(ctx.conversation!.id)
      const user = history.find((m) => m.id && m.content.startsWith('我上一条消息'))
      expect(user?.parentMessageId).toBe(ctx.asstMsg1)
      ctx.userMsg2 = user!.id
      ctx.asstMsg2 = draft.messageId!
    },
    TIMEOUT,
  )

  it(
    '3. 停止：长回答中途停止，状态为已停止且保留部分正文',
    async () => {
      expect(ctx.conversation).toBeTruthy()
      let leaf = ctx.asstMsg2
      let finalDraft: StreamDraft | null = null
      // 最多试三次：如果模型在停止生效前就数完了，换一条更长的再试
      for (let attempt = 0; attempt < 3 && !finalDraft; attempt++) {
        let stopped = false
        const { draft } = await streamOnceCollectingDuringStream(
          ctx.conversation!.id,
          leaf,
          async () => {
            if (stopped) return
            stopped = true
            await apiStopGeneration(ctx.conversation!.id)
          },
        )
        if (
          draft.finishReason === 'cancelled' &&
          draftStatus(draft) === 'stopped' &&
          draft.content.length > 0
        ) {
          finalDraft = draft
        } else {
          // 本次没停住：沿最新叶子继续（下一次更早地停止）
          leaf = draft.messageId ?? leaf
        }
      }
      expect(finalDraft).not.toBeNull()
      expect(finalDraft!.finishReason).toBe('cancelled')
      expect(draftStatus(finalDraft!)).toBe('stopped')
      expect(finalDraft!.content.length).toBeGreaterThan(0)

      // 落库状态同样是 stopped 且保留部分正文
      const history = await readAllMessages(ctx.conversation!.id)
      const stopped = history.find((m) => m.id === finalDraft!.messageId)
      expect(stopped?.status).toBe('stopped')
      expect(stopped?.content).toBe(finalDraft!.content)
      ctx.stoppedAsst = stopped!.id
    },
    TIMEOUT,
  )

  it(
    '4. 重新生成：新消息是兄弟分支，树上出现分支切换器数据',
    async () => {
      const { events, draft } = await streamOnce(ctx.conversation!.id, {
        regenerateMessageId: ctx.asstMsg1,
      })
      expect(events[0]?.event).toBe('message.start')
      expect(draftStatus(draft)).toBe('completed')
      const newId = events[0]!.data
        ? (events[0]!.data as { message_id: string }).message_id
        : draft.messageId!
      expect(newId).not.toBe(ctx.asstMsg1)
      ctx.regeneratedAsst = draft.messageId!

      // 全量历史建树：新消息与原回答同父（同级分支），分支数 ≥ 2
      const history = await readAllMessages(ctx.conversation!.id)
      const tree = buildMessageTree(history)
      const branch = branchInfoOf(tree, ctx.regeneratedAsst)
      expect(branch).not.toBeNull()
      expect(branch!.parentId).toBe(ctx.userMsg1)
      expect(branch!.count).toBeGreaterThanOrEqual(2)
      expect(branch!.siblingIds).toContain(ctx.asstMsg1)
    },
    TIMEOUT,
  )

  it(
    '5. 编辑后重发（edit_of）：新消息挂在被编辑消息的父节点下',
    async () => {
      const { draft } = await streamOnce(ctx.conversation!.id, {
        body: { content: '请只回复：二', edit_of: ctx.userMsg1 },
      })
      expect(draftStatus(draft)).toBe('completed')

      const history = await readAllMessages(ctx.conversation!.id)
      const resent = history.find((m) => m.role === 'user' && m.content === '请只回复：二')
      expect(resent).toBeTruthy()
      // 被编辑的是首条消息（父为 null）：服务端把新消息挂到同一父节点下，即根下的新分支
      expect(resent!.parentMessageId).toBeNull()
      ctx.editedUser = resent!.id

      // 它的助手回复
      const reply = history
        .filter((m) => m.parentMessageId === resent!.id && m.role === 'assistant')
        .sort((a, b) => (a.createdAt < b.createdAt ? 1 : -1))[0]
      expect(reply).toBeTruthy()
      ctx.editedReply = reply!.id
    },
    TIMEOUT,
  )

  it(
    '6. 反馈：点赞后消息 rating 为 like，撤销后为 none',
    async () => {
      await apiRateMessage(ctx.asstMsg1, 'like')
      let history = await readAllMessages(ctx.conversation!.id)
      expect(history.find((m) => m.id === ctx.asstMsg1)?.rating).toBe('like')

      await apiRateMessage(ctx.asstMsg1, 'none')
      history = await readAllMessages(ctx.conversation!.id)
      expect(history.find((m) => m.id === ctx.asstMsg1)?.rating).toBe('none')
    },
    TIMEOUT,
  )

  it(
    '7. 同步通道：改会话名能收到 conversation.updated',
    async () => {
      const received: Array<{ id: string; conversationId?: string }> = []
      const channel = createSyncChannel({
        onEvent: (event) => {
          if (event.event === 'conversation.updated') {
            const data = event.data as { conversation_id?: string } | undefined
            received.push({ id: event.event, conversationId: data?.conversation_id })
          }
        },
        // jsdom 测试环境里 AbortController 是 jsdom 的实现，而 fetch 仍是 Node 的
        // （undici）：跨 realm 的 AbortSignal 会被 fetch 直接拒绝（浏览器同 realm
        // 无此问题）。测试里剥掉 signal 让连接能建立；close() 的中止在用例结束
        // 后由进程退出兜底。
        fetchImpl: (async (input: string | URL, init?: RequestInit) => {
          const { signal: _ignored, ...rest } = init ?? {}
          return fetch(String(input), rest)
        }) as unknown as typeof fetch,
      })
      channel.start()
      try {
        // 先等连接就绪，再触发变更，避免事件发在订阅建立之前
        await waitFor(() => channel.state === 'open', 15000)
        const newTitle = `联调改名-${Date.now()}`
        await apiUpdateConversation(ctx.conversation!.id, { title: newTitle })
        await waitFor(() => received.some((r) => r.conversationId === ctx.conversation!.id), 15000)
        const updated = await apiGetConversation(ctx.conversation!.id)
        expect(updated.title).toBe(newTitle)
      } finally {
        channel.close()
      }
    },
    TIMEOUT,
  )

  it(
    '8a. E1 删除消息：连同后续消息一起删除',
    async () => {
      await apiDeleteMessage(ctx.userMsg2)
      const history = await readAllMessages(ctx.conversation!.id)
      expect(history.find((m) => m.id === ctx.userMsg2)).toBeUndefined()
      expect(history.find((m) => m.id === ctx.asstMsg2)).toBeUndefined()
      expect(history.find((m) => m.id === ctx.stoppedAsst)).toBeUndefined()
    },
    TIMEOUT,
  )

  it(
    '8b. E2 批量删除：deleted/skipped 计数正确',
    async () => {
      const agent = (await apiListAgents({ page: 1, pageSize: 1 })).list[0]!
      const extra = await apiCreateConversation({ agentId: agent.id, title: '联调-批量删除' })
      ctx.extraConversationIds.push(extra.id)
      const result = await apiBatchDeleteConversations([extra.id])
      expect(result.deleted).toBe(1)
      expect(result.skipped).toBe(0)
      await expect(apiGetConversation(extra.id)).rejects.toMatchObject({ status: 404 })
    },
    TIMEOUT,
  )

  it(
    '8c. E4 会话内切换智能体',
    async () => {
      const agents = await apiListAgents({ page: 1, pageSize: 100 })
      expect(agents.list.length).toBeGreaterThan(0)
      const target = agents.list.find((a) => a.id !== ctx.conversation!.agentId) ?? agents.list[0]!
      const updated = await apiUpdateConversation(ctx.conversation!.id, { agentId: target.id })
      expect(updated.agentId).toBe(target.id)
    },
    TIMEOUT,
  )

  it(
    '8d. E3 文件夹：新建 → 移入 → 筛选 → 重命名 → 移出（folder_id null）→ 删除',
    async () => {
      const folder = await apiCreateFolder(`联调文件夹-${Date.now()}`)
      ctx.folderNames.push(folder.name)
      expect(folder.conversation_count).toBe(0)

      // 移入
      await apiUpdateConversation(ctx.conversation!.id, { folderId: folder.id })
      const filtered = await apiListConversations({ folderId: folder.id })
      expect(filtered.list.some((c) => c.id === ctx.conversation!.id)).toBe(true)
      const folders1 = await apiListFoldersNow()
      expect(folders1.find((f) => f.id === folder.id)?.conversation_count).toBe(1)

      // 重命名
      const renamed = await apiRenameFolder(folder.id, `${folder.name}-改名`)
      expect(renamed.name).toBe(`${folder.name}-改名`)

      // 移出（folder_id: null）：后端已修复，应返回 200
      await apiUpdateConversation(ctx.conversation!.id, { folderId: null })
      const conv = await apiGetConversation(ctx.conversation!.id)
      expect(conv.folderId).toBeNull()
      const folders2 = await apiListFoldersNow()
      expect(folders2.find((f) => f.id === folder.id)?.conversation_count).toBe(0)

      // 删除文件夹（会话不受影响）
      await apiDeleteFolder(folder.id)
      const folders3 = await apiListFoldersNow()
      expect(folders3.find((f) => f.id === folder.id)).toBeUndefined()
      expect(await apiGetConversation(ctx.conversation!.id)).toBeTruthy()
      ctx.folderId = null
      ctx.folderNames = ctx.folderNames.filter((n) => n !== folder.name)
    },
    TIMEOUT,
  )

  it('8e. 记忆管理联调：新增/列表/修改/置顶/禁用/启用/删除 + 总开关 + 422 硬拦截', async () => {
    await memorySection()
  }, 30000)

  it(
    '9. 清理：删除测试会话',
    async () => {
      await apiDeleteConversation(ctx.conversation!.id)
      await expect(apiGetConversation(ctx.conversation!.id)).rejects.toMatchObject({ status: 404 })
      ctx.conversation = null
    },
    TIMEOUT,
  )
})

// ---- 局部辅助 ----

/** 与 streamOnce 相同，但允许在流进行中执行动作（用于中途停止） */
async function streamOnceCollectingDuringStream(
  conversationId: string,
  parentMessageId: string,
  during: () => Promise<void>,
): Promise<{ events: ChatStreamEvent[]; draft: StreamDraft }> {
  let draft = createStreamDraft()
  const events: ChatStreamEvent[] = []
  let actionDone = false
  await openChatStream({
    conversationId,
    body: {
      content: '请从 1 数到 300，每个数字单独占一行，不要提前停止，不要总结。',
      parent_message_id: parentMessageId,
    },
    onEvent: (event) => {
      if (event.event !== 'ping') events.push(event)
      draft = applyStreamEvent(draft, event)
      if (!actionDone && draft.content.length > 0) {
        actionDone = true
        void during()
      }
    },
  })
  return { events, draft }
}

/** 文件夹列表的短别名（用例里多次读取计数） */
function apiListFoldersNow() {
  return apiListFolders()
}

// ---------- 记忆管理联调（E 节；后端已实现） ----------
async function memorySection() {
  const { useAuthStore } = await import('@/stores/auth')
  const auth = useAuthStore()
  if (!auth.isAuthenticated) {
    await auth.login({
      email: EMAIL!,
      password: PASSWORD!,
      deviceName: 'vitest-memory',
      platform: 'web',
    })
  }
  const {
    apiCreateMemory,
    apiListMemories,
    apiUpdateMemory,
    apiDeleteMemory,
    apiClearMemories,
    apiUpdateMemorySettings,
  } = await import('@/api/memory')
  const { ApiError } = await import('@/api/client')

  // 422 硬拦截：像密码的内容
  let hit422 = false
  try {
    await apiCreateMemory({ type: 'preference', content: '我的银行卡号是6222021234567890' })
  } catch (error) {
    hit422 = error instanceof ApiError && error.status === 422
  }
  expect(hit422).toBe(true)

  // 新增（正常）
  const created = await apiCreateMemory({ type: 'preference', content: 'vitest-记忆-回答简洁' })
  expect(created.id).toBeTruthy()
  expect(created.explicit).toBe(true)
  expect(created.status).toBe('active')

  // 列表能查到
  const list = await apiListMemories({ q: 'vitest-记忆' })
  expect(list.list.some((m) => m.id === created.id)).toBe(true)

  // 修改
  const updated = await apiUpdateMemory(created.id, { content: 'vitest-记忆-回答简洁（改）' })
  expect(updated.content).toContain('（改）')

  // 置顶
  const pinned = await apiUpdateMemory(created.id, { pinned: true })
  expect(pinned.pinned).toBe(true)

  // 禁用
  const disabled = await apiUpdateMemory(created.id, { status: 'disabled' })
  expect(disabled.status).toBe('disabled')

  // 启用
  const enabled = await apiUpdateMemory(created.id, { status: 'active' })
  expect(enabled.status).toBe('active')

  // 总开关：关 → 开
  const off = await apiUpdateMemorySettings(false)
  expect(off.enabled).toBe(false)
  const on = await apiUpdateMemorySettings(true)
  expect(on.enabled).toBe(true)

  // 删除 + 清空
  await apiDeleteMemory(created.id)
  const after = await apiListMemories({ q: 'vitest-记忆' })
  expect(after.list.some((m) => m.id === created.id)).toBe(false)
  const cleared = await apiClearMemories()
  expect(cleared).toBeGreaterThanOrEqual(0)
}
