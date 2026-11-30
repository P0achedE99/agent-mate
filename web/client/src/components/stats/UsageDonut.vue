<script lang="ts">
// 环形图的数据形状：<script setup> 里不能 export，单独开一个普通 script 块
export interface DonutItem {
  name: string
  calls: number
  /** 数值化的费用（元），用于切片大小与提示 */
  cost: number
  /** 展示用的费用文本（保持后端十进制字符串的精度） */
  costLabel: string
}
</script>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TooltipComponentOption } from 'echarts/components'
import type { PieSeriesOption } from 'echarts/charts'
import type { ComposeOption } from 'echarts/core'
import VChart from 'vue-echarts'
import { chartBorderColor, sliceColor } from './palette'
import { escapeChartHtml, tooltipStyle, useChartThemeVersion } from './chart-theme'

/**
 * 用量环形图（J1）：按需引入 echarts（CanvasRenderer 等模块的注册集中在
 * chart-theme.ts，import 本模块即完成），颜色从设计令牌取（见 palette.ts），
 * 亮暗主题与主题色切换时通过 chart-theme 的版本号触发重算；
 * 容器自适应宽度（vue-echarts autoresize）。导出/截图不需要，未做。
 */

const { t } = useI18n()

const props = defineProps<{ items: DonutItem[] }>()

// 令牌只在主题/主题色变化时重读：把版本号计入 computed 依赖
const themeVersion = useChartThemeVersion()

/** 切片值：费用优先（钱的分布最有信息量）；费用全为 0 时退化成次数分布 */
const useCost = computed(() => props.items.some((item) => item.cost > 0))

const chartData = computed(() => {
  void themeVersion.value
  return props.items.map((item, index) => ({
    name: item.name,
    value: useCost.value ? item.cost : item.calls,
    itemStyle: { color: sliceColor(index) },
    calls: item.calls,
    costLabel: item.costLabel,
  }))
})

type Option = ComposeOption<TooltipComponentOption | PieSeriesOption>

const option = computed<Option>(() => {
  void themeVersion.value
  return {
    tooltip: {
      confine: true,
      ...tooltipStyle(),
      formatter: (params: unknown) => {
        const p = params as {
          name: string
          percent?: number
          data?: { calls: number; costLabel: string }
        }
        const lines = [
          escapeChartHtml(p.name),
          `${escapeChartHtml(t('stats.colCalls'))}：${p.data?.calls ?? 0}`,
          // costLabel 同样来自接口数据（十进制字符串），进 HTML 前一并转义
          `${escapeChartHtml(t('stats.colCost'))}：${escapeChartHtml(p.data?.costLabel ?? '0')} ${escapeChartHtml(t('stats.costUnit'))}`,
        ]
        if (typeof p.percent === 'number') {
          lines.push(`${escapeChartHtml(t('stats.colShare'))}：${p.percent}%`)
        }
        return lines.join('<br/>')
      },
    },
    series: [
      {
        type: 'pie',
        radius: ['58%', '82%'],
        center: ['50%', '50%'],
        avoidLabelOverlap: true,
        label: { show: false },
        emphasis: { scaleSize: 4, label: { show: false } },
        // 切片分隔线跟随面板底色（亮暗主题下分别取值）
        itemStyle: { borderColor: chartBorderColor(), borderWidth: 2 },
        data: chartData.value,
      },
    ],
  }
})
</script>

<template>
  <!-- vue-echarts 注入的未分层样式（height:100%）会盖掉 Tailwind 分层工具类，
       直接把高度类写在 VChart 上等于没写：父元素高度不定时环形图高度随内容
       （图例换行）漂移。根节点用固定高度的普通 div 兜住，echarts 填满容器。 -->
  <div class="h-52 w-full" data-testid="usage-donut">
    <VChart class="h-full w-full" :option="option" autoresize />
  </div>
</template>
