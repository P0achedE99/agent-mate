/**
 * 统计图表的公共部分（J1 + 按天/按模型增强）：echarts 按需注册、
 * 主题令牌读取、主题响应式版本号。环形图与趋势图共用这里，保证：
 * - 按需引入（不整包 echarts）只发生一次；
 * - 亮暗主题 / 主题色切换时所有图表一起重算（调用方把版本号计入 computed 依赖，
 *   版本号变化触发 computed 重算，重算时令牌重新读取）；
 * - 轴、提示的颜色全部来自设计令牌，不写死。
 */
import { computed, type ComputedRef } from 'vue'
import { use } from 'echarts/core'
import { CanvasRenderer } from 'echarts/renderers'
import { BarChart, LineChart, PieChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { useThemeStore } from '@/stores/theme'

use([CanvasRenderer, PieChart, LineChart, BarChart, GridComponent, TooltipComponent])

/** 主题/主题色变化时图表配置要重算：调用方在 computed 里 void 一下返回值即可 */
export function useChartThemeVersion(): ComputedRef<string> {
  const theme = useThemeStore()
  return computed(() => `${theme.resolved}:${theme.accent}`)
}

function readToken(name: string): string {
  if (typeof window === 'undefined') return ''
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim()
}

/**
 * 读一个颜色类设计令牌（图表内部用；切片取色阶梯仍走 palette.ts）。
 * 令牌必须真实存在（main.css 映射的 --am-*），不再写死亮色兜底——
 * 兜底值在暗色主题下不可读，宁可取空让问题暴露。
 */
export function chartToken(name: string): string {
  return readToken(name)
}

/** 提示框浮层样式：面板底色 + 边框色 + 正文色，亮暗主题跟随 */
export function tooltipStyle(): Record<string, unknown> {
  return {
    backgroundColor: chartToken('--am-panel'),
    borderColor: chartToken('--am-border'),
    textStyle: { color: chartToken('--am-text') },
  }
}

/**
 * 提示框以 HTML 拼接：名称等来自接口数据，必须转义后再进 HTML（P2-7）。
 * 放在这个共享模块而不是某个图表组件里：环形图与趋势图都要用，
 * 且 .vue 文件的命名导出经 vite 解析不可靠。
 */
export function escapeChartHtml(text: string): string {
  return text.replace(/[&<>"']/g, (ch) => {
    switch (ch) {
      case '&':
        return '&amp;'
      case '<':
        return '&lt;'
      case '>':
        return '&gt;'
      case '"':
        return '&quot;'
      default:
        return '&#39;'
    }
  })
}

/** 直角坐标系轴的公共样式（按天趋势图的类目轴与数值轴） */
export function axisStyles() {
  const line = chartToken('--am-border')
  const label = chartToken('--am-text-secondary')
  return {
    axisLine: { lineStyle: { color: line } },
    axisLabel: { color: label },
    axisTick: { lineStyle: { color: line } },
    splitLine: { lineStyle: { color: line } },
  }
}
