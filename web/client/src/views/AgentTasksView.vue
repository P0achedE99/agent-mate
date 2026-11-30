<script setup lang="ts">
/**
 * 自主任务列表页（T3）：状态页签（进行中 = 排队 + 运行中 / 已暂停 /
 * 已完成 / 已结束）、新建（下达目标）、卡片（目标、智能体、状态、已用
 * 时长、步骤进度、费用）。进行中的任务每 5 秒静默刷新，全部离开
 * 「排队 / 运行中」或页面隐藏即停；agent_task.progress 同步事件到达时
 * 刷新对应任务（后端发出该事件后自动生效，未发出时轮询兜底）。
 */
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { apiListAgents, type Agent } from '@/api/agents'
import {
  apiCreateAgentTask,
  apiDeleteAgentTask,
  apiListAgentTaskSteps,
  apiListAgentTasks,
  apiListAgentTasksByStatuses,
  type AgentTaskItem,
} from '@/api/agentTasks'
import { onSyncAgentTaskProgress, type AgentTaskProgressEvent } from '@/stores/sync'
import AgentTaskCreateDialog from '@/components/agentTasks/AgentTaskCreateDialog.vue'
import {
  AGENT_TASK_TABS,
  dispatchableAgents,
  elapsedTextOf,
  formatCostCents,
  hasActiveTask,
  isAwaitingConfirm,
  isPauseRequested,
  isTaskActive,
  isTaskTerminal,
  shouldPoll,
  statusesOfTab,
  stepProgressOf,
  statusBadgeVariant,
  statusText,
  type AgentTaskTab,
} from '@/components/agentTasks/agentTaskDisplay'

const POLL_INTERVAL_MS = 5000
const PAGE_SIZE = 20
/** 步骤列表单页上限（契约 100；卡片只取进度摘要） */
const STEPS_PAGE_SIZE = 100

const { t } = useI18n()
const router = useRouter()

// ---- 智能体清单：卡片名称回显与新建下拉（后者只列允许派发的自建智能体） ----
const agents = ref<Agent[]>([])

async function loadAgents(): Promise<void> {
  try {
    const result = await apiListAgents({ page: 1, pageSize: 100 })
    agents.value = result.list
  } catch {
    // 智能体清单失败不阻塞任务列表；新建下拉为空并在表单里提示
    agents.value = []
  }
}

const dispatchableList = computed(() => dispatchableAgents(agents.value))

function agentName(agentId: string): string {
  return agents.value.find((agent) => agent.id === agentId)?.name ?? t('agentTasks.card.unknownAgent')
}

// ---- 列表 ----
const activeTab = ref<AgentTaskTab>('active')
const items = ref<AgentTaskItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = ref(false)

/** 请求竞态守卫：轮询、切页签与加载更多并发时只认最新一次的结果 */
let loadSeq = 0

const tabStatuses = computed(() => [...statusesOfTab(activeTab.value)])

/** 单状态页签走单查询；「进行中」并发展开成 queued / running 各一页再合并 */
function fetchTabPage(pageNo: number): Promise<{ list: AgentTaskItem[]; total: number; page: number }> {
  const statuses = tabStatuses.value
  if (statuses.length === 1) {
    return apiListAgentTasks({ status: statuses[0], page: pageNo, pageSize: PAGE_SIZE })
  }
  return apiListAgentTasksByStatuses(statuses, { page: pageNo, pageSize: PAGE_SIZE })
}

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await fetchTabPage(1)
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
    hasMore.value = result.list.length < result.total
    prefetchSteps()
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
    const result = await fetchTabPage(page.value + 1)
    if (seq !== loadSeq) return
    const known = new Set(items.value.map((item) => item.id))
    const fresh = result.list.filter((item) => !known.has(item.id))
    items.value = [...items.value, ...fresh]
    total.value = result.total
    page.value = result.page
    hasMore.value = fresh.length > 0 && items.value.length < total.value
    prefetchSteps()
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    loadingMore.value = false
  }
}

/** 轮询用的静默刷新：不进骨架屏，失败也不打扰（下个周期再试） */
async function silentRefresh(): Promise<void> {
  const seq = ++loadSeq
  try {
    const result = await fetchTabPage(1)
    if (seq !== loadSeq) return
    items.value = result.list
    total.value = result.total
    page.value = result.page
    hasMore.value = result.list.length < result.total
    nowTick.value = Date.now()
    // 进行中任务的步骤在变：这一轮强制重取它们的进度，其余条目仍走缓存
    prefetchSteps(true)
  } catch {
    // 静默刷新失败不打扰用户：轮询还在继续，下个周期会再试
  }
}

