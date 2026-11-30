<script setup lang="ts">
/**
 * 自动化页（H1–H4）：列表卡片（开关、触发器人话摘要、动作标签、最近一次
 * 运行）、新建/编辑（含一句话起草）、删除、手动运行（202 排队 / 409 在途）、
 * webhook 触发令牌的一次性展示与轮换。运行结束时订阅 automation.completed
 * 就地更新卡片，并把事件交给展开区合并（不整页重拉）。所有错误提示用后端
 * 返回的中文说明。
 */
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton, Switch } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import { apiListAgents } from '@/api/agents'
import {
  apiCreateAutomation,
  apiDeleteAutomation,
  apiListAutomationRuns,
  apiListAutomations,
  apiRotateAutomationWebhookToken,
  apiRunAutomation,
  apiToggleAutomation,
  apiUpdateAutomation,
  type AutomationCompletedEvent,
  type AutomationItem,
  type AutomationRunRecord,
  type AutomationRunStatus,
} from '@/api/automations'
import { onSyncAutomationCompleted } from '@/stores/sync'
import { useConversationsStore } from '@/stores/conversations'
import AutomationFormDialog from '@/components/automations/AutomationFormDialog.vue'
import AutomationRunsPanel from '@/components/automations/AutomationRunsPanel.vue'
import {
  automationToForm,
  emptyAutomationForm,
  type AutomationFormState,
  type AutomationFormSubmit,
} from '@/components/automations/automationForm'
import { triggerText } from '@/components/automations/cronText'

const PAGE_SIZE = 20

const { t } = useI18n()

// ---- 主对话 ID：「发回到：主对话」的判定来源（侧栏加载过就有；没有就按普通会话显示） ----
const conversationsStore = useConversationsStore()
const mainConversationId = computed(() => conversationsStore.mainConversationId)

// ---- 智能体清单：表单下拉与卡片上的名称回显 ----
const agents = ref<{ id: string; name: string }[]>([])

async function loadAgents(): Promise<void> {
  try {
    const result = await apiListAgents({ page: 1, pageSize: 100 })
    agents.value = result.list.map((agent) => ({ id: agent.id, name: agent.name }))
  } catch {
    // 智能体清单失败不阻塞自动化列表；表单里下拉为空并提示后端校验兜底
    agents.value = []
  }
}

function agentName(agentId: string): string {
  return agents.value.find((agent) => agent.id === agentId)?.name ?? t('automations.unknownAgent')
}

// ---- 列表 ----
const items = ref<AutomationItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
/** 还有更多按「本次是否真的取到新条目」判定：翻页去重后 length < total 会恒真 */
const hasMore = ref(false)

/** 请求竞态守卫：刷新与加载更多并发时只认最新一次的结果 */
let loadSeq = 0

/**
 * 「最近一次运行」缓存：值是最新一条运行记录的（状态, 时间），null 是
 * 「后端确认还没有记录」的负缓存。卡片的时间与状态徽标都以这里为准（列表
 * 接口的 last_run_at 只在缓存未就绪时先顶一下），手动运行、完成事件与补查
 * 都写这里，两个来源不会各说各话。
 */
const lastRunCache = reactive<Record<string, { status: AutomationRunStatus | null; at: string | null } | null>>({})
/** 正在补查的条目：load 与 loadMore 并发时不重复发同一批请求 */
const lastRunInflight = new Set<string>()

/** 按发生时间取较新的一条；同时刻（同一条记录的新旧响应）保留已有的印象 */
function newerOf(
  prev: { status: AutomationRunStatus | null; at: string | null },
  next: { status: AutomationRunStatus | null; at: string | null },
): { status: AutomationRunStatus | null; at: string | null } {
  return new Date(next.at ?? 0).getTime() > new Date(prev.at ?? 0).getTime() ? next : prev
}

/**
 * 补查某条自动化的最新一条运行记录。merge：列表加载后补缓存（已缓存/在途
 * 跳过）；replace：完成事件后的重取，响应一定比事件新，直接采用——这样
 * 超时/已跳过等事件负载里没有的准确状态才能显示出来。
 */
