<script setup lang="ts">
/**
 * 记账页（P1–P4 / F7）：三个分区用页内标签切换。
 * - 记账：一句话解析（POST /expenses/parse）预填表单，失败保留原文可重试；
 *   提交换算成分（十进制文本，不经浮点），成功后清空金额与备注便于连续记。
 * - 流水：按月（默认本月，本地时区——后端统计口径是 UTC+8，边界日可能差
 *   一两条，已知口径）+ 方向 + 分类筛选，「加载更多」分页，行内编辑与删除。
 * - 统计与预算：见 StatsBudgetCard；分区用 v-if 切换，统计分区每次切入都重新
 *   挂载即拿到写操作后的实时值，选中的月份提升到本页持有，切分区不丢。
 */
import { computed, nextTick, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Card, Dialog, Input, Label, Select, Skeleton, type SelectItemOption } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import { formatDateTime } from '@/lib/datetime'
import {
  apiCreateExpense,
  apiDeleteExpense,
  apiListExpenses,
  apiParseExpenseText,
  apiUpdateExpense,
  categoriesOf,
  type ExpenseDirection,
  type ExpenseItem,
  type ExpenseUpdateInput,
} from '@/api/finance'
import {
  currentMonthKey,
  emptyExpenseForm,
  errorFieldOf,
  formToCreateInput,
  monthRange,
  parseInputToForm,
  validateExpenseForm,
  applyFormPatch,
  categoryIsValid,
  minorToYuanText,
} from '@/components/finance/expenseForm'
import ExpenseFields from '@/components/finance/ExpenseFields.vue'
import ExpenseFormDialog from '@/components/finance/ExpenseFormDialog.vue'
import StatsBudgetCard from '@/components/finance/StatsBudgetCard.vue'

const PAGE_SIZE = 20

/** 「全部」选项的哨兵值：reka-ui 的 SelectItem 不允许空串 value */
const FILTER_ALL = 'all'

const { t } = useI18n()

/** 分类中文名；未知键（新版本后端先行）原样兜底 */
function categoryLabel(direction: ExpenseDirection, category: string): string {
  return categoryIsValid(direction, category)
    ? t(`finance.category.${direction}.${category}`)
    : category
}

// ---- 页内标签 ----
type FinanceTab = 'record' | 'list' | 'stats'
const tab = ref<FinanceTab>('record')
/** 流水数据是否因写操作而过期；切到流水分区时再刷新 */
const listDirty = ref(false)
/** 统计区选中的月份：提升到本页持有，切分区重挂载后选择不丢 */
const statsMonth = ref(currentMonthKey())

function switchTab(next: FinanceTab): void {
  tab.value = next
  if (next === 'list' && listDirty.value && itemsLoaded.value) {
    listDirty.value = false
    void load()
  }
}

/** 统计分区按挂载时传入的月份取数，月份选择因此跨分区保留 */
function onStatsMonth(value: string): void {
  statsMonth.value = value
}

/** 左右方向键在标签间移动（roving tabindex 的页签惯例） */
function onTabKeydown(e: KeyboardEvent): void {
  const delta = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
  if (delta === 0) return
  e.preventDefault()
  const index = tabs.value.findIndex((entry) => entry.value === tab.value)
  const next = tabs.value[(index + delta + tabs.value.length) % tabs.value.length]
  switchTab(next.value)
  document.getElementById(`finance-tab-${next.value}`)?.focus()
}

const tabs = computed(() => [
  { value: 'record', label: t('finance.tabs.record') },
  { value: 'list', label: t('finance.tabs.list') },
  { value: 'stats', label: t('finance.tabs.stats') },
] as Array<{ value: FinanceTab; label: string }>)

// ---- 一句话解析：结果直接预填下面的新建表单 ----
const quickText = ref('')
const parsing = ref(false)
/** 失败时保留原文，就地给「重试 / 手动填写」；提示优先用后端的中文说明 */
const parseFailed = ref(false)
const parseError = ref('')

async function parseQuick(): Promise<void> {
  const text = quickText.value.trim()
  if (!text || parsing.value) return
  parsing.value = true
  parseFailed.value = false
  try {
    const result = await apiParseExpenseText(text)
    createForm.value = parseInputToForm(result)
    // 预填成功说明表单即将被换掉：顺手清掉上一次的提交错误，别让旧红条挂在好表单上方
    createError.value = null
    createErrorField.value = null
  } catch (e) {
    // 解析是模型调用，失败常见且可重试：保留输入原文，就地给重试入口
    parseFailed.value = true
    parseError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    parsing.value = false
  }
}

