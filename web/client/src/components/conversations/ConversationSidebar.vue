<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useMediaQuery } from '@vueuse/core'
import { toast } from 'vue-sonner'
import {
  // DropdownMenuContent 此前漏导入：未解析的组件会以普通自定义元素挂进
  // DOM，浮层内容渲染不出来，行内菜单不可用
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuPortal,
  DropdownMenuRoot,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from 'reka-ui'
import { Icon } from '@/components/icons/Icon'
import AgentAvatar from '@/components/agents/AgentAvatar.vue'
import { Button, Dialog, Input, Spinner } from '@/components/ui'
import { useChatContextStore } from '@/stores/chat-context'
import { useConversationsStore } from '@/stores/conversations'
import { useUiStore } from '@/stores/ui'
import { onSyncAgentUpdated } from '@/stores/sync'
import { ApiError } from '@/api/client'
import { apiGetAgent, type Agent } from '@/api/agents'
import {
  apiExportConversationWord,
  apiGetMainConversation,
  type Conversation,
} from '@/api/conversations'
import ShareDialog from '@/components/share/ShareDialog.vue'
import {
  isMainConversationRestrictedAction,
  type ConversationRowAction,
} from '@/lib/chat/proactive'
import { isThemeColor } from '@/lib/agents/theme'
import { cn, debounce } from '@/lib/utils'

/**
 * 会话列表（B5 + E2/E3）：搜索（防抖）、置顶、归档视图、文件夹、
 * 多选批量删除；行内操作走悬停菜单与右键菜单（键盘可达）。
 *
 * 菜单用受控 DropdownMenu 且仅在打开时挂载：关闭状态不渲染任何
 * reka-ui 内容节点，列表随搜索/同步频繁重排时不会触发其补丁错误。
 *
 * 图标态（rail 收起，或中屏 768–1279 的强制图标态）下窄条只放一个
 * 带 title 的「会话」按钮，点击弹出浮层抽屉承载完整列表（搜索、
 * 文件夹、归档、多选、菜单都可用）；抽屉点外部或按 Esc 关闭。
 */
const props = defineProps<{ variant: 'rail' | 'drawer' }>()

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const store = useConversationsStore()
const ui = useUiStore()
const chatContext = useChatContextStore()

/** 中屏（768–1279）：侧栏固定 72px 图标态 */
const midScreen = useMediaQuery('(min-width: 768px) and (max-width: 1279px)')
/** rail 收起（宽屏用户点了收起，或中屏强制图标态） */
const iconMode = computed(
  () => props.variant === 'rail' && (ui.sidebarCollapsed || midScreen.value),
)

// ---- 图标态的浮层抽屉 ----

const drawerOpen = ref(false)

function closeDrawer() {
  drawerOpen.value = false
}

function onDrawerKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') {
    // 抽屉自己消费 Esc：阻止冒泡到 window 上的全局快捷键，避免关抽屉的同时
    // 把「生成中」的回答也停掉（两道弹层检查会因抽屉先行移除而双双放行）
    event.preventDefault()
    event.stopPropagation()
    closeDrawer()
  }
}

watch(drawerOpen, (open) => {
  if (open) document.addEventListener('keydown', onDrawerKeydown)
  else document.removeEventListener('keydown', onDrawerKeydown)
})

// 图标态解除时（拉宽窗口 / 取消收起）宿主按钮随模板一起消失，但 drawerOpen
// 不会自己变假：监听若留在 document 上会把之后全站的 Esc 都吞掉，这里主动复位
watch(iconMode, (enabled) => {
  if (!enabled) drawerOpen.value = false
})

onBeforeUnmount(() => document.removeEventListener('keydown', onDrawerKeydown))

const searchLocal = ref('')
const debouncedSearch = debounce((value: string) => void store.setSearch(value), 300)

// ---- 快捷键聚焦搜索框（W4）：ui store 的自增信号是跨组件桥，见 focusConversationSearch ----

watch(
  () => ui.searchFocusTick,
  async () => {
    // 图标态下搜索框在浮层抽屉里：先打开再聚焦
    if (props.variant === 'rail' && iconMode.value) drawerOpen.value = true
    await nextTick()
    // 抽屉里的列表是本组件的嵌套实例（Teleport 到 body），直接按可见性找输入框
    const inputs = [
      ...document.querySelectorAll<HTMLInputElement>('[data-testid="conversation-search"]'),
    ]
    const visible = inputs.find((el) => el.offsetParent !== null) ?? inputs[inputs.length - 1]
    visible?.focus()
    visible?.select()
  },
)

function onSearchInput(value: string) {
  searchLocal.value = value
  debouncedSearch(value)
}

function clearSearch() {
  searchLocal.value = ''
  debouncedSearch.cancel()
  void store.setSearch('')
}

