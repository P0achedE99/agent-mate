<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Card, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import {
  heatmapCellSize,
  heatmapColumns,
  heatmapSummary,
  hourAxis,
  hourBars,
  weekdayBars,
  type HeatmapCell,
} from '@/components/stats/profile'
import { ApiError } from '@/api/client'
import { apiGetUsageProfile, type UsageProfile, type UsageProfileDays } from '@/api/usage'

/**
 * 使用画像（统计页的活跃维度）：活跃热力图、一天 / 一周的分布条形图、
 * 常用智能体榜单与连续活跃天数。时间口径与用量统计一致（UTC+8 日历日，
 * 后端按天分桶并补零，前端只做展示换算）。范围切换 7 / 30 / 90 天，
 * 与统计页用量区的范围按钮同一风格。
 */
const { t } = useI18n()

type DaysOption = `${UsageProfileDays}`
const DAY_OPTIONS: DaysOption[] = ['7', '30', '90']

const days = ref<UsageProfileDays>(30)
const loading = ref(true)
const loadError = ref('')
const profile = ref<UsageProfile | null>(null)

// ---- 请求竞态守卫：快速切换跨度时只认最新一次的结果（同统计页主区） ----

let loadSeq = 0

async function load() {
  const seq = ++loadSeq
  loading.value = true
  loadError.value = ''
  try {
    const data = await apiGetUsageProfile(days.value)
    if (seq !== loadSeq) return
    profile.value = data
  } catch (error) {
    if (seq !== loadSeq) return
    profile.value = null
    loadError.value = error instanceof ApiError ? error.message : t('stats.profile.loadFailed')
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

function selectDays(option: DaysOption) {
  const next = Number(option) as UsageProfileDays
  if (next === days.value) return
  days.value = next
  void load()
}

function retry() {
  void load()
}

// ---- 关键数字 ----

const numberFormat = new Intl.NumberFormat()
const formatInt = (value: number): string => numberFormat.format(value)

const totalMessages = computed(() => {
  if (!profile.value) return 0
  return profile.value.totals.userMessages + profile.value.totals.assistantMessages
})

const streakText = computed(() => {
  const current = profile.value?.streak.current ?? 0
  const longest = profile.value?.streak.longest ?? 0
  return t('stats.profile.streakText', { current, longest })
})

const busiestText = computed(() => {
  const busiest = profile.value?.busiestDay
  if (!busiest) return t('stats.profile.busiestNone')
  return t('stats.profile.busiestText', {
    date: busiest.date,
    count: formatInt(busiest.count),
  })
})

// ---- 活跃热力图 ----

const columns = computed(() => heatmapColumns(profile.value?.heatmap ?? []))
const heatmapStat = computed(() => heatmapSummary(profile.value?.heatmap ?? []))
const heatmapSummaryText = computed(() =>
  t('stats.profile.heatmapSummary', {
    active: heatmapStat.value.activeDays,
    total: formatInt(heatmapStat.value.total),
  }),
)

/** 周一在首行：热力图按周排列时行标固定为 一 ~ 日 */
const weekdayRowLabels = computed(() => [1, 2, 3, 4, 5, 6, 7].map((w) => t(`stats.profile.weekday.${w}`)))

// ---- 容器宽度测量：时段图刻度抽稀与热力图格子尺寸都随容器宽度自适应。
// 图表在数据到达后才渲染（loading 分支先行），所以用 watch 盯模板 ref 的
// 挂载时机再测量；jsdom（测试环境）clientWidth 恒为 0 且 ResizeObserver
// 不触发，走「未测量」分支：时段刻度按 3 小时步长、热力图格子取最小边长。 ----

const hourListEl = ref<HTMLElement | null>(null)
const heatmapEl = ref<HTMLElement | null>(null)
const hourListWidth = ref(0)
const heatmapWidth = ref(0)

let resizeObserver: ResizeObserver | null = null
const widthSetters = new Map<Element, (width: number) => void>()

function trackWidth(target: Ref<HTMLElement | null>, width: Ref<number>) {
  watch(
    target,
    (el) => {
      if (!el) return
      width.value = el.clientWidth
      if (typeof ResizeObserver === 'undefined') return
      if (!resizeObserver) {
        resizeObserver = new ResizeObserver((entries) => {
          for (const entry of entries) {
            widthSetters.get(entry.target)?.(entry.contentRect.width)
          }
        })
      }
      widthSetters.set(el, (value) => (width.value = value))
      resizeObserver.observe(el)
    },
    { flush: 'post' },
  )
}

trackWidth(hourListEl, hourListWidth)
trackWidth(heatmapEl, heatmapWidth)

onBeforeUnmount(() => {
  resizeObserver?.disconnect()
  resizeObserver = null
  widthSetters.clear()
})

/** 热力图格子边长（px）：按容器宽与列数均分，夹在 20-36 */
const heatCellStyle = computed(() => `${heatmapCellSize(heatmapWidth.value, columns.value.length)}px`)

function cellStyle(cell: HeatmapCell | null): Record<string, string | undefined> {
  return {
    width: heatCellStyle.value,
    height: heatCellStyle.value,
    background: cell ? cellBackground(cell.level) : undefined,
  }
}

/**
 * 格子颜色：5 档全部走主题主色令牌（--am-primary）+ color-mix 深浅，
 * 跟随主题色与亮暗模式，不用 JS 读令牌（避免主题切换时重算）。
 * 第 0 档无消息：只留格子底色。
 */
function cellBackground(level: number): string | undefined {
  if (level <= 0) return undefined
  const percent = [0, 25, 45, 70, 100][level] ?? 25
  return `color-mix(in srgb, var(--am-primary) ${percent}%, transparent)`
}

function cellLabel(date: string, count: number): string {
  return t('stats.profile.cellLabel', { date, count: formatInt(count) })
}

// ---- 时段 / 星期条形图 ----

const hourItems = computed(() =>
  hourBars(profile.value?.byHour ?? [], (hour) => t('stats.profile.hourShort', { hour })),
)
const weekdayItems = computed(() =>
  weekdayBars(profile.value?.byWeekday ?? [], (weekday) => t(`stats.profile.weekday.${weekday}`)),
)

/** 时段图横轴（柱子下方独立的轴行）：刻度小时与标签形式（窄容器只标数字） */
const hourAxisSpec = computed(() => hourAxis(hourListWidth.value))

function hourAxisLabel(hour: number): string {
  return hourAxisSpec.value.bare
    ? t('stats.profile.hourTick', { hour })
    : t('stats.profile.hourShort', { hour })
}

function barLabel(label: string, count: number): string {
  return t('stats.profile.barLabel', { label, count: formatInt(count) })
}

// ---- 常用智能体 ----

/**
 * 后端对查不到名称的智能体（已删除等）回退这个占位文案（与服务端
 * stats 模块的 profileUnknownAgent 同一字面量，契约里没有独立标志位，
 * 只能按名称识别）。命中时前端换成本地化文案展示，且不渲染成链接：
 * 已删除的智能体没有可去的详情页。
 */
const UNKNOWN_AGENT_NAME = '未知智能体'

function isKnownAgent(name: string): boolean {
  return name !== UNKNOWN_AGENT_NAME
}

function agentDisplayName(name: string): string {
  return isKnownAgent(name) ? name : t('stats.profile.agentUnknown')
}

const hasMessages = computed(() => totalMessages.value > 0)

onMounted(() => {
  void load()
})
</script>

<template>
  <Card class="p-4" data-testid="usage-profile">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h2 class="text-14 font-medium text-fg">{{ t('stats.profile.title') }}</h2>
        <p class="mt-0.5 text-12 text-fg-secondary">{{ t('stats.profile.subtitle') }}</p>
      </div>
      <div class="flex gap-1" data-testid="profile-days">
        <Button
          v-for="option in DAY_OPTIONS"
          :key="option"
          size="sm"
          variant="secondary"
          :class="days === Number(option) ? 'border-primary text-primary' : ''"
          :aria-pressed="days === Number(option)"
          :data-testid="`profile-days-${option}`"
          @click="selectDays(option)"
        >
          {{ t(`stats.profile.range.${option}`) }}
        </Button>
      </div>
    </div>

    <!-- 加载中 -->
    <template v-if="loading">
      <div class="mt-4 grid gap-3 sm:grid-cols-4">
        <Skeleton v-for="i in 4" :key="i" class="h-16 w-full" />
      </div>
      <Skeleton class="mt-3 h-28 w-full" />
    </template>

    <!-- 加载失败：可重试 -->
    <Alert v-else-if="loadError" variant="danger" :title="loadError" data-testid="profile-error">
      <Button variant="secondary" size="sm" data-testid="profile-retry" @click="retry">
        {{ t('common.retry') }}
      </Button>
    </Alert>

    <!-- 空态 -->
    <div v-else-if="!hasMessages" class="py-10 text-center" data-testid="profile-empty">
      <Icon name="chart" :size="28" class="mx-auto text-fg-placeholder" />
      <p class="mt-3 text-14 font-medium text-fg">{{ t('stats.profile.emptyTitle') }}</p>
      <p class="mx-auto mt-1 max-w-md text-13 leading-5 text-fg-secondary">
        {{ t('stats.profile.emptyHint') }}
      </p>
    </div>

    <!-- 主体 -->
    <template v-else>
      <!-- 关键数字 -->
      <div class="mt-4 grid gap-3 sm:grid-cols-4">
        <div class="rounded-lg border border-line p-3" data-testid="profile-metric-messages">
          <p class="text-12 text-fg-secondary">{{ t('stats.profile.messages') }}</p>
          <p class="mt-1 text-18 font-semibold tabular-nums text-fg">
            {{ formatInt(totalMessages) }}
          </p>
        </div>
        <div class="rounded-lg border border-line p-3" data-testid="profile-metric-conversations">
          <p class="text-12 text-fg-secondary">{{ t('stats.profile.conversations') }}</p>
          <p class="mt-1 text-18 font-semibold tabular-nums text-fg">
            {{ formatInt(profile!.totals.conversations) }}
          </p>
        </div>
        <div class="rounded-lg border border-line p-3" data-testid="profile-metric-streak">
          <p class="text-12 text-fg-secondary">{{ t('stats.profile.streakCurrent') }}</p>
          <p class="mt-1 text-18 font-semibold tabular-nums text-fg">{{ streakText }}</p>
        </div>
        <div class="rounded-lg border border-line p-3" data-testid="profile-metric-busiest">
          <p class="text-12 text-fg-secondary">{{ t('stats.profile.busiestDay') }}</p>
          <p class="mt-1 text-13 font-medium leading-5 text-fg">{{ busiestText }}</p>
        </div>
      </div>

      <!-- 活跃热力图：按周排列的格子，颜色深浅 = 当日消息数 -->
      <div class="mt-4" data-testid="profile-heatmap">
        <div class="flex items-center justify-between gap-2">
          <h3 class="text-13 font-medium text-fg">{{ t('stats.profile.heatmapTitle') }}</h3>
          <!-- 文字摘要：格子图对读屏不友好，活跃天数与总量在这里给出一句话概括 -->
          <p class="text-12 text-fg-placeholder" data-testid="profile-heatmap-summary">
            {{ heatmapSummaryText }}
          </p>
        </div>
        <div ref="heatmapEl" class="mt-2 overflow-x-auto pb-1">
          <!-- 表格语义成立（行表头 + caption/aria-label）。整个表格是唯一的
               Tab 停靠点：90 个格子逐格 Tab 不可接受，读屏/键盘用户聚焦表格
               后用读屏的表格导航（方向键）逐格读 aria-label。 -->
          <table
            class="border-separate border-spacing-1"
            tabindex="0"
            :aria-label="t('stats.profile.heatmapTitle')"
          >
            <caption class="sr-only">
              {{ t('stats.profile.heatmapCaption', { range: `${profile!.range.startDate} ~ ${profile!.range.endDate}` }) }}
            </caption>
            <tbody>
              <tr v-for="(rowLabel, row) in weekdayRowLabels" :key="rowLabel">
                <!-- 行标列固定 w-8，与 profile.ts 里 HEATMAP_ROW_LABEL 的预留宽度对应（「周一」两个汉字不折行） -->
                <th
                  scope="row"
                  class="w-8 whitespace-nowrap pr-1 text-right text-11 font-normal text-fg-placeholder"
                >
                  {{ rowLabel }}
                </th>
                <!-- 格子边长由容器宽与列数均分得出（20-36px），窄容器仍可横向滚动 -->
                <td
                  v-for="(cell, column) in columns[row] ?? []"
                  :key="cell ? cell.date : `empty-${column}`"
                  class="rounded-sm border border-line/60"
                  :style="cellStyle(cell)"
                  :aria-label="cell ? cellLabel(cell.date, cell.count) : undefined"
                  :title="cell ? cellLabel(cell.date, cell.count) : undefined"
                  :data-testid="cell ? `profile-cell-${cell.date}` : undefined"
                  :data-level="cell ? cell.level : undefined"
                />
              </tr>
            </tbody>
          </table>
        </div>
        <!-- 列是按周排列的：给一行可见的起止日期说明（sr-only caption 的日期范围这里给明眼人看） -->
        <p class="mt-1 text-11 text-fg-placeholder" data-testid="profile-heatmap-range">
          {{ t('stats.profile.heatmapRange', { start: profile!.range.startDate, end: profile!.range.endDate }) }}
        </p>
      </div>

      <!-- 时段 / 星期分布：纯 CSS 条形图 -->
      <div class="mt-4 grid gap-6 md:grid-cols-2">
        <div data-testid="profile-hours">
          <h3 class="text-13 font-medium text-fg">{{ t('stats.profile.hoursTitle') }}</h3>
          <!-- 左右内边距给边缘刻度标签让位：轴行刻度按 小时/23 比例定位、
               两端对齐，首尾标签各有一半宽溢出内容区，由这层内边距吸收，
               不会被图表容器边界裁掉。内边距放在外层，ref 指向的 ul 不含
               padding，测得的就是纯内容宽。 -->
          <div class="mt-2 px-4">
            <!-- 柱区：宽度在这里测量，24 根柱子只有轨道、不含文字，
                 柱子永远不会和轴行的标签重叠 -->
            <ul ref="hourListEl" class="flex h-28 items-end gap-1">
              <li
                v-for="item in hourItems"
                :key="item.label"
                class="h-full min-w-0 flex-1"
                :aria-label="barLabel(item.label, item.count)"
                :title="barLabel(item.label, item.count)"
              >
                <!-- 百分比作用在条身上、相对柱列整高 -->
                <div class="flex h-full w-full items-end" aria-hidden="true">
                  <div
                    class="w-full rounded-t-sm bg-primary/70"
                    :style="{ height: `${item.percent}%` }"
                  />
                </div>
              </li>
            </ul>
            <!-- 轴行：独立于柱列的一行，刻度按 小时/23 比例居中定位
                 （0% ~ 100% 两端对齐）。对读屏隐藏：每小时的信息由各柱的
                 aria-label / title（「N 点：N 条消息」）完整给出。 -->
            <div
              class="relative mt-1 h-4"
              aria-hidden="true"
              data-testid="profile-hours-axis"
            >
              <span
                v-for="hour in hourAxisSpec.hours"
                :key="hour"
                class="absolute top-0 -translate-x-1/2 whitespace-nowrap text-12 leading-4 text-fg-placeholder"
                :style="{ left: `${(hour / 23) * 100}%` }"
              >
                {{ hourAxisLabel(hour) }}
              </span>
            </div>
          </div>
        </div>
        <div data-testid="profile-weekdays">
          <h3 class="text-13 font-medium text-fg">{{ t('stats.profile.weekdaysTitle') }}</h3>
          <ul class="mt-2 flex h-28 items-end gap-2">
            <li
              v-for="item in weekdayItems"
              :key="item.label"
              class="flex h-full min-w-0 flex-1 flex-col items-center gap-1"
              :aria-label="barLabel(item.label, item.count)"
              :title="barLabel(item.label, item.count)"
            >
              <!-- 与时段条形图同一做法：百分比相对条形轨道（flex-1 = li 减标签的高度） -->
              <div class="flex w-full flex-1 items-end" aria-hidden="true">
                <div
                  class="w-full rounded-t-sm bg-primary/70"
                  :style="{ height: `${item.percent}%` }"
                />
              </div>
              <span class="shrink-0 text-11 text-fg-placeholder">{{ item.label }}</span>
            </li>
          </ul>
        </div>
      </div>

      <!-- 常用智能体 -->
      <div class="mt-4" data-testid="profile-agents">
        <h3 class="text-13 font-medium text-fg">{{ t('stats.profile.agentsTitle') }}</h3>
        <p v-if="(profile!.topAgents ?? []).length === 0" class="py-6 text-center text-13 text-fg-placeholder">
          {{ t('stats.profile.agentsEmpty') }}
        </p>
        <ul v-else class="mt-2 divide-y divide-line/60">
          <li v-for="agent in profile!.topAgents" :key="agent.id" class="flex items-center gap-3 py-2">
            <!-- 查不到名称（已删除等）的智能体只展示占位文案，不渲染成链接 -->
            <RouterLink
              v-if="isKnownAgent(agent.name)"
              :to="`/agents/${agent.id}`"
              class="min-w-0 flex-1 truncate text-13 font-medium text-link hover:underline"
              :data-testid="`profile-agent-${agent.id}`"
            >
              {{ agentDisplayName(agent.name) }}
            </RouterLink>
            <span
              v-else
              class="min-w-0 flex-1 truncate text-13 font-medium text-fg-secondary"
              :data-testid="`profile-agent-${agent.id}`"
            >
              {{ agentDisplayName(agent.name) }}
            </span>
            <span
              v-if="agent.isBuiltin"
              class="rounded border border-line px-1.5 py-0.5 text-11 text-fg-secondary"
            >
              {{ t('stats.profile.builtinTag') }}
            </span>
            <span class="whitespace-nowrap text-12 tabular-nums text-fg-secondary">
              {{ t('stats.profile.agentMessages', { count: formatInt(agent.messages) }) }}
              {{ t('stats.profile.agentSeparator') }}
              {{ t('stats.profile.agentConversations', { count: formatInt(agent.conversations) }) }}
            </span>
          </li>
        </ul>
      </div>
    </template>
  </Card>
</template>
