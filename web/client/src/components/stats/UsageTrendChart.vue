<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { BarSeriesOption } from 'echarts/charts'
import type {
  GridComponentOption,
  TooltipComponentOption,
} from 'echarts/components'
import type { ComposeOption } from 'echarts/core'
import VChart from 'vue-echarts'
import type { UsageDayEntry } from '@/api/usage'
import { axisStyles, escapeChartHtml, tooltipStyle, useChartThemeVersion } from './chart-theme'
import { sliceColor } from './palette'

/**
 * 按天趋势图（J1 增强）：区间内每天的调用次数或 Token 用量，柱状图。
 * - echarts 模块注册集中在 chart-theme.ts（import 即生效），不整包引入；
 * - 颜色与轴样式全部来自设计令牌，亮暗主题 / 主题色切换时经版本号重算；
 * - autoresize 跟随容器宽度，窄屏由 echarts 自动抽稀类目标签。
 */
const props = defineProps<{
  days: UsageDayEntry[]
  /** 当前指标：调用次数或 token（页面上可切换） */
  metric: 'calls' | 'tokens'
}>()

const { t } = useI18n()
const themeVersion = useChartThemeVersion()

type Option = ComposeOption<GridComponentOption | TooltipComponentOption | BarSeriesOption>

const option = computed<Option>(() => {
  void themeVersion.value
  const axis = axisStyles()
  const label = props.metric === 'calls' ? t('stats.trendCalls') : t('stats.trendTokens')
  return {
    tooltip: {
      trigger: 'axis',
      confine: true,
      ...tooltipStyle(),
      formatter: (params: unknown) => {
        const list = params as Array<{ axisValue: string; dataIndex: number; value: number | null }>
        const first = list[0]
        if (!first) return ''
        // 轴标签省了年份，提示框给完整日期：区间跨年时 MM-DD 会有歧义
        const date = props.days[first.dataIndex]?.date ?? first.axisValue
        return `${escapeChartHtml(date)}<br/>${escapeChartHtml(label)}：${(first.value ?? 0).toLocaleString('zh-CN')}`
      },
    },
    // 纵轴刻度是「2,500,000」这样的 9 位数字，左边距按它留够；不用 containLabel
    // （实测它会把右侧边距吃掉，最后一天的柱子贴到画布边上）
    grid: { left: 72, right: 12, top: 16, bottom: 28, containLabel: false },
    xAxis: {
      type: 'category',
      // YYYY-MM-DD 去掉年份就是轴上的短标签
      data: props.days.map((day) => day.date.slice(5)),
      axisLabel: { ...axis.axisLabel, hideOverlap: true },
      axisLine: axis.axisLine,
      axisTick: axis.axisTick,
    },
    yAxis: {
      type: 'value',
      axisLabel: axis.axisLabel,
      splitLine: axis.splitLine,
    },
    series: [
      {
        type: 'bar',
        name: label,
        // 不计 token 的日子 tokens 为 null：与「补零日」一样按 0 画
        data: props.days.map((day) => (props.metric === 'calls' ? day.calls : day.tokens ?? 0)),
        itemStyle: { color: sliceColor(0) },
        barMaxWidth: 18,
      },
    ],
  }
})
</script>

<template>
  <!-- vue-echarts 会向文档注入一段不在任何 cascade layer 里的样式
       （x-vue-echarts{display:block;width:100%;height:100%}），未分层样式
       优先于 Tailwind v4 的 @layer utilities，直接写在 VChart 上的 h-56 会被
       覆盖成 height:100%；父元素高度为 auto 时百分比高度不成立，图表塌成 0 高。
       所以必须用这个固定高度的普通 div 当容器（根节点），echarts 只负责填满它。 -->
  <div class="h-56 w-full" data-testid="usage-trend-chart">
    <VChart class="h-full w-full" :option="option" autoresize />
  </div>
</template>
