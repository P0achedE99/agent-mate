/**
 * 会话列表状态（B5）：分页、搜索、归档视图、文件夹（E3）、多选批量删除（E2）。
 *
 * 排序遵循接口返回顺序（置顶在前、其余按最近消息时间倒序），客户端不重排。
 * 自动命名等同步事件经 applySyncConversation 原位更新，标题不会闪成「新对话」。
 */
import { defineStore } from 'pinia'
import {
  apiBatchDeleteConversations,
  apiCreateConversation,
  apiCreateFolder,
  apiDeleteConversation,
  apiDeleteFolder,
  apiListConversations,
  apiListFolders,
  apiRenameFolder,
  apiUpdateConversation,
  mapConversation,
  type Conversation,
  type ConversationUpdate,
  type Folder,
} from '@/api/conversations'

export const CONVERSATION_PAGE_SIZE = 20

/** 列表排序口径与后端一致：主对话恒第一（不依赖置顶），其余置顶在前、按最近消息时间倒序 */
function sortByListOrder(items: Conversation[]): Conversation[] {
  const next = [...items]
  next.sort((a, b) => {
    const aMain = a.isMain === true
    const bMain = b.isMain === true
    if (aMain !== bMain) return aMain ? -1 : 1
    if (a.pinned !== b.pinned) return a.pinned ? -1 : 1
    const at = a.lastMessageAt ?? a.updatedAt
    const bt = b.lastMessageAt ?? b.updatedAt
    return at > bt ? -1 : at < bt ? 1 : 0
  })
  return next
}

