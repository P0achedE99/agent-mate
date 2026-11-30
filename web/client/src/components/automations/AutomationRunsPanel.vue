<script setup lang="ts">
/**
 * 自动化详情展开区（H3–H4）：配置摘要、手动运行 / 编辑 / 删除 / 轮换令牌、
 * 运行记录列表（倒序 + 加载更多）。运行记录自带加载逻辑；API 动作抛给
 * 父组件（toast、列表刷新与一次性令牌对话框都在父层）。运行结束时父组件
 * 把事件交给 applyCompleted()：已有记录就地推进状态、新记录静默合并第一页，
 * 已加载的页保留、骨架屏不闪。
 */
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Badge, Button, Skeleton, Alert, Switch } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiListAutomationRuns,
  type AutomationCompletedEvent,
  type AutomationItem,
  type AutomationRunRecord,
  type AutomationRunStatus,
} from '@/api/automations'
import { triggerText } from './cronText'

const props = withDefaults(
  defineProps<{
    automation: AutomationItem
    /** 智能体名称（由父组件从智能体清单解析） */
    agentName: string
    /** 手动运行请求进行中（按钮转圈并防重复点击） */
    runBusy: boolean
    /** automation.conversationId 是否指向用户的主对话（父组件按会话清单判定） */
    conversationIsMain?: boolean
    /** 「结果回到对话」切换请求进行中（开关置灰防重复提交） */
    deliverBusy?: boolean
  }>(),
  { conversationIsMain: false, deliverBusy: false },
)

const emit = defineEmits<{
  edit: []
  delete: []
  run: []
  rotate: []
  'toggle-deliver': [value: boolean]
}>()

const { t } = useI18n()

const PAGE_SIZE = 10

// ---- 运行记录（组件自持；父组件经 ref.upsertRun / ref.applyCompleted 增量更新） ----
const runs = ref<AutomationRunRecord[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
/** 还有更多按「本次是否真的取到新条目」判定：翻页去重后 length < total 会恒真 */
const hasMore = ref(false)

/** 请求竞态守卫：reload 与加载更多并发时只认最新一次的结果 */
let loadSeq = 0

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListAutomationRuns(props.automation.id, { page: 1, pageSize: PAGE_SIZE })
    if (seq !== loadSeq) return
    runs.value = result.list
    total.value = result.total
    page.value = result.page
    hasMore.value = result.list.length < result.total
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
    const result = await apiListAutomationRuns(props.automation.id, {
      page: page.value + 1,
      pageSize: PAGE_SIZE,
    })
    if (seq !== loadSeq) return
    const known = new Set(runs.value.map((run) => run.id))
    const fresh = result.list.filter((run) => !known.has(run.id))
    runs.value = [...runs.value, ...fresh]
    total.value = result.total
    page.value = result.page
    hasMore.value = fresh.length > 0 && runs.value.length < total.value
  } catch (e) {
    if (seq === loadSeq) listError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    loadingMore.value = false
  }
}

/** 静默合并进行中：同一时刻只放一个，重复事件不必排队 */
let mergeInflight = false

/**
 * 静默重取第一页并与已加载的页合并：新记录按服务端排序进顶部，旧页保留、
 * 骨架屏不闪。失败静默——新记录等下一次事件或重新展开时再出现。
 */
async function mergeFirstPage(): Promise<void> {
  if (mergeInflight) return
  mergeInflight = true
  try {
    const result = await apiListAutomationRuns(props.automation.id, { page: 1, pageSize: PAGE_SIZE })
    const fetchedIds = new Set(result.list.map((run) => run.id))
    // 旧页与新页重复的条目以新数据为准丢掉，其余保留原顺序
    const rest = runs.value.filter((run) => !fetchedIds.has(run.id))
    runs.value = [...result.list, ...rest]
    total.value = result.total
    page.value = result.page
    hasMore.value = runs.value.length < result.total
  } catch {
    // 静默合并不打断界面；整页重拉（重新展开/重试）总会修正
  } finally {
    mergeInflight = false
  }
}

