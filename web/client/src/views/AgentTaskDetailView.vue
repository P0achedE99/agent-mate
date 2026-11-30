<script setup lang="ts">
/**
 * 自主任务详情页（T3 / 第二棒的界面部分）：状态与用时、步骤时间线（按序号，
 * 类型图标、进行中动画、完成耗时、展开看输入 / 输出摘要）、结果（完成走
 * Markdown 渲染，失败 / 超时 / 取消显示原因）、用量（轮数 / 上限、token、
 * 费用）与干预（排队中立即暂停；运行中点暂停是「请求暂停」，执行侧在轮间
 * 收口成 paused，提示「将在本轮结束后暂停」且按钮不可重复点；可取消；
 * 已暂停经恢复对话框续跑——paused(limit) 时可放宽轮数与费用上限；
 * paused(confirm) 给「回到发起对话」入口）。任务进行中时每 5 秒静默刷新，
 * 到终态或页面隐藏即停；agent_task.progress 事件到达时就地替换步骤与状态
 * （步骤整页替换渲染），其余字段仍靠轮询兜底。
 */
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter, RouterLink } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Input, Label, Skeleton } from '@/components/ui'
import { Icon, type IconName } from '@/components/icons/Icon'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import { ApiError } from '@/api/client'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import { apiListAgents } from '@/api/agents'
import {
  apiCancelAgentTask,
  apiDeleteAgentTask,
  apiGetAgentTask,
  apiPauseAgentTask,
  apiResumeAgentTask,
  type AgentTaskDetailItem,
  type AgentTaskItem,
  type AgentTaskStatus,
  type AgentTaskStepItem,
} from '@/api/agentTasks'
import { onSyncAgentTaskProgress, type AgentTaskProgressEvent } from '@/stores/sync'
import {
  buildResumeInput,
  canCancelTask,
  canPauseTask,
  canResumeTask,
  COST_LIMIT_INPUT_MAX_YUAN,
  emptyResumeForm,
  elapsedTextOf,
  formatCostCents,
  formatDurationText,
  isAwaitingConfirm,
  isPauseRequested,
  isTaskTerminal,
  RESUME_MAX_ROUNDS_MAX,
  RESUME_MAX_ROUNDS_MIN,
  sortSteps,
  suggestResumeMaxRounds,
  statusBadgeVariant,
  statusText,
  validateResumeForm,
  type AgentTaskResumeFormState,
} from '@/components/agentTasks/agentTaskDisplay'

const POLL_INTERVAL_MS = 5000

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const taskId = computed(() => String(route.params.taskId ?? ''))

// ---- 详情数据 ----
const detail = ref<AgentTaskDetailItem | null>(null)
const loading = ref(true)
const loadError = ref<string | null>(null)
/** 任务不存在 / 别人的任务：后端统一 404，界面给明确空态 */
const notFound = ref(false)

/** 请求竞态守卫：轮询刷新与重试并发时只认最新一次 */
let loadSeq = 0

/**
 * 静默重取失败后的一次性重试：事件把状态就地改成 paused / 终态后轮询停止，
 * 这次重取若失败（网络抖动等），pause_reason、result 会一直停在旧值——安排
 * 一次补取。只补一次，再失败等下一次事件 / 回到前台触发，不无限循环。
 */
let silentRetryTimer: ReturnType<typeof setTimeout> | null = null
const SILENT_RETRY_DELAY_MS = 2000

function scheduleSilentRetry(): void {
  if (silentRetryTimer) return
  silentRetryTimer = setTimeout(() => {
    silentRetryTimer = null
    void load(true)
  }, SILENT_RETRY_DELAY_MS)
}

function cancelSilentRetry(): void {
  if (silentRetryTimer) {
    clearTimeout(silentRetryTimer)
    silentRetryTimer = null
  }
}

async function load(silent = false): Promise<void> {
  if (!taskId.value) return
  const seq = ++loadSeq
  if (!silent) {
    loading.value = true
    loadError.value = null
    notFound.value = false
  }
  try {
    const result = await apiGetAgentTask(taskId.value)
    if (seq !== loadSeq) return
    detail.value = result
  } catch (e) {
    if (seq !== loadSeq) return
    if (e instanceof ApiError && e.status === 404) {
      notFound.value = true
      return
    }
    if (silent) {
      // 静默失败不打扰用户，但要在轮询停摆前补一次（见 scheduleSilentRetry）
      scheduleSilentRetry()
      return
    }
    loadError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    // loading 复位只看竞态守卫、不看 silent：事件触发的静默重取可能在首屏
    // 加载在途时把它作废，若不复位骨架屏会永久停留
    if (seq === loadSeq) loading.value = false
  }
}

