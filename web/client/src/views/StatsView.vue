<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Card, Input, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import UsageDonut, { type DonutItem } from '@/components/stats/UsageDonut.vue'
import UsageTrendChart from '@/components/stats/UsageTrendChart.vue'
import { sliceColor } from '@/components/stats/palette'
import UsageProfile from '@/components/stats/UsageProfile.vue'
import { useThemeStore } from '@/stores/theme'
import { ApiError } from '@/api/client'
import {
  apiGetUsageSummary,
  type UsageBusinessType,
  type UsageSummary,
} from '@/api/usage'

/**
 * 用量统计页（J1 + 增强）：时间范围筛选、概览卡片（较上一周期的变化）、
 * 按天趋势图（token / 调用次数可切换）、以及渠道 / 业务类型 / 模型
 * 三个维度的环形图与明细表。
 *
 * 日期统一按 Asia/Shanghai（UTC+8）计算：后端按天分桶固定 UTC+8，
 * 前端若按浏览器时区算「今天」，两端会差一天（P2-4）。
 * 概览的「较上一周期」用同一接口取上一个等长区间，客户端相减。
 */
const { t } = useI18n()
const theme = useThemeStore()
/** 主题/主题色变化时明细表的色点要跟着环形图重算（同一条取色阶梯） */
const themeVersion = computed(() => `${theme.resolved}:${theme.accent}`)

type Preset = '7' | '30' | '90' | 'custom'

const PRESETS: Preset[] = ['7', '30', '90']

// ---- 日期工具（统一 Asia/Shanghai 的 YYYY-MM-DD，与后端分桶对齐） ----

/** en-CA 的 format 恰好是 YYYY-MM-DD，用它按目标时区取日历日 */
const SHANGHAI_DATE = new Intl.DateTimeFormat('en-CA', {
  timeZone: 'Asia/Shanghai',
  year: 'numeric',
  month: '2-digit',
  day: '2-digit',
})

function todayISO(): string {
  return SHANGHAI_DATE.format(new Date())
}

function toISODate(y: number, m: number, d: number): string {
  return `${y}-${String(m).padStart(2, '0')}-${String(d).padStart(2, '0')}`
}

/** ISO 日期加减整天；上海无夏令时，按 UTC 毫秒平移不会跨出日历日 */
function addDays(iso: string, days: number): string {
  const [y, m, d] = iso.split('-').map(Number) as [number, number, number]
  const shifted = new Date(Date.UTC(y, m - 1, d + days))
  return toISODate(shifted.getUTCFullYear(), shifted.getUTCMonth() + 1, shifted.getUTCDate())
}

/** 最近 N 天（含今天，今天按 Asia/Shanghai） */
function windowFor(days: number): { start: string; end: string } {
  const end = todayISO()
  return { start: addDays(end, -(days - 1)), end }
}

function windowLength(win: { start: string; end: string }): number {
  const [sy, sm, sd] = win.start.split('-').map(Number) as [number, number, number]
  const [ey, em, ed] = win.end.split('-').map(Number) as [number, number, number]
  const start = Date.UTC(sy, sm - 1, sd)
  const end = Date.UTC(ey, em - 1, ed)
  return Math.round((end - start) / 86_400_000) + 1
}

/** 同长度的上一个区间 */
function previousWindow(win: { start: string; end: string }): { start: string; end: string } {
  const length = windowLength(win)
  const end = addDays(win.start, -1)
  return { start: addDays(end, -(length - 1)), end }
}

const range = ref<Preset>('30')
const customStart = ref('')
const customEnd = ref('')
/** 已应用的统计窗口（自定义必须点「查看」才生效） */
const applied = ref<{ start: string; end: string }>(windowFor(30))
/** 自定义区间校验错误（跨度超限等），应用前拦截 */
const customRangeError = ref('')

const loading = ref(true)
const loadError = ref('')
const current = ref<UsageSummary | null>(null)
const previous = ref<UsageSummary | null>(null)
/** 上一周期请求失败（区别于「上一周期没有数据」），概览的对比文案要区分 */
const previousFailed = ref(false)
/**
 * 上一周期是否有可比数据：没取到（失败）或三项合计全为零都算没有。
 * 概览三张卡片共用这个判定——否则费用卡片在当前费用也为 0 时会按
 * 「0 对 0」报「与上一周期持平」，与其它两卡的「上一周期无数据」不一致。
 */
