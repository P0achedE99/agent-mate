<script lang="ts">
/**
 * 命令面板（Ctrl/Cmd+K）：全局搜索 + 快速动作。
 *
 * 自绘弹层（参照 CitationChunkDialog 的做法）而不走 ui/Dialog：面板要
 * 靠近顶部、窄屏全宽，且打开时焦点要落在搜索输入框里。带 role="dialog"，
 * 让全局快捷键的「有弹层打开」判定自然生效——打开时 K 不再触发、Esc 的
 * 停止生成分支也让位（这里在 document 上先消费 Esc 并 preventDefault）。
 */
import type { IconName } from '@/components/icons/Icon'
import type { SearchItem, SearchItemType } from '@/api/search'

/** 高亮切片：hit 为 true 的段在模板里渲染成 <mark>（纯切片不拼 HTML，天然防注入） */
export interface HighlightPart {
  text: string
  hit: boolean
}

/** 把查询词在纯文本里的出现位置切开；大小写不敏感，查询为空时整段原样返回 */
export function highlightParts(text: string, query: string): HighlightPart[] {
  const needle = query.trim().toLowerCase()
  if (!needle) return [{ text, hit: false }]
  const haystack = text.toLowerCase()
  const parts: HighlightPart[] = []
  let cursor = 0
  for (;;) {
    const index = haystack.indexOf(needle, cursor)
    if (index === -1) break
    if (index > cursor) parts.push({ text: text.slice(cursor, index), hit: false })
    parts.push({ text: text.slice(index, index + needle.length), hit: true })
    cursor = index + needle.length
  }
  if (cursor < text.length) parts.push({ text: text.slice(cursor), hit: false })
  return parts
}

/** 相对时间的文案（用回调注入，便于测试与多语言） */
export interface RelativeTimeLabels {
  justNow: string
  minutesAgo: (n: number) => string
  hoursAgo: (n: number) => string
  daysAgo: (n: number) => string
}

/**
 * 相对时间：1 小时内按分钟、24 小时内按小时、30 天内按天，更早显示日期。
 * 更新时间缺失或非法时返回空串（后端契约稍后补 created_at，不能假设必有值）。
 */
export function formatRelativeTime(
  iso: string | null | undefined,
  nowMs: number,
  labels: RelativeTimeLabels,
): string {
  if (!iso) return ''
  const time = new Date(iso).getTime()
  if (!Number.isFinite(time)) return ''
  const diff = Math.max(0, nowMs - time)
  const minute = 60_000
  const hour = 3_600_000
  const day = 86_400_000
  if (diff < minute) return labels.justNow
  if (diff < hour) return labels.minutesAgo(Math.floor(diff / minute))
  if (diff < day) return labels.hoursAgo(Math.floor(diff / hour))
  if (diff < 30 * day) return labels.daysAgo(Math.floor(diff / day))
  return new Date(time).toLocaleDateString()
}

/** 类型 → 分组文案键；未知类型（契约扩充的容错路径）走「其他」 */
const GROUP_LABEL_KEYS: Record<string, string> = {
  conversation: 'commandPalette.groupConversation',
  agent: 'commandPalette.groupAgent',
  knowledge_base: 'commandPalette.groupKnowledgeBase',
  document: 'commandPalette.groupDocument',
  voice_note: 'commandPalette.groupVoiceNote',
  note: 'commandPalette.groupNote',
}

/** 类型 → 图标；未知类型用 more 兜底 */
const ITEM_ICONS: Record<string, IconName> = {
  conversation: 'message',
  agent: 'sparkles',
  knowledge_base: 'library',
  document: 'list',
  voice_note: 'mic',
  note: 'pencil',
}

/** 结果分组的固定展示顺序；未列出的类型（未知/新增）追加在其后 */
export const GROUP_ORDER: SearchItemType[] = [
  'conversation',
  'agent',
  'knowledge_base',
  'document',
  'voice_note',
  'note',
]

export function groupLabelKey(type: string): string {
  return GROUP_LABEL_KEYS[type] ?? 'commandPalette.groupOther'
}

export function itemIcon(type: string): IconName {
  return ITEM_ICONS[type] ?? 'more'
}

/**
 * 结果 → 跳转目标；返回 null 表示当前没有可用的落点（文档缺所属库 ID、
 * 未知类型），调用方显示「暂不支持打开」，不报错。
 */