// ---- 智能体名称回显（详情只有 agent_id） ----
const agentName = ref('')
let agentsLoaded = false

async function loadAgents(): Promise<void> {
  try {
    const result = await apiListAgents({ page: 1, pageSize: 100 })
    const match = result.list.find((agent) => agent.id === detail.value?.agentId)
    agentName.value = match?.name ?? t('agentTasks.card.unknownAgent')
  } catch {
    agentName.value = t('agentTasks.card.unknownAgent')
  } finally {
    agentsLoaded = true
  }
}

// ---- 步骤时间线 ----
const steps = computed(() => (detail.value ? sortSteps(detail.value.steps) : []))
/** 展开看输入 / 输出摘要的步骤（按 index 记） */
const expandedSteps = ref(new Set<number>())

function toggleStep(index: number): void {
  const next = new Set(expandedSteps.value)
  if (next.has(index)) next.delete(index)
  else next.add(index)
  expandedSteps.value = next
}

const STEP_TYPE_ICONS: Record<Exclude<AgentTaskStepItem['type'], undefined>, IconName> = {
  think: 'sparkles',
  tool: 'settings',
  message: 'message',
}

/** progress 事件的步骤 type 可省略（契约）：缺失时给中性图标与兜底文案 */
function stepIconOf(type: AgentTaskStepItem['type']): IconName {
  return type != null ? STEP_TYPE_ICONS[type] : 'info'
}

function stepTypeText(type: AgentTaskStepItem['type']): string {
  return type != null ? t(`agentTasks.stepType.${type}`) : t('agentTasks.stepType.unknown')
}

function stepStatusVariant(status: AgentTaskStepItem['status']): 'neutral' | 'primary' | 'success' | 'warning' | 'danger' {
  if (status === 'running') return 'primary'
  if (status === 'done') return 'success'
  if (status === 'failed') return 'danger'
  return 'neutral'
}

function stepDurationText(step: AgentTaskStepItem): string | null {
  // 完成才显示耗时（未结束为 null）
  return step.status === 'done' || step.status === 'failed'
    ? formatDurationText(step.durationMs, t)
    : null
}

// ---- 结果与用量 ----
/** 任务是否已到终态（不再需要干预）；paused 能恢复，不算终态 */
const isTerminal = computed(() => {
  const status = detail.value?.status
  return status != null && !isTaskActiveOf(status) && status !== 'paused'
})

function isTaskActiveOf(status: AgentTaskStatus): boolean {
  return status === 'queued' || status === 'running'
}

/** 结果区：完成显示结果；失败 / 超时 / 取消显示原因（无原因给兜底文案） */
const failureText = computed(() => {
  const task = detail.value
  if (!task) return null
  if (task.status !== 'failed' && task.status !== 'timeout' && task.status !== 'cancelled') return null
  return task.errorMessage || t(`agentTasks.detail.terminalNote.${task.status}`)
})

const usageRows = computed(() => {
  const task = detail.value
  if (!task) return []
  const rows: { label: string; value: string }[] = []
  // 轮数带约束上限（「2 / 5」）；constraints 未给上限时只显示已用轮数
  if (task.roundsUsed > 0 || task.maxRounds != null) {
    rows.push({
      label: t('agentTasks.detail.usageRounds'),
      value: task.maxRounds != null ? `${task.roundsUsed} / ${task.maxRounds}` : String(task.roundsUsed),
    })
  }
  const usage = task.usage
  if (usage) {
    if (usage.inputTokens > 0) {
      rows.push({ label: t('agentTasks.detail.usageInputTokens'), value: String(usage.inputTokens) })
    }
    if (usage.outputTokens > 0) {
      rows.push({ label: t('agentTasks.detail.usageOutputTokens'), value: String(usage.outputTokens) })
    }
  }
  // 费用一行：优先 usage.cost（元十进制串），没有再用汇总的 cost_amount（分）
  const cost = usage?.cost
  if (cost) {
    rows.push({ label: t('agentTasks.detail.usageCost'), value: `${cost} ${t('agentTasks.detail.costUnit')}` })
  } else if (task.costAmount != null && task.costAmount > 0) {
    rows.push({
      label: t('agentTasks.detail.usageCost'),
      value: `${formatCostCents(task.costAmount)} ${t('agentTasks.detail.costUnit')}`,
    })
  }
  return rows
})