function setTab(tab: AgentTaskTab): void {
  if (activeTab.value === tab) return
  activeTab.value = tab
  void load()
}

// ---- 卡片步骤进度：列表接口不带步骤，逐条补查（仅当前页签的卡片） ----
/** null 表示后端确认还没有步骤 → 显示「准备中」 */
const stepProgress = reactive<Record<string, { done: number; total: number } | null>>({})
const stepInflight = new Set<string>()

async function fetchStepsOf(task: AgentTaskItem, replace: boolean): Promise<void> {
  if (!replace && (task.id in stepProgress || stepInflight.has(task.id))) return
  stepInflight.add(task.id)
  try {
    const result = await apiListAgentTaskSteps(task.id, { page: 1, pageSize: STEPS_PAGE_SIZE })
    stepProgress[task.id] = stepProgressOf(result.list)
  } catch {
    // 补查失败静默：卡片先不显示步骤进度，下次刷新再试
  } finally {
    stepInflight.delete(task.id)
  }
}

function prefetchSteps(refreshActiveOnly = false): void {
  for (const item of items.value) {
    if (!refreshActiveOnly || isTaskActiveOf(item)) void fetchStepsOf(item, refreshActiveOnly)
  }
}

function isTaskActiveOf(task: AgentTaskItem): boolean {
  return isTaskActive(task.status)
}

function stepsTextOf(task: AgentTaskItem): string {
  const progress = stepProgress[task.id]
  if (!progress) return t('agentTasks.card.preparing')
  return t('agentTasks.card.stepProgress', { done: progress.done, total: progress.total })
}

// ---- 轮询：有进行中的任务且页面可见才轮询，全部到终态或隐藏即停 ----
const nowTick = ref(Date.now())
const pageVisible = ref(document.visibilityState === 'visible')
let pollTimer: ReturnType<typeof setInterval> | null = null

const hasActive = computed(() => hasActiveTask(items.value))