async function fetchLatestRun(id: string, replace: boolean): Promise<void> {
  if (!replace && (id in lastRunCache || lastRunInflight.has(id))) return
  lastRunInflight.add(id)
  try {
    const result = await apiListAutomationRuns(id, { page: 1, pageSize: 1 })
    const latest = result.list[0]
    if (!latest) {
      // 负缓存：已有印象（事件/手动运行）时不覆盖成「从未运行」
      if (!(id in lastRunCache)) lastRunCache[id] = null
      return
    }
    const entry = { status: latest.status, at: latest.startedAt ?? latest.createdAt }
    const prev = lastRunCache[id]
    // merge 按时间取较新：事件前发出的旧响应不得倒灌（旧「成功」盖掉新「失败」）
    lastRunCache[id] = replace || !prev ? entry : newerOf(prev, entry)
  } catch {
    // 补查失败静默：卡片先按列表接口的时间显示，下次 load 再试
  } finally {
    lastRunInflight.delete(id)
  }
}

/** 列表（首屏/加载更多）后就地补查还没有缓存的条目，不做整页批量接口 */
function prefetchLastRuns(): void {
  for (const item of items.value) {
    if (!(item.id in lastRunCache)) void fetchLatestRun(item.id, false)
  }
}

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListAutomations({ page: 1, pageSize: PAGE_SIZE })
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
    hasMore.value = result.list.length < result.total
    prefetchLastRuns()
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
    const result = await apiListAutomations({ page: page.value + 1, pageSize: PAGE_SIZE })
    if (seq !== loadSeq) return
    const known = new Set(items.value.map((item) => item.id))
    const fresh = result.list.filter((item) => !known.has(item.id))
    items.value = [...items.value, ...fresh]
    total.value = result.total
    page.value = result.page
    hasMore.value = fresh.length > 0 && items.value.length < total.value
    prefetchLastRuns()
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    loadingMore.value = false
  }
}

function replaceItem(item: AutomationItem): void {
  const index = items.value.findIndex((entry) => entry.id === item.id)
  if (index !== -1) items.value.splice(index, 1, item)
}

// ---- 展开详情 ----
const expandedId = ref<string | null>(null)
/** 展开区实例经函数 ref 拿到（v-for 内的模板 ref 会变成数组，不能直接用） */
const runsPanel = shallowRef<{
  upsertRun(record: AutomationRunRecord): void
  applyCompleted(event: AutomationCompletedEvent): void
} | null>(null)

function setRunsPanel(el: unknown): void {
  runsPanel.value =
    (el as { upsertRun(record: AutomationRunRecord): void; applyCompleted(event: AutomationCompletedEvent): void } | null) ??
    null
}

function toggleExpand(id: string): void {
  expandedId.value = expandedId.value === id ? null : id
}

// ---- 开关 ----
// 只记录正在切换的条目：开关是受控的（没有乐观更新），失败时界面本来就
// 没动，无需回滚；其余开关保持可用，不整页变灰
const togglingIds = reactive(new Set<string>())

