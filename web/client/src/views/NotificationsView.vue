<script setup lang="ts">
/**
 * 通知中心（N7 / T1）：列表、未读标记、点击已读并跳转目标、全部已读、
 * 单条删除、清空已读（后端契约只允许清已读，未读是待办信号，前端顺契给
 * 二次确认）。收到 SSE notification.received 时把通知插到列表顶部；角标
 * 的增减以 notifications store 为准（页面在后台也不丢）。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import BellIcon from '@/components/notifications/BellIcon.vue'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiClearNotifications,
  apiDeleteNotification,
  apiListNotifications,
  apiMarkAllNotificationsRead,
  apiMarkNotificationRead,
  notificationTarget,
  type NotificationItem,
} from '@/api/notifications'
import { useNotificationsStore } from '@/stores/notifications'
import { useInboxStore } from '@/stores/inbox'
import { onSyncNotificationReceived } from '@/stores/sync'

const PAGE_SIZE = 20

const { t } = useI18n()
const router = useRouter()
const store = useNotificationsStore()
// 铃铛角标已切到收件箱摘要（stores/inbox.ts）：本页的已读/删除改变未读口径，
// 动作成功后按服务端重拉一次，两个入口的角标保持一致
const inbox = useInboxStore()

// ---- 列表状态 ----
const items = ref<NotificationItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = computed(() => items.value.length < total.value)
/** 有内容可清（只清已读，与后端口径一致）才给「清空已读」入口 */
const hasRead = computed(() => items.value.some((item) => item.readAt != null))

let loadSeq = 0

/** 本次 load 在途期间经 SSE 插到列表顶部的通知 ID：快照里没有它们，应用时要补回 */
let liveIds = new Set<string>()

/**
 * 本地删除一条会让服务端分页窗口前移：记下自上次成功取数以来删除的条数，
 * 「加载更多」时从 page − floor(删除数 / 每页条数) 起重取到当前页，靠已知 ID
 * 去重补回被顶进来的条目。位移超过一页时只重取一页补不回来，所以记条数
 * 而不是布尔标志；请求失败不清账，下一次仍按漂移口径重取。
 */