export function resolveItemTarget(
  item: SearchItem,
): { path: string; query?: Record<string, string> } | null {
  switch (item.type) {
    case 'conversation':
      return { path: `/c/${item.id}` }
    case 'agent':
      return { path: `/agents/${item.id}` }
    case 'knowledge_base':
      return { path: `/knowledge/${item.id}` }
    case 'document':
      // 详情页支持用 q 参数按标题过滤文档列表，带上去即完成「定位」
      return item.knowledgeBaseId
        ? { path: `/knowledge/${item.knowledgeBaseId}`, query: { q: item.title } }
        : null
    case 'voice_note':
      return { path: `/voice-notes/${item.id}` }
    case 'note':
      // 笔记没有独立详情页：落到笔记页
      return { path: '/notes' }
    default:
      return null
  }
}
</script>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { Icon } from '@/components/icons/Icon'
import { Button, Spinner } from '@/components/ui'
import { useUiStore } from '@/stores/ui'
import { apiGlobalSearch } from '@/api/search'
import { debounce } from '@/lib/utils'

const { t } = useI18n()
const ui = useUiStore()
const route = useRoute()
const router = useRouter()

const query = ref('')
const searching = ref(false)
const error = ref(false)
const items = ref<SearchItem[]>([])
const activeIndex = ref(0)
/** 命中「暂不支持打开」的类型时给一行提示，下一次输入或打开成功后消失 */
const unsupportedVisible = ref(false)
const inputRef = ref<HTMLInputElement | null>(null)

/** 过期响应守卫：防抖切换关键词后，晚到的旧响应不得覆盖新结果 */
let requestSeq = 0

interface PaletteAction {
  id: string
  icon: IconName
  label: () => string
  run: () => void
}

/** 快速动作：输入为空或只有空白时展示；执行前先关面板 */
const actions = computed<PaletteAction[]>(() => [
  {
    id: 'new-chat',
    icon: 'plus',
    label: () => t('commandPalette.actionNewChat'),
    run: () => void router.push('/new'),
  },
  {
    id: 'agents',
    icon: 'sparkles',
    label: () => t('commandPalette.actionAgents'),
    run: () => void router.push('/agents'),
  },
  {
    id: 'memory',
    icon: 'bookmark',
    label: () => t('commandPalette.actionMemory'),
    run: () => void router.push('/memory'),
  },
  {
    id: 'knowledge',
    icon: 'library',
    label: () => t('commandPalette.actionKnowledge'),
    run: () => void router.push('/knowledge'),
  },
  {
    id: 'stats',
    icon: 'chart',
    label: () => t('commandPalette.actionStats'),
    run: () => void router.push('/stats'),
  },
  {
    id: 'new-todo',
    icon: 'checkCircle',
    label: () => t('commandPalette.actionNewTodo'),
    // 带意图跳转：待办页消费 ?new=1 直接打开新建对话框（已在待办页时也生效），
    // 只 router.push('/todos') 的话在待办页上选它什么都不会发生
    run: () => void router.push({ path: '/todos', query: { new: '1' } }),
  },
  {
    id: 'settings',
    icon: 'settings',
    label: () => t('commandPalette.actionSettings'),
    run: () => void router.push('/settings'),
  },
  {
    id: 'shortcuts',
    icon: 'keyboard',
    label: () => t('commandPalette.actionShortcuts'),
    run: () => ui.openShortcutsHelp(),
  },
])

const showQuickActions = computed(() => query.value.trim() === '')

const groups = computed(() => {
  const byType = new Map<string, SearchItem[]>()
  for (const item of items.value) {
    const list = byType.get(item.type) ?? []
    list.push(item)
    byType.set(item.type, list)
  }
  const ordered: { type: string; label: string; items: SearchItem[] }[] = []
  for (const type of GROUP_ORDER) {
    const list = byType.get(type)
    if (list?.length) {
      ordered.push({ type, label: t(groupLabelKey(type)), items: list })
    }
  }
  for (const [type, list] of byType) {
    if (!GROUP_ORDER.includes(type as SearchItemType)) {
      ordered.push({ type, label: t(groupLabelKey(type)), items: list })
    }
  }
  return ordered
})

/** 结果区的扁平行序（跨组连续编号），键盘上下移动与激活都用它 */
const resultRows = computed(() => groups.value.flatMap((group) => group.items))

const timeLabels = computed<RelativeTimeLabels>(() => ({
  justNow: t('commandPalette.justNow'),
  minutesAgo: (n) => t('commandPalette.minutesAgo', { n }),
  hoursAgo: (n) => t('commandPalette.hoursAgo', { n }),
  daysAgo: (n) => t('commandPalette.daysAgo', { n }),
}))