// ---- 干预 ----
const actionBusy = ref(false)

/** 干预动作返回的只有任务本身：步骤不变，就地合并进详情 */
function applyTaskUpdate(updated: AgentTaskItem): void {
  if (!detail.value) return
  detail.value = { ...detail.value, ...updated }
}

/**
 * 运行中任务的暂停按钮：已请求暂停（running + pause_reason=user）后不可
 * 重复点击，等执行侧在轮间收口成 paused；排队中暂停保持原行为。
 */
const pauseBlocked = computed(() => {
  const task = detail.value
  if (!task) return true
  return actionBusy.value || isPauseRequested(task)
})

async function pauseTask(): Promise<void> {
  const task = detail.value
  if (!task || pauseBlocked.value || !canPauseTask(task.status)) return
  actionBusy.value = true
  try {
    // 运行中暂停：后端先置「请求暂停」标记（status 仍 running、pause_reason=user），
    // 执行侧在轮间收口成 paused；排队中暂停立即生效
    const updated = await apiPauseAgentTask(task.id)
    applyTaskUpdate(updated)
    toast.success(
      isPauseRequested(updated)
        ? t('agentTasks.detail.pauseRequestedToast')
        : t('agentTasks.detail.pausedToast'),
    )
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actionBusy.value = false
  }
}

// ---- 恢复对话框：一句指示；paused(limit) 时可放宽轮数 / 费用上限 ----
const resumeOpen = ref(false)
const resumeForm = ref<AgentTaskResumeFormState>(emptyResumeForm())
const resumeErrorKey = ref<string | null>(null)

/** 只在 paused(limit) 时显示放宽上限的两个输入（其余暂停原因沿用原约束） */
const resumeCanRelaxLimits = computed(() => detail.value?.pauseReason === 'limit')

const resumeMaxRoundsHint = computed(() =>
  t('agentTasks.detail.resumeMaxRoundsHint', {
    min: RESUME_MAX_ROUNDS_MIN,
    max: RESUME_MAX_ROUNDS_MAX,
  }),
)

/** 对话框顶部信息行：当前已用轮数 / 上限与已对账费用，放宽前先看到现状 */
const resumeInfo = computed(() => {
  const task = detail.value
  if (!task) return null
  const rounds = task.maxRounds != null ? `${task.roundsUsed} / ${task.maxRounds}` : String(task.roundsUsed)
  const cost =
    task.costAmount != null
      ? `¥${formatCostCents(task.costAmount)}`
      : t('agentTasks.detail.resumeInfoCostNone')
  return { rounds, cost }
})

function openResume(): void {
  const task = detail.value
  // 只有 paused(limit)（对话框里显示放宽上限输入）才预填：其它暂停原因的
  // 上限输入不渲染，预填会变成「隐藏字段悄悄改请求」。撞上限暂停的任务
  // 原样填旧上限必然校验失败，所以预填放宽建议值；清空则沿用任务原约束
  const relaxLimits = task?.pauseReason === 'limit'
  resumeForm.value = {
    guidance: '',
    maxRounds: relaxLimits
      ? String(suggestResumeMaxRounds(task?.maxRounds ?? null, task?.roundsUsed ?? 0))
      : '',
    costLimit: relaxLimits && task?.costLimit != null ? formatCostCents(task.costLimit) : '',
  }
  resumeErrorKey.value = null
  resumeOpen.value = true
}

async function submitResume(): Promise<void> {
  const task = detail.value
  if (!task || actionBusy.value) return
  const errorKey = validateResumeForm(resumeForm.value, task.roundsUsed)
  if (errorKey) {
    resumeErrorKey.value = errorKey
    return
  }
  resumeErrorKey.value = null
  actionBusy.value = true
  try {
    // 留空的字段不发送：服务端沿用任务原约束；填 0 也发送（= 不限制）；
    // 费用上限「元」折「分」
    applyTaskUpdate(await apiResumeAgentTask(task.id, buildResumeInput(resumeForm.value)))
    resumeOpen.value = false
    toast.success(t('agentTasks.detail.resumedToast'))
  } catch (e) {
    // 弹层保持打开：后端中文说明（14104 状态不允许、14100 参数不合法）就地可读
    resumeErrorKey.value = null
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actionBusy.value = false
  }
}

