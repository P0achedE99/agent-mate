<script setup lang="ts">
/**
 * 待办页（H5）：筛选（未完成/已完成/全部）、一句话解析填表、新建/编辑、
 * 完成/重开、延后、删除。列表按接口默认排序（提醒时间升序），分页用
 * 「加载更多」。时间一律按浏览器本地时区展示（toLocaleString），不硬编码格式。
 * 延后口径与后端一致：POST /tasks/{id}/snooze 推后 N 分钟，只有设了提醒
 * 时间的进行中任务可延后（没有提醒时间的任务后端会 422，前端直接不给入口）。
 */
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiCompleteTask,
  apiCreateTask,
  apiDeleteTask,
  apiListTasks,
  apiParseTask,
  apiReopenTask,
  apiSnoozeTask,
  apiUpdateTask,
  type TaskCreateInput,
  type TaskItem,
  type TaskStatus,
} from '@/api/todos'
import TaskFormDialog from '@/components/todos/TaskFormDialog.vue'
import {
  emptyTaskForm,
  taskInputToForm,
  taskInputToUpdatePatch,
  taskItemToForm,
  type TaskFormState,
} from '@/components/todos/taskForm'

const PAGE_SIZE = 20

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

// ---- 列表状态 ----
type StatusFilter = Exclude<TaskStatus, 'cancelled'> | 'all'
const statusFilter = ref<StatusFilter>('pending')
const items = ref<TaskItem[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = computed(() => items.value.length < total.value)

/** 请求竞态守卫：切筛选/加载更多并发时只认最新一次的结果 */
let loadSeq = 0

/**
 * 本地移除（删除/完成后移出筛选）会让服务端的分页窗口前移：记下自上次成功
 * 取数以来移除的条数，「加载更多」时从 page − floor(移除数 / 每页条数) 起重取
 * 到当前页，靠已知 ID 去重补齐被顶进来的条目。位移超过一页时只重取一页补
 * 不回来，所以记条数而不是布尔标志；请求失败不清账，下一次仍按漂移口径重取。
 */
let removedSinceFetch = 0

async function load(): Promise<void> {
  const seq = ++loadSeq
  loading.value = true
  listError.value = null
  try {
    const result = await apiListTasks({
      status: statusFilter.value,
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
  // 与 load() 共用竞态守卫：切筛选后晚到的「加载更多」响应必须丢弃，
  // 否则旧筛选的条目会追加进新列表，页码也会错位
  const seq = loadSeq
  loadingMore.value = true
  try {
    // 漂移补偿：有移除时从被移除条数覆盖到的第一页起重取到当前页，一次补回
    // 全部被顶进来的条目（位移超过一页时只重取一页补不回来）；无移除时照常
    // 取下一页
    const drift = removedSinceFetch
    const driftPages = Math.floor(drift / PAGE_SIZE)
    const firstPage = drift > 0 ? Math.max(1, page.value - driftPages) : page.value + 1
    const lastPage = drift > 0 ? page.value : page.value + 1
    const results = await Promise.all(
      Array.from({ length: lastPage - firstPage + 1 }, (_, i) =>
        apiListTasks({
          status: statusFilter.value,
          page: firstPage + i,
          pageSize: PAGE_SIZE,
        }),
      ),
    )
    if (seq !== loadSeq) return
    const known = new Set(items.value.map((task) => task.id))
    const merged = [...items.value]
    for (const result of results) {
      for (const task of result.list) {
        if (known.has(task.id)) continue
        known.add(task.id)
        merged.push(task)
      }
    }
    items.value = merged
    const last = results[results.length - 1]!
    total.value = last.total
    page.value = last.page
    // 成功才清账：发起后在途的新移除仍留在账上，下一次继续按漂移口径重取
    removedSinceFetch -= drift
  } catch (e) {
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    // 不看 seq：晚到的响应也要释放标志，否则切换后按钮永远转圈
    loadingMore.value = false
  }
}

function setStatusFilter(value: unknown): void {
  statusFilter.value = value as StatusFilter
  void load()
}

// ---- 一句话解析：结果填进新建表单，失败给可重试的提示 ----
const quickText = ref('')
const parsing = ref(false)
/** 最近一次失败时保留原文，重试按钮直接复用，不用用户重打一遍 */
const parseFailed = ref(false)

async function parseQuick(): Promise<void> {
  const text = quickText.value.trim()
  if (!text || parsing.value) return
  parsing.value = true
  parseFailed.value = false
  try {
    const result = await apiParseTask(text)
    // 解析不出标题时后端返回空串：把用户刚输入的原句预填进标题（超长截断），
    // 不让这句话凭空消失
    openCreate(taskInputToForm(result, text))
  } catch {
    // 解析是模型调用，失败常见且可重试：保留输入原文，就地给重试入口
    parseFailed.value = true
  } finally {
    parsing.value = false
  }
}

// ---- 新建/编辑表单 ----
const formOpen = ref(false)
const formBusy = ref(false)
const editingId = ref<string | null>(null)
/** 被编辑的任务原值：产出最小 patch 用（全字段提交会把原值带秒的时间截成 0） */
const editingTask = ref<TaskItem | null>(null)
const formInitial = ref<TaskFormState>(emptyTaskForm())

function openCreate(initial: TaskFormState = emptyTaskForm()): void {
  editingId.value = null
  editingTask.value = null
  formInitial.value = initial
  formOpen.value = true
}

function openEdit(task: TaskItem): void {
  editingId.value = task.id
  editingTask.value = task
  formInitial.value = taskItemToForm(task)
  formOpen.value = true
}

const formTitle = computed(() =>
  editingId.value ? t('todos.editTitle') : t('todos.createTitle'),
)

async function submitForm(input: TaskCreateInput): Promise<void> {
  formBusy.value = true
  try {
    if (editingId.value) {
      const patch = editingTask.value
        ? taskInputToUpdatePatch(input, editingTask.value)
        : null
      // 没有任何改动就不发请求（空 patch 后端会 422），直接关对话框
      if (patch && Object.keys(patch).length > 0) {
        const updated = await apiUpdateTask(editingId.value, patch)
        replaceTask(updated)
        toast.success(t('todos.updatedToast'))
      }
    } else {
      await apiCreateTask(input)
      toast.success(t('todos.createdToast'))
      // 清空一句话输入：否则关掉对话框再点「帮我填好」会重复建一条相同的
      quickText.value = ''
      // 服务端有自己的排序（提醒时间升序），新建后整页重拉比本地插队更可靠
      await load()
    }
    formOpen.value = false
  } catch (e) {
    // 表单仍开着：后端返回的中文说明就地可读，直接改即可
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    formBusy.value = false
  }
}

/** 与服务端一致的排序口径（见 api/todos.ts 契约注释）：提醒时间升序、
 * 无提醒靠后、再按创建时间。本地改动时间字段后按它重排，保持与服务端一致 */
function compareServerOrder(a: TaskItem, b: TaskItem): number {
  const at = a.remindAt ? new Date(a.remindAt).getTime() : Number.POSITIVE_INFINITY
  const bt = b.remindAt ? new Date(b.remindAt).getTime() : Number.POSITIVE_INFINITY
  if (at !== bt) return at - bt
  return new Date(a.createdAt).getTime() - new Date(b.createdAt).getTime()
}

/** 任务更新后回写列表；不再匹配当前筛选（如「未完成」里被完成）时移除 */
function replaceTask(task: TaskItem): void {
  const index = items.value.findIndex((item) => item.id === task.id)
  if (index === -1) return
  if (!matchesFilter(task)) {
    items.value.splice(index, 1)
    total.value = Math.max(0, total.value - 1)
    removedSinceFetch += 1
    return
  }
  items.value.splice(index, 1, task)
  // 延后/编辑可能改了提醒时间：按服务端排序口径本地重排，不原位滞留
  items.value.sort(compareServerOrder)
}

function matchesFilter(task: TaskItem): boolean {
  if (statusFilter.value === 'all') return true
  return task.status === statusFilter.value
}

// ---- 完成 / 重开 / 延后 ----
const togglingId = ref<string | null>(null)

async function toggleDone(task: TaskItem): Promise<void> {
  if (togglingId.value) return
  togglingId.value = task.id
  try {
    const updated =
      task.status === 'pending'
        ? await apiCompleteTask(task.id)
        : await apiReopenTask(task.id)
    replaceTask(updated)
    toast.success(t(updated.status === 'done' ? 'todos.completedToast' : 'todos.reopenedToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    togglingId.value = null
  }
}

/** 可延后 = 进行中且设了提醒时间（没有提醒时间的任务后端按 422 拒绝） */
function canSnooze(task: TaskItem): boolean {
  return task.status === 'pending' && task.remindAt != null
}

const snoozeTarget = ref<TaskItem | null>(null)
const snoozeBusy = ref(false)

/** 延后档位（分钟）：覆盖「稍后再说」到「下周再说」的常用间隔，上限 7 天与契约一致 */
const SNOOZE_OPTIONS = [10, 60, 1440, 4320]

async function snooze(minutes: number): Promise<void> {
  const target = snoozeTarget.value
  if (!target || snoozeBusy.value) return
  snoozeBusy.value = true
  try {
    const updated = await apiSnoozeTask(target.id, minutes)
    replaceTask(updated)
    snoozeTarget.value = null
    toast.success(t('todos.snoozedToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    snoozeBusy.value = false
  }
}

// ---- 删除（二次确认） ----
const deleteTarget = ref<TaskItem | null>(null)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteTask(target.id)
    const index = items.value.findIndex((item) => item.id === target.id)
    if (index !== -1) {
      items.value.splice(index, 1)
      total.value = Math.max(0, total.value - 1)
      removedSinceFetch += 1
    }
    deleteTarget.value = null
    toast.success(t('todos.deletedToast'))
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

// ---- 展示辅助 ----
/** 已过期未完成：进行中且到期时间已过（本地时区比较） */
function isOverdue(task: TaskItem): boolean {
  if (task.status !== 'pending' || !task.dueAt) return false
  const time = new Date(task.dueAt).getTime()
  return Number.isFinite(time) && time < Date.now()
}

/** 重复规则一行摘要；空规则返回空串 */
function repeatSummary(task: TaskItem): string {
  const rule = task.repeatRule
  if (!rule) return ''
  const freq = rule.interval > 1
    ? t('todos.repeat.every', { n: rule.interval, unit: t(`todos.repeat.unit.${rule.freq}`) })
    : t(`todos.repeat.${rule.freq}`)
  if (rule.until) return `${freq} · ${t('todos.repeat.untilPrefix')} ${formatDateTime(rule.until)}`
  if (rule.count != null) return `${freq} · ${t('todos.repeat.countPrefix', { n: rule.count })}`
  return freq
}

const filterOptions = computed(() => [
  { value: 'pending', label: t('todos.filter.pending') },
  { value: 'done', label: t('todos.filter.done') },
  { value: 'all', label: t('todos.filter.all') },
])

function sourceLabel(task: TaskItem): string | null {
  if (task.source === 'manual') return null
  return t(`todos.source.${task.source}`)
}

// ---- 命令面板「新建待办」意图：带 ?new=1 落到本页时直接打开新建对话框 ----
function consumeNewIntent(): void {
  if (route.query.new == null) return
  // 对话框已开着（如正在编辑）时忽略新建意图，只消费参数：把编辑表单换成
  // 新建语义后提交，会把正在编辑的任务改掉，还会新建出一条重复任务
  if (!formOpen.value) openCreate()
  // 用掉意图参数：刷新或后退时不得再次弹出
  const query = { ...route.query }
  delete (query as Record<string, unknown>).new
  void router.replace({ query })
}

onMounted(() => {
  void load()
  consumeNewIntent()
})

watch(
  () => route.query.new,
  () => consumeNewIntent(),
)
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="todos-view">
    <div class="flex items-start justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('todos.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('todos.subtitle') }}</p>
      </div>
      <Button data-testid="todos-create" @click="openCreate()">
        <Icon name="plus" :size="16" />
        {{ t('todos.create') }}
      </Button>
    </div>

    <!-- 一句话解析：成功后打开预填好的新建表单，也可以不解析直接手填 -->
    <Card class="space-y-2 p-4">
      <form class="flex flex-wrap items-center gap-2" @submit.prevent="parseQuick">
        <div class="relative min-w-56 flex-1">
          <Icon
            name="sparkles"
            :size="14"
            class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
          />
          <input
            v-model="quickText"
            type="text"
            class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
            :placeholder="t('todos.quickPlaceholder')"
            :aria-label="t('todos.quickLabel')"
            maxlength="500"
            data-testid="todos-quick-input"
          />
        </div>
        <Button
          variant="secondary"
          size="sm"
          :loading="parsing"
          :disabled="!quickText.trim()"
          data-testid="todos-quick-parse"
          type="submit"
        >
          {{ t('todos.quickParse') }}
        </Button>
      </form>
      <Alert
        v-if="parseFailed"
        variant="warning"
        :title="t('todos.parseFailed')"
        data-testid="todos-parse-failed"
      >
        <div class="flex gap-2 pt-1">
          <Button variant="secondary" size="sm" data-testid="todos-parse-retry" @click="parseQuick">
            {{ t('common.retry') }}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            data-testid="todos-parse-manual"
            @click="parseFailed = false; openCreate()"
          >
            {{ t('todos.parseManual') }}
          </Button>
        </div>
      </Alert>
    </Card>

    <!-- 筛选：同一时刻可多选语义上更贴切的是切换按钮组（aria-pressed），不是页签 -->
    <div
      class="flex items-center gap-1 rounded-card border border-line bg-panel p-1"
      role="group"
      :aria-label="t('todos.filterLabel')"
    >
      <button
        v-for="option in filterOptions"
        :key="option.value"
        type="button"
        class="h-8 flex-1 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          statusFilter === option.value
            ? 'bg-primary-soft text-primary'
            : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
        "
        :aria-pressed="statusFilter === option.value"
        :data-testid="`todos-filter-${option.value}`"
        @click="setStatusFilter(option.value)"
      >
        {{ option.label }}
      </button>
    </div>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <div v-if="loading" class="space-y-2" data-testid="todos-loading">
      <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
    </div>
    <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="todos-error">
      <Button variant="secondary" size="sm" data-testid="todos-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <template v-else-if="items.length > 0">
      <ul class="space-y-2" data-testid="todos-list">
        <li
          v-for="task in items"
          :key="task.id"
          :data-testid="`todo-item-${task.id}`"
        >
          <Card class="p-4">
            <div class="flex items-start gap-3">
              <!-- 完成/重开：圆圈勾选钮，语义是切换完成状态；已取消用灰色叉、
                   与已完成的绿色对勾区分开（同为「非进行中」但含义不同） -->
              <button
                type="button"
                class="mt-0.5 inline-flex size-6 shrink-0 items-center justify-center rounded-full border outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
                :class="
                  task.status === 'pending'
                    ? 'border-line text-fg-placeholder hover:border-primary hover:text-primary'
                    : task.status === 'cancelled'
                      ? 'border-line bg-panel-secondary text-fg-placeholder'
                      : 'border-success bg-success-soft text-success'
                "
                :aria-label="
                  task.status === 'pending' ? t('todos.complete') : t('todos.reopen')
                "
                :data-testid="`todo-toggle-${task.id}`"
                @click="toggleDone(task)"
              >
                <Icon
                  :name="
                    task.status === 'pending'
                      ? 'check'
                      : task.status === 'cancelled'
                        ? 'x'
                        : 'checkCircle'
                  "
                  :size="14"
                />
              </button>

              <div class="min-w-0 flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <p
                    class="min-w-0 truncate text-14 font-medium"
                    :class="task.status === 'pending' ? 'text-fg' : 'text-fg-secondary line-through'"
                  >
                    {{ task.title }}
                  </p>
                  <Badge v-if="isOverdue(task)" variant="danger" :data-testid="`todo-overdue-${task.id}`">
                    {{ t('todos.overdueBadge') }}
                  </Badge>
                  <Badge v-if="task.status === 'done'" variant="success">
                    {{ t('todos.doneBadge') }}
                  </Badge>
                  <Badge v-if="task.status === 'cancelled'" variant="neutral">
                    {{ t('todos.cancelledBadge') }}
                  </Badge>
                  <Badge v-if="task.deliveryStatus === 'failed'" variant="warning">
                    {{ t('todos.deliveryFailedBadge') }}
                  </Badge>
                  <Badge v-if="sourceLabel(task)" variant="neutral">{{ sourceLabel(task) }}</Badge>
                </div>
                <p v-if="task.notes" class="mt-1 truncate text-13 text-fg-secondary">
                  {{ task.notes }}
                </p>
                <div class="mt-1.5 flex flex-wrap gap-x-4 gap-y-0.5 text-12 text-fg-placeholder">
                  <span v-if="task.dueAt" :data-testid="`todo-due-${task.id}`">
                    {{ t('todos.duePrefix') }} {{ formatDateTime(task.dueAt) }}
                  </span>
                  <span v-if="task.remindAt" :data-testid="`todo-remind-${task.id}`">
                    {{ t('todos.remindPrefix') }} {{ formatDateTime(task.remindAt) }}
                  </span>
                  <span v-if="repeatSummary(task)">{{ repeatSummary(task) }}</span>
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                <Button
                  v-if="canSnooze(task)"
                  variant="ghost"
                  size="sm"
                  :aria-label="t('todos.snooze')"
                  :data-testid="`todo-snooze-${task.id}`"
                  @click="snoozeTarget = task"
                >
                  {{ t('todos.snooze') }}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  :aria-label="t('common.edit')"
                  :data-testid="`todo-edit-${task.id}`"
                  @click="openEdit(task)"
                >
                  <Icon name="pencil" :size="14" />
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  :aria-label="t('common.delete')"
                  :data-testid="`todo-delete-${task.id}`"
                  @click="deleteTarget = task"
                >
                  <Icon name="trash" :size="14" />
                </Button>
              </div>
            </div>
          </Card>
        </li>
      </ul>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('todos.total', { count: total }) }}</span>
        <Button
          v-if="hasMore"
          variant="secondary"
          size="sm"
          :loading="loadingMore"
          data-testid="todos-load-more"
          @click="loadMore"
        >
          {{ loadingMore ? t('common.loading') : t('todos.loadMore') }}
        </Button>
      </div>
    </template>

    <Card v-else class="space-y-3 p-6 text-center" data-testid="todos-empty">
      <Icon name="checkCircle" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="text-14 font-medium text-fg">
        {{
          statusFilter === 'done'
            ? t('todos.emptyDoneTitle')
            : t('todos.emptyTitle')
        }}
      </p>
      <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">
        {{ statusFilter === 'done' ? t('todos.emptyDoneBody') : t('todos.emptyBody') }}
      </p>
      <Button
        v-if="statusFilter !== 'done'"
        data-testid="todos-empty-create"
        @click="openCreate()"
      >
        {{ t('todos.create') }}
      </Button>
    </Card>

    <!-- 新建 / 编辑表单 -->
    <TaskFormDialog
      :open="formOpen"
      :initial="formInitial"
      :title="formTitle"
      :submit-label="editingId ? t('common.save') : t('todos.create')"
      :busy="formBusy"
      @update:open="formOpen = $event"
      @submit="submitForm"
    />

    <!-- 延后：选一个常用间隔，推后提醒（有到期时间时后端会一起推后） -->
    <Dialog
      :open="snoozeTarget != null"
      :title="t('todos.snoozeTitle')"
      :description="snoozeTarget ? t('todos.snoozeDescription', { title: snoozeTarget.title }) : ''"
      @update:open="(v) => !v && (snoozeTarget = null)"
    >
      <div class="grid grid-cols-2 gap-2" data-testid="todos-snooze-options">
        <Button
          v-for="minutes in SNOOZE_OPTIONS"
          :key="minutes"
          variant="secondary"
          :loading="snoozeBusy"
          :data-testid="`todo-snooze-option-${minutes}`"
          @click="snooze(minutes)"
        >
          {{ t(`todos.snoozeOption.${minutes}`) }}
        </Button>
      </div>
    </Dialog>

    <!-- 删除：二次确认 -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('todos.deleteTitle')"
      :description="deleteTarget ? t('todos.deleteBody', { title: deleteTarget.title }) : ''"
      @update:open="(v) => !v && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="todos-delete-confirm">
        <Button variant="secondary" :disabled="deleteBusy" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="todos-delete-confirm-button" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