function timeText(item: SearchItem): string {
  return formatRelativeTime(item.updatedAt, Date.now(), timeLabels.value)
}

async function runSearch() {
  // 契约上限 200 字：超长输入直接截断，不再发必被 422 拒掉的请求
  const q = query.value.trim().slice(0, 200)
  if (!q) return
  const id = ++requestSeq
  searching.value = true
  error.value = false
  try {
    const results = await apiGlobalSearch({ q })
    if (id !== requestSeq) return
    items.value = results
    activeIndex.value = 0
  } catch {
    if (id !== requestSeq) return
    error.value = true
    items.value = []
    activeIndex.value = 0
  } finally {
    if (id === requestSeq) searching.value = false
  }
}

const debouncedSearch = debounce(() => void runSearch(), 250)

watch(query, () => {
  unsupportedVisible.value = false
  if (showQuickActions.value) {
    // 清空输入即回到快速动作视图：取消在途防抖，不发空查询
    debouncedSearch.cancel()
    searching.value = false
    error.value = false
    items.value = []
    activeIndex.value = 0
    return
  }
  debouncedSearch()
})

function retry() {
  debouncedSearch.cancel()
  void runSearch()
}

function resetForOpen() {
  query.value = ''
  searching.value = false
  error.value = false
  items.value = []
  activeIndex.value = 0
  unsupportedVisible.value = false
  requestSeq += 1 // 丢弃上一个打开周期里可能还在途的响应
}

function close() {
  ui.closeCommandPalette()
}

watch(
  () => ui.commandPaletteOpen,
  async (open) => {
    if (open) {
      resetForOpen()
      await nextTick()
      inputRef.value?.focus()
      document.addEventListener('keydown', onDocumentKeydown)
    } else {
      debouncedSearch.cancel()
      document.removeEventListener('keydown', onDocumentKeydown)
    }
  },
)

// 打开其它弹层/切路由时收起面板：路由地址一变即关（面板是全局浮层，不跟随页面）
watch(
  () => route.fullPath,
  () => {
    if (ui.commandPaletteOpen) close()
  },
)

// 面板是弹层：Esc 在这里先消费（preventDefault 让 window 上的全局处理器让位），
// 只关面板、不会落到「停止生成」分支
function onDocumentKeydown(event: KeyboardEvent) {
  if (event.key !== 'Escape') return
  event.preventDefault()
  close()
}

onBeforeUnmount(() => document.removeEventListener('keydown', onDocumentKeydown))

function moveActive(delta: number) {
  const total = showQuickActions.value ? actions.value.length : resultRows.value.length
  if (total === 0) return
  const next = activeIndex.value + delta
  activeIndex.value = Math.min(total - 1, Math.max(0, next))
}

function onInputKeydown(event: KeyboardEvent) {
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    moveActive(1)
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    moveActive(-1)
  } else if (event.key === 'Enter') {
    event.preventDefault()
    activateActive()
  }
}

function activateActive() {
  if (showQuickActions.value) {
    const action = actions.value[activeIndex.value]
    if (action) runAction(action)
    return
  }
  const item = resultRows.value[activeIndex.value]
  if (item) openItem(item)
}

function runAction(action: PaletteAction) {
  close()
  action.run()
}

function openItem(item: SearchItem) {
  const target = resolveItemTarget(item)
  if (!target) {
    unsupportedVisible.value = true
    return
  }
  close()
  void router.push(target)
}

function rowClass(active: boolean): string {
  return [
    'flex w-full items-center gap-3 rounded-control px-3 py-2 text-left outline-none transition-colors duration-150',
    active ? 'bg-panel-secondary text-fg' : 'text-fg hover:bg-panel-secondary/60',
  ]
    .filter(Boolean)
    .join(' ')
}
</script>