/** paused(confirm)：回到发起对话回答 task_confirm 卡片（会话 ID 能拿到时给入口） */
function openOriginConversation(): void {
  const conversationId = detail.value?.conversationId
  if (conversationId) void router.push(`/c/${conversationId}`)
}

/** 无关联会话的任务（如安卓任务页新建）：确认卡回退在主对话，跳首页 */
function openMainConversation(): void {
  void router.push('/')
}

// ---- 删除：仅终态任务（completed / failed / cancelled / timeout），带确认 ----
const deleteOpen = ref(false)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const task = detail.value
  if (!task || deleteBusy.value || !isTaskTerminal(task.status)) return
  deleteBusy.value = true
  try {
    await apiDeleteAgentTask(task.id)
    deleteOpen.value = false
    toast.success(t('agentTasks.deletedToast'))
    // 任务已不存在：回列表（终止进行中的轮询与订阅）
    void router.push('/tasks')
  } catch (e) {
    // 后端中文说明（14104 任务尚未结束、404 不存在）就地可读；弹层关闭，
    // 详情数据等轮询 / 事件刷新到终态后入口自然恢复
    deleteOpen.value = false
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

const cancelTarget = ref<AgentTaskDetailItem | null>(null)

function requestCancel(): void {
  if (detail.value && canCancelTask(detail.value.status)) cancelTarget.value = detail.value
}

async function confirmCancel(): Promise<void> {
  const target = cancelTarget.value
  if (!target || actionBusy.value) return
  actionBusy.value = true
  try {
    applyTaskUpdate(await apiCancelAgentTask(target.id))
    cancelTarget.value = null
    toast.success(t('agentTasks.detail.cancelledToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    actionBusy.value = false
  }
}

// ---- 轮询与实时接入点 ----
const pageVisible = ref(document.visibilityState === 'visible')
let pollTimer: ReturnType<typeof setInterval> | null = null
/** 累计运行时长的秒级时钟：仅进行中且页面可见时走（elapsedTextOf 现算用） */
const nowTick = ref(Date.now())
let tickTimer: ReturnType<typeof setInterval> | null = null

const hasActive = computed(() => detail.value != null && isTaskActiveOf(detail.value.status))

function stopPolling(): void {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
  if (tickTimer) {
    clearInterval(tickTimer)
    tickTimer = null
  }
}

function startPolling(): void {
  if (pollTimer) return
  pollTimer = setInterval(() => void load(true), POLL_INTERVAL_MS)
  tickTimer = setInterval(() => {
    nowTick.value = Date.now()
  }, 1000)
}

watch([hasActive, pageVisible], ([active, visible]) => {
  // 有进行中的任务且页面可见才轮询；全部到终态或页面隐藏即停
  if (active && visible) startPolling()
  else stopPolling()
})

function onVisibilityChange(): void {
  pageVisible.value = document.visibilityState === 'visible'
  if (pageVisible.value && hasActive.value) void load(true)
}

let unsubscribe: (() => void) | null = null

/** 事件触发的重取做合并：重连回放会一次补发多条事件，逐条重取会打风暴 */
const PROGRESS_REFETCH_DEBOUNCE_MS = 400
let progressRefetchTimer: ReturnType<typeof setTimeout> | null = null

function scheduleProgressRefetch(): void {
  if (progressRefetchTimer) clearTimeout(progressRefetchTimer)
  progressRefetchTimer = setTimeout(() => {
    progressRefetchTimer = null
    void load(true)
  }, PROGRESS_REFETCH_DEBOUNCE_MS)
}

function cancelProgressRefetch(): void {
  if (progressRefetchTimer) {
    clearTimeout(progressRefetchTimer)
    progressRefetchTimer = null
  }
}

function onAgentTaskProgress(event: AgentTaskProgressEvent): void {
  if (event.taskId !== taskId.value) return
  // 先就地替换步骤与状态（步骤是整页替换渲染：页面不刷新也能看到步骤逐步
  // 出现）；事件载荷没带的字段（轮数、用量等）随后靠合并后的静默重取补齐——
  // 映射层丢弃了全部步骤（空列表）时保留现有步骤，避免旧后端的缺字段事件清屏
  const current = detail.value
  if (current) {
    detail.value = {
      ...current,
      status: event.status,
      ...(event.steps.length > 0 ? { steps: event.steps } : {}),
    }
  }
  scheduleProgressRefetch()
}

onMounted(() => {
  void load().then(() => {
    if (!agentsLoaded) void loadAgents()
  })
  document.addEventListener('visibilitychange', onVisibilityChange)
  unsubscribe = onSyncAgentTaskProgress(onAgentTaskProgress)
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
  stopPolling()
  cancelProgressRefetch()
  cancelSilentRetry()
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

// 路由参数变化（同组件复用）时重载
watch(taskId, () => {
  expandedSteps.value = new Set()
  cancelProgressRefetch()
  cancelSilentRetry()
  void load().then(() => {
    if (detail.value) void loadAgents()
  })
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="agent-task-detail-view">
    <RouterLink
      to="/tasks"
      class="inline-flex items-center gap-1 text-13 text-fg-secondary transition-colors duration-150 hover:text-fg"
      data-testid="agent-task-back"
    >
      <Icon name="chevronLeft" :size="15" />
      {{ t('agentTasks.detail.back') }}
    </RouterLink>

    <!-- 加载 / 失败 / 不存在 -->
    <div v-if="loading" class="space-y-2" data-testid="agent-task-detail-loading">
      <Skeleton class="h-8 w-2/3" />
      <Skeleton class="h-24 w-full" />
      <Skeleton class="h-24 w-full" />
    </div>
    <Card v-else-if="notFound" class="space-y-3 p-6 text-center" data-testid="agent-task-detail-not-found">
      <Icon name="alertCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">{{ t('agentTasks.detail.notFound') }}</p>
      <RouterLink to="/tasks">
        <Button variant="secondary" size="sm">{{ t('agentTasks.detail.back') }}</Button>
      </RouterLink>
    </Card>
    <Alert v-else-if="loadError" variant="danger" :title="loadError" data-testid="agent-task-detail-error">
      <Button variant="secondary" size="sm" data-testid="agent-task-detail-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <template v-else-if="detail">
      <!-- 概要：状态、目标、背景与元信息 -->
      <Card class="space-y-3 p-5" data-testid="agent-task-summary">
        <div class="flex flex-wrap items-center gap-2">
          <Badge :variant="statusBadgeVariant(detail.status)" :data-testid="`agent-task-status-${detail.id}`">
            {{ statusText(detail.status, t) }}
          </Badge>
          <Badge
            v-if="detail.pauseReason"
            variant="warning"
            :data-testid="`agent-task-pause-reason-${detail.id}`"
          >
            {{ isPauseRequested(detail) ? t('agentTasks.pauseRequested') : t(`agentTasks.pauseReason.${detail.pauseReason}`) }}
          </Badge>
        </div>
        <h1 class="text-16 font-medium leading-6 text-fg" data-testid="agent-task-detail-goal">
          {{ detail.goal }}
        </h1>
        <p
          v-if="detail.context"
          class="whitespace-pre-wrap rounded-card bg-panel-secondary px-3 py-2 text-13 leading-6 text-fg-secondary"
          data-testid="agent-task-detail-context"
        >
          {{ detail.context }}
        </p>
        <div class="flex flex-wrap gap-x-5 gap-y-1 text-12 text-fg-placeholder">
          <span data-testid="agent-task-detail-agent">{{ t('agentTasks.card.agentPrefix') }} {{ agentName }}</span>
          <span data-testid="agent-task-detail-elapsed">
            {{ t('agentTasks.card.elapsedPrefix') }}
            {{ elapsedTextOf(detail, nowTick, t) ?? t('agentTasks.card.pendingStart') }}
          </span>
          <span v-if="detail.startedAt" data-testid="agent-task-detail-started">
            {{ t('agentTasks.detail.startedPrefix') }} {{ formatDateTime(detail.startedAt) }}
          </span>
          <span v-if="detail.finishedAt" data-testid="agent-task-detail-finished">
            {{ t('agentTasks.detail.finishedPrefix') }} {{ formatDateTime(detail.finishedAt) }}
          </span>
          <span data-testid="agent-task-detail-created">
            {{ t('agentTasks.detail.createdPrefix') }} {{ formatDateTime(detail.createdAt) }}
          </span>
        </div>
      </Card>

      <!-- 步骤时间线 -->
      <Card class="p-5" data-testid="agent-task-steps">
        <h2 class="text-14 font-semibold text-fg">{{ t('agentTasks.detail.stepsTitle') }}</h2>
        <p v-if="steps.length === 0" class="mt-2 text-13 text-fg-secondary" data-testid="agent-task-steps-empty">
          {{ t('agentTasks.detail.stepsEmpty') }}
        </p>
        <ol v-else class="mt-3 space-y-1">
          <li
            v-for="step in steps"
            :key="step.index"
            class="rounded-card border border-line"
            :data-testid="`agent-task-step-${step.index}`"
          >
            <div class="flex items-center gap-2 px-3 py-2">
              <span
                class="inline-flex size-7 shrink-0 items-center justify-center rounded-full"
                :class="
                  step.status === 'running'
                    ? 'bg-primary-soft text-primary animate-pulse'
                    : step.status === 'done'
                      ? 'bg-success-soft text-success'
                      : step.status === 'failed'
                        ? 'bg-danger-soft text-danger'
                        : 'bg-panel-secondary text-fg-placeholder'
                "
              >
                <Icon :name="stepIconOf(step.type)" :size="14" />
              </span>
              <div class="min-w-0 flex-1">
                <p class="truncate text-13 font-medium text-fg">{{ step.title }}</p>
                <p class="text-12 text-fg-placeholder">
                  {{ t('agentTasks.detail.stepIndex', { index: step.index }) }} · {{ stepTypeText(step.type) }}
                </p>
              </div>
              <Badge :variant="stepStatusVariant(step.status)" :data-testid="`agent-task-step-status-${step.index}`">
                {{ t(`agentTasks.stepStatus.${step.status}`) }}
              </Badge>
              <span
                v-if="stepDurationText(step)"
                class="shrink-0 text-12 text-fg-placeholder"
                :data-testid="`agent-task-step-duration-${step.index}`"
              >
                {{ stepDurationText(step) }}
              </span>
              <Button
                variant="ghost"
                size="sm"
                :aria-label="expandedSteps.has(step.index) ? t('agentTasks.detail.collapseStep') : t('agentTasks.detail.expandStep')"
                :data-testid="`agent-task-step-toggle-${step.index}`"
                @click="toggleStep(step.index)"
              >
                <Icon name="chevronDown" :size="14" :class="expandedSteps.has(step.index) ? 'rotate-180' : ''" />
              </Button>
            </div>
            <div
              v-if="expandedSteps.has(step.index)"
              class="space-y-1.5 border-t border-line px-3 py-2 text-13"
              :data-testid="`agent-task-step-detail-${step.index}`"
            >
              <div v-if="step.inputSummary">
                <p class="text-12 font-medium text-fg-secondary">{{ t('agentTasks.detail.stepInput') }}</p>
                <p class="whitespace-pre-wrap leading-6 text-fg-secondary">{{ step.inputSummary }}</p>
              </div>
              <div v-if="step.outputSummary">
                <p class="text-12 font-medium text-fg-secondary">{{ t('agentTasks.detail.stepOutput') }}</p>
                <p class="whitespace-pre-wrap leading-6 text-fg-secondary">{{ step.outputSummary }}</p>
              </div>
              <p v-if="!step.inputSummary && !step.outputSummary" class="text-fg-placeholder">
                {{ t('agentTasks.detail.stepNoDetail') }}
              </p>
            </div>
          </li>
        </ol>
      </Card>

      <!-- 结果 / 失败原因 -->
      <Card v-if="detail.status === 'completed' && detail.result" class="p-5" data-testid="agent-task-result">
        <h2 class="text-14 font-semibold text-fg">{{ t('agentTasks.detail.resultTitle') }}</h2>
        <div class="mt-2">
          <MarkdownContent :text="detail.result" />
        </div>
      </Card>
      <Alert
        v-else-if="failureText"
        :variant="detail.status === 'cancelled' ? 'warning' : 'danger'"
        :title="failureText"
        data-testid="agent-task-failure"
      />

      <!-- 用量 -->
      <Card class="p-5" data-testid="agent-task-usage">
        <h2 class="text-14 font-semibold text-fg">{{ t('agentTasks.detail.usageTitle') }}</h2>
        <p v-if="usageRows.length === 0" class="mt-2 text-13 text-fg-secondary" data-testid="agent-task-usage-pending">
          {{ t('agentTasks.detail.usagePending') }}
        </p>
        <dl v-else class="mt-2 space-y-1.5 text-13">
          <div v-for="row in usageRows" :key="row.label" class="flex items-center justify-between gap-4">
            <dt class="text-fg-secondary">{{ row.label }}</dt>
            <dd class="font-medium text-fg">{{ row.value }}</dd>
          </div>
        </dl>
      </Card>

      <!-- 干预 -->
      <Card class="space-y-3 p-5" data-testid="agent-task-intervene">
        <h2 class="text-14 font-semibold text-fg">{{ t('agentTasks.detail.interveneTitle') }}</h2>
        <p v-if="isTerminal" class="text-13 text-fg-secondary" data-testid="agent-task-intervene-ended">
          {{ t('agentTasks.detail.endedNote') }}
        </p>
        <p v-else-if="detail.status === 'paused'" class="text-13 text-fg-secondary" data-testid="agent-task-intervene-paused-note">
          {{ t('agentTasks.detail.pausedNote') }}
        </p>
        <!-- 运行中已请求暂停：按钮不可重复点，等执行侧在轮间收口成 paused -->
        <p
          v-else-if="isPauseRequested(detail)"
          class="text-12 text-fg-placeholder"
          data-testid="agent-task-pause-requested-note"
        >
          {{ t('agentTasks.detail.pauseRequestedNote') }}
        </p>
        <p v-else-if="detail.status === 'running'" class="text-12 text-fg-placeholder" data-testid="agent-task-pause-hint-running">
          {{ t('agentTasks.detail.pauseHintRunning') }}
        </p>

        <!-- 等待确认（paused(confirm)）：有关联会话去发起对话；无会话的任务
             确认卡回退在主对话，去首页的主对话入口确认 -->
        <div
          v-if="isAwaitingConfirm(detail)"
          class="space-y-2"
          data-testid="agent-task-await-confirm"
        >
          <p class="text-13 text-fg-secondary">
            {{
              detail.conversationId
                ? t('agentTasks.detail.awaitConfirmNote')
                : t('agentTasks.detail.awaitConfirmMainNote')
            }}
          </p>
          <Button
            v-if="detail.conversationId"
            variant="secondary"
            size="sm"
            data-testid="agent-task-open-conversation"
            @click="openOriginConversation"
          >
            {{ t('agentTasks.detail.openConversation') }}
            <Icon name="chevronRight" :size="14" />
          </Button>
          <Button
            v-else
            variant="secondary"
            size="sm"
            data-testid="agent-task-open-main-conversation"
            @click="openMainConversation"
          >
            {{ t('agentTasks.card.goMainConversation') }}
            <Icon name="chevronRight" :size="14" />
          </Button>
        </div>

        <div class="flex flex-wrap gap-2">
          <Button
            v-if="detail.status === 'queued' || detail.status === 'running'"
            variant="secondary"
            :disabled="pauseBlocked"
            :loading="actionBusy && canPauseTask(detail.status)"
            :title="isPauseRequested(detail) ? t('agentTasks.detail.pauseRequestedNote') : undefined"
            data-testid="agent-task-pause"
            @click="pauseTask"
          >
            {{ t('agentTasks.detail.pause') }}
          </Button>
          <Button
            v-if="canResumeTask(detail.status)"
            data-testid="agent-task-resume"
            @click="openResume"
          >
            {{ t('agentTasks.detail.resume') }}
          </Button>
          <Button
            v-if="canCancelTask(detail.status)"
            variant="danger"
            :disabled="actionBusy"
            data-testid="agent-task-cancel"
            @click="requestCancel"
          >
            {{ t('agentTasks.detail.cancel') }}
          </Button>
          <!-- 终态任务：删除（带确认；非终态不显示） -->
          <Button
            v-if="isTerminal"
            variant="secondary"
            :disabled="deleteBusy"
            data-testid="agent-task-delete"
            @click="deleteOpen = true"
          >
            {{ t('agentTasks.delete') }}
          </Button>
        </div>
      </Card>
    </template>

    <!-- 取消：二次确认 -->
    <Dialog
      :open="cancelTarget != null"
      :title="t('agentTasks.detail.cancelTitle')"
      :description="cancelTarget ? t('agentTasks.detail.cancelBody') : ''"
      @update:open="(v) => !v && (cancelTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="agent-task-cancel-confirm">
        <Button variant="secondary" :disabled="actionBusy" @click="cancelTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="actionBusy" data-testid="agent-task-cancel-confirm-button" @click="confirmCancel">
          {{ t('agentTasks.detail.cancel') }}
        </Button>
      </div>
    </Dialog>

    <!-- 恢复：一句指示；paused(limit) 时可放宽轮数 / 费用上限（预填当前约束） -->
    <Dialog
      :open="resumeOpen"
      :title="t('agentTasks.detail.resumeTitle')"
      :description="t('agentTasks.detail.resumeDescription')"
      @update:open="(v) => !actionBusy && (resumeOpen = v)"
    >
      <form class="space-y-4" data-testid="agent-task-resume-form" novalidate @submit.prevent="submitResume">
        <!-- 现状信息行：放宽前先看到已用轮数 / 上限与已对账费用 -->
        <p
          v-if="resumeInfo"
          class="rounded-card bg-panel-secondary px-3 py-2 text-12 text-fg-secondary"
          data-testid="agent-task-resume-info"
        >
          {{ t('agentTasks.detail.resumeInfoRounds') }} {{ resumeInfo.rounds }}
          · {{ t('agentTasks.detail.resumeInfoCost') }} {{ resumeInfo.cost }}
        </p>

        <div class="space-y-1">
          <Label for="agent-task-resume-guidance">{{ t('agentTasks.detail.resumeGuidance') }}</Label>
          <Input
            id="agent-task-resume-guidance"
            v-model="resumeForm.guidance"
            :maxlength="2000"
            :placeholder="t('agentTasks.detail.resumeGuidancePlaceholder')"
            :aria-label="t('agentTasks.detail.resumeGuidance')"
            data-testid="agent-task-resume-guidance"
          />
        </div>

        <template v-if="resumeCanRelaxLimits">
          <p class="text-12 leading-4 text-fg-placeholder" data-testid="agent-task-resume-limits-note">
            {{ t('agentTasks.detail.resumeLimitsNote') }}
          </p>
          <div class="space-y-1">
            <Label for="agent-task-resume-max-rounds">{{ t('agentTasks.detail.resumeMaxRounds') }}</Label>
            <Input
              id="agent-task-resume-max-rounds"
              v-model="resumeForm.maxRounds"
              type="number"
              :min="RESUME_MAX_ROUNDS_MIN"
              :max="RESUME_MAX_ROUNDS_MAX"
              :placeholder="t('agentTasks.detail.resumeMaxRoundsPlaceholder')"
              :aria-label="t('agentTasks.detail.resumeMaxRounds')"
              data-testid="agent-task-resume-max-rounds"
            />
            <p class="text-12 leading-4 text-fg-placeholder">{{ resumeMaxRoundsHint }}</p>
          </div>
          <div class="space-y-1">
            <Label for="agent-task-resume-cost-limit">{{ t('agentTasks.detail.resumeCostLimit') }}</Label>
            <Input
              id="agent-task-resume-cost-limit"
              v-model="resumeForm.costLimit"
              type="number"
              :min="0"
              :max="COST_LIMIT_INPUT_MAX_YUAN"
              :step="0.01"
              :placeholder="t('agentTasks.detail.resumeCostLimitPlaceholder')"
              :aria-label="t('agentTasks.detail.resumeCostLimit')"
              data-testid="agent-task-resume-cost-limit"
            />
            <p class="text-12 leading-4 text-fg-placeholder">{{ t('agentTasks.detail.resumeCostLimitHint') }}</p>
          </div>
        </template>

        <Alert
          v-if="resumeErrorKey"
          variant="danger"
          role="alert"
          :title="
            t(resumeErrorKey, {
              min: RESUME_MAX_ROUNDS_MIN,
              max: RESUME_MAX_ROUNDS_MAX,
              used: detail?.roundsUsed ?? 0,
            })
          "
          data-testid="agent-task-resume-error"
        />

        <div class="flex justify-end gap-2 pt-1">
          <Button variant="secondary" :disabled="actionBusy" data-testid="agent-task-resume-cancel" @click="resumeOpen = false">
            {{ t('common.cancel') }}
          </Button>
          <Button type="submit" :loading="actionBusy" data-testid="agent-task-resume-submit">
            {{ t('agentTasks.detail.resume') }}
          </Button>
        </div>
      </form>
    </Dialog>

    <!-- 删除：二次确认（仅终态任务） -->
    <Dialog
      :open="deleteOpen"
      :title="t('agentTasks.detail.deleteTitle')"
      :description="t('agentTasks.detail.deleteBody')"
      @update:open="(v) => !deleteBusy && (deleteOpen = v)"
    >
      <div class="flex justify-end gap-2" data-testid="agent-task-delete-dialog">
        <Button variant="secondary" :disabled="deleteBusy" data-testid="agent-task-delete-cancel" @click="deleteOpen = false">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="agent-task-delete-confirm-button" @click="confirmDelete">
          {{ t('agentTasks.delete') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