function stopPolling(): void {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

function startPolling(): void {
  if (pollTimer) return
  pollTimer = setInterval(() => void silentRefresh(), POLL_INTERVAL_MS)
}

watch([hasActive, pageVisible], ([active, visible]) => {
  if (shouldPoll({ hasActive: active, visible })) startPolling()
  else stopPolling()
})

function onVisibilityChange(): void {
  pageVisible.value = document.visibilityState === 'visible'
  // 回到页面且有进行中的任务：立即刷一次，不等下个周期
  if (pageVisible.value && hasActive.value) void silentRefresh()
}

// ---- 卡片 → 详情 ----
function openDetail(task: AgentTaskItem): void {
  void router.push({ name: 'agent-task-detail', params: { taskId: task.id } })
}

/** 等待确认（paused(confirm)）：去发起对话回答 task_confirm 卡片 */
function openConversation(task: AgentTaskItem): void {
  if (task.conversationId) void router.push(`/c/${task.conversationId}`)
}

/** 无关联会话的任务：确认卡回退在主对话，跳首页由主对话入口接管 */
function openMainConversation(): void {
  void router.push('/')
}

// ---- 新建：提交后跳详情 ----
const createOpen = ref(false)
const createBusy = ref(false)

async function submitCreate(input: {
  agentId: string
  goal: string
  context?: string
  timeLimitMinutes?: number
  costLimit?: number
}): Promise<void> {
  if (createBusy.value) return
  createBusy.value = true
  try {
    const created = await apiCreateAgentTask(input)
    createOpen.value = false
    toast.success(t('agentTasks.createdToast'))
    void router.push({ name: 'agent-task-detail', params: { taskId: created.id } })
  } catch (e) {
    // 弹层仍开着：后端返回的中文说明（14100/14101/14102/14105）就地可读
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    createBusy.value = false
  }
}

// ---- 删除：仅终态任务（completed / failed / cancelled / timeout），带确认 ----
const deleteTarget = ref<AgentTaskItem | null>(null)
const deleteBusy = ref(false)

function requestDelete(task: AgentTaskItem): void {
  if (!isTaskTerminal(task.status)) return
  deleteTarget.value = task
}

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteAgentTask(target.id)
    deleteTarget.value = null
    // 就地从列表移除（total 同步收口，不整页重取）
    items.value = items.value.filter((item) => item.id !== target.id)
    total.value = Math.max(0, total.value - 1)
    toast.success(t('agentTasks.deletedToast'))
  } catch (e) {
    // 后端中文说明（14104 任务尚未结束等）就地可读；弹层关闭，列表等下次刷新
    deleteTarget.value = null
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

// ---- 实时接入点：agent_task.progress（后端发出后自动生效；轮询兜底） ----
let unsubscribe: (() => void) | null = null

/** 事件触发的重取做合并：重连回放可能一次补发多条事件，逐条重取会打风暴 */
const PROGRESS_REFETCH_DEBOUNCE_MS = 400
let progressRefetchTimer: ReturnType<typeof setTimeout> | null = null

function scheduleProgressRefetch(): void {
  if (progressRefetchTimer) clearTimeout(progressRefetchTimer)
  progressRefetchTimer = setTimeout(() => {
    progressRefetchTimer = null
    void silentRefresh()
  }, PROGRESS_REFETCH_DEBOUNCE_MS)
}

function onAgentTaskProgress(event: AgentTaskProgressEvent): void {
  // 列表里有这个任务，或当前页签本就覆盖它的状态（新任务可能要拉进来）才刷新
  const inList = items.value.some((item) => item.id === event.taskId)
  if (inList || statusesOfTab(activeTab.value).includes(event.status)) scheduleProgressRefetch()
}

onMounted(() => {
  void load()
  void loadAgents()
  document.addEventListener('visibilitychange', onVisibilityChange)
  unsubscribe = onSyncAgentTaskProgress(onAgentTaskProgress)
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
  stopPolling()
  if (progressRefetchTimer) {
    clearTimeout(progressRefetchTimer)
    progressRefetchTimer = null
  }
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

// ---- 展示辅助 ----
function elapsedOrPending(task: AgentTaskItem): string {
  return elapsedTextOf(task, nowTick.value, t) ?? t('agentTasks.card.pendingStart')
}

function costText(task: AgentTaskItem): string | null {
  // 费用只在后端回填（cost_amount，单位「分」）后显示
  return task.costAmount != null ? formatCostCents(task.costAmount) : null
}

function pauseReasonText(task: AgentTaskItem): string | null {
  // 运行中已请求暂停 ≠ 已暂停：徽标写「暂停请求中」，避免误读成用户暂停
  if (isPauseRequested(task)) return t('agentTasks.pauseRequested')
  return task.pauseReason ? t(`agentTasks.pauseReason.${task.pauseReason}`) : null
}
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="agent-tasks-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('agentTasks.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('agentTasks.subtitle') }}</p>
      </div>
      <Button data-testid="agent-tasks-create" @click="createOpen = true">
        <Icon name="plus" :size="16" />
        {{ t('agentTasks.create') }}
      </Button>
    </div>

    <!-- 状态页签：进行中 / 已暂停 / 已完成 / 已结束 -->
    <div
      class="flex items-center gap-1 rounded-card border border-line bg-panel p-1"
      role="group"
      :aria-label="t('agentTasks.tabLabel')"
    >
      <button
        v-for="tab in AGENT_TASK_TABS"
        :key="tab"
        type="button"
        class="h-8 flex-1 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          activeTab === tab
            ? 'bg-primary-soft text-primary'
            : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
        "
        :aria-pressed="activeTab === tab"
        :data-testid="`agent-tasks-tab-${tab}`"
        @click="setTab(tab)"
      >
        {{ t(`agentTasks.tab.${tab}`) }}
      </button>
    </div>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="agent-tasks-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-20 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="agent-tasks-error">
      <Button variant="secondary" size="sm" data-testid="agent-tasks-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <Card v-else-if="items.length === 0" class="space-y-3 p-6 text-center" data-testid="agent-tasks-empty">
      <Icon name="zap" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">
        {{ activeTab === 'active' ? t('agentTasks.emptyTitle') : t('agentTasks.emptyTabTitle') }}
      </p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
        {{ activeTab === 'active' ? t('agentTasks.emptyBody') : t('agentTasks.emptyTabBody') }}
      </p>
      <Button v-if="activeTab === 'active'" data-testid="agent-tasks-empty-create" @click="createOpen = true">
        {{ t('agentTasks.create') }}
      </Button>
    </Card>

    <template v-else>
      <ul class="space-y-2" data-testid="agent-tasks-list">
        <li v-for="task in items" :key="task.id">
          <!-- 整卡可点进详情；等待确认时卡内还有「回到发起对话」按钮，
               外层用 div + role="button" 承载，避免按钮嵌套按钮。键盘事件
               加 .self：焦点在内层按钮上时 Enter / 空格由按钮自己激活，
               不被外层的整卡跳详情吞掉 -->
          <div
            role="button"
            tabindex="0"
            class="block w-full cursor-pointer text-left outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
            :data-testid="`agent-task-card-${task.id}`"
            @click="openDetail(task)"
            @keydown.enter.self.prevent="openDetail(task)"
            @keydown.space.self.prevent="openDetail(task)"
          >
            <Card class="p-4 transition-colors duration-150 hover:border-primary/40">
              <div class="flex items-start gap-3">
                <div class="min-w-0 flex-1">
                  <p class="line-clamp-2 text-14 font-medium text-fg" :data-testid="`agent-task-goal-${task.id}`">
                    {{ task.goal }}
                  </p>
                  <div class="mt-1.5 flex flex-wrap items-center gap-1.5">
                    <Badge :variant="statusBadgeVariant(task.status)" :data-testid="`agent-task-status-${task.id}`">
                      {{ statusText(task.status, t) }}
                    </Badge>
                    <Badge v-if="pauseReasonText(task)" variant="warning" :data-testid="`agent-task-pause-reason-${task.id}`">
                      {{ pauseReasonText(task) }}
                    </Badge>
                  </div>
                  <div class="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-12 text-fg-placeholder">
                    <span :data-testid="`agent-task-agent-${task.id}`">
                      {{ t('agentTasks.card.agentPrefix') }} {{ agentName(task.agentId) }}
                    </span>
                    <span :data-testid="`agent-task-elapsed-${task.id}`">
                      {{ t('agentTasks.card.elapsedPrefix') }} {{ elapsedOrPending(task) }}
                    </span>
                    <span :data-testid="`agent-task-steps-${task.id}`">
                      {{ stepsTextOf(task) }}
                    </span>
                    <span v-if="costText(task)" :data-testid="`agent-task-cost-${task.id}`">
                      {{ t('agentTasks.card.costPrefix') }} ¥{{ costText(task) }}
                    </span>
                  </div>
                  <!-- 等待确认：给确认入口（有关联会话 → 发起对话；无会话的任务
                       确认卡回退在主对话 → 首页的主对话入口） -->
                  <div v-if="isAwaitingConfirm(task)" class="mt-2 flex flex-wrap items-center gap-2">
                    <span v-if="!task.conversationId" class="text-12 text-fg-placeholder">
                      {{ t('agentTasks.detail.awaitConfirmMainNote') }}
                    </span>
                    <Button
                      v-if="task.conversationId"
                      variant="secondary"
                      size="sm"
                      :data-testid="`agent-task-go-conversation-${task.id}`"
                      @click.stop="openConversation(task)"
                    >
                      {{ t('agentTasks.card.goConversation') }}
                      <Icon name="chevronRight" :size="14" />
                    </Button>
                    <Button
                      v-else
                      variant="secondary"
                      size="sm"
                      :data-testid="`agent-task-go-main-${task.id}`"
                      @click.stop="openMainConversation()"
                    >
                      {{ t('agentTasks.card.goMainConversation') }}
                      <Icon name="chevronRight" :size="14" />
                    </Button>
                  </div>
                  <!-- 终态任务：删除入口（带确认；非终态不显示） -->
                  <div v-if="isTaskTerminal(task.status)" class="mt-2 flex justify-end">
                    <Button
                      variant="secondary"
                      size="sm"
                      :data-testid="`agent-task-delete-${task.id}`"
                      @click.stop="requestDelete(task)"
                    >
                      <Icon name="trash" :size="14" />
                      {{ t('agentTasks.delete') }}
                    </Button>
                  </div>
                </div>
                <Icon name="chevronRight" :size="16" class="mt-1 shrink-0 text-fg-placeholder" />
              </div>
            </Card>
          </div>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('agentTasks.total', { count: total }) }}</span>
        <Button
          v-if="hasMore"
          variant="secondary"
          size="sm"
          :loading="loadingMore"
          data-testid="agent-tasks-load-more"
          @click="loadMore"
        >
          {{ loadingMore ? t('common.loading') : t('agentTasks.loadMore') }}
        </Button>
      </div>
    </template>

    <!-- 新建：下达目标 -->
    <AgentTaskCreateDialog
      :open="createOpen"
      :title="t('agentTasks.createTitle')"
      :submit-label="t('agentTasks.create')"
      :busy="createBusy"
      :agents="dispatchableList.map((agent) => ({ id: agent.id, name: agent.name }))"
      @update:open="createOpen = $event"
      @submit="submitCreate"
    />

    <!-- 删除：二次确认（仅终态任务） -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('agentTasks.detail.deleteTitle')"
      :description="t('agentTasks.detail.deleteBody')"
      @update:open="(v) => !deleteBusy && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="agent-tasks-delete-dialog">
        <Button variant="secondary" :disabled="deleteBusy" data-testid="agent-tasks-delete-cancel" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="agent-tasks-delete-confirm" @click="confirmDelete">
          {{ t('agentTasks.delete') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