onMounted(() => {
  if (!store.loaded) void store.fetch()
  if (!store.foldersLoaded) void store.loadFolders().catch(() => {})
})

// ---- 受控行内菜单（会话行 / 文件夹行共用一个打开位） ----

const rowMenuId = ref<string | null>(null)
const folderMenuId = ref<string | null>(null)

function openRowMenu(id: string | null) {
  rowMenuId.value = id
}

function onRowMenuOpenChange(open: boolean) {
  if (!open) rowMenuId.value = null
}

function onFolderMenuOpenChange(open: boolean) {
  if (!open) folderMenuId.value = null
}

// ---- 行动作 ----

/**
 * 行菜单动作对主对话的裁剪（T1）：重命名 / 移动文件夹 / 归档 / 删除对主对话
 * 不显示（后端对这些一律 422/11522，见 isMainConversationRestrictedAction）；
 * 置顶、分享、记忆开关照常。
 */
function showRowAction(conversation: Conversation, action: ConversationRowAction): boolean {
  return !(conversation.isMain && isMainConversationRestrictedAction(action))
}

/**
 * 生成中的会话不能分享（P2-4）：分享在创建时固化快照，固化规则会跳过
 * 「生成中」的消息，还会把首答自动起的默认标题永久固化——分享出来的链接
 * 会永久缺最后一条回答。生成中状态复用 chat-context store（对话页写入、
 * 右侧上下文面板消费的那份），只对「菜单指向的会话就是当前正在生成回复的
 * 会话」生效。这只是本视图内的入口禁用：跨标签页、其它设备或直接调接口
 * 仍可能走到创建，服务端对生成中的分支兜底拒绝（422/14303）。
 */
function shareBlocked(conversation: Conversation): boolean {
  return chatContext.generating && chatContext.conversation?.id === conversation.id
}

// ---- 主对话固定入口（T1）：取或建后进入 ----

const openingMain = ref(false)

async function openMainConversation() {
  if (openingMain.value) return
  openingMain.value = true
  try {
    const conversation = await apiGetMainConversation()
    // 取或建的结果直接记给 store：列表响应还没见过主对话（旧会话存档）时也能亮选中态
    store.mainConversationId = conversation.id
    emit('navigate')
    await router.push(`/c/${conversation.id}`)
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    openingMain.value = false
  }
}

/** 固定入口的选中态：当前路由正指向主对话 */
const mainEntryActive = computed(
  () => store.mainConversationId !== null && route.params.id === store.mainConversationId,
)

/** 列表空态文案：主视图下主对话由上方固定卡片承载，列表空即「还没有其它对话」 */
const listEmptyText = computed(() => {
  if (store.search) return t('chat.searchEmpty')
  if (store.view === 'active' && store.folderId === null) return t('chat.listEmptyOther')
  return t('chat.listEmpty')
})

async function togglePin(conversation: Conversation) {
  try {
    await store.update(conversation.id, { pinned: !conversation.pinned })
  } catch (error) {
    toast.error(errorMessage(error))
  }
}

/** 会话级记忆开关（E 节）：菜单项与右侧面板同文案同语义——勾选 = 本对话使用记忆 */
async function toggleMemory(conversation: Conversation) {
  try {
    await store.update(conversation.id, { memoryEnabled: !conversation.memoryEnabled })
    toast.success(conversation.memoryEnabled ? t('chat.memoryOffToast') : t('chat.memoryOnToast'))
  } catch (error) {
    toast.error(errorMessage(error))
  }
}

async function toggleArchive(conversation: Conversation) {
  try {
    await store.update(conversation.id, { archived: !conversation.archived })
    toast.success(conversation.archived ? t('chat.unarchived') : t('chat.archived'))
    if (route.params.id === conversation.id) void router.push({ name: 'home' })
  } catch (error) {
    toast.error(errorMessage(error))
  }
}

function errorMessage(error: unknown): string {
  return error instanceof ApiError ? error.message : t('common.error')
}

// ---- 导出 Word（下载当前分支的 .docx，入口在会话操作菜单） ----

const exportBusyId = ref<string | null>(null)

async function exportWord(conversation: Conversation) {
  if (exportBusyId.value) return
  exportBusyId.value = conversation.id
  try {
    const name = await apiExportConversationWord(conversation)
    toast.success(t('chat.exportWordDone', { name }))
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    exportBusyId.value = null
    // 导出结束后收起行内菜单（@select.prevent 让菜单在请求期间保持打开）；
    // 只在仍是发起导出的那一行时才收，别误关导出期间打开的其它菜单
    if (rowMenuId.value === conversation.id) rowMenuId.value = null
  }
}

// ---- 重命名会话 ----

const renameTarget = ref<Conversation | null>(null)
const renameDraft = ref('')
const renameBusy = ref(false)
function openRename(conversation: Conversation) {
  renameTarget.value = conversation
  renameDraft.value = conversation.title
}

