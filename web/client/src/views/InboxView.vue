<script lang="ts">
/**
 * 收件箱页（M4）：提醒、待确认操作与自动化结果的统一处理入口。
 * 纯展示映射（分类图标/颜色、处理结论徽标、自动化运行状态徽标）从这里的
 * 普通脚本块导出，供测试直接断言（与 CommandPalette 同一做法）。
 */
import type { IconName } from '@/components/icons/Icon'
import type { InboxKind, InboxResolution } from '@/api/inbox'

/** 分类 → 图标；notice 不设页签但仍要展示（落在「全部」里） */
export const KIND_ICONS: Record<InboxKind, IconName> = {
  reminder: 'checkCircle',
  confirm: 'alertCircle',
  automation: 'zap',
  feed: 'message',
  notice: 'info',
}

/** 分类 → 图标配色（与页签/卡片上的图标一致，用于一眼区分类型） */
export const KIND_ICON_CLASSES: Record<InboxKind, string> = {
  reminder: 'text-primary',
  confirm: 'text-warning',
  automation: 'text-success',
  feed: 'text-fg-secondary',
  notice: 'text-fg-placeholder',
}

export type BadgeVariant = 'neutral' | 'primary' | 'success' | 'warning' | 'danger'

/** 处理结论 → 徽标样式；键即文案后缀（inbox.resolution.*） */
export const RESOLUTION_BADGES: Record<InboxResolution, BadgeVariant> = {
  done: 'success',
  dismissed: 'neutral',
  approved: 'success',
  rejected: 'danger',
  expired: 'neutral',
}

/**
 * 自动化运行状态 → 徽标样式；status 是服务端 data 里的开放字符串，未知的
 * 取值返回 null（不渲染徽标），文案复用 automations.status.* 家族。
 */
export function automationStatusBadge(
  status: unknown,
): { variant: BadgeVariant; labelKey: string } | null {
  if (typeof status !== 'string' || !status) return null
  switch (status) {
    case 'success':
      return { variant: 'success', labelKey: 'automations.status.success' }
    case 'failed':
    case 'timeout':
      return { variant: 'danger', labelKey: `automations.status.${status}` }
    default:
      return { variant: 'neutral', labelKey: `automations.status.${status}` }
  }
}
</script>

<script setup lang="ts">
/**
 * 收件箱页：顶部分类页签（带摘要计数）+ 状态筛选（待处理/已处理/已归档），
 * 列表未读加粗、提醒项带完成/推迟按钮、自动化项带运行状态徽标；顶部全局
 * 动作「全部已读」「归档已处理项」。点击条目按 data/kind 跳转（见
 * inboxItemTarget）。角标（summary）与 SSE 分发见 stores/inbox.ts。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiActOnInboxItem,
  apiArchiveAllInbox,
  apiArchiveInboxItem,
  apiListInbox,
  apiMarkAllInboxRead,
  apiMarkInboxRead,
  apiRestoreInboxItem,
  inboxItemTarget,
  inboxTabs,
  type InboxItem,
  type InboxState,
} from '@/api/inbox'
import { useInboxStore } from '@/stores/inbox'
import { onSyncNotificationReceived } from '@/stores/sync'

const PAGE_SIZE = 20
/** 「推迟 1 小时」固定档位（契约缺省 60 分钟） */
const SNOOZE_MINUTES = 60

const { t } = useI18n()
const router = useRouter()
const inboxStore = useInboxStore()

// ---- 页签与筛选 ----
const kindFilter = ref<InboxKind | 'all'>('all')
const stateFilter = ref<InboxState>('open')

const tabs = computed(() => inboxTabs(inboxStore.summary))
const stateOptions: InboxState[] = ['open', 'resolved', 'archived']

// ---- 列表状态 ----
const items = ref<InboxItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = computed(() => items.value.length < total.value)

/** 请求竞态守卫：切筛选/加载更多并发时只认最新一次的结果 */
let loadSeq = 0

/**
 * 本地移除（处理/归档后移出筛选）会让服务端的分页窗口前移：记下自上次成功
 * 取数以来移除的条数，「加载更多」时从被移除条数覆盖到的第一页起重取到当前
 * 页补回被顶进来的条目（与待办页同一套漂移口径）。
 */
let removedSinceFetch = 0