function dismissParseFailed(): void {
  parseFailed.value = false
}

// ---- 新建表单（内联卡片） ----
const createForm = ref(emptyExpenseForm())
const creating = ref(false)
const createError = ref<string | null>(null)
/** 校验错误要标红的字段；后端错误等无法归类时不标红任何控件，只落错误条 */
const createErrorField = ref<'amount' | 'category' | 'note' | null>(null)

async function submitCreate(): Promise<void> {
  const key = validateExpenseForm(createForm.value)
  createErrorField.value = key ? errorFieldOf(key) : null
  if (key) {
    createError.value = t(key)
    return
  }
  createError.value = null
  creating.value = true
  try {
    await apiCreateExpense(formToCreateInput(createForm.value))
    toast.success(t('finance.createdToast'))
    // 只清金额与备注，方向/分类/时间保留，方便连着记同类账
    createForm.value = { ...createForm.value, amount: '', note: '' }
    listDirty.value = true
  } catch (e) {
    // 后端返回的中文说明就地可读，表单保留可改后重提；错误无法归到具体控件
    createError.value = apiErrorMessage(e, t('common.error'))
    createErrorField.value = null
  } finally {
    creating.value = false
  }
}

// ---- 流水列表 ----
const listMonth = ref(currentMonthKey())
const listDirection = ref<'all' | ExpenseDirection>('all')
/** 分类筛选用哨兵值：reka-ui 的 SelectItem 不允许空串 value */
const listCategory = ref(FILTER_ALL)
const items = ref<ExpenseItem[]>([])
const itemsLoaded = ref(false)
const total = ref(0)
const page = ref(1)
const sumExpense = ref(0)
const sumIncome = ref(0)
const loading = ref(true)
const listError = ref<string | null>(null)
const loadingMore = ref(false)
const hasMore = computed(() => items.value.length < total.value)

/** 请求竞态守卫：切筛选/加载更多并发时只认最新一次的结果 */
let loadSeq = 0

function currentQuery() {
  const range = /^\d{4}-\d{2}$/.test(listMonth.value) ? monthRange(listMonth.value) : null
  return {
    from: range?.from,
    to: range?.to,
    direction: listDirection.value === FILTER_ALL ? undefined : listDirection.value,
    category: listCategory.value === FILTER_ALL ? undefined : listCategory.value,
  }
}

/**
 * 重查流水。silent（编辑/删除后的重查）时保留现有行、不闪骨架，并按当前已
 * 展开的条数取回相应的页数——逐条修改时列表不再整页塌回第一页；合计行与
 * 列表仍以服务端为准。silent 失败只提示、不清空列表。
 */
async function load(options: { silent?: boolean } = {}): Promise<void> {
  const seq = ++loadSeq
  const silent = options.silent === true
  const pages = silent ? Math.max(1, Math.ceil(items.value.length / PAGE_SIZE)) : 1
  if (!silent) loading.value = true
  listError.value = null
  try {
    const query = currentQuery()
    const results = await Promise.all(
      Array.from({ length: pages }, (_, i) =>
        apiListExpenses({ ...query, page: i + 1, pageSize: PAGE_SIZE }),
      ),
    )
    if (seq !== loadSeq) return
    // 多页并行返回按页序拼接（编辑可能让行跨页移动，按 ID 去重）
    const known = new Set<string>()
    const merged: ExpenseItem[] = []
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
    sumExpense.value = last.sum.expenseMinor
    sumIncome.value = last.sum.incomeMinor
    itemsLoaded.value = true
    listDirty.value = false
  } catch (e) {
    if (seq !== loadSeq) return
    if (silent) {
      // 静默重查失败不打断现有列表：保留已展开的行，就地提示即可
      toast.error(apiErrorMessage(e, t('common.error')))
      return
    }
    listError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    if (seq === loadSeq && !silent) loading.value = false
  }
}

async function loadMore(): Promise<void> {
  if (loadingMore.value) return
  // 记下发起时的序号：期间若 load() 因切筛选触发，loadSeq 会推进，
  // 迟到的这一页属于旧筛选，必须整体丢弃而不是追加并覆盖 total/合计
  const seq = loadSeq
  loadingMore.value = true
  try {
    const result = await apiListExpenses({ ...currentQuery(), page: page.value + 1, pageSize: PAGE_SIZE })
    if (seq !== loadSeq) return
    const known = new Set(items.value.map((item) => item.id))
    items.value = [...items.value, ...result.list.filter((item) => !known.has(item.id))]
    total.value = result.total
    page.value = result.page
    sumExpense.value = result.sum.expenseMinor
    sumIncome.value = result.sum.incomeMinor
  } catch (e) {
    // 被切筛选放弃的旧请求失败时不提示：用户早已不看那份列表
    if (seq === loadSeq) toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    loadingMore.value = false
  }
}