export const useConversationsStore = defineStore('conversations', {
  state: () => ({
    items: [] as Conversation[],
    total: 0,
    page: 1,
    pageSize: CONVERSATION_PAGE_SIZE,
    /** 首屏 / 切换筛选时的加载态 */
    loading: false,
    /** 列表加载失败的错误信息（P2-6），非空时界面提供重试 */
    listError: null as string | null,
    loadingMore: false,
    /** 加载失败后的冷却时间戳（P2-6）：避免滚动事件反复触发失败请求 */
    loadMoreFailedAt: 0,
    loaded: false,
    /** 搜索框的原始输入；search 是防抖后真正生效的词 */
    searchInput: '',
    search: '',
    /** 主列表或归档视图 */
    view: 'active' as 'active' | 'archived',
    /** E3：当前浏览的文件夹；null 为全部 */
    folderId: null as string | null,
    folders: [] as Folder[],
    foldersLoading: false,
    foldersLoaded: false,
    /** 多选模式与已勾选的会话（E2） */
    selectionMode: false,
    selectedIds: [] as string[],
    /**
     * 主对话 ID：侧栏固定入口的选中态判断来源。主对话不进普通列表（T1 去重，
     * 由固定卡片承载），ID 在列表响应或更新/同步事件里见到 is_main 时记录；
     * 主对话不可删除，记下后永不过期
     */
    mainConversationId: null as string | null,
    /** 当前筛选范围内含已剔除的主对话：接口 total 把它算在内，本地分页口径要扣掉这 1 条 */
    mainInListScope: false,
  }),

  getters: {
    hasMore(state): boolean {
      return state.items.length < state.total
    },
  },

  actions: {
    async fetch() {
      this.loading = true
      try {
        const result = await apiListConversations({
          search: this.search || undefined,
          archived: this.view === 'archived' ? true : undefined,
          folderId: this.folderId ?? undefined,
          page: 1,
          pageSize: CONVERSATION_PAGE_SIZE,
        })
        // 主对话由侧栏固定入口承载（T1 去重）：从列表数据里剔除而非仅隐藏，
        // 总数同步扣减，否则 hasMore 多算一条会让末页之后反复触发加载
        const visible = result.list.filter((item) => !item.isMain)
        const mainItem = result.list.find((item) => item.isMain)
        if (mainItem) this.mainConversationId = mainItem.id
        this.mainInListScope = mainItem !== undefined
        this.items = visible
        this.total = result.total - (mainItem ? 1 : 0)
        this.page = 1
        this.loaded = true
        this.listError = null
      } catch (error) {
        this.listError = error instanceof Error ? error.message : 'list failed'
      } finally {
        this.loading = false
      }
    },

    async loadMore() {
      if (this.loadingMore || !this.hasMore) return
      this.loadingMore = true
      try {
        const nextPage = this.page + 1
        const result = await apiListConversations({
          search: this.search || undefined,
          archived: this.view === 'archived' ? true : undefined,
          folderId: this.folderId ?? undefined,
          page: nextPage,
          pageSize: CONVERSATION_PAGE_SIZE,
        })
        // P2-7：按 ID 去重合并（本地插入/删除可能与页码不一致）；主对话同样剔除
        const visible = result.list.filter((item) => !item.isMain)
        const mainItem = result.list.find((item) => item.isMain)
        if (mainItem) {
          this.mainConversationId = mainItem.id
          this.mainInListScope = true
        }
        const known = new Set(this.items.map((item) => item.id))
        this.items = [...this.items, ...visible.filter((item) => !known.has(item.id))]
        // 主对话恒排第一、不会出现在后续页，但接口 total 仍含它：按首轮口径恒扣 1
        this.total = result.total - (this.mainInListScope ? 1 : 0)
        this.page = nextPage
        this.listError = null
      } catch (error) {
        // P2-6：失败记录冷却并进入错误态
        this.loadMoreFailedAt = Date.now()
        this.listError = error instanceof Error ? error.message : 'list failed'
      } finally {
        this.loadingMore = false
      }
    },

    /** 防抖后的搜索词生效入口（组件负责防抖） */
    async setSearch(value: string) {
      const next = value.trim()
      if (next === this.search && this.loaded) return
      this.search = next
      await this.fetch()
    },

    async setView(view: 'active' | 'archived') {
      if (this.view === view && this.loaded) return
      this.view = view
      await this.fetch()
    },

    async setFolder(folderId: string | null) {
      if (this.folderId === folderId && this.loaded) return
      this.folderId = folderId
      await this.fetch()
    },

    async createConversation(
      agentId: string,
      options: { title?: string; variables?: Record<string, string> } = {},
    ): Promise<Conversation> {
      const conversation = await apiCreateConversation({
        agentId,
        title: options.title,
        variables: options.variables,
      })
      // 只有当前筛选下可见的会话才插入列表（归档/搜索视图不插入）
      const visible =
        !conversation.archived &&
        this.view === 'active' &&
        !this.folderId &&
        !this.search &&
        this.page === 1
      if (visible) {
        // 插入后按接口口径重排：主对话恒第一，不被新会话挤到第二
        this.items = sortByListOrder([conversation, ...this.items])
        this.total += 1
      }
      return conversation
    },

    async update(id: string, patch: ConversationUpdate): Promise<Conversation> {
      const updated = await apiUpdateConversation(id, patch)
      this.applyConversation(updated)
      return updated
    },

    /** 原位更新（含同步事件）；与当前筛选不符的会话从列表里移除 */
    applyConversation(conversation: Conversation) {
      // 主对话不在列表里，但更新/同步响应会带来它的信息：记下 ID 供固定入口选中态判断
      if (conversation.isMain) this.mainConversationId = conversation.id
      const index = this.items.findIndex((item) => item.id === conversation.id)
      const matches =
        (this.view === 'active' ? !conversation.archived : conversation.archived) &&
        !this.search &&
        (!this.folderId || conversation.folderId === this.folderId)
      if (index === -1) {
        // P2-7：不在当前列表里的更新不插入（可能在后续页），总数也不动
        return
      }
      if (!matches) {
        this.items = this.items.filter((item) => item.id !== conversation.id)
        this.total = Math.max(0, this.total - 1)
        return
      }
      // P1-6：原位更新后按接口顺序重排——主对话恒第一，置顶在前，未置顶按最近消息时间倒序
      this.items = this.items.filter((item) => item.id !== conversation.id)
      this.items = sortByListOrder([...this.items, conversation])
    },

    /**
     * 主动消息到达（message.appended）：只刷新该会话的「最后一条消息」时间并
     * 重排（别的页面也能看到列表跳到最前），消息本体由会话视图经订阅插入。
     * 列表里没有该会话（在后续页 / 未加载）时不插入，等下次拉取自然新鲜。
     */
    applyProactiveMessage(conversationId: string, lastMessageAt: string) {
      const index = this.items.findIndex((item) => item.id === conversationId)
      if (index === -1) return
      const updated: Conversation = { ...this.items[index]!, lastMessageAt }
      this.items = this.items.filter((item) => item.id !== conversationId)
      this.items = sortByListOrder([...this.items, updated])
    },

    /** 同步通道 conversation.updated 的入口；deleted 时移除 */
    applySyncEvent(data: {
      conversation_id: string
      action: 'created' | 'updated' | 'deleted'
      conversation?: unknown
    }) {
      if (data.action === 'deleted' || !data.conversation) {
        this.items = this.items.filter((item) => item.id !== data.conversation_id)
        this.total = Math.max(0, this.total - 1)
        return
      }
      this.applyConversation(
        mapConversation(data.conversation as Parameters<typeof mapConversation>[0]),
      )
    },

    async remove(id: string) {
      await apiDeleteConversation(id)
      this.items = this.items.filter((item) => item.id !== id)
      this.total = Math.max(0, this.total - 1)
      this.selectedIds = this.selectedIds.filter((selected) => selected !== id)
    },

    /** E2：批量删除；返回 {deleted, skipped}（生成中的会话跳过计入 skipped） */
    async removeMany(ids: string[]): Promise<{ deleted: number; skipped: number }> {
      const result = await apiBatchDeleteConversations(ids)
      this.items = this.items.filter((item) => !ids.includes(item.id))
      this.total = Math.max(0, this.total - result.deleted)
      this.exitSelection()
      await this.fetch()
      return result
    },

    startSelection() {
      this.selectionMode = true
      this.selectedIds = []
    },

    exitSelection() {
      this.selectionMode = false
      this.selectedIds = []
    },

    toggleSelected(id: string) {
      if (this.selectedIds.includes(id)) this.selectedIds = this.selectedIds.filter((v) => v !== id)
      else this.selectedIds = [...this.selectedIds, id]
    },

    // ---- E3 文件夹 ----

    async loadFolders() {
      this.foldersLoading = true
      try {
        this.folders = await apiListFolders()
        this.foldersLoaded = true
      } finally {
        this.foldersLoading = false
      }
    },

    async createFolder(name: string): Promise<Folder> {
      const folder = await apiCreateFolder(name)
      this.folders = [...this.folders, folder]
      return folder
    },

    async renameFolder(folderId: string, name: string): Promise<Folder> {
      const updated = await apiRenameFolder(folderId, name)
      this.folders = this.folders.map((folder) => (folder.id === folderId ? updated : folder))
      return updated
    },

    /** 删除文件夹：里面的会话回到未归类，本地同步调整 */
    async removeFolder(folderId: string) {
      await apiDeleteFolder(folderId)
      this.folders = this.folders.filter((folder) => folder.id !== folderId)
      this.items = this.items.map((item) =>
        item.folderId === folderId ? { ...item, folderId: null } : item,
      )
      if (this.folderId === folderId) {
        this.folderId = null
        await this.fetch()
      }
    },

    /** 会话移入 / 移出文件夹 */
    async moveToFolder(conversationId: string, folderId: string | null) {
      await this.update(conversationId, { folderId })
      // 文件夹计数会变，刷新计数（接口按创建时间正序返回全部）
      this.loadFolders().catch(() => {})
    },
  },
})