let removedSinceFetch = 0

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  liveIds = new Set()
  // 标记校准在途：响应期间经 SSE 累加的未读由 store 记账，不被旧口径覆盖
  const calibrationSeq = store.beginCalibrate()
  try {
    const result = await apiListNotifications({ page: 1, pageSize: PAGE_SIZE })
    if (seq !== loadSeq) {
      // 响应被竞态丢弃：在途标记也要解除，否则增量账目永远不清
      store.cancelCalibrate()
      return
    }
    // 快照是请求发出时刻的旧口径：在途经 SSE 插到顶部的通知不在快照里，
    // 按原顺序补回，避免刚收到的通知被整页替换抹掉
    const previous = items.value
    const snapshotIds = new Set(result.list.map((item) => item.id))
    const liveMissing = previous.filter(
      (item) => liveIds.has(item.id) && !snapshotIds.has(item.id),
    )
    items.value = [...liveMissing, ...result.list]
    total.value = result.total + liveMissing.length
    page.value = result.page
    removedSinceFetch = 0
    // 列表响应顺带校准角标（打开页面时以服务端为准，保留在途 SSE 增量）
    store.applyServerCount(result.unreadCount, calibrationSeq)
    store.loaded = true
  } catch (e) {
    store.cancelCalibrate()
    if (seq !== loadSeq) return
    listError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

async function loadMore(): Promise<void> {
  if (loadingMore.value) return
  // 与 load() 共用竞态守卫：清空已读等重拉之后晚到的「加载更多」响应必须
  // 丢弃，否则刚清掉的通知会被旧响应追加回来
  const seq = loadSeq
  loadingMore.value = true
  try {
    // 漂移补偿：有删除时从被删除条数覆盖到的第一页起重取到当前页，一次补回
    // 全部被顶进来的通知（位移超过一页时只重取一页补不回来）；无删除时照常
    // 取下一页
    const drift = removedSinceFetch
    const driftPages = Math.floor(drift / PAGE_SIZE)
    const firstPage = drift > 0 ? Math.max(1, page.value - driftPages) : page.value + 1
    const lastPage = drift > 0 ? page.value : page.value + 1
    const results = await Promise.all(
      Array.from({ length: lastPage - firstPage + 1 }, (_, i) =>
        apiListNotifications({ page: firstPage + i, pageSize: PAGE_SIZE }),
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
    // 成功才清账：发起后在途的新删除仍留在账上，下一次继续按漂移口径重取
    removedSinceFetch -= drift
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    // 不看 seq：晚到的响应也要释放标志，否则按钮永远转圈
    loadingMore.value = false
  }
}

// ---- SSE：新通知插到列表顶部；角标已由 sync 分发更新到 store ----
let unsubscribe: (() => void) | null = null

function onReceived(item: NotificationItem): void {
  if (items.value.some((existing) => existing.id === item.id)) return
  items.value.unshift(item)
  total.value += 1
  // 记下是在途 load 期间插进来的：响应快照里没有这条，应用时要补回
  liveIds.add(item.id)
}

// ---- 点击一条：标记已读（幂等）并跳到目标 ----
const openingId = ref<string | null>(null)

async function openItem(item: NotificationItem): Promise<void> {
  if (openingId.value) return
  const wasUnread = item.readAt == null
  if (wasUnread) {
    openingId.value = item.id
    try {
      const updated = await apiMarkNotificationRead(item.id)
      replaceItem(updated)
      store.onMarkedRead(true)
      void inbox.refresh().catch(() => { /* 角标维持现值，等下次校准 */ })
    } catch (e) {
      toast.error(apiErrorMessage(e, t('common.error')))
      return
    } finally {
      openingId.value = null
    }
  }
  const target = notificationTarget(item)
  if (target) void router.push(target)
}

function replaceItem(item: NotificationItem): void {
  const index = items.value.findIndex((existing) => existing.id === item.id)
  if (index !== -1) items.value.splice(index, 1, item)
}

// ---- 全部已读 / 删除 / 清空已读 ----
const markingAll = ref(false)

async function markAllRead(): Promise<void> {
  if (markingAll.value) return
  markingAll.value = true
  try {
    await apiMarkAllNotificationsRead()
    items.value = items.value.map((item) =>
      item.readAt == null ? { ...item, readAt: new Date().toISOString() } : item,
    )
    store.onAllRead()
    void inbox.refresh().catch(() => { /* 角标维持现值，等下次校准 */ })
    toast.success(t('notifications.allReadToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    markingAll.value = false
  }
}

const deleteBusyId = ref<string | null>(null)

async function removeItem(item: NotificationItem): Promise<void> {
  if (deleteBusyId.value) return
  deleteBusyId.value = item.id
  try {
    await apiDeleteNotification(item.id)
    const index = items.value.findIndex((existing) => existing.id === item.id)
    if (index !== -1) {
      items.value.splice(index, 1)
      total.value = Math.max(0, total.value - 1)
      removedSinceFetch += 1
    }
    store.onDeleted(item)
    void inbox.refresh().catch(() => { /* 角标维持现值，等下次校准 */ })
    toast.success(t('notifications.deletedToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusyId.value = null
  }
}

const clearOpen = ref(false)
const clearBusy = ref(false)

async function clearRead(): Promise<void> {
  if (clearBusy.value) return
  clearBusy.value = true
  try {
    await apiClearNotifications()
    clearOpen.value = false
    toast.success(t('notifications.clearedToast'))
    await load()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    clearBusy.value = false
  }
}

// ---- 展示辅助 ----
/** 通知类型徽标：未知类型按通用样式（契约约定 type 是开放字符串） */
function typeLabel(item: NotificationItem): string {
  const known = ['reminder_due', 'budget_alert', 'automation_finished', 'subagent_report', 'system']
  return t(`notifications.type.${known.includes(item.type) ? item.type : 'generic'}`)
}

/** 提醒已错过：到期提醒补发时 data.missed=true（补发超过 10 分钟的提醒） */
function isMissed(item: NotificationItem): boolean {
  return item.type === 'reminder_due' && item.data?.missed === true
}

onMounted(() => {
  void load()
  void store.ensureLoaded()
  unsubscribe = onSyncNotificationReceived(onReceived)
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="notifications-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('notifications.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('notifications.subtitle') }}</p>
      </div>
      <div class="flex shrink-0 items-center gap-2">
        <Button
          variant="secondary"
          size="sm"
          :loading="markingAll"
          :disabled="store.unreadCount === 0 && items.length === 0"
          data-testid="notifications-mark-all"
          @click="markAllRead"
        >
          {{ t('notifications.markAll') }}
        </Button>
        <Button
          v-if="hasRead"
          variant="ghost"
          size="sm"
          data-testid="notifications-clear-open"
          @click="clearOpen = true"
        >
          {{ t('notifications.clearRead') }}
        </Button>
      </div>
    </div>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="notifications-loading">
      <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="notifications-error">
      <Button variant="secondary" size="sm" data-testid="notifications-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <template v-else-if="items.length > 0">
      <ul class="space-y-2" data-testid="notifications-list">
        <li
          v-for="item in items"
          :key="item.id"
          :data-testid="`notification-item-${item.id}`"
        >
          <Card
            role="button"
            tabindex="0"
            class="cursor-pointer transition-colors duration-150 [&>div]:hover:bg-panel-secondary"
            :data-testid="`notification-card-${item.id}`"
            @click="openItem(item)"
            @keydown.enter="openItem(item)"
            @keydown.space.prevent="openItem(item)"
          >
            <div class="flex items-start gap-3 p-4">
              <!-- 未读圆点只做视觉标记（aria-hidden）；「未读」状态另给读屏
                   一段可读文本，进卡片按钮的可访问名称 -->
              <span
                class="mt-1.5 inline-block size-2 shrink-0 rounded-full"
                :class="item.readAt == null ? 'bg-primary' : 'bg-transparent'"
                :aria-hidden="true"
                :data-testid="`notification-unread-dot-${item.id}`"
              />
              <span v-if="item.readAt == null" class="sr-only">
                {{ t('notifications.unreadLabel') }}
              </span>
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <p
                    class="min-w-0 truncate text-14 font-medium"
                    :class="item.readAt == null ? 'text-fg' : 'text-fg-secondary'"
                  >
                    {{ item.title }}
                  </p>
                  <Badge :variant="item.readAt == null ? 'primary' : 'neutral'">
                    {{ typeLabel(item) }}
                  </Badge>
                  <Badge v-if="isMissed(item)" variant="warning" :data-testid="`notification-missed-${item.id}`">
                    {{ t('notifications.missedBadge') }}
                  </Badge>
                </div>
                <p v-if="item.body" class="mt-1 line-clamp-3 text-13 leading-5 text-fg-secondary">
                  {{ item.body }}
                </p>
                <p class="mt-1.5 text-12 text-fg-placeholder">{{ formatDateTime(item.createdAt) }}</p>
              </div>
              <!-- 删除按钮的 Enter/Space 只删除：不冒泡到卡片（否则「打开/已读」
                   和「删除」会同时触发）；prevent 防止原生激活再补一次点击 -->
              <button
                type="button"
                class="inline-flex size-8 shrink-0 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
                :aria-label="t('common.delete')"
                :data-testid="`notification-delete-${item.id}`"
                @click.stop="removeItem(item)"
                @keydown.enter.stop.prevent="removeItem(item)"
                @keydown.space.stop
              >
                <Icon name="trash" :size="14" />
              </button>
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('notifications.total', { count: total }) }}</span>
        <Button
          v-if="hasMore"
          variant="secondary"
          size="sm"
          :loading="loadingMore"
          data-testid="notifications-load-more"
          @click="loadMore"
        >
          {{ loadingMore ? t('common.loading') : t('notifications.loadMore') }}
        </Button>
      </div>
    </template>

    <Card v-else class="space-y-3 p-6 text-center" data-testid="notifications-empty">
      <BellIcon :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('notifications.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
        {{ t('notifications.emptyBody') }}
      </p>
      <Button data-testid="notifications-empty-todos" @click="void router.push('/todos')">
        {{ t('notifications.emptyAction') }}
      </Button>
    </Card>

    <!-- 清空已读：二次确认（后端契约只清已读） -->
    <Dialog
      :open="clearOpen"
      :title="t('notifications.clearTitle')"
      :description="t('notifications.clearBody')"
      @update:open="(v) => !v && (clearOpen = false)"
    >
      <div class="flex justify-end gap-2" data-testid="notifications-clear-confirm">
        <Button variant="secondary" :disabled="clearBusy" @click="clearOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="clearBusy" data-testid="notifications-clear-confirm-button" @click="clearRead">
          {{ t('notifications.clearRead') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