async function submitRename() {
  const target = renameTarget.value
  const name = renameDraft.value.trim()
  if (!target || !name || renameBusy.value) return
  renameBusy.value = true
  try {
    await store.update(target.id, { title: name })
    renameTarget.value = null
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    renameBusy.value = false
  }
}

// ---- 删除（单个） ----

const deleteTarget = ref<Conversation | null>(null)
const deleteBusy = ref(false)

async function submitDelete() {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await store.remove(target.id)
    deleteTarget.value = null
    if (route.params.id === target.id) void router.push({ name: 'home' })
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    deleteBusy.value = false
  }
}

// ---- E2 批量删除 ----

const batchConfirmOpen = ref(false)
const batchBusy = ref(false)

function confirmBatchDelete() {
  if (store.selectedIds.length === 0) return
  batchConfirmOpen.value = true
}

async function submitBatchDelete() {
  if (batchBusy.value) return
  // 契约上限：一次最多 50 个
  if (store.selectedIds.length > 50) {
    toast.error(t('chat.batchDeleteLimit'))
    return
  }
  batchBusy.value = true
  // P2-5：removeMany 会清空选中集合，先留快照判断当前会话是否一并被删
  const snapshot = [...store.selectedIds]
  try {
    const { deleted, skipped } = await store.removeMany(snapshot)
    batchConfirmOpen.value = false
    toast.success(t('chat.batchDeleted', { count: deleted }))
    if (skipped > 0) toast.info(t('chat.batchDeleteSkipped', { count: skipped }))
    const currentId = String(route.params.id ?? '')
    if (currentId && snapshot.includes(currentId)) void router.push({ name: 'home' })
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    batchBusy.value = false
  }
}

// ---- E3 文件夹 ----

const folderDialogOpen = ref(false)
const folderDialogMode = ref<'create' | 'rename'>('create')
const folderRenameTarget = ref<string | null>(null)
const folderDraft = ref('')
const folderBusy = ref(false)
const folderDeleteTarget = ref<string | null>(null)

function openCreateFolder() {
  folderDialogMode.value = 'create'
  folderRenameTarget.value = null
  folderDraft.value = ''
  folderDialogOpen.value = true
}

function openRenameFolder(folderId: string, name: string) {
  folderDialogMode.value = 'rename'
  folderRenameTarget.value = folderId
  folderDraft.value = name
  folderDialogOpen.value = true
}

async function submitFolder() {
  const name = folderDraft.value.trim()
  if (!name || folderBusy.value) return
  folderBusy.value = true
  try {
    if (folderDialogMode.value === 'create') await store.createFolder(name)
    else if (folderRenameTarget.value) await store.renameFolder(folderRenameTarget.value, name)
    folderDialogOpen.value = false
  } catch (error) {
    toast.error(errorMessage(error))
  } finally {
    folderBusy.value = false
  }
}

async function submitDeleteFolder() {
  const id = folderDeleteTarget.value
  if (!id) return
  try {
    await store.removeFolder(id)
    folderDeleteTarget.value = null
  } catch (error) {
    toast.error(errorMessage(error))
  }
}

async function moveToFolder(conversation: Conversation, folderId: string | null) {
  try {
    await store.moveToFolder(conversation.id, folderId)
  } catch (error) {
    toast.error(errorMessage(error))
  }
}

function folderName(folderId: string): string {
  return store.folders.find((folder) => folder.id === folderId)?.name ?? ''
}

// ---- 分享链接（B11）：菜单项进入对话框，状态查询/生成/撤销都在对话框内 ----

const shareTarget = ref<Conversation | null>(null)

// ---- 导航与行样式 ----

const emit = defineEmits<{ navigate: [] }>()

function openConversation(conversation: Conversation) {
  if (store.selectionMode) {
    store.toggleSelected(conversation.id)
    return
  }
  emit('navigate')
  void router.push(`/c/${conversation.id}`)
}

function isActive(conversation: Conversation): boolean {
  return route.params.id === conversation.id
}

function rowClass(active: boolean) {
  // 行内「…」按钮是锚点的兄弟节点（见行模板说明）：行本体在这里只占 flex 剩余宽度
  return cn(
    'flex min-w-0 flex-1 items-center gap-2 rounded-control px-2.5 py-2 text-14 outline-none transition-colors duration-150 ease-standard',
    active
      ? 'bg-primary-soft text-primary'
      : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg',
  )
}

/**
 * 行首的智能体视觉（与安卓端抽屉会话行同口径）：有头像显示图片并用主题色
 * 描边，没有头像但有主题色显示空心圆环，都没有不占位（退回原来的图钉 /
 * 消息图标，行高与密度不变）。
 */