/** 运行结束事件：列表里已有这条就就地推进一步状态；新记录走静默合并 */
function applyCompleted(event: AutomationCompletedEvent): void {
  const status: AutomationRunStatus = event.status === 'done' ? 'success' : 'failed'
  const existing = runs.value.find((run) => run.id === event.runId)
  if (existing) {
    // 同一条运行（比如刚手动运行排队的那条）：只更新状态，不重拉
    if (existing.status === 'queued' || existing.status === 'running') {
      runs.value = runs.value.map((run) => (run.id === event.runId ? { ...run, status } : run))
    }
    return
  }
  void mergeFirstPage()
}

/** 手动运行接口直接带回完整记录：就地插到顶部（或替换同名记录），不重拉 */
function upsertRun(record: AutomationRunRecord): void {
  const index = runs.value.findIndex((run) => run.id === record.id)
  if (index === -1) {
    runs.value = [record, ...runs.value]
    total.value += 1
  } else {
    runs.value = runs.value.map((run) => (run.id === record.id ? record : run))
  }
}

defineExpose({ upsertRun, applyCompleted })

onMounted(() => {
  void load()
})

// 父组件替换了 automation 对象（编辑/开关后）时按新对象重取
watch(
  () => props.automation.id,
  () => {
    void load()
  },
)

// ---- 展示辅助 ----
const cronLabel = computed(() => triggerText(props.automation.trigger, t))

/** 「结果回到对话」的收件方文案：主对话给专名，其余给通用「会话」（都可点击跳过去） */
const deliverTargetLabel = computed(() =>
  props.conversationIsMain
    ? t('automations.deliverTargetMain')
    : t('automations.deliverTargetConversation'),
)

const STATUS_VARIANT: Record<AutomationRunStatus, 'neutral' | 'primary' | 'success' | 'warning' | 'danger'> = {
  queued: 'neutral',
  running: 'primary',
  success: 'success',
  failed: 'danger',
  timeout: 'warning',
  skipped: 'neutral',
}

/** 毫秒 → 人话耗时；null（未结束）返回空串 */
function durationLabel(run: AutomationRunRecord): string {
  if (run.durationMs == null) return ''
  if (run.durationMs < 1000) return t('automations.detail.durationMs', { n: run.durationMs })
  const seconds = run.durationMs / 1000
  if (seconds < 60) {
    const rounded = Math.round(seconds * 10) / 10
    return t('automations.detail.durationSec', { n: rounded })
  }
  // 秒的零头向下取整：四舍五入会进位出「1 分 60 秒」
  const minutes = Math.floor(seconds / 60)
  const rest = Math.floor(seconds % 60)
  return t('automations.detail.durationMinSec', { min: minutes, sec: rest })
}

/** 输出预览截断长度；展开后显示全文（契约截到 64 KiB） */
const OUTPUT_PREVIEW_CHARS = 300

const expandedOutputIds = ref(new Set<string>())

function isOutputExpanded(runId: string): boolean {
  return expandedOutputIds.value.has(runId)
}

function toggleOutput(runId: string): void {
  const next = new Set(expandedOutputIds.value)
  if (next.has(runId)) next.delete(runId)
  else next.add(runId)
  expandedOutputIds.value = next
}

function outputPreview(output: string, runId: string): string {
  if (output.length <= OUTPUT_PREVIEW_CHARS || isOutputExpanded(runId)) return output
  return output.slice(0, OUTPUT_PREVIEW_CHARS) + '…'
}

/** 动作类型 → 人话文本；未知类型按原样回显（契约开放字符串兜底） */
function actionLabel(type: string): string {
  return ['notify', 'create_todo', 'webhook'].includes(type) ? t(`automations.action.${type}`) : type
}
</script>