<template>
  <Teleport to="body">
    <div
      v-if="ui.commandPaletteOpen"
      class="fixed inset-0 z-[70] flex items-start justify-center overflow-y-auto bg-black/50 p-2 pt-[8vh] sm:p-4 sm:pt-[12vh]"
      role="dialog"
      aria-modal="true"
      :aria-label="t('commandPalette.placeholder')"
      data-testid="command-palette"
      @click="close"
    >
      <div
        class="flex max-h-[80dvh] w-full max-w-2xl flex-col overflow-hidden rounded-card border border-line bg-panel shadow-e3"
        data-testid="command-palette-panel"
        @click.stop
      >
        <div class="flex items-center gap-2 border-b border-line px-4 py-3">
          <Icon name="search" :size="16" class="shrink-0 text-fg-placeholder" />
          <input
            ref="inputRef"
            v-model="query"
            type="text"
            maxlength="200"
            :placeholder="t('commandPalette.placeholder')"
            class="w-full bg-transparent text-14 text-fg outline-none placeholder:text-fg-placeholder"
            data-testid="command-palette-input"
            @keydown="onInputKeydown"
          />
        </div>

        <div class="min-h-0 flex-1 overflow-y-auto p-2" data-testid="command-palette-results">
          <!-- 空输入：快速动作 -->
          <template v-if="showQuickActions">
            <p class="px-3 pb-1 pt-1 text-12 font-medium text-fg-placeholder">
              {{ t('commandPalette.actionsTitle') }}
            </p>
            <button
              v-for="(action, index) in actions"
              :key="`action-${action.id}`"
              type="button"
              role="option"
              :aria-selected="index === activeIndex"
              :class="rowClass(index === activeIndex)"
              :data-testid="`palette-action-${action.id}`"
              @click="runAction(action)"
              @mousemove="activeIndex = index"
            >
              <Icon :name="action.icon" :size="16" class="shrink-0 text-fg-secondary" />
              <span class="min-w-0 flex-1 truncate text-13">{{ action.label() }}</span>
            </button>
          </template>

          <!-- 关键词搜索：加载中 -->
          <p
            v-else-if="searching"
            class="flex items-center gap-2 px-3 py-2 text-13 text-fg-secondary"
            data-testid="palette-loading"
          >
            <Spinner :size="14" />
            {{ t('commandPalette.loading') }}
          </p>

          <!-- 关键词搜索：失败 + 重试 -->
          <div v-else-if="error" class="flex flex-col gap-2 px-3 py-2" data-testid="palette-error">
            <p class="text-13 text-danger">{{ t('commandPalette.failed') }}</p>
            <Button
              size="sm"
              variant="secondary"
              class="self-start"
              data-testid="palette-retry"
              @click="retry"
            >
              {{ t('common.retry') }}
            </Button>
          </div>

          <!-- 关键词搜索：按类型分组的结果 -->
          <template v-else-if="groups.length">
            <section v-for="group in groups" :key="group.type" class="mb-1 last:mb-0">
              <p class="px-3 pb-1 pt-2 text-12 font-medium text-fg-placeholder">
                {{ group.label }}
              </p>
              <button
                v-for="item in group.items"
                :key="`${item.type}-${item.id}`"
                type="button"
                role="option"
                :aria-selected="resultRows[activeIndex] === item"
                :class="rowClass(resultRows[activeIndex] === item)"
                :data-testid="`palette-item-${item.type}-${item.id}`"
                @click="openItem(item)"
                @mousemove="activeIndex = resultRows.indexOf(item)"
              >
                <Icon :name="itemIcon(item.type)" :size="16" class="shrink-0 text-fg-secondary" />
                <span class="min-w-0 flex-1">
                  <span class="block truncate text-13 text-fg" data-testid="palette-item-title">
                    <template
                      v-for="(part, partIndex) in highlightParts(item.title, query)"
                      :key="partIndex"
                    >
                      <mark v-if="part.hit" class="bg-transparent font-medium text-primary">{{
                        part.text
                      }}</mark>
                      <template v-else>{{ part.text }}</template>
                    </template>
                  </span>
                  <span
                    v-if="item.snippet"
                    class="mt-0.5 block truncate text-12 text-fg-secondary"
                    data-testid="palette-item-snippet"
                  >
                    <template
                      v-for="(part, partIndex) in highlightParts(item.snippet, query)"
                      :key="partIndex"
                    >
                      <mark v-if="part.hit" class="bg-transparent font-medium text-primary">{{
                        part.text
                      }}</mark>
                      <template v-else>{{ part.text }}</template>
                    </template>
                  </span>
                </span>
                <span v-if="timeText(item)" class="shrink-0 text-12 text-fg-placeholder">
                  {{ timeText(item) }}
                </span>
              </button>
            </section>
          </template>

          <!-- 关键词搜索：空结果 -->
          <p v-else class="px-3 py-2 text-13 text-fg-secondary" data-testid="palette-empty">
            {{ t('commandPalette.empty') }}
          </p>
        </div>

        <p
          v-if="unsupportedVisible"
          class="border-t border-line px-4 py-2 text-12 text-fg-secondary"
          data-testid="palette-unsupported"
        >
          {{ t('commandPalette.unsupportedOpen') }}
        </p>
      </div>
    </div>
  </Teleport>
</template>