function hasAgentVisual(conversation: Conversation): boolean {
  return Boolean(conversation.agent.avatarUrl) || isThemeColor(conversation.agent.themeColor)
}

// 智能体形象变更（agent.updated，AI 生成头像换上等）：重新拉取该智能体，
// 把列表里所有绑定它的会话行的摘要（头像 + 主题色）原位换新。列表 store 只被
// conversation.updated 与接口响应更新，头像变更不会推它，这里补齐就地刷新。
// 拉取失败（如智能体已删除）静默：下次拉列表自然拿到新形象
const unsubscribeAgentUpdated = onSyncAgentUpdated(async (agentId) => {
  // 列表里没有绑定它的会话行：不必拉取（可能在别的页 / 已被筛选）
  if (!store.items.some((item) => item.agent.id === agentId)) return
  let fresh: Agent
  try {
    fresh = await apiGetAgent(agentId)
  } catch {
    return
  }
  const brief = {
    id: fresh.id,
    name: fresh.name,
    avatarFileId: fresh.avatarFileId,
    avatarUrl: fresh.avatarUrl,
    themeColor: fresh.themeColor,
  }
  store.items = store.items.map((item) =>
    item.agent.id === agentId ? { ...item, agent: { ...brief } } : item,
  )
})
onBeforeUnmount(() => unsubscribeAgentUpdated())

/** 列表滚动到底部附近时加载下一页 */
function onListScroll(event: Event) {
  const el = event.target as HTMLElement
  if (el.scrollHeight - el.scrollTop - el.clientHeight < 60) void store.loadMore()
}
</script>

