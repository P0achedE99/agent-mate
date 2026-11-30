<script setup lang="ts">
/**
 * 统计与预算区（P4 / F7 预算部分）：
 * - 月度统计：月份选择器（本地时区，默认本月，选中值由父组件持有）、
 *   总支出 / 总收入 / 结余、分类占比横向条形（不引图表库）；
 * - 预算：月度总预算与支出分类预算的新建 / 改额度 / 删除，进度条与超支提示。
 *   已用与进度是后端返回的当前周期实时值（预算按月生效，与上面选的统计月份
 *   无关）；提醒档位用后端默认值（契约允许改，这里先不给编辑入口）。
 */
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Input, Label, Select, Skeleton, type SelectItemOption } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiErrorMessage } from '@/lib/api-error'
import {
  EXPENSE_CATEGORIES,
  apiCreateBudget,
  apiDeleteBudget,
  apiGetFinanceStats,
  apiListBudgets,
  apiUpdateBudget,
  type BudgetItem,
  type FinanceStats,
} from '@/api/finance'
import {
  addMonths,
  categoryIsValid,
  currentMonthKey,
  minorToYuanText,
  yuanTextToMinor,
} from './expenseForm'

const props = defineProps<{
  /** 统计月份（YYYY-MM），由父组件持有：本区随页内标签挂载/卸载，月份选择不能跟着丢 */
  month: string
}>()

const emit = defineEmits<{ 'update:month': [string] }>()

const { t } = useI18n()

/** 分 → 「x.xx」文本；展示时在模板里接「元」单位文案 */
function money(minor: number): string {
  return minorToYuanText(minor)
}

// ---- 月度统计 ----
const statsLoading = ref(true)
const statsError = ref<string | null>(null)
const stats = ref<FinanceStats | null>(null)

let statsSeq = 0

/** 显式传入月份：emit 之后父组件的 prop 还没流回来，同步读 props.month 拿到的是旧值 */
async function loadStats(month: string): Promise<void> {
  const seq = ++statsSeq
  statsLoading.value = true
  statsError.value = null
  try {
    const result = await apiGetFinanceStats(month)
    if (seq !== statsSeq) return
    stats.value = result
  } catch (e) {
    if (seq !== statsSeq) return
    statsError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    if (seq === statsSeq) statsLoading.value = false
  }
}

function shiftMonth(delta: number): void {
  // 月份缺失（理论上来不到，输入框清空会立即回落）时兜底到本月，避免
  // addMonths 产出 NaN-NaN 并发出注定无效的查询
  const base = /^\d{4}-\d{2}$/.test(props.month) ? props.month : currentMonthKey()
  const next = addMonths(base, delta)
  emit('update:month', next)
  void loadStats(next)
}

/** 输入框的显示值：跟随父组件持有的月份，另承载「清空后短暂置空」的过渡态 */
const monthText = ref(props.month)
watch(
  () => props.month,
  (value) => (monthText.value = value),
)

async function onMonthInput(value: string): Promise<void> {
  if (/^\d{4}-\d{2}$/.test(value)) {
    if (value !== props.month) {
      emit('update:month', value)
      void loadStats(value)
    }
    return
  }
  // 清空/非法值：不发请求，输入框回落到当前选中的月份（月份缺失时兜底到
  // 本月）。先短暂置空再在下个 tick 还原——若直接保持原值，Vue 检测不到
  // model-value 变化，不会把已经清空的输入框 DOM 纠正回来
  monthText.value = ''
  await nextTick()
  monthText.value = /^\d{4}-\d{2}$/.test(props.month) ? props.month : currentMonthKey()
}

/** 结余 = 收入 − 支出，可为负 */
const balanceMinor = computed(() =>
  stats.value ? stats.value.incomeTotalMinor - stats.value.expenseTotalMinor : 0,
)

const balancePositive = computed(() => balanceMinor.value >= 0)

interface CategoryBar {
  key: string
  label: string
  totalMinor: number
  count: number
  /** 占该方向当月合计的百分比（0–100，一位小数）；条形宽度用同一口径，
   *  不按两方向的最大值再归一——收支悬殊时会让两边长度与百分比对不上 */
  percent: number
  income: boolean
}