function matchesFilter(item: InboxItem): boolean {
  if (item.state !== stateFilter.value) return false
  if (kindFilter.value !== 'all' && item.kind !== kindFilter.value) return false
  return true
}

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListInbox({
      kind: kindFilter.value === 'all' ? undefined : kindFilter.value,
      state: stateFilter.value,
      page: 1,
      pageSize: PAGE_SIZE,
    })
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
    removedSinceFetch = 0
  } catch (e) {
    if (seq !== loadSeq) return
    listError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function loadMore(): Promise<void> {
  if (loadingMore.value) return
  const seq = loadSeq
  loadingMore.value = true
  try {
    const drift = removedSinceFetch
    const driftPages = Math.floor(drift / PAGE_SIZE)
    const firstPage = drift > 0 ? Math.max(1, page.value - driftPages) : page.value + 1
    const lastPage = drift > 0 ? page.value : page.value + 1
    const results = await Promise.all(
      Array.from({ length: lastPage - firstPage + 1 }, (_, i) =>
        apiListInbox({
          kind: kindFilter.value === 'all' ? undefined : kindFilter.value,
          state: stateFilter.value,
          page: firstPage + i,
          pageSize: PAGE_SIZE,
        }),
      ),
    )
    if (seq !== loadSeq) return
    const known = new Set(items.value.map((item) => item.id))
    const merged = [...items.value]
    for (const result of results) {
      for (const item of result.list) {
        if (known.has(item.id)) continue
        known.add(item.id)
        merged.push(item)
      }
    }
    items.value = merged
    const last = results[results.length - 1]!
    total.value = last.total
    page.value = last.page
    removedSinceFetch -= drift
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    loadingMore.value = false
  }
}

function setKindFilter(value: InboxKind | 'all'): void {
  if (kindFilter.value === value) return
  kindFilter.value = value
  page.value = 1
  void load()
}

function setStateFilter(value: InboxState): void {
  if (stateFilter.value === value) return
  stateFilter.value = value
  page.value = 1
  void load()
}

// ---- 摘要（角标数据源）：动作之后整份重拉校准，不做本地推算 ----
async function refreshSummary(): Promise<void> {
  try {
    await inboxStore.refresh()
  } catch {
    /* 尽力而为：角标维持现值，等下一次校准 */
  }
}

/** 更新后回写列表；不再匹配当前筛选（如「待处理」里被处理掉）时移除 */
function replaceItem(item: InboxItem): void {
  const index = items.value.findIndex((existing) => existing.id === item.id)
  if (index === -1) return
  if (!matchesFilter(item)) {
    items.value.splice(index, 1)
    total.value = Math.max(0, total.value - 1)
    removedSinceFetch += 1
    return
  }
  items.value.splice(index, 1, item)
}

// ---- 单条动作：完成 / 推迟 / 归档 / 移回 ----
const actingId = ref<string | null>(null)

async function act(item: InboxItem, action: 'complete' | 'snooze'): Promise<void> {
  if (actingId.value) return
  actingId.value = item.id
  try {
    const updated = await apiActOnInboxItem(item.id, {
      action,
      ...(action === 'snooze' ? { snoozeMinutes: SNOOZE_MINUTES } : {}),
    })
    replaceItem(updated)
    toast.success(t(action === 'complete' ? 'inbox.completedToast' : 'inbox.snoozedToast'))
    void refreshSummary()
  } catch (e) {
    // 业务码提示：已处理不能重复操作（409/13903）、无可执行动作（13904）、
    // 待确认未接线（13905）——后端中文说明经 toast 直接展示
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actingId.value = null
  }
}

async function archiveItem(item: InboxItem): Promise<void> {
  if (actingId.value) return
  actingId.value = item.id
  try {
    const updated = await apiArchiveInboxItem(item.id)
    replaceItem(updated)
    toast.success(t('inbox.archivedItemToast'))
    void refreshSummary()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actingId.value = null
  }
}

async function restoreItem(item: InboxItem): Promise<void> {
  if (actingId.value) return
  actingId.value = item.id
  try {
    const updated = await apiRestoreInboxItem(item.id)
    replaceItem(updated)
    toast.success(t('inbox.restoredToast'))
    void refreshSummary()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actingId.value = null
  }
}

// ---- 全局动作：全部已读 / 归档已处理项 ----
const markingAll = ref(false)

async function markAllRead(): Promise<void> {
  if (markingAll.value) return
  markingAll.value = true
  try {
    await apiMarkAllInboxRead()
    // 全部已读把未读清零；列表就地置已读，不整页重拉（排序不变）
    items.value = items.value.map((item) =>
      item.readAt == null ? { ...item, readAt: new Date().toISOString() } : item,
    )
    toast.success(t('inbox.allReadToast'))
    void refreshSummary()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    markingAll.value = false
  }
}

const archivingAll = ref(false)

async function archiveProcessed(): Promise<void> {
  if (archivingAll.value) return
  archivingAll.value = true
  try {
    // 不传筛选：未处理的提醒与待确认由后端保护，其余可归档的全部归档
    const count = await apiArchiveAllInbox({})
    toast.success(t('inbox.archivedToast', { n: count }))
    await load()
    void refreshSummary()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    archivingAll.value = false
  }
}

// ---- 点击条目：标记已读并按目标跳转 ----
const openingId = ref<string | null>(null)

async function openItem(item: InboxItem): Promise<void> {
  if (openingId.value) return
  if (item.readAt == null) {
    openingId.value = item.id
    try {
      const updated = await apiMarkInboxRead(item.id)
      replaceItem(updated)
      void refreshSummary()
    } catch (e) {
      toast.error(apiErrorMessage(e, t('common.error')))
      return
    } finally {
      openingId.value = null
    }
  }
  const target = inboxItemTarget(item)
  if (target) void router.push(target)
}

// ---- SSE：新通知进收件箱。摘要必刷；列表只在「待处理」视图下重拉
// （新通知必然落在该视图），已处理/已归档视图不受影响 ----
let unsubscribe: (() => void) | null = null

function onReceived(): void {
  void refreshSummary()
  if (stateFilter.value === 'open') void load()
}

// ---- 空态文案：按状态筛选区分（静态键，避免引入动态家族） ----
const emptyTitle = computed(() => {
  if (stateFilter.value === 'resolved') return t('inbox.emptyResolvedTitle')
  if (stateFilter.value === 'archived') return t('inbox.emptyArchivedTitle')
  return t('inbox.emptyOpenTitle')
})
const emptyBody = computed(() => {
  if (stateFilter.value === 'resolved') return t('inbox.emptyResolvedBody')
  if (stateFilter.value === 'archived') return t('inbox.emptyArchivedBody')
  return t('inbox.emptyOpenBody')
})

onMounted(() => {
  void load()
  void refreshSummary()
  unsubscribe = onSyncNotificationReceived(onReceived)
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="inbox-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('inbox.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('inbox.subtitle') }}</p>
      </div>
      <div class="flex shrink-0 items-center gap-2">
        <Button
          variant="secondary"
          size="sm"
          :loading="markingAll"
          data-testid="inbox-mark-all"
          @click="markAllRead"
        >
          {{ t('inbox.markAllRead') }}
        </Button>
        <Button
          variant="ghost"
          size="sm"
          :loading="archivingAll"
          data-testid="inbox-archive-all"
          @click="archiveProcessed"
        >
          {{ t('inbox.archiveProcessed') }}
        </Button>
      </div>
    </div>

    <!-- 分类页签：计数来自 summary（未归档口径，含已处理） -->
    <div
      class="flex flex-wrap items-center gap-1 rounded-card border border-line bg-panel p-1"
      role="tablist"
      :aria-label="t('inbox.tablistLabel')"
      data-testid="inbox-tabs"
    >
      <button
        v-for="tab in tabs"
        :key="tab.kind"
        type="button"
        role="tab"
        class="flex h-8 items-center gap-1.5 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          kindFilter === tab.kind
            ? 'bg-primary-soft text-primary'
            : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
        "
        :aria-selected="kindFilter === tab.kind"
        :data-testid="`inbox-tab-${tab.kind}`"
        @click="setKindFilter(tab.kind)"
      >
        <Icon
          v-if="tab.kind !== 'all'"
          :name="KIND_ICONS[tab.kind]"
          :size="14"
          :class="KIND_ICON_CLASSES[tab.kind]"
        />
        {{ t(tab.kind === 'all' ? 'inbox.tabAll' : `inbox.kind.${tab.kind}`) }}
        <span
          class="min-w-4 rounded-full px-1 text-11 tabular-nums"
          :class="kindFilter === tab.kind ? 'bg-primary/15 text-primary' : 'bg-panel-secondary text-fg-secondary'"
          :data-testid="`inbox-tab-count-${tab.kind}`"
        >
          {{ tab.count }}
        </span>
      </button>
    </div>

    <!-- 状态筛选：待处理 / 已处理 / 已归档 -->
    <div
      class="flex items-center gap-1 rounded-card border border-line bg-panel p-1"
      role="group"
      :aria-label="t('inbox.filterLabel')"
    >
      <button
        v-for="option in stateOptions"
        :key="option"
        type="button"
        class="h-8 flex-1 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          stateFilter === option
            ? 'bg-primary-soft text-primary'
            : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
        "
        :aria-pressed="stateFilter === option"
        :data-testid="`inbox-state-${option}`"
        @click="setStateFilter(option)"
      >
        {{ t(`inbox.state.${option}`) }}
      </button>
    </div>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="inbox-loading">
      <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="inbox-error">
      <Button variant="secondary" size="sm" data-testid="inbox-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <template v-else-if="items.length > 0">
      <ul class="space-y-2" data-testid="inbox-list">
        <li v-for="item in items" :key="item.id" :data-testid="`inbox-item-${item.id}`">
          <Card
            role="button"
            tabindex="0"
            class="cursor-pointer transition-colors duration-150 [&>div]:hover:bg-panel-secondary"
            :data-testid="`inbox-card-${item.id}`"
            @click="openItem(item)"
            @keydown.enter="openItem(item)"
            @keydown.space.prevent="openItem(item)"
          >
            <div class="flex items-start gap-3 p-4">
              <!-- 未读圆点只做视觉标记；「未读」另给读屏一段可读文本 -->
              <span
                class="mt-1.5 inline-block size-2 shrink-0 rounded-full"
                :class="item.readAt == null ? 'bg-primary' : 'bg-transparent'"
                :aria-hidden="true"
                :data-testid="`inbox-unread-dot-${item.id}`"
              />
              <span v-if="item.readAt == null" class="sr-only">{{ t('inbox.unreadLabel') }}</span>

              <Icon
                :name="KIND_ICONS[item.kind]"
                :size="16"
                class="mt-0.5 shrink-0"
                :class="KIND_ICON_CLASSES[item.kind]"
              />

              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <p
                    class="min-w-0 truncate text-14"
                    :class="item.readAt == null ? 'font-semibold text-fg' : 'text-fg-secondary'"
                  >
                    {{ item.title }}
                  </p>
                  <Badge :variant="item.readAt == null ? 'primary' : 'neutral'">
                    {{ t(`inbox.kind.${item.kind}`) }}
                  </Badge>
                  <Badge
                    v-if="item.resolution"
                    :variant="RESOLUTION_BADGES[item.resolution]"
                    :data-testid="`inbox-resolution-${item.id}`"
                  >
                    {{ t(`inbox.resolution.${item.resolution}`) }}
                  </Badge>
                  <Badge
                    v-if="item.kind === 'automation' && automationStatusBadge(item.data?.status)"
                    :variant="automationStatusBadge(item.data?.status)!.variant"
                    :data-testid="`inbox-run-status-${item.id}`"
                  >
                    {{ t(automationStatusBadge(item.data?.status)!.labelKey) }}
                  </Badge>
                </div>
                <p
                  v-if="item.body"
                  class="mt-1 line-clamp-2 text-13 leading-5"
                  :class="item.readAt == null ? 'text-fg' : 'text-fg-secondary'"
                >
                  {{ item.body }}
                </p>
                <p class="mt-1.5 text-12 text-fg-placeholder">{{ formatDateTime(item.createdAt) }}</p>

                <!-- 提醒项（未处理）：完成 / 推迟 1 小时直接放在条目上；
                     待确认不放假按钮（对话通道未接线，后端 409/13905） -->
                <div
                  v-if="item.kind === 'reminder' && item.actions.length > 0"
                  class="mt-2 flex gap-2"
                >
                  <Button
                    variant="secondary"
                    size="sm"
                    :disabled="actingId === item.id"
                    :data-testid="`inbox-complete-${item.id}`"
                    @click.stop="act(item, 'complete')"
                  >
                    {{ t('inbox.complete') }}
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    :disabled="actingId === item.id"
                    :data-testid="`inbox-snooze-${item.id}`"
                    @click.stop="act(item, 'snooze')"
                  >
                    {{ t('inbox.snooze1h') }}
                  </Button>
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                <Button
                  v-if="item.state !== 'archived'"
                  variant="ghost"
                  size="sm"
                  :disabled="actingId === item.id"
                  :data-testid="`inbox-archive-${item.id}`"
                  @click.stop="archiveItem(item)"
                >
                  {{ t('inbox.archive') }}
                </Button>
                <Button
                  v-else
                  variant="ghost"
                  size="sm"
                  :disabled="actingId === item.id"
                  :data-testid="`inbox-restore-${item.id}`"
                  @click.stop="restoreItem(item)"
                >
                  {{ t('inbox.restore') }}
                </Button>
              </div>
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('inbox.total', { count: total }) }}</span>
        <Button
          v-if="hasMore"
          variant="secondary"
          size="sm"
          :loading="loadingMore"
          data-testid="inbox-load-more"
          @click="loadMore"
        >
          {{ loadingMore ? t('common.loading') : t('inbox.loadMore') }}
        </Button>
      </div>
    </template>

    <Card v-else class="space-y-3 p-6 text-center" data-testid="inbox-empty">
      <Icon name="checkCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ emptyTitle }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ emptyBody }}</p>
    </Card>
  </div>
</template>