<template>
  <!-- min-h-40：列表的保底高度（原 min-h-0 允许压到 0，矮窗口下被压没导致溢出盖住功能区）；
       内部的滚动列表用 overflow-y-auto 消化超出的内容 -->
  <div class="flex min-h-40 flex-1 flex-col" data-testid="conversation-sidebar">
    <!-- 图标态：窄条里只留「会话」按钮，完整列表在浮层抽屉里 -->
    <template v-if="iconMode">
      <button
        type="button"
        class="mx-auto mt-1 flex size-10 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        :title="t('nav.conversations')"
        :aria-label="t('nav.conversations')"
        :aria-haspopup="'dialog'"
        data-testid="rail-conversations-button"
        @click="drawerOpen = true"
      >
        <Icon name="message" :size="18" />
      </button>

      <Teleport to="body">
        <Transition name="fade">
          <div
            v-if="drawerOpen"
            class="fixed inset-0 z-40 bg-black/40"
            aria-hidden="true"
            data-testid="rail-drawer-overlay"
            @click="closeDrawer"
          />
        </Transition>
        <aside
          v-if="drawerOpen"
          class="fixed inset-y-0 left-0 z-50 flex w-[320px] max-w-[85vw] flex-col border-r border-line bg-panel shadow-e3"
          role="dialog"
          aria-modal="true"
          :aria-label="t('nav.conversations')"
          data-testid="rail-drawer"
        >
          <div class="flex h-12 shrink-0 items-center justify-between border-b border-line px-3">
            <span class="text-13 font-medium text-fg-secondary">{{ t('nav.conversations') }}</span>
            <button
              type="button"
              class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
              :aria-label="t('common.cancel')"
              data-testid="rail-drawer-close"
              @click="closeDrawer"
            >
              <Icon name="x" :size="16" />
            </button>
          </div>
          <!-- 与展开态同一份列表组件：搜索/文件夹/归档/多选/菜单全部可用 -->
          <ConversationSidebar variant="drawer" @navigate="closeDrawer" />
        </aside>
      </Teleport>
    </template>
    <template v-else>
      <!-- 工具行：搜索 + 归档视图 + 新建文件夹（中屏强制图标态时随 xl: 断点隐藏） -->
      <div
        class="shrink-0 items-center gap-1 px-1.5 pt-1"
        :class="props.variant === 'rail' ? 'hidden xl:flex' : 'flex'"
      >
        <div class="relative min-w-0 flex-1">
          <Icon
            name="search"
            :size="14"
            class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
          />
          <input
            v-model="searchLocal"
            type="search"
            data-testid="conversation-search"
            class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-7 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
            :placeholder="t('chat.searchPlaceholder')"
            :aria-label="t('chat.searchConversations')"
            @input="onSearchInput(($event.target as HTMLInputElement).value)"
          />
          <button
            v-if="searchLocal"
            type="button"
            class="absolute right-1.5 top-1/2 inline-flex size-6 -translate-y-1/2 items-center justify-center rounded-control text-fg-secondary outline-none hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
            :aria-label="t('chat.clearSearch')"
            @click="clearSearch"
          >
            <Icon name="x" :size="13" />
          </button>
        </div>
        <button
          type="button"
          class="inline-flex size-9 shrink-0 items-center justify-center rounded-control outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
          :class="
            store.view === 'archived'
              ? 'bg-primary-soft text-primary'
              : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
          "
          :aria-label="t('chat.archivedView')"
          :aria-pressed="store.view === 'archived'"
          :title="t('chat.archivedView')"
          data-testid="archived-view-toggle"
          @click="void store.setView(store.view === 'archived' ? 'active' : 'archived')"
        >
          <Icon name="archive" :size="16" />
        </button>
        <button
          v-if="store.view === 'active'"
          type="button"
          class="inline-flex size-9 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('chat.newFolder')"
          :title="t('chat.newFolder')"
          data-testid="new-folder-button"
          @click="openCreateFolder"
        >
          <Icon name="folderPlus" :size="16" />
        </button>
      </div>

      <!-- 多选操作条 -->
      <div
        v-if="store.selectionMode"
        class="flex shrink-0 items-center gap-2 border-b border-line px-3 py-2"
      >
        <span class="text-12 text-fg-secondary">
          {{ t('chat.selectedCount', { count: store.selectedIds.length }) }}
        </span>
        <Button
          size="sm"
          variant="danger"
          :disabled="store.selectedIds.length === 0"
          data-testid="batch-delete-button"
          @click="confirmBatchDelete"
        >
          {{ t('chat.batchDelete') }}
        </Button>
        <Button size="sm" variant="ghost" @click="store.exitSelection()">
          {{ t('common.cancel') }}
        </Button>
      </div>
      <div
        v-else
        class="shrink-0 px-3 pt-1"
        :class="props.variant === 'rail' ? 'hidden xl:block' : 'block'"
      >
        <button
          type="button"
          class="text-12 text-fg-placeholder outline-none transition-colors duration-150 hover:text-fg-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
          data-testid="enter-selection"
          @click="store.startSelection()"
        >
          {{ t('chat.enterSelection') }}
        </button>
      </div>

      <!-- 主对话固定入口（T1）：取或建后进入，恒在所有会话之前；做成「图标 + 标题 +
           副标题」的卡片。只有当前正在看主对话才亮主色描边：未选中时也给
           primary 浅底描边会和当前会话行看起来像两个选中项（界面验收） -->
      <div
        class="shrink-0 px-1.5 pb-1 pt-1"
        :class="props.variant === 'rail' ? 'hidden xl:block' : 'block'"
      >
        <button
          type="button"
          class="flex w-full items-start gap-2.5 rounded-card border p-2.5 text-left outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-60"
          :class="
            mainEntryActive
              ? 'border-primary bg-primary/15'
              : 'border-line bg-panel hover:bg-panel-secondary'
          "
          :aria-current="mainEntryActive ? 'true' : undefined"
          data-testid="main-conversation-entry"
          :disabled="openingMain"
          @click="openMainConversation"
        >
          <Icon name="sparkles" :size="18" class="mt-0.5 shrink-0 text-primary" />
          <span class="min-w-0 flex-1">
            <span class="block truncate text-14 font-medium text-fg">{{
              t('chat.mainConversationEntry')
            }}</span>
            <span class="mt-0.5 block truncate text-12 text-fg-secondary">{{
              t('chat.mainConversationEntryHint')
            }}</span>
          </span>
          <Spinner v-if="openingMain" :size="13" class="mt-1 shrink-0" />
        </button>
      </div>

      <!-- 分区标题：主对话在上一区、历史会话在下一区（归档视图语义不同，不显示） -->
      <div
        v-if="store.view === 'active'"
        class="shrink-0 px-1.5"
        :class="props.variant === 'rail' ? 'hidden xl:block' : 'block'"
      >
        <p
          class="border-b border-line px-1 pb-1.5 pt-2.5 text-12 font-medium text-fg-placeholder"
          data-testid="recent-conversations-heading"
        >
          {{ t('nav.conversations') }}
        </p>
      </div>

      <!-- 列表 -->
      <div
        class="min-h-0 flex-1 overflow-y-auto px-1.5 pb-2"
        :class="props.variant === 'rail' ? 'hidden xl:block' : 'block'"
        @scroll.passive="onListScroll"
      >
        <div v-if="store.loading && store.items.length === 0" class="flex justify-center py-6">
          <Spinner :size="18" />
        </div>
        <div
          v-else-if="store.listError"
          class="space-y-2 px-2.5 py-4 text-13 text-fg-secondary"
          data-testid="conversation-list-error"
        >
          <p>{{ store.listError }}</p>
          <Button
            size="sm"
            variant="secondary"
            data-testid="conversation-list-retry"
            @click="store.fetch()"
          >
            {{ t('common.retry') }}
          </Button>
        </div>
        <p
          v-else-if="store.items.length === 0"
          class="px-2.5 py-6 text-13 leading-5 text-fg-placeholder"
        >
          {{ listEmptyText }}
        </p>

        <!-- 文件夹分组（仅主视图） -->
        <template v-if="store.view === 'active' && store.folderId === null">
          <div
            v-for="folder in store.folders"
            :key="folder.id"
            class="group/folder relative mt-1 flex items-center"
          >
            <button
              type="button"
              class="flex min-w-0 flex-1 items-center gap-2 rounded-control px-2.5 py-2 text-13 text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
              :title="folder.name"
              :data-testid="`folder-row-${folder.id}`"
              @click="void store.setFolder(folder.id)"
            >
              <Icon name="folder" :size="15" class="shrink-0" />
              <span class="min-w-0 flex-1 truncate text-left">{{ folder.name }}</span>
              <span class="text-11 tabular-nums text-fg-placeholder">{{
                folder.conversation_count
              }}</span>
            </button>
            <template v-if="folderMenuId === folder.id">
              <DropdownMenuRoot :open="true" @update:open="onFolderMenuOpenChange">
                <DropdownMenuTrigger
                  class="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none hover:bg-line focus-visible:ring-2 focus-visible:ring-primary/40"
                  :aria-label="t('chat.folderActions')"
                  data-testid="folder-menu-trigger"
                >
                  <Icon name="more" :size="14" />
                </DropdownMenuTrigger>
                <DropdownMenuPortal>
                  <DropdownMenuContent
                    align="end"
                    :side-offset="4"
                    class="z-50 min-w-36 rounded-card border border-line bg-panel p-1 shadow-e3"
                  >
                    <DropdownMenuItem
                      class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                      @select="openRenameFolder(folder.id, folder.name)"
                    >
                      {{ t('chat.rename') }}
                    </DropdownMenuItem>
                    <DropdownMenuItem
                      class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-danger outline-none data-[highlighted]:bg-panel-secondary"
                      @select="folderDeleteTarget = folder.id"
                    >
                      {{ t('common.delete') }}
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenuPortal>
              </DropdownMenuRoot>
            </template>
            <button
              v-else
              type="button"
              class="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-fg-secondary opacity-0 outline-none transition-opacity duration-150 hover:bg-line focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-primary/40 group-hover/folder:opacity-100"
              :aria-label="t('chat.folderActions')"
              @click.stop="folderMenuId = folder.id"
              @contextmenu.prevent.stop="folderMenuId = folder.id"
            >
              <Icon name="more" :size="14" />
            </button>
          </div>
        </template>
        <button
          v-if="store.view === 'active' && store.folderId !== null"
          type="button"
          class="mt-1 flex w-full items-center gap-2 rounded-control px-2.5 py-2 text-13 text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          data-testid="back-to-all"
          @click="void store.setFolder(null)"
        >
          <Icon name="chevronLeft" :size="14" />
          <span class="truncate text-left">{{ folderName(store.folderId) }}</span>
        </button>

        <!-- 会话行：行内「…」按钮与菜单浮层是行本体的兄弟节点——按钮嵌在 <a> 里
             既是无效的交互元素嵌套，左键还会先落进锚点的默认导航（整页重载）；
             与文件夹行的「本体 + 兄弟按钮」结构保持一致，键盘（Enter/空格）由
             原生 button 激活，右键菜单行为不变 -->
        <div
          v-for="conversation in store.items"
          :key="conversation.id"
          class="group/row relative flex items-center"
          :data-testid="`conversation-row-${conversation.id}`"
        >
          <component
            :is="store.selectionMode ? 'div' : 'RouterLink'"
            :to="store.selectionMode ? undefined : `/c/${conversation.id}`"
            :class="rowClass(isActive(conversation))"
            :title="conversation.title"
            tabindex="0"
            role="button"
            @keydown.enter.prevent="openConversation(conversation)"
            @keydown.space.prevent="openConversation(conversation)"
            @click="store.selectionMode ? openConversation(conversation) : emit('navigate')"
            @contextmenu.prevent.stop="openRowMenu(conversation.id)"
          >
            <input
              v-if="store.selectionMode"
              type="checkbox"
              class="size-4 shrink-0 accent-[var(--am-color-primary)]"
              :checked="store.selectedIds.includes(conversation.id)"
              :aria-label="t('chat.selectConversation')"
              @click.stop="store.toggleSelected(conversation.id)"
            />
            <!-- 行首智能体视觉：有头像（主题色描边）或有主题色（空心圆环）时显示；
                 都没有不占位，退回原来的图钉 / 消息图标（行高与密度不变） -->
            <AgentAvatar
              v-if="hasAgentVisual(conversation)"
              :name="conversation.agent.name"
              :avatar-url="conversation.agent.avatarUrl"
              :theme-color="conversation.agent.themeColor"
              :size="18"
              :hollow-ring="true"
            />
            <template v-else>
              <Icon
                v-if="conversation.pinned"
                name="pin"
                :size="13"
                class="shrink-0 text-primary"
              />
              <Icon v-else name="message" :size="15" class="shrink-0" />
            </template>
            <!-- 有视觉时图钉退到头像之后（仍恒可见），保持置顶信息不丢 -->
            <Icon
              v-if="hasAgentVisual(conversation) && conversation.pinned"
              name="pin"
              :size="12"
              class="shrink-0 text-primary"
            />
            <span class="min-w-0 flex-1 truncate text-left">{{ conversation.title }}</span>
          </component>

          <!-- 悬停操作菜单（仅打开时挂载，见文件头说明）；触发按钮在行本体之外 -->
          <template v-if="rowMenuId === conversation.id">
            <DropdownMenuRoot :open="true" @update:open="onRowMenuOpenChange">
              <DropdownMenuTrigger
                class="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none hover:bg-line focus-visible:ring-2 focus-visible:ring-primary/40"
                :aria-label="t('chat.conversationActions')"
                data-testid="row-menu-trigger"
              >
                <Icon name="more" :size="15" />
              </DropdownMenuTrigger>
              <DropdownMenuPortal>
                <DropdownMenuContent
                  align="end"
                  :side-offset="4"
                  class="z-50 min-w-36 rounded-card border border-line bg-panel p-1 shadow-e3"
                >
                  <DropdownMenuItem
                    v-if="store.view === 'active' && showRowAction(conversation, 'rename')"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                    data-testid="row-rename-action"
                    @select="openRename(conversation)"
                  >
                    {{ t('chat.rename') }}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    v-if="store.view === 'active'"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                    @select="togglePin(conversation)"
                  >
                    {{ conversation.pinned ? t('chat.unpin') : t('chat.pin') }}
                  </DropdownMenuItem>
                  <DropdownMenuSub
                    v-if="store.view === 'active' && showRowAction(conversation, 'moveToFolder')"
                  >
                    <DropdownMenuSubTrigger
                      class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                    >
                      {{ t('chat.moveToFolder') }}
                    </DropdownMenuSubTrigger>
                    <DropdownMenuPortal>
                      <DropdownMenuSubContent
                        class="z-50 min-w-36 rounded-card border border-line bg-panel p-1 shadow-e3"
                      >
                        <DropdownMenuItem
                          v-for="folder in store.folders.filter(
                            (f) => f.id !== conversation.folderId,
                          )"
                          :key="folder.id"
                          class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                          @select="moveToFolder(conversation, folder.id)"
                        >
                          {{ folder.name }}
                        </DropdownMenuItem>
                        <DropdownMenuItem
                          v-if="conversation.folderId"
                          class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                          @select="moveToFolder(conversation, null)"
                        >
                          {{ t('chat.removeFromFolder') }}
                        </DropdownMenuItem>
                        <p
                          v-if="store.folders.length === 0"
                          class="px-2.5 py-1.5 text-12 text-fg-placeholder"
                        >
                          {{ t('chat.noFolders') }}
                        </p>
                      </DropdownMenuSubContent>
                    </DropdownMenuPortal>
                  </DropdownMenuSub>
                  <DropdownMenuItem
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                    data-testid="row-memory-toggle"
                    @select="toggleMemory(conversation)"
                  >
                    <span class="inline-flex w-4 shrink-0 items-center justify-center">
                      <Icon v-if="conversation.memoryEnabled" name="check" :size="13" />
                    </span>
                    {{ t('chat.memoryToggleMenu') }}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    :disabled="shareBlocked(conversation)"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary data-[disabled]:opacity-60 data-[disabled]:cursor-not-allowed"
                    :title="shareBlocked(conversation) ? t('share.generatingWait') : undefined"
                    data-testid="row-share-action"
                    @select="shareTarget = conversation"
                  >
                    <!-- 禁用原因常显成一行小字：触屏没有 hover，读屏也不依赖 title -->
                    <span class="flex flex-col items-start">
                      {{ t('share.menuItem') }}
                      <span
                        v-if="shareBlocked(conversation)"
                        class="text-12 text-fg-placeholder"
                        data-testid="row-share-blocked-hint"
                      >
                        {{ t('share.generatingWait') }}
                      </span>
                    </span>
                  </DropdownMenuItem>
                  <!-- 导出 Word：请求期间菜单保持打开、菜单项转进行中（避免点了没反馈） -->
                  <DropdownMenuItem
                    :disabled="exportBusyId !== null"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary data-[disabled]:opacity-60"
                    data-testid="row-export-word-action"
                    @select.prevent="exportWord(conversation)"
                  >
                    <span class="inline-flex items-center gap-1.5">
                      <Spinner v-if="exportBusyId === conversation.id" :size="13" />
                      {{ exportBusyId === conversation.id ? t('chat.exportWordBusy') : t('chat.exportWord') }}
                    </span>
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    v-if="showRowAction(conversation, 'archive')"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-fg outline-none data-[highlighted]:bg-panel-secondary"
                    @select="toggleArchive(conversation)"
                  >
                    {{ conversation.archived ? t('chat.unarchive') : t('chat.archive') }}
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    v-if="showRowAction(conversation, 'delete')"
                    class="cursor-pointer rounded-control px-2.5 py-1.5 text-13 text-danger outline-none data-[highlighted]:bg-panel-secondary"
                    data-testid="row-delete-action"
                    @select="deleteTarget = conversation"
                  >
                    {{ t('common.delete') }}
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenuPortal>
            </DropdownMenuRoot>
          </template>
          <button
            v-else
            type="button"
            class="inline-flex size-6 shrink-0 items-center justify-center rounded-control text-fg-secondary opacity-0 outline-none transition-opacity duration-150 hover:bg-line focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-primary/40 group-hover/row:opacity-100"
            :aria-label="t('chat.conversationActions')"
            data-testid="row-menu-button"
            @click="openRowMenu(conversation.id)"
            @contextmenu.prevent.stop="openRowMenu(conversation.id)"
          >
            <Icon name="more" :size="15" />
          </button>
        </div>

        <div v-if="store.loadingMore" class="flex justify-center py-3">
          <Spinner :size="14" />
        </div>
      </div>
    </template>

    <!-- 重命名会话 -->
    <Dialog
      :open="renameTarget !== null"
      :title="t('chat.renameTitle')"
      @update:open="(open) => (open ? null : (renameTarget = null))"
    >
      <Input v-model="renameDraft" :placeholder="t('chat.renamePlaceholder')" max-length="100" />
      <template #footer>
        <Button variant="ghost" @click="renameTarget = null">{{ t('common.cancel') }}</Button>
        <Button
          :disabled="!renameDraft.trim() || renameBusy"
          data-testid="rename-confirm"
          @click="submitRename"
        >
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除会话确认 -->
    <Dialog
      :open="deleteTarget !== null"
      :title="t('chat.deleteTitle')"
      :description="t('chat.deleteBody', { name: deleteTarget?.title ?? '' })"
      @update:open="(open) => (open ? null : (deleteTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" @click="deleteTarget = null">{{ t('common.cancel') }}</Button>
        <Button
          variant="danger"
          :disabled="deleteBusy"
          data-testid="delete-confirm"
          @click="submitDelete"
        >
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 批量删除确认（E2） -->
    <Dialog
      :open="batchConfirmOpen"
      :title="t('chat.batchDeleteTitle')"
      :description="t('chat.batchDeleteBody', { count: store.selectedIds.length })"
      @update:open="batchConfirmOpen = $event"
    >
      <template #footer>
        <Button variant="ghost" @click="batchConfirmOpen = false">{{ t('common.cancel') }}</Button>
        <Button
          variant="danger"
          :disabled="batchBusy"
          data-testid="batch-delete-confirm"
          @click="submitBatchDelete"
        >
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 新建 / 重命名文件夹 -->
    <Dialog
      :open="folderDialogOpen"
      :title="folderDialogMode === 'create' ? t('chat.newFolder') : t('chat.renameFolderTitle')"
      @update:open="folderDialogOpen = $event"
    >
      <Input v-model="folderDraft" :placeholder="t('chat.folderNamePlaceholder')" max-length="50" />
      <template #footer>
        <Button variant="ghost" @click="folderDialogOpen = false">{{ t('common.cancel') }}</Button>
        <Button
          :disabled="!folderDraft.trim() || folderBusy"
          data-testid="folder-confirm"
          @click="submitFolder"
        >
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 删除文件夹确认 -->
    <Dialog
      :open="folderDeleteTarget !== null"
      :title="t('chat.deleteFolderTitle')"
      :description="t('chat.deleteFolderBody', { name: folderName(folderDeleteTarget ?? '') })"
      @update:open="(open) => (open ? null : (folderDeleteTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" @click="folderDeleteTarget = null">{{ t('common.cancel') }}</Button>
        <Button variant="danger" data-testid="folder-delete-confirm" @click="submitDeleteFolder">
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>

    <!-- 分享链接（B11）：生成/查看/重新生成/撤销都在这一个对话框里 -->
    <ShareDialog
      :open="shareTarget !== null"
      :conversation-id="shareTarget?.id ?? null"
      @update:open="(open) => (open ? null : (shareTarget = null))"
    />
  </div>
</template>

<style scoped>
/* 隐藏 type=search 的原生清除按钮（自带了清空按钮） */
input[type='search']::-webkit-search-cancel-button {
  display: none;
}
</style>