const categoryBars = computed<CategoryBar[]>(() => {
  const data = stats.value
  if (!data) return []
  return data.byCategory.map((row) => {
    const directionTotal =
      row.direction === 'income' ? data.incomeTotalMinor : data.expenseTotalMinor
    const label = categoryIsValid(row.direction as 'expense' | 'income', row.category)
      ? t(`finance.category.${row.direction}.${row.category}`)
      : row.category
    return {
      key: `${row.direction}:${row.category}`,
      label,
      totalMinor: row.totalMinor,
      count: row.count,
      percent: directionTotal > 0 ? (row.totalMinor / directionTotal) * 100 : 0,
      income: row.direction === 'income',
    }
  })
})

const statsEmpty = computed(
  () =>
    stats.value !== null &&
    stats.value.expenseTotalMinor === 0 &&
    stats.value.incomeTotalMinor === 0 &&
    stats.value.byCategory.length === 0,
)

// ---- 预算列表 ----
const budgetsLoading = ref(true)
const budgetsError = ref<string | null>(null)
const budgets = ref<BudgetItem[]>([])

async function loadBudgets(): Promise<void> {
  budgetsLoading.value = true
  budgetsError.value = null
  try {
    budgets.value = await apiListBudgets()
  } catch (e) {
    budgetsError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    budgetsLoading.value = false
  }
}

/** 预算行的范围名：总预算或支出分类中文名（未知键原样兜底） */
function budgetScopeLabel(budget: BudgetItem): string {
  if (budget.category === null) return t('finance.budgetTotalScope')
  return categoryIsValid('expense', budget.category)
    ? t(`finance.category.expense.${budget.category}`)
    : budget.category
}

/** 进度条宽度按 100% 封顶（超支后不再变宽），文案里仍显示真实百分比 */
function usageWidth(budget: BudgetItem): number {
  return Math.min(100, budget.usage * 100)
}

function usagePercent(budget: BudgetItem): number {
  return Math.round(budget.usage * 100)
}

/** 接近上限 = 已达最高提醒档位（后端默认 0.8）但还没超支 */
function isNearLimit(budget: BudgetItem): boolean {
  const threshold = budget.alertThresholds.length > 0 ? Math.max(...budget.alertThresholds) : 0.8
  return budget.usage < 1 && budget.usage >= threshold
}

function isOverLimit(budget: BudgetItem): boolean {
  return budget.usage >= 1
}

// ---- 新建预算 ----
const budgetScope = ref<string>('total')
const budgetAmount = ref('')
const budgetCreating = ref(false)
const budgetFormError = ref<string | null>(null)

const scopeOptions = computed<SelectItemOption[]>(() => [
  { value: 'total', label: t('finance.budgetTotalScope') },
  ...EXPENSE_CATEGORIES.map((key) => ({
    value: key,
    label: t(`finance.category.expense.${key}`),
  })),
])

async function createBudget(): Promise<void> {
  const minor = yuanTextToMinor(budgetAmount.value)
  if (minor === null) {
    budgetFormError.value = t('finance.errorBudgetAmount')
    return
  }
  budgetFormError.value = null
  budgetCreating.value = true
  try {
    await apiCreateBudget({
      period: 'month',
      category: budgetScope.value === 'total' ? null : budgetScope.value,
      limitMinor: minor,
    })
    budgetAmount.value = ''
    toast.success(t('finance.budgetCreatedToast'))
    // 只重查预算：概览卡与分类条形不依赖预算数据，重查统计只会让它们闪一次骨架
    await loadBudgets()
  } catch (e) {
    // 重复创建（409/13503）等后端中文说明直接展示，提示改用原预算
    budgetFormError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    budgetCreating.value = false
  }
}

// ---- 修改额度 ----
const editTarget = ref<BudgetItem | null>(null)
const editAmount = ref('')
const editBusy = ref(false)
const editError = ref<string | null>(null)

function openEdit(budget: BudgetItem): void {
  editTarget.value = budget
  editAmount.value = minorToYuanText(budget.limitMinor)
  editError.value = null
}

async function confirmEdit(): Promise<void> {
  const target = editTarget.value
  if (!target || editBusy.value) return
  const minor = yuanTextToMinor(editAmount.value)
  if (minor === null) {
    editError.value = t('finance.errorBudgetAmount')
    return
  }
  editBusy.value = true
  try {
    const updated = await apiUpdateBudget(target.id, { limitMinor: minor })
    const index = budgets.value.findIndex((b) => b.id === updated.id)
    if (index !== -1) budgets.value.splice(index, 1, updated)
    editTarget.value = null
    toast.success(t('finance.budgetUpdatedToast'))
    // 只重查预算（进度在预算行上实时给出），不动统计：概览卡与分类条形
    // 不依赖预算数据，重查统计只会让它们闪一次骨架
    void loadBudgets()
  } catch (e) {
    editError.value = apiErrorMessage(e, t('common.error'))
  } finally {
    editBusy.value = false
  }
}