const previousHasData = computed(
  () =>
    previous.value !== null &&
    (callsOf(previous.value) > 0 || tokensOf(previous.value) > 0 || costOf(previous.value) > 0),
)

/** 契约上限：单次查询最多覆盖 366 天（超限后端直接拒绝，前端提前拦下） */
const MAX_RANGE_DAYS = 366

const customValid = computed(
  () => Boolean(customStart.value && customEnd.value && customStart.value <= customEnd.value),
)

// ---- 请求竞态守卫：快速切换时间范围时只认最新一次的结果（P2-3） ----

let loadSeq = 0

async function load() {
  const seq = ++loadSeq
  loading.value = true
  loadError.value = ''
  try {
    const prev = previousWindow(applied.value)
    // 两个区间并行取；上一个区间失败不阻塞主区间，只是没有对比
    const [currentResult, previousResult] = await Promise.allSettled([
      apiGetUsageSummary({ startDate: applied.value.start, endDate: applied.value.end }),
      apiGetUsageSummary({ startDate: prev.start, endDate: prev.end }),
    ])
    // 已有更新的请求在路上：丢弃过期结果，避免先发后至覆盖新数据
    if (seq !== loadSeq) return
    if (currentResult.status === 'rejected') throw currentResult.reason
    current.value = currentResult.value
    previousFailed.value = previousResult.status === 'rejected'
    previous.value = previousResult.status === 'fulfilled' ? previousResult.value : null
  } catch (error) {
    if (seq !== loadSeq) return
    current.value = null
    previous.value = null
    previousFailed.value = false
    // 后端的中文 message 可直接展示（如区间超限），比通用失败更有用（P2-5）
    loadError.value = error instanceof ApiError ? error.message : t('stats.loadFailed')
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function selectPreset(preset: Preset) {
  if (preset === 'custom') {
    range.value = 'custom'
    return
  }
  range.value = preset
  customRangeError.value = ''
  applied.value = windowFor(Number(preset))
  void load()
}

function applyCustom() {
  if (!customValid.value) return
  const next = { start: customStart.value, end: customEnd.value }
  if (windowLength(next) > MAX_RANGE_DAYS) {
    customRangeError.value = t('stats.rangeTooLong')
    return
  }
  customRangeError.value = ''
  applied.value = next
  void load()
}

function retry() {
  void load()
}

// ---- 汇总与格式化 ----

function callsOf(summary: UsageSummary | null): number {
  if (!summary) return 0
  const source = summary.byBusinessType.length > 0 ? summary.byBusinessType : summary.byProvider
  return source.reduce((sum, entry) => sum + entry.calls, 0)
}

function tokensOf(summary: UsageSummary | null): number {
  return summary ? summary.totalInputTokens + summary.totalOutputTokens : 0
}

function costOf(summary: UsageSummary | null): number {
  if (!summary) return 0
  const value = Number(summary.totalCost)
  return Number.isFinite(value) ? value : 0
}

const numberFormat = new Intl.NumberFormat('zh-CN')
const formatInt = (value: number): string => numberFormat.format(value)

/** 费用文本：保留后端十进制字符串的精度，只给整数部分加千分位 */
function formatCostLabel(raw: string): string {
  const match = /^(\d+)(\.\d+)?$/.exec(raw.trim())
  if (!match) return raw
  return `${numberFormat.format(Number(match[1]))}${match[2] ?? ''}`
}

/**
 * 十进制字符串精确求和（合并同名渠道行用）：费用文本要保持后端的十进制
 * 精度，先转 number 相加会出现 0.30000000000000004 这类浮点尾数。
 * 非十进制数字串（正常不会出现）退回首条原值，保证展示始终有值。
 */
function sumCostLabel(values: string[]): string {
  const parsed = values.map((value) => /^(\d+)(?:\.(\d+))?$/.exec(value.trim()))
  if (parsed.some((match) => match === null)) return values[0] ?? '0'
  const scale = Math.max(0, ...parsed.map((match) => match![2]?.length ?? 0))
  let total = 0n
  for (const match of parsed as RegExpExecArray[]) {
    total +=
      BigInt(match[1]!) * 10n ** BigInt(scale) + BigInt((match[2] ?? '').padEnd(scale, '0') || '0')
  }
  const digits = total.toString().padStart(scale + 1, '0')
  const whole = digits.slice(0, digits.length - scale)
  const frac = scale === 0 ? '' : digits.slice(-scale).replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : whole
}

type Trend = 'up' | 'down' | 'flat' | 'new'

function trendOf(currentValue: number, previousValue: number): Trend {
  if (previousValue === 0) return currentValue > 0 ? 'new' : 'flat'
  if (currentValue === previousValue) return 'flat'
  return currentValue > previousValue ? 'up' : 'down'
}

function percentOf(currentValue: number, previousValue: number): number {
  // 上一周期为 0 时没有可比基数：按 0 处理（此时趋势是 new/flat，不展示百分比）
  if (previousValue === 0) return 0
  return Math.round((Math.abs(currentValue - previousValue) / previousValue) * 100)
}

interface OverviewItem {
  key: 'calls' | 'tokens' | 'cost'
  label: string
  value: string
  trend: Trend
  percent: number
  /** 费用涨是坏事：涨跌的语义色与其他两项相反 */
  invert: boolean
}

const overview = computed<OverviewItem[]>(() => {
  const pairs: Array<Pick<OverviewItem, 'key' | 'label' | 'value'> & { raw: number }> = [
    {
      key: 'calls',
      label: t('stats.calls'),
      value: formatInt(callsOf(current.value)),
      raw: callsOf(current.value),
    },
    {
      key: 'tokens',
      label: t('stats.tokens'),
      value: formatInt(tokensOf(current.value)),
      raw: tokensOf(current.value),
    },
    {
      key: 'cost',
      label: `${t('stats.cost')}（${t('stats.costUnit')}）`,
      value: formatCostLabel(current.value?.totalCost ?? '0'),
      raw: costOf(current.value),
    },
  ]
  return pairs.map((pair) => {
    const prevValue =
      pair.key === 'calls'
        ? callsOf(previous.value)
        : pair.key === 'tokens'
          ? tokensOf(previous.value)
          : costOf(previous.value)
    return {
      key: pair.key,
      label: pair.label,
      value: pair.value,
      // 上一周期没有可比数据时一律按「无数据」走 trendText 的提示分支，
      // 不进 trendOf——0 对 0 在那里会算成 flat，误报「与上一周期持平」
      trend: previousHasData.value ? trendOf(pair.raw, prevValue) : 'new',
      percent: percentOf(pair.raw, prevValue),
      invert: pair.key === 'cost',
    }
  })
})

/** 用量涨=活跃（成功色）；费用涨=支出变多（警示色） */
function trendColor(item: OverviewItem): string {
  const up = item.trend === 'up'
  const positive = item.invert ? !up : up
  return positive ? 'text-success' : 'text-danger'
}

function trendText(item: OverviewItem): string {
  if (item.trend === 'flat') return t('stats.vsFlat')
  if (item.trend === 'new') {
    // 上一周期请求失败 ≠ 上一周期无数据：分别提示，不说反实际情况
    return previousFailed.value ? t('stats.previousFailed') : t('stats.vsNew')
  }
  const direction = item.trend === 'up' ? t('stats.directionUp') : t('stats.directionDown')
  return t('stats.vsPrevious', { direction, percent: item.percent })
}

// ---- 维度明细 ----

interface DimensionRow extends DonutItem {
  /** 行键：模型维度后端按「模型 + 业务类型」分组，只用名字会重复（P2） */
  key: string
  tokens: number | null
}

function shareLabel(item: DonutItem, rows: DonutItem[]): string {
  const totalCost = rows.reduce((sum, row) => sum + row.cost, 0)
  const base = totalCost > 0 ? item.cost / totalCost : item.calls / rows.reduce((s, r) => s + r.calls, 0)
  if (!Number.isFinite(base) || base <= 0) return '0%'
  return `${(base * 100).toFixed(1)}%`
}

/**
 * 按服务渠道的明细。后端按渠道 ID 分组（渠道为空与每个已删除/查不到的
 * 渠道 ID 各自成行），名称兜底都译成同一个「未知渠道」，前端会拿到多行
 * 同名数据。展示层只有名字可辨，按名字把同名行合并（次数、Token、费用
 * 相加），否则出现两行无法分辨的「未知渠道」，环形图与占比也被拆成两份。
 */
const providerRows = computed<DimensionRow[]>(() => {
  const merged = new Map<string, DimensionRow>()
  // 费用文本的累加必须走原始十进制串：costLabel 已加千分位，再求和会解析失败
  const rawCost = new Map<string, string>()
  for (const entry of current.value?.byProvider ?? []) {
    const existing = merged.get(entry.providerName)
    if (!existing) {
      merged.set(entry.providerName, {
        key: entry.providerName,
        name: entry.providerName,
        calls: entry.calls,
        cost: Number(entry.cost) || 0,
        costLabel: formatCostLabel(entry.cost),
        tokens: entry.tokens,
      })
      rawCost.set(entry.providerName, entry.cost)
      continue
    }
    existing.calls += entry.calls
    // Token 只有一组计、另一组不计（null）时取计入的那份；都计才相加
    existing.tokens =
      existing.tokens === null
        ? entry.tokens
        : entry.tokens === null
          ? existing.tokens
          : existing.tokens + entry.tokens
    existing.cost += Number(entry.cost) || 0
    const nextRawCost = sumCostLabel([rawCost.get(entry.providerName) ?? '0', entry.cost])
    rawCost.set(entry.providerName, nextRawCost)
    existing.costLabel = formatCostLabel(nextRawCost)
  }
  return [...merged.values()]
})

const businessRows = computed<DimensionRow[]>(() =>
  (current.value?.byBusinessType ?? []).map((entry) => ({
    key: entry.businessType,
    name: t(`stats.businessType.${entry.businessType as UsageBusinessType}`),
    calls: entry.calls,
    cost: Number(entry.cost) || 0,
    costLabel: formatCostLabel(entry.cost),
    tokens: entry.tokens,
  })),
)

const modelRows = computed<DimensionRow[]>(() =>
  (current.value?.byModel ?? []).map((entry) => {
    const typeLabel = t(`stats.businessType.${entry.businessType as UsageBusinessType}`)
    // model 为空串（语音识别、搜索等没有模型的用量）显示成「未记录模型」
    const modelLabel = entry.model === '' ? t('stats.noModelName') : entry.model
    return {
      // 键与名称都带业务类型：同一模型用于对话和向量、或空模型对应搜索和
      // 语音识别时，不会出现重复键或两行无法分辨的同名行
      key: `${entry.model}:${entry.businessType}`,
      name: t('stats.modelWithType', { model: modelLabel, type: typeLabel }),
      calls: entry.calls,
      cost: Number(entry.cost) || 0,
      costLabel: formatCostLabel(entry.cost),
      tokens: entry.tokens,
    }
  }),
)

const hasData = computed(
  () =>
    callsOf(current.value) > 0 || tokensOf(current.value) > 0 || costOf(current.value) > 0,
)

// ---- 对账口径提示（usage-billing）：费用合计旁标注金额口径与未计价次数 ----

/** 已计费的调用次数：> 0 时费用合计标注「已对账金额」 */
const billedCalls = computed(() => current.value?.billedCalls ?? 0)
/** 还没有实际金额的调用次数：> 0 时提示其中 N 次未计价 */
const unbilledCalls = computed(() => current.value?.unbilledCalls ?? 0)

// ---- 按天趋势（J1 增强） ----

type TrendMetric = 'calls' | 'tokens'
const trendMetric = ref<TrendMetric>('tokens')
const dayRows = computed(() => current.value?.byDay ?? [])

/** 明细表的色点颜色与环形图切片一一对应（同用 palette 的阶梯） */
function rowDotColor(index: number): string {
  void themeVersion.value
  return sliceColor(index)
}

const dimensions = computed(() => [
  { key: 'provider', title: t('stats.byProvider'), rows: providerRows.value },
  { key: 'business', title: t('stats.byBusinessType'), rows: businessRows.value },
  { key: 'model', title: t('stats.byModel'), rows: modelRows.value },
])

onMounted(() => {
  void load()
})
</script>

<template>
  <div class="mx-auto w-full max-w-4xl space-y-5 px-4 py-6 md:px-6">
    <div>
      <h1 class="text-20 font-semibold text-fg">{{ t('stats.title') }}</h1>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('stats.subtitle') }}</p>
    </div>

    <!-- 使用画像：活跃热力图、时段 / 星期分布与常用智能体，独立取数 -->
    <UsageProfile />

    <!-- 时间范围 -->
    <Card class="p-4">
      <div class="flex flex-wrap items-center gap-2">
        <span class="text-13 font-medium text-fg-secondary">{{ t('stats.rangeLabel') }}</span>
        <div class="flex flex-wrap gap-1" data-testid="stats-range">
          <Button
            v-for="preset in PRESETS"
            :key="preset"
            size="sm"
            variant="secondary"
            :class="range === preset ? 'border-primary text-primary' : ''"
            :aria-pressed="range === preset"
            :data-testid="`stats-range-${preset}`"
            @click="selectPreset(preset)"
          >
            {{ t(`stats.range.${preset}`) }}
          </Button>
          <Button
            size="sm"
            variant="secondary"
            :class="range === 'custom' ? 'border-primary text-primary' : ''"
            :aria-pressed="range === 'custom'"
            data-testid="stats-range-custom"
            @click="selectPreset('custom')"
          >
            {{ t('stats.range.custom') }}
          </Button>
        </div>
      </div>
      <div v-if="range === 'custom'" class="mt-3 flex flex-wrap items-end gap-2">
        <label class="space-y-1 text-12 text-fg-secondary">
          <span>{{ t('stats.startDate') }}</span>
          <Input
            v-model="customStart"
            type="date"
            data-testid="stats-start-date"
            class="w-40"
          />
        </label>
        <label class="space-y-1 text-12 text-fg-secondary">
          <span>{{ t('stats.endDate') }}</span>
          <Input v-model="customEnd" type="date" data-testid="stats-end-date" class="w-40" />
        </label>
        <Button size="sm" :disabled="!customValid" data-testid="stats-apply" @click="applyCustom">
          {{ t('stats.apply') }}
        </Button>
      </div>
      <!-- 跨度超限的应用前校验（P2-5）：在点「查看」之前就提示，不发注定失败的请求 -->
      <p
        v-if="customRangeError"
        class="mt-2 text-12 text-danger"
        data-testid="stats-range-error"
      >
        {{ customRangeError }}
      </p>
      <p class="mt-2 text-12 text-fg-placeholder">
        {{ applied.start }} ~ {{ applied.end }}
      </p>
    </Card>

    <!-- 加载中 -->
    <template v-if="loading">
      <div class="grid gap-3 sm:grid-cols-3">
        <Skeleton v-for="i in 3" :key="i" class="h-24 w-full" />
      </div>
      <Skeleton class="h-64 w-full" />
    </template>

    <!-- 加载失败 -->
    <Alert v-else-if="loadError" variant="danger" :title="loadError" data-testid="stats-error">
      <Button variant="secondary" size="sm" data-testid="stats-retry" @click="retry">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <!-- 空态 -->
    <Card v-else-if="!hasData" class="p-10 text-center" data-testid="stats-empty">
      <Icon name="chart" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="mt-3 text-14 font-medium text-fg">{{ t('stats.emptyTitle') }}</p>
      <p class="mx-auto mt-1 max-w-md text-13 leading-5 text-fg-secondary">
        {{ t('stats.emptyHint') }}
      </p>
    </Card>

    <!-- 主体 -->
    <template v-else>
      <!-- 概览 -->
      <div class="grid gap-3 sm:grid-cols-3">
        <Card
          v-for="item in overview"
          :key="item.key"
          class="p-4"
          :data-testid="`stats-overview-${item.key}`"
        >
          <p class="text-13 text-fg-secondary">{{ item.label }}</p>
          <p class="mt-1 text-20 font-semibold tabular-nums text-fg">{{ item.value }}</p>
          <!-- 费用卡的对账口径：有已计费调用才标「已对账金额」；未计价 > 0 时提示 -->
          <p
            v-if="item.key === 'cost' && billedCalls > 0"
            class="mt-1 text-12 text-fg-placeholder"
            data-testid="stats-billed-hint"
          >
            {{ t('stats.billedLabel') }}
          </p>
          <p
            v-if="item.key === 'cost' && unbilledCalls > 0"
            class="mt-1 text-12 text-warning"
            data-testid="stats-unbilled-hint"
          >
            {{ t('stats.unbilledHint', { count: unbilledCalls }) }}
          </p>
          <p class="mt-1 flex items-center gap-1 text-12" :class="trendColor(item)">
            <Icon v-if="item.trend === 'up'" name="arrowUp" :size="12" />
            <Icon v-else-if="item.trend === 'down'" name="arrowDown" :size="12" />
            <span v-if="item.trend === 'up' || item.trend === 'down'">{{ trendText(item) }}</span>
            <span v-else class="text-fg-placeholder">{{ trendText(item) }}</span>
          </p>
        </Card>
      </div>

      <!-- 按天趋势：token / 调用次数可切换 -->
      <Card class="p-4" data-testid="stats-trend">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h2 class="text-14 font-medium text-fg">{{ t('stats.byDay') }}</h2>
          <div class="flex gap-1" data-testid="stats-trend-metric">
            <Button
              v-for="metric in (['tokens', 'calls'] as TrendMetric[])"
              :key="metric"
              size="sm"
              variant="secondary"
              :class="trendMetric === metric ? 'border-primary text-primary' : ''"
              :aria-pressed="trendMetric === metric"
              :data-testid="`stats-trend-${metric}`"
              @click="trendMetric = metric"
            >
              {{ metric === 'tokens' ? t('stats.trendTokens') : t('stats.trendCalls') }}
            </Button>
          </div>
        </div>
        <p
          v-if="dayRows.length === 0"
          class="py-8 text-center text-13 text-fg-placeholder"
        >
          {{ t('stats.noDayData') }}
        </p>
        <UsageTrendChart v-else :days="dayRows" :metric="trendMetric" class="mt-2" />
      </Card>

      <!-- 维度：环形图 + 明细表 -->
      <section
        v-for="dimension in dimensions"
        :key="dimension.key"
        class="space-y-3"
        :data-testid="`stats-dimension-${dimension.key}`"
      >
        <Card class="p-4">
          <h2 class="text-14 font-medium text-fg">{{ dimension.title }}</h2>
          <p v-if="dimension.rows.length === 0" class="py-8 text-center text-13 text-fg-placeholder">
            {{ t('stats.noDimensionData') }}
          </p>
          <div v-else class="mt-2 grid items-center gap-4 lg:grid-cols-[16rem_1fr]">
            <UsageDonut :items="dimension.rows" class="mx-auto w-full max-w-64" />
            <div class="overflow-x-auto">
              <table class="w-full text-13">
                <thead>
                  <tr class="border-b border-line text-left text-12 text-fg-placeholder">
                    <th scope="col" class="py-2 pr-3 font-medium">{{ t('stats.colName') }}</th>
                    <th scope="col" class="py-2 pr-3 text-right font-medium">
                      {{ t('stats.colCalls') }}
                    </th>
                    <th scope="col" class="py-2 pr-3 text-right font-medium">
                      {{ t('stats.colTokens') }}
                    </th>
                    <th scope="col" class="py-2 pr-3 text-right font-medium">
                      {{ t('stats.colCost') }}（{{ t('stats.costUnit') }}）
                    </th>
                    <th scope="col" class="py-2 text-right font-medium">
                      {{ t('stats.colShare') }}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  <tr
                    v-for="row in dimension.rows"
                    :key="row.key"
                    class="border-b border-line/60 last:border-b-0"
                  >
                    <td class="py-2 pr-3">
                      <span class="flex items-center gap-2 text-fg">
                        <span
                          class="inline-block size-2.5 rounded-full"
                          :style="{ backgroundColor: rowDotColor(dimension.rows.indexOf(row)) }"
                        />
                        <span class="truncate">{{ row.name }}</span>
                      </span>
                    </td>
                    <td class="py-2 pr-3 text-right tabular-nums text-fg-secondary">
                      {{ formatInt(row.calls) }}
                    </td>
                    <!-- token 列三个维度都展示；不计 token 的分组显示 —（P3 + 增强） -->
                    <td class="py-2 pr-3 text-right tabular-nums text-fg-secondary">
                      {{ row.tokens === null ? '—' : formatInt(row.tokens) }}
                    </td>
                    <td class="py-2 pr-3 text-right tabular-nums text-fg-secondary">
                      {{ row.costLabel }}
                    </td>
                    <td class="py-2 text-right tabular-nums text-fg-secondary">
                      {{ shareLabel(row, dimension.rows) }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </Card>
      </section>
    </template>
  </div>
</template>