async function onListMonth(value: string): Promise<void> {
  if (/^\d{4}-\d{2}$/.test(value)) {
    if (value !== listMonth.value) {
      listMonth.value = value
      void load()
    }
    return
  }
  // 清空/非法值：不发请求，输入框回落到当前筛选的月份保持与列表一致。
  // 先短暂置空再在下个 tick 还原——若直接保持原值，Vue 检测不到 model-value
  // 变化，不会把已经清空的输入框 DOM 纠正回来
  const current = listMonth.value
  listMonth.value = ''
  await nextTick()
  listMonth.value = current
}

function onListDirection(value: unknown): void {
  listDirection.value = value as 'all' | ExpenseDirection
  // 方向变化后原分类可能不属于新方向：落回「全部」，避免发出注定为空的查询
  if (listDirection.value !== FILTER_ALL) {
    const valid = (categoriesOf(listDirection.value) as readonly string[]).includes(listCategory.value)
    if (!valid) listCategory.value = FILTER_ALL
  }
  void load()
}

function onListCategory(value: unknown): void {
  listCategory.value = value as string
  void load()
}

/** 分类筛选选项：选了方向只列该方向，未选方向给两方向并集（other 两边同名） */
const categoryFilterOptions = computed<SelectItemOption[]>(() => {
  const source: Array<{ direction: ExpenseDirection; keys: readonly string[] }> =
    listDirection.value === FILTER_ALL
      ? [
          { direction: 'expense', keys: categoriesOf('expense') },
          { direction: 'income', keys: categoriesOf('income') },
        ]
      : [{ direction: listDirection.value, keys: categoriesOf(listDirection.value) }]
  const seen = new Set<string>()
  const options: SelectItemOption[] = [{ value: FILTER_ALL, label: t('finance.filterAllCategories') }]
  for (const { direction, keys } of source) {
    for (const key of keys) {
      if (seen.has(key)) continue
      seen.add(key)
      options.push({ value: key, label: t(`finance.category.${direction}.${key}`) })
    }
  }
  return options
})

const directionFilterOptions = computed<SelectItemOption[]>(() => [
  { value: 'all', label: t('finance.filterAllDirections') },
  { value: 'expense', label: t('finance.direction.expense') },
  { value: 'income', label: t('finance.direction.income') },
])

/** 行内金额：支出负号红色、收入正号绿色 */
function amountText(item: ExpenseItem): string {
  const sign = item.direction === 'expense' ? '-' : '+'
  return `${sign}${minorToYuanText(item.amountMinor)} ${t('finance.yuan')}`
}

function amountClass(item: ExpenseItem): string {
  return item.direction === 'expense' ? 'text-danger' : 'text-success'
}

function itemSummary(item: ExpenseItem): string {
  return `${categoryLabel(item.direction, item.category)} ${amountText(item)}`
}

// ---- 行内编辑 ----
const editing = ref<ExpenseItem | null>(null)
const editBusy = ref(false)

async function submitEdit(patch: ExpenseUpdateInput): Promise<void> {
  const target = editing.value
  if (!target || editBusy.value) return
  editBusy.value = true
  try {
    await apiUpdateExpense(target.id, patch)
    editing.value = null
    toast.success(t('finance.updatedToast'))
    // 整页重查而不是本地拼补：合计行、total、以及「改后不再符合当前筛选」的
    // 行（如支出列表里改成收入）只有服务端口径能一次给对；静默进行，已展开
    // 的页数与行不塌回骨架
    void load({ silent: true })
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    editBusy.value = false
  }
}

// ---- 删除（二次确认） ----
const deleteTarget = ref<ExpenseItem | null>(null)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteExpense(target.id)
    deleteTarget.value = null
    toast.success(t('finance.deletedToast'))
    // 同编辑：合计行与「共 N 条」跟整页重查走，避免删空后合计还挂着旧值；
    // 静默进行，不收回已展开的页数
    void load({ silent: true })
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