async function toggleEnabled(item: AutomationItem, enabled: boolean): Promise<void> {
  if (togglingIds.has(item.id)) return
  togglingIds.add(item.id)
  try {
    const updated = await apiToggleAutomation(item.id, enabled)
    replaceItem(updated)
    toast.success(t(enabled ? 'automations.enabledToast' : 'automations.disabledToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    togglingIds.delete(item.id)
  }
}

// ---- 新建 / 编辑 ----
const formOpen = ref(false)
const formBusy = ref(false)
const editingId = ref<string | null>(null)
const formInitial = ref<AutomationFormState>(emptyAutomationForm())

function openCreate(): void {
  editingId.value = null
  formInitial.value = emptyAutomationForm()
  formOpen.value = true
}

function openEdit(item: AutomationItem): void {
  editingId.value = item.id
  formInitial.value = automationToForm(item)
  formOpen.value = true
}

const formTitle = computed(() =>
  editingId.value ? t('automations.editTitle', { name: formInitial.value.name }) : t('automations.createTitle'),
)

/** 创建/改触发器可能带来一次性 webhook 令牌，展示交给令牌对话框 */
async function submitForm(input: AutomationFormSubmit): Promise<void> {
  formBusy.value = true
  try {
    if (editingId.value) {
      const result = await apiUpdateAutomation(editingId.value, input)
      replaceItem(result.automation)
      toast.success(t('automations.updatedToast'))
      if (result.webhookToken) showTokenDialog(result.webhookToken)
    } else {
      const result = await apiCreateAutomation(input)
      toast.success(t('automations.createdToast'))
      // 服务端有自己的排序（定时按下次运行时间），新建后整页重拉更可靠
      await load()
      if (result.webhookToken) showTokenDialog(result.webhookToken)
    }
    formOpen.value = false
  } catch (e) {
    // 表单仍开着：后端返回的中文说明就地可读，直接改即可
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    formBusy.value = false
  }
}

// ---- 删除（二次确认，说明连带删除运行记录） ----
const deleteTarget = ref<AutomationItem | null>(null)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteAutomation(target.id)
    const index = items.value.findIndex((item) => item.id === target.id)
    if (index !== -1) {
      items.value.splice(index, 1)
      total.value = Math.max(0, total.value - 1)
    }
    if (expandedId.value === target.id) expandedId.value = null
    deleteTarget.value = null
    toast.success(t('automations.deletedToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

// ---- 「结果回到对话」开关（展开区）：切换即 PATCH，只带这一个字段 ----
const deliverBusyIds = reactive(new Set<string>())

async function toggleDeliver(item: AutomationItem, value: boolean): Promise<void> {
  if (deliverBusyIds.has(item.id)) return
  deliverBusyIds.add(item.id)
  try {
    const result = await apiUpdateAutomation(item.id, { deliverToConversation: value })
    replaceItem(result.automation)
    toast.success(t(value ? 'automations.deliverOnToast' : 'automations.deliverOffToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deliverBusyIds.delete(item.id)
  }
}

// ---- 手动运行：202 排队 / 409 在途（说明用后端返回的中文） ----
const runBusyId = ref<string | null>(null)

async function runNow(item: AutomationItem): Promise<void> {
  if (runBusyId.value) return
  runBusyId.value = item.id
  try {
    const run = await apiRunAutomation(item.id)
    // 排队中的记录也计入「最近一次运行」，状态徽标随之出现
    lastRunCache[item.id] = { status: run.status, at: run.startedAt ?? run.createdAt }
    item.lastRunAt = run.startedAt ?? run.createdAt
    toast.success(t('automations.detail.runQueuedToast'))
    // 运行接口已带回完整记录：展开区就地插到顶部即可，不再整页重拉
    runsPanel.value?.upsertRun(run)
  } catch (e) {
    toast.error(apiErrorMessage(e, t('automations.detail.runFailedGeneric')))
  } finally {
    runBusyId.value = null
  }
}

// ---- 轮换令牌（二次确认：旧令牌立即失效，新令牌只显示一次） ----
const rotateTarget = ref<AutomationItem | null>(null)
const rotateBusy = ref(false)

async function confirmRotate(): Promise<void> {
  const target = rotateTarget.value
  if (!target || rotateBusy.value) return
  rotateBusy.value = true
  try {
    const token = await apiRotateAutomationWebhookToken(target.id)
    rotateTarget.value = null
    toast.success(t('automations.rotatedToast'))
    showTokenDialog(token)
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    rotateBusy.value = false
  }
}

// ---- 接入信息对话框：令牌只显示这一次 ----
const tokenDialogOpen = ref(false)
const tokenValue = ref('')
/** 触发地址与站点同源（令牌走请求头，不进路径） */
const hookUrl = `${window.location.origin}/api/v1/hooks/automations`
const hookHeader = computed(() => `X-Agentmate-Hook-Token: ${tokenValue.value}`)
const hookCurl = computed(
  () =>
    `curl -X POST ${hookUrl} -H "X-Agentmate-Hook-Token: ${tokenValue.value}" -H "Content-Type: application/json" -d '{"hello":"world"}'`,
)

function showTokenDialog(token: string): void {
  tokenValue.value = token
  tokenDialogOpen.value = true
}

/** 关闭即清空明文：令牌只在该展示的窗口里存在于内存 */
function setTokenDialogOpen(open: boolean): void {
  tokenDialogOpen.value = open
  if (!open) tokenValue.value = ''
}

async function copyText(text: string): Promise<void> {
  if (!navigator.clipboard?.writeText) return
  try {
    await navigator.clipboard.writeText(text)
    toast.success(t('automations.token.copiedToast'))
  } catch {
    // 复制失败不打断流程：内容仍在界面上可手动选择
  }
}

// ---- 卡片展示辅助 ----
/** 触发器行：定时摘要是北京时间口径、once 带只跑一次标注；冒号与括号都在文案键里 */
function triggerLine(item: AutomationItem): string {
  const summary = triggerText(item.trigger, t)
  const note =
    item.trigger.type === 'schedule'
      ? t('automations.beijingTimeNote')
      : item.trigger.type === 'once'
        ? t('automations.onceOnlyNote')
        : ''
  return t('automations.triggerLine', { summary, note })
}

/** 卡片的最近一次运行：缓存优先，缓存未就绪时先按列表接口的时间顶一下 */
function lastRunOf(item: AutomationItem): { status: AutomationRunStatus | null; at: string | null } | null {
  const cached = lastRunCache[item.id]
  if (cached !== undefined) return cached
  return item.lastRunAt ? { status: null, at: item.lastRunAt } : null
}

function lastRunText(item: AutomationItem): string {
  const entry = lastRunOf(item)
  return entry?.at
    ? `${t('automations.lastRunPrefix')} ${formatDateTime(entry.at)}`
    : t('automations.neverRun')
}

function lastRunStatusOf(item: AutomationItem): AutomationRunStatus | null {
  return lastRunOf(item)?.status ?? null
}

/** 一次性自动化跑完自动停用（enabled=false 且已有运行记录）：卡片给出明确状态而不是像坏了 */
function isFinishedOnce(item: AutomationItem): boolean {
  return item.trigger.type === 'once' && !item.enabled && lastRunOf(item) !== null
}

const RUN_STATUS_VARIANT: Record<AutomationRunStatus, 'neutral' | 'primary' | 'success' | 'warning' | 'danger'> = {
  queued: 'neutral',
  running: 'primary',
  success: 'success',
  failed: 'danger',
  timeout: 'warning',
  skipped: 'neutral',
}

// ---- 实时：automation.completed 更新卡片最近一次运行，并把事件交给展开区合并 ----
function onAutomationCompleted(event: AutomationCompletedEvent): void {
  const item = items.value.find((entry) => entry.id === event.automationId)
  if (!item) return
  // 事件负载只有 done/failed：先照事件显示（徽标立即变化），随后重取这条
  // 的最新记录换上准确状态（超时/已跳过）与开始时间
  const at = new Date().toISOString()
  lastRunCache[item.id] = { status: event.status === 'done' ? 'success' : 'failed', at }
  item.lastRunAt = at
  void fetchLatestRun(item.id, true)
  if (expandedId.value === event.automationId) runsPanel.value?.applyCompleted(event)
}

let unsubscribe: (() => void) | null = null

onMounted(() => {
  void load()
  void loadAgents()
  unsubscribe = onSyncAutomationCompleted(onAutomationCompleted)
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="automations-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('automations.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('automations.subtitle') }}</p>
      </div>
      <Button data-testid="automations-create" @click="openCreate">
        <Icon name="plus" :size="16" />
        {{ t('automations.create') }}
      </Button>
    </div>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="automations-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-20 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="automations-error">
      <Button variant="secondary" size="sm" data-testid="automations-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <Card v-else-if="items.length === 0" class="space-y-3 p-6 text-center" data-testid="automations-empty">
      <Icon name="zap" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('automations.emptyTitle') }}</p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('automations.emptyBody') }}</p>
      <Button data-testid="automations-empty-create" @click="openCreate">
        {{ t('automations.create') }}
      </Button>
    </Card>

    <template v-else>
      <ul class="space-y-2" data-testid="automations-list">
        <li v-for="item in items" :key="item.id" :data-testid="`automation-item-${item.id}`">
          <Card class="p-4">
            <div class="flex items-start gap-3">
              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-1.5">
                  <h3 class="min-w-0 truncate text-15 font-medium text-fg">{{ item.name }}</h3>
                  <Badge :variant="item.enabled ? 'success' : 'neutral'">
                    {{ t(item.enabled ? 'common.on' : 'common.off') }}
                  </Badge>
                  <!-- 一次性跑完自动停用：明确状态，避免让人以为它坏了 -->
                  <Badge
                    v-if="isFinishedOnce(item)"
                    variant="neutral"
                    :data-testid="`automation-once-finished-${item.id}`"
                  >
                    {{ t('automations.onceFinishedBadge') }}
                  </Badge>
                  <!-- 从对话里创建的自动化：带一个小标记 -->
                  <Badge
                    v-if="item.conversationId"
                    variant="neutral"
                    :data-testid="`automation-from-conversation-${item.id}`"
                  >
                    {{ t('automations.fromConversationBadge') }}
                  </Badge>
                  <Badge
                    v-for="(action, index) in item.actions"
                    :key="index"
                    variant="primary"
                    :data-testid="`automation-action-badge-${item.id}-${index}`"
                  >
                    {{ t(`automations.action.${action.type}`) }}
                  </Badge>
                </div>
                <p v-if="item.description" class="mt-1 line-clamp-2 text-13 text-fg-secondary">
                  {{ item.description }}
                </p>
                <div class="mt-1.5 flex flex-wrap gap-x-4 gap-y-0.5 text-12 text-fg-placeholder">
                  <span :data-testid="`automation-trigger-${item.id}`">
                    {{ triggerLine(item) }}
                  </span>
                  <span v-if="item.trigger.type === 'webhook'" :data-testid="`automation-token-state-${item.id}`">
                    {{ t(item.webhookTokenSet ? 'automations.webhookTokenSetBadge' : 'automations.webhookTokenMissingBadge') }}
                  </span>
                  <span v-if="item.trigger.type === 'schedule' && item.nextRunAt" :data-testid="`automation-next-run-${item.id}`">
                    {{ t('automations.nextRunPrefix') }} {{ formatDateTime(item.nextRunAt) }}{{ t('automations.localTimeNote') }}
                  </span>
                  <span>{{ t('automations.agentPrefix') }} {{ agentName(item.agentId) }}</span>
                </div>
                <div class="mt-1 flex flex-wrap items-center gap-2 text-12 text-fg-placeholder">
                  <span :data-testid="`automation-last-run-${item.id}`">
                    {{ lastRunText(item) }}
                  </span>
                  <Badge
                    v-if="lastRunStatusOf(item)"
                    :variant="RUN_STATUS_VARIANT[lastRunStatusOf(item)!]"
                    :data-testid="`automation-last-run-status-${item.id}`"
                  >
                    {{ t(`automations.status.${lastRunStatusOf(item)}`) }}
                  </Badge>
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                <!-- 启用开关：可访问名是稳定的「启用「名称」」，开关状态交给选中态表达 -->
                <Switch
                  :model-value="item.enabled"
                  :disabled="togglingIds.has(item.id)"
                  :aria-label="t('automations.switchLabel', { name: item.name })"
                  :data-testid="`automation-toggle-${item.id}`"
                  @update:checked="(checked) => toggleEnabled(item, checked)"
                />
                <Button
                  variant="ghost"
                  size="sm"
                  :aria-label="expandedId === item.id ? t('automations.collapse') : t('automations.expand')"
                  :data-testid="`automation-expand-${item.id}`"
                  @click="toggleExpand(item.id)"
                >
                  <Icon name="chevronDown" :size="15" :class="expandedId === item.id ? 'rotate-180' : ''" />
                </Button>
              </div>
            </div>

            <!-- 详情展开区：配置摘要、操作与运行记录 -->
            <AutomationRunsPanel
              v-if="expandedId === item.id"
              :ref="setRunsPanel"
              :automation="item"
              :agent-name="agentName(item.agentId)"
              :run-busy="runBusyId === item.id"
              :conversation-is-main="item.conversationId === mainConversationId"
              :deliver-busy="deliverBusyIds.has(item.id)"
              @edit="openEdit(item)"
              @delete="deleteTarget = item"
              @run="runNow(item)"
              @rotate="rotateTarget = item"
              @toggle-deliver="(value) => toggleDeliver(item, value)"
            />
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('automations.total', { count: total }) }}</span>
        <Button
          v-if="hasMore"
          variant="secondary"
          size="sm"
          :loading="loadingMore"
          data-testid="automations-load-more"
          @click="loadMore"
        >
          {{ loadingMore ? t('common.loading') : t('automations.loadMore') }}
        </Button>
      </div>
    </template>

    <!-- 新建 / 编辑表单（新建带一句话起草） -->
    <AutomationFormDialog
      :open="formOpen"
      :initial="formInitial"
      :title="formTitle"
      :submit-label="editingId ? t('common.save') : t('automations.create')"
      :busy="formBusy"
      :agents="agents"
      :allow-draft="!editingId"
      @update:open="formOpen = $event"
      @submit="submitForm"
    />

    <!-- 删除：二次确认（连带删除运行记录） -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('automations.deleteTitle')"
      :description="deleteTarget ? t('automations.deleteBody', { name: deleteTarget.name }) : ''"
      @update:open="(v) => !v && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="automations-delete-confirm">
        <Button variant="secondary" :disabled="deleteBusy" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="automations-delete-confirm-button" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </div>
    </Dialog>

    <!-- 轮换令牌：二次确认（旧令牌立即失效） -->
    <Dialog
      :open="rotateTarget != null"
      :title="t('automations.rotateTitle')"
      :description="rotateTarget ? t('automations.rotateBody', { name: rotateTarget.name }) : ''"
      @update:open="(v) => !v && (rotateTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="automations-rotate-confirm">
        <Button variant="secondary" :disabled="rotateBusy" @click="rotateTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="rotateBusy" data-testid="automations-rotate-confirm-button" @click="confirmRotate">
          {{ t('automations.detail.rotate') }}
        </Button>
      </div>
    </Dialog>

    <!-- 接入信息：令牌只显示这一次，带复制与醒目提示；关闭即清空明文 -->
    <Dialog
      :open="tokenDialogOpen"
      :title="t('automations.token.title')"
      :description="t('automations.token.description')"
      @update:open="setTokenDialogOpen"
    >
      <div class="space-y-3" data-testid="automation-token-dialog">
        <Alert variant="warning" :title="t('automations.token.warning')" data-testid="automation-token-warning" />
        <div class="space-y-1">
          <p class="text-13 font-medium text-fg">{{ t('automations.token.urlLabel') }}</p>
          <div class="flex items-center gap-2">
            <code class="min-w-0 flex-1 break-all rounded-control bg-panel-secondary px-2 py-1.5 text-12 text-fg" data-testid="automation-token-url">
              {{ hookUrl }}
            </code>
            <Button variant="ghost" size="sm" :aria-label="t('automations.token.copy')" data-testid="automation-token-url-copy" @click="copyText(hookUrl)">
              <Icon name="copy" :size="14" />
            </Button>
          </div>
        </div>
        <div class="space-y-1">
          <p class="text-13 font-medium text-fg">{{ t('automations.token.tokenLabel') }}</p>
          <div class="flex items-center gap-2">
            <code class="min-w-0 flex-1 break-all rounded-control bg-panel-secondary px-2 py-1.5 text-12 text-fg" data-testid="automation-token-value">
              {{ tokenValue }}
            </code>
            <Button variant="ghost" size="sm" :aria-label="t('automations.token.copy')" data-testid="automation-token-copy" @click="copyText(tokenValue)">
              <Icon name="copy" :size="14" />
            </Button>
          </div>
        </div>
        <div class="space-y-1">
          <p class="text-13 font-medium text-fg">{{ t('automations.token.headerLabel') }}</p>
          <code class="block break-all rounded-control bg-panel-secondary px-2 py-1.5 text-12 text-fg" data-testid="automation-token-header">
            {{ hookHeader }}
          </code>
        </div>
        <div class="space-y-1">
          <p class="text-13 font-medium text-fg">{{ t('automations.token.curlLabel') }}</p>
          <pre class="overflow-x-auto rounded-control bg-panel-secondary px-2 py-1.5 text-12 leading-5 text-fg" data-testid="automation-token-curl"><code>{{ hookCurl }}</code></pre>
        </div>
      </div>
      <template #footer>
        <Button data-testid="automation-token-done" @click="setTokenDialogOpen(false)">
          {{ t('automations.token.done') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