<template>
  <div class="space-y-4 border-t border-line pt-3" :data-testid="`automation-detail-${automation.id}`">
    <!-- 配置摘要 -->
    <div class="space-y-1" :data-testid="`automation-summary-${automation.id}`">
      <p class="text-12 font-medium text-fg-secondary">{{ t('automations.detail.summaryTitle') }}</p>
      <p class="text-13 text-fg">
        {{ t('automations.detail.agentLine', { name: agentName }) }}
        · {{ t('automations.detail.triggerLine', { summary: cronLabel }) }}
      </p>
      <p class="whitespace-pre-wrap break-words text-13 leading-5 text-fg-secondary">
        {{ t('automations.detail.promptLine', { prompt: automation.prompt }) }}
      </p>
    </div>

    <!-- 「结果回到对话」开关（对话里创建的自动化才有收件会话）：切换即 PATCH -->
    <div
      v-if="automation.conversationId"
      class="flex items-start justify-between gap-4 rounded-card border border-line p-3"
      :data-testid="`automation-deliver-${automation.id}`"
    >
      <span class="min-w-0">
        <Label for="automation-deliver-switch">{{ t('automations.deliverTitle') }}</Label>
        <p class="mt-0.5 text-12 leading-4 text-fg-secondary">
          {{ t('automations.deliverHint') }}
        </p>
        <RouterLink
          :to="`/c/${automation.conversationId}`"
          class="mt-1 inline-flex items-center gap-1 text-12 text-primary hover:underline"
          :data-testid="`automation-deliver-target-${automation.id}`"
        >
          {{ t('automations.deliverTargetPrefix') }}{{ deliverTargetLabel }}
          <Icon name="chevronRight" :size="12" />
        </RouterLink>
      </span>
      <Switch
        id="automation-deliver-switch"
        :model-value="automation.deliverToConversation"
        :disabled="deliverBusy"
        :aria-label="t('automations.deliverTitle')"
        :data-testid="`automation-deliver-switch-${automation.id}`"
        @update:checked="(checked) => emit('toggle-deliver', checked)"
      />
    </div>

    <!-- 操作区 -->
    <div class="flex flex-wrap items-center gap-2">
      <Button
        variant="secondary"
        size="sm"
        :loading="runBusy"
        :data-testid="`automation-run-${automation.id}`"
        @click="emit('run')"
      >
        {{ t('automations.detail.run') }}
      </Button>
      <Button variant="secondary" size="sm" :data-testid="`automation-edit-${automation.id}`" @click="emit('edit')">
        {{ t('automations.detail.edit') }}
      </Button>
      <Button variant="danger" size="sm" :data-testid="`automation-delete-${automation.id}`" @click="emit('delete')">
        {{ t('automations.detail.delete') }}
      </Button>
      <Button
        v-if="automation.trigger.type === 'webhook'"
        variant="secondary"
        size="sm"
        :data-testid="`automation-rotate-${automation.id}`"
        @click="emit('rotate')"
      >
        {{ t('automations.detail.rotate') }}
      </Button>
    </div>

    <!-- 运行记录：倒序 + 加载更多；三态齐全 -->
    <div class="space-y-2">
      <p class="text-12 font-medium text-fg-secondary">{{ t('automations.detail.runsTitle') }}</p>
      <div v-if="loading" class="space-y-2" :data-testid="`automation-runs-loading-${automation.id}`">
        <Skeleton v-for="i in 2" :key="i" class="h-16 w-full" />
      </div>
      <Alert
        v-else-if="listError"
        variant="danger"
        :title="listError"
        :data-testid="`automation-runs-error-${automation.id}`"
      >
        <Button variant="secondary" size="sm" :data-testid="`automation-runs-retry-${automation.id}`" @click="load">
          {{ t('common.retry') }}
        </Button>
      </Alert>
      <p
        v-else-if="runs.length === 0"
        class="text-13 text-fg-placeholder"
        :data-testid="`automation-runs-empty-${automation.id}`"
      >
        {{ t('automations.detail.runsEmpty') }}
      </p>
      <ul v-else class="space-y-2" :data-testid="`automation-runs-${automation.id}`">
        <li
          v-for="run in runs"
          :key="run.id"
          class="space-y-2 rounded-card border border-line p-3"
          :data-testid="`automation-run-${run.id}`"
        >
          <div class="flex flex-wrap items-center gap-2 text-12 text-fg-secondary">
            <Badge :variant="STATUS_VARIANT[run.status]" :data-testid="`run-status-${run.id}`">
              {{ t(`automations.status.${run.status}`) }}
            </Badge>
            <span>{{ t(`automations.runTrigger.${run.triggerType}`) }}</span>
            <span v-if="run.startedAt">{{ formatDateTime(run.startedAt) }}</span>
            <span v-if="durationLabel(run)">{{ durationLabel(run) }}</span>
            <span v-else-if="!run.startedAt">{{ t('automations.detail.notStarted') }}</span>
          </div>

          <p
            v-if="run.errorMessage"
            class="break-words text-13 text-danger"
            :data-testid="`run-error-${run.id}`"
          >
            {{ t('automations.detail.errorLine', { error: run.errorMessage }) }}
          </p>

          <div v-if="run.output" class="space-y-1">
            <p class="text-12 font-medium text-fg-secondary">{{ t('automations.detail.outputLabel') }}</p>
            <p
              class="whitespace-pre-wrap break-words text-13 leading-5 text-fg"
              :data-testid="`run-output-${run.id}`"
            >
              {{ outputPreview(run.output, run.id) }}
            </p>
            <Button
              v-if="run.output.length > OUTPUT_PREVIEW_CHARS"
              variant="ghost"
              size="sm"
              :data-testid="`run-output-toggle-${run.id}`"
              @click="toggleOutput(run.id)"
            >
              {{ isOutputExpanded(run.id) ? t('automations.detail.outputCollapse') : t('automations.detail.outputExpand') }}
            </Button>
          </div>

          <div v-if="run.actionResults && run.actionResults.length > 0" class="space-y-1">
            <p class="text-12 font-medium text-fg-secondary">{{ t('automations.detail.actionResultsLabel') }}</p>
            <ul class="space-y-1">
              <li
                v-for="(result, index) in run.actionResults"
                :key="`${run.id}-${index}`"
                class="flex flex-wrap items-center gap-2 text-12"
                :data-testid="`run-action-${run.id}-${index}`"
              >
                <Icon :name="result.ok ? 'checkCircle' : 'alertCircle'" :size="13" :class="result.ok ? 'text-success' : 'text-danger'" />
                <span class="text-fg">{{ actionLabel(result.type) }}</span>
                <span :class="result.ok ? 'text-success' : 'text-danger'">
                  {{ result.ok ? t('automations.detail.actionOk') : (result.error ?? t(`automations.status.failed`)) }}
                </span>
                <span v-if="result.statusCode != null" class="text-fg-placeholder">HTTP {{ result.statusCode }}</span>
              </li>
            </ul>
          </div>

          <RouterLink
            v-if="run.conversationId"
            :to="`/c/${run.conversationId}`"
            class="inline-flex items-center gap-1 text-13 text-primary hover:underline"
            :data-testid="`run-conversation-${run.id}`"
          >
            {{ t('automations.detail.viewConversation') }}
            <Icon name="chevronRight" :size="13" />
          </RouterLink>
        </li>
      </ul>
      <Button
        v-if="hasMore && !loading"
        variant="secondary"
        size="sm"
        :loading="loadingMore"
        :data-testid="`automation-runs-load-more-${automation.id}`"
        @click="loadMore"
      >
        {{ loadingMore ? t('common.loading') : t('automations.detail.runsLoadMore') }}
      </Button>
    </div>
  </div>
</template>