onMounted(() => {
  // 流水与统计都是首次进入页面就取（各自分区有独立加载态），
  // 记账表单是纯本地状态无需预取
  void load()
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6" data-testid="finance-view">
    <div>
      <h1 class="text-20 font-semibold text-fg">{{ t('finance.title') }}</h1>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('finance.subtitle') }}</p>
    </div>

    <!-- 页内标签：roving tabindex + 左右方向键切换 -->
    <div
      class="flex items-center gap-1 rounded-card border border-line bg-panel p-1"
      role="tablist"
      :aria-label="t('finance.tabsLabel')"
      @keydown="onTabKeydown"
    >
      <button
        v-for="entry in tabs"
        :id="`finance-tab-${entry.value}`"
        :key="entry.value"
        type="button"
        role="tab"
        class="h-8 flex-1 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
        :class="
          tab === entry.value
            ? 'bg-primary-soft text-primary'
            : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
        "
        :aria-selected="tab === entry.value"
        :aria-controls="`finance-panel-${entry.value}`"
        :tabindex="tab === entry.value ? 0 : -1"
        :data-testid="`finance-tab-${entry.value}`"
        @click="switchTab(entry.value)"
      >
        {{ entry.label }}
      </button>
    </div>

    <!-- 记账 -->
    <div
      v-if="tab === 'record'"
      id="finance-panel-record"
      role="tabpanel"
      :aria-labelledby="'finance-tab-record'"
      class="space-y-5"
    >
      <!-- 一句话解析：成功后直接预填下面的表单 -->
      <Card class="space-y-2 p-4">
        <form class="flex flex-wrap items-center gap-2" @submit.prevent="parseQuick">
          <div class="relative min-w-56 flex-1">
            <Icon
              name="sparkles"
              :size="14"
              class="pointer-events-none absolute left-2.5 top-1/2 z-10 -translate-y-1/2 text-fg-placeholder"
            />
            <Input
              v-model="quickText"
              type="text"
              class="pl-8"
              :placeholder="t('finance.quickPlaceholder')"
              :aria-label="t('finance.quickLabel')"
              maxlength="500"
              data-testid="finance-quick-input"
            />
          </div>
          <Button
            variant="secondary"
            size="sm"
            :loading="parsing"
            :disabled="!quickText.trim()"
            data-testid="finance-quick-parse"
            type="submit"
          >
            {{ t('finance.quickParse') }}
          </Button>
        </form>
        <Alert
          v-if="parseFailed"
          variant="warning"
          :title="parseError || t('finance.parseFailed')"
          data-testid="finance-parse-failed"
        >
          <div class="flex gap-2 pt-1">
            <Button variant="secondary" size="sm" data-testid="finance-parse-retry" @click="parseQuick">
              {{ t('common.retry') }}
            </Button>
            <Button variant="ghost" size="sm" data-testid="finance-parse-manual" @click="dismissParseFailed">
              {{ t('finance.parseManual') }}
            </Button>
          </div>
        </Alert>
      </Card>

      <Card class="p-4" data-testid="finance-create-card">
        <form class="space-y-4" @submit.prevent="submitCreate">
          <ExpenseFields
            :form="createForm"
            prefix="expense-create"
            :invalid-amount="createErrorField === 'amount'"
            :invalid-category="createErrorField === 'category'"
            :invalid-note="createErrorField === 'note'"
            @change="applyFormPatch(createForm, $event)"
          />
          <Alert v-if="createError" variant="danger" :title="createError" data-testid="finance-create-error" />
          <div class="flex justify-end">
            <Button type="submit" :loading="creating" data-testid="finance-create-submit">
              {{ t('finance.create') }}
            </Button>
          </div>
        </form>
      </Card>
    </div>

    <!-- 流水 -->
    <div
      v-else-if="tab === 'list'"
      id="finance-panel-list"
      role="tabpanel"
      :aria-labelledby="'finance-tab-list'"
      class="space-y-5"
    >
      <Card class="space-y-3 p-4">
        <div class="grid gap-3 sm:grid-cols-3">
          <div class="space-y-1">
            <Label for="finance-list-month">{{ t('finance.monthLabel') }}</Label>
            <Input
              id="finance-list-month"
              :model-value="listMonth"
              type="month"
              :aria-label="t('finance.monthLabel')"
              data-testid="finance-list-month"
              @update:model-value="onListMonth"
            />
          </div>
          <div class="space-y-1">
            <Label>{{ t('finance.fieldDirection') }}</Label>
            <!-- Select 的 attrs 落不到 reka-ui 触发器上，可访问名称走 aria-label，Label 不挂 for -->
            <Select
              :model-value="listDirection"
              :items="directionFilterOptions"
              :aria-label="t('finance.fieldDirection')"
              @update:model-value="onListDirection"
            />
          </div>
          <div class="space-y-1">
            <Label>{{ t('finance.fieldCategory') }}</Label>
            <Select
              :model-value="listCategory"
              :items="categoryFilterOptions"
              :aria-label="t('finance.fieldCategory')"
              @update:model-value="onListCategory"
            />
          </div>
        </div>
        <p class="text-12 text-fg-placeholder" data-testid="finance-list-sum">
          {{
            t('finance.sumLine', {
              expense: `${minorToYuanText(sumExpense)} ${t('finance.yuan')}`,
              income: `${minorToYuanText(sumIncome)} ${t('finance.yuan')}`,
            })
          }}
        </p>
      </Card>

      <!-- 三态：加载 / 失败重试 / 空态 -->
      <div v-if="loading" class="space-y-2" data-testid="finance-list-loading">
        <Skeleton v-for="i in 4" :key="i" class="h-14 w-full" />
      </div>
      <Alert v-else-if="listError" variant="danger" :title="listError" data-testid="finance-list-error">
        <Button variant="secondary" size="sm" data-testid="finance-list-retry" @click="load">
          {{ t('common.retry') }}
        </Button>
      </Alert>

      <template v-else-if="items.length > 0">
        <ul class="space-y-2" data-testid="finance-list">
          <li v-for="item in items" :key="item.id" :data-testid="`finance-item-${item.id}`">
            <Card class="p-3">
              <div class="flex items-center gap-3">
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-14 font-medium text-fg">
                      {{ categoryLabel(item.direction, item.category) }}
                    </span>
                    <span class="text-12 text-fg-placeholder">{{ formatDateTime(item.occurredAt) }}</span>
                  </div>
                  <p v-if="item.note" class="mt-0.5 truncate text-13 text-fg-secondary">
                    {{ item.note }}
                  </p>
                </div>
                <span class="shrink-0 text-14 font-semibold tabular-nums" :class="amountClass(item)">
                  {{ amountText(item) }}
                </span>
                <div class="flex shrink-0 items-center gap-1">
                  <Button
                    variant="ghost"
                    size="sm"
                    :aria-label="t('common.edit')"
                    :data-testid="`finance-edit-${item.id}`"
                    @click="editing = item"
                  >
                    <Icon name="pencil" :size="14" />
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    :aria-label="t('common.delete')"
                    :data-testid="`finance-delete-${item.id}`"
                    @click="deleteTarget = item"
                  >
                    <Icon name="trash" :size="14" />
                  </Button>
                </div>
              </div>
            </Card>
          </li>
        </ul>

        <div class="flex items-center justify-between text-13 text-fg-secondary">
          <span>{{ t('finance.total', { count: total }) }}</span>
          <Button
            v-if="hasMore"
            variant="secondary"
            size="sm"
            :loading="loadingMore"
            data-testid="finance-load-more"
            @click="loadMore"
          >
            {{ loadingMore ? t('common.loading') : t('finance.loadMore') }}
          </Button>
        </div>
      </template>

      <Card v-else class="space-y-3 p-6 text-center" data-testid="finance-list-empty">
        <Icon name="wallet" :size="28" class="mx-auto text-fg-placeholder" />
        <p class="text-14 font-medium text-fg">{{ t('finance.emptyTitle') }}</p>
        <p class="mx-auto max-w-xl text-13 leading-6 text-fg-secondary">{{ t('finance.emptyBody') }}</p>
        <Button data-testid="finance-empty-record" @click="switchTab('record')">
          {{ t('finance.create') }}
        </Button>
      </Card>
    </div>

    <!-- 统计与预算 -->
    <div
      v-else
      id="finance-panel-stats"
      role="tabpanel"
      :aria-labelledby="'finance-tab-stats'"
      class="space-y-5"
    >
      <StatsBudgetCard :month="statsMonth" @update:month="onStatsMonth" />
    </div>
  </div>

  <!-- 对话框放布局壳内：Teleport 到 body，Esc 只关对话框（reka-ui 行为），不影响生成停止 -->
  <Teleport to="body">
    <ExpenseFormDialog
      :open="editing != null"
      :item="editing"
      :title="t('finance.editTitle')"
      :busy="editBusy"
      @update:open="(v) => (!v ? (editing = null) : null)"
      @submit="submitEdit"
    />

    <!-- 删除流水：二次确认 -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('finance.deleteTitle')"
      :description="deleteTarget ? t('finance.deleteBody', { summary: itemSummary(deleteTarget) }) : ''"
      @update:open="(v) => !v && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="finance-delete-confirm">
        <Button variant="secondary" :disabled="deleteBusy" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="finance-delete-confirm-button" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </div>
    </Dialog>
  </Teleport>
</template>