// ---- 删除（二次确认） ----
const deleteTarget = ref<BudgetItem | null>(null)
const deleteBusy = ref(false)

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target || deleteBusy.value) return
  deleteBusy.value = true
  try {
    await apiDeleteBudget(target.id)
    budgets.value = budgets.value.filter((b) => b.id !== target.id)
    deleteTarget.value = null
    toast.success(t('finance.budgetDeletedToast'))
    // 同改额度：只重查预算，不动统计
    void loadBudgets()
  } catch (e) {
    toast.error(apiErrorMessage(e, t('common.error')))
  } finally {
    deleteBusy.value = false
  }
}

onMounted(() => {
  void loadStats(props.month)
  void loadBudgets()
})
</script>

<template>
  <div class="space-y-5" data-testid="finance-stats-section">
    <!-- 月份选择 -->
    <Card class="p-4">
      <div class="flex flex-wrap items-center gap-2">
        <span class="text-13 font-medium text-fg-secondary">{{ t('finance.monthLabel') }}</span>
        <div class="flex items-center gap-1">
          <Button
            variant="ghost"
            size="sm"
            :aria-label="t('finance.prevMonth')"
            data-testid="finance-stats-prev-month"
            @click="shiftMonth(-1)"
          >
            <Icon name="chevronLeft" :size="14" />
          </Button>
          <Input
            :model-value="monthText"
            type="month"
            class="w-36"
            :aria-label="t('finance.monthLabel')"
            data-testid="finance-stats-month"
            @update:model-value="onMonthInput"
          />
          <Button
            variant="ghost"
            size="sm"
            :aria-label="t('finance.nextMonth')"
            data-testid="finance-stats-next-month"
            @click="shiftMonth(1)"
          >
            <Icon name="chevronRight" :size="14" />
          </Button>
        </div>
      </div>
    </Card>

    <!-- 三态：加载 / 失败重试 / 空态 -->
    <template v-if="statsLoading">
      <div class="grid gap-3 sm:grid-cols-3">
        <Skeleton v-for="i in 3" :key="i" class="h-20 w-full" />
      </div>
      <Skeleton class="h-40 w-full" />
    </template>
    <Alert v-else-if="statsError" variant="danger" :title="statsError" data-testid="finance-stats-error">
      <!-- 显式传月份：直接绑 loadStats 会把鼠标事件当成月份发出（month=[object MouseEvent]） -->
      <Button variant="secondary" size="sm" data-testid="finance-stats-retry" @click="loadStats(props.month)">
        {{ t('common.retry') }}
      </Button>
    </Alert>
    <Card v-else-if="statsEmpty" class="p-8 text-center" data-testid="finance-stats-empty">
      <Icon name="chart" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="mt-3 text-14 font-medium text-fg">{{ t('finance.statsEmptyTitle') }}</p>
      <p class="mx-auto mt-1 max-w-md text-13 leading-5 text-fg-secondary">
        {{ t('finance.statsEmptyBody') }}
      </p>
    </Card>

    <template v-else>
      <!-- 概览：总支出 / 总收入 / 结余 -->
      <div class="grid gap-3 sm:grid-cols-3">
        <Card class="p-4" data-testid="finance-stat-expense">
          <p class="text-13 text-fg-secondary">{{ t('finance.statExpense') }}</p>
          <p class="mt-1 text-20 font-semibold tabular-nums text-danger">
            {{ money(stats!.expenseTotalMinor) }} {{ t('finance.yuan') }}
          </p>
        </Card>
        <Card class="p-4" data-testid="finance-stat-income">
          <p class="text-13 text-fg-secondary">{{ t('finance.statIncome') }}</p>
          <p class="mt-1 text-20 font-semibold tabular-nums text-success">
            {{ money(stats!.incomeTotalMinor) }} {{ t('finance.yuan') }}
          </p>
        </Card>
        <Card class="p-4" data-testid="finance-stat-balance">
          <p class="text-13 text-fg-secondary">{{ t('finance.statBalance') }}</p>
          <p
            class="mt-1 text-20 font-semibold tabular-nums"
            :class="balancePositive ? 'text-fg' : 'text-danger'"
          >
            {{ balancePositive ? '+' : '-' }}{{ money(Math.abs(balanceMinor)) }}
            {{ t('finance.yuan') }}
          </p>
        </Card>
      </div>

      <!-- 分类占比：横向条形 -->
      <Card class="p-4" data-testid="finance-category-bars">
        <h2 class="text-14 font-medium text-fg">{{ t('finance.byCategoryTitle') }}</h2>
        <div v-if="categoryBars.length === 0" class="py-6 text-center text-13 text-fg-placeholder">
          {{ t('finance.noCategoryData') }}
        </div>
        <ul v-else class="mt-3 space-y-3">
          <li v-for="bar in categoryBars" :key="bar.key">
            <div class="flex items-baseline justify-between gap-2 text-13">
              <span class="text-fg">{{ bar.label }}</span>
              <span class="tabular-nums" :class="bar.income ? 'text-success' : 'text-fg-secondary'">
                {{ money(bar.totalMinor) }} {{ t('finance.yuan') }} ·
                {{ bar.percent.toFixed(1) }}%
              </span>
            </div>
            <div class="mt-1 h-2 w-full overflow-hidden rounded-full bg-panel-secondary">
              <div
                class="h-full rounded-full"
                :class="bar.income ? 'bg-success' : 'bg-primary'"
                :style="{ width: `${Math.max(bar.percent, 1)}%` }"
              />
            </div>
          </li>
        </ul>
      </Card>
    </template>

    <!-- 预算 -->
    <Card class="space-y-3 p-4" data-testid="finance-budgets">
      <div class="flex items-center justify-between gap-2">
        <h2 class="text-14 font-medium text-fg">{{ t('finance.budgetTitle') }}</h2>
        <Button variant="secondary" size="sm" data-testid="finance-budget-reload" @click="loadBudgets">
          {{ t('common.refresh') }}
        </Button>
      </div>
      <p class="text-12 text-fg-placeholder">{{ t('finance.budgetCycleHint') }}</p>

      <Alert v-if="budgetsError" variant="danger" :title="budgetsError" data-testid="finance-budgets-error">
        <Button variant="secondary" size="sm" data-testid="finance-budgets-retry" @click="loadBudgets">
          {{ t('common.retry') }}
        </Button>
      </Alert>

      <div v-if="budgetsLoading" class="space-y-2">
        <Skeleton v-for="i in 2" :key="i" class="h-16 w-full" />
      </div>

      <template v-else-if="budgets.length > 0">
        <ul class="space-y-3">
          <li v-for="budget in budgets" :key="budget.id">
            <div class="rounded-card border border-line p-3">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                  <span class="text-14 font-medium text-fg">{{ budgetScopeLabel(budget) }}</span>
                  <Badge v-if="isOverLimit(budget)" variant="danger" data-testid="finance-budget-over-badge">
                    {{ t('finance.budgetOverBadge') }}
                  </Badge>
                  <Badge v-else-if="isNearLimit(budget)" variant="warning">
                    {{ t('finance.budgetNearBadge') }}
                  </Badge>
                </div>
                <div class="flex items-center gap-1">
                  <Button
                    variant="ghost"
                    size="sm"
                    :aria-label="t('common.edit')"
                    :data-testid="`finance-budget-edit-${budget.id}`"
                    @click="openEdit(budget)"
                  >
                    <Icon name="pencil" :size="14" />
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    :aria-label="t('common.delete')"
                    :data-testid="`finance-budget-delete-${budget.id}`"
                    @click="deleteTarget = budget"
                  >
                    <Icon name="trash" :size="14" />
                  </Button>
                </div>
              </div>
              <p class="mt-1 text-12 text-fg-secondary">
                {{ t('finance.budgetUsageLine', {
                  spent: `${money(budget.spentMinor)} ${t('finance.yuan')}`,
                  limit: `${money(budget.limitMinor)} ${t('finance.yuan')}`,
                  percent: usagePercent(budget),
                }) }}
              </p>
              <div class="mt-2 h-2 w-full overflow-hidden rounded-full bg-panel-secondary">
                <div
                  class="h-full rounded-full"
                  :class="isOverLimit(budget) ? 'bg-danger' : isNearLimit(budget) ? 'bg-warning' : 'bg-primary'"
                  :style="{ width: `${Math.max(usageWidth(budget), 1)}%` }"
                />
              </div>
              <p
                v-if="budget.limitMinor - budget.spentMinor < 0"
                class="mt-1 text-12 text-danger"
              >
                {{ t('finance.budgetOverAmount', { amount: `${money(budget.spentMinor - budget.limitMinor)} ${t('finance.yuan')}` }) }}
              </p>
              <p v-else class="mt-1 text-12 text-fg-placeholder">
                {{ t('finance.budgetRemainingLine', { amount: `${money(budget.limitMinor - budget.spentMinor)} ${t('finance.yuan')}` }) }}
              </p>
            </div>
          </li>
        </ul>
      </template>
      <p v-else class="py-4 text-center text-13 text-fg-placeholder" data-testid="finance-budgets-empty">
        {{ t('finance.budgetEmpty') }}
      </p>

      <!-- 新建预算 -->
      <form
        class="space-y-2 rounded-card border border-line p-3"
        data-testid="finance-budget-form"
        @submit.prevent="createBudget"
      >
        <p class="text-13 font-medium text-fg-secondary">{{ t('finance.budgetAdd') }}</p>
        <div class="grid gap-2 sm:grid-cols-2">
          <!-- Select 的 attrs 落不到 reka-ui 触发器上，可访问名称走 aria-label，Label 不挂 for -->
          <Label class="sr-only">{{ t('finance.budgetScope') }}</Label>
          <Select
            v-model="budgetScope"
            :items="scopeOptions"
            :aria-label="t('finance.budgetScope')"
          />
          <div class="space-y-1">
            <Label :for="'finance-budget-amount'" class="sr-only">{{ t('finance.fieldAmount') }}</Label>
            <Input
              id="finance-budget-amount"
              v-model="budgetAmount"
              type="text"
              inputmode="decimal"
              placeholder="0.00"
              :aria-label="t('finance.fieldAmount')"
              data-testid="finance-budget-amount"
            />
          </div>
        </div>
        <p v-if="budgetFormError" class="text-12 text-danger" data-testid="finance-budget-form-error">
          {{ budgetFormError }}
        </p>
        <div class="flex justify-end">
          <Button
            type="submit"
            size="sm"
            :loading="budgetCreating"
            :disabled="!budgetAmount.trim()"
            data-testid="finance-budget-submit"
          >
            {{ t('finance.budgetAdd') }}
          </Button>
        </div>
      </form>
    </Card>

    <!-- 修改额度 -->
    <Dialog
      :open="editTarget != null"
      :title="t('finance.budgetEditTitle')"
      :description="editTarget ? t('finance.budgetEditBody', { name: budgetScopeLabel(editTarget) }) : ''"
      @update:open="(v) => !editBusy && (editTarget = null)"
    >
      <form class="space-y-3" data-testid="finance-budget-edit-form" @submit.prevent="confirmEdit">
        <div class="space-y-1">
          <Label for="finance-budget-edit-amount">{{ t('finance.budgetLimit') }}</Label>
          <Input
            id="finance-budget-edit-amount"
            v-model="editAmount"
            type="text"
            inputmode="decimal"
            placeholder="0.00"
            data-testid="finance-budget-edit-amount"
          />
        </div>
        <Alert v-if="editError" variant="danger" :title="editError" data-testid="finance-budget-edit-error" />
        <div class="flex justify-end gap-2">
          <Button variant="secondary" :disabled="editBusy" @click="editTarget = null">
            {{ t('common.cancel') }}
          </Button>
          <Button type="submit" :loading="editBusy" data-testid="finance-budget-edit-submit">
            {{ t('common.save') }}
          </Button>
        </div>
      </form>
    </Dialog>

    <!-- 删除：二次确认 -->
    <Dialog
      :open="deleteTarget != null"
      :title="t('finance.budgetDeleteTitle')"
      :description="deleteTarget ? t('finance.budgetDeleteBody', { name: budgetScopeLabel(deleteTarget) }) : ''"
      @update:open="(v) => !v && (deleteTarget = null)"
    >
      <div class="flex justify-end gap-2" data-testid="finance-budget-delete-confirm">
        <Button variant="secondary" :disabled="deleteBusy" @click="deleteTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="deleteBusy" data-testid="finance-budget-delete-button" @click="confirmDelete">
          {{ t('common.delete') }}
        </Button>
      </div>
    </Dialog>
  </div>
</template>
