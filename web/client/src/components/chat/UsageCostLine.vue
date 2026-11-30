<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { formatCostAmount } from '@/lib/cost-format'
import type { ConversationUsageSummary } from '@/api/usage'

/**
 * 输入栏上方的会话费用行：数据来自会话用量摘要接口（对账每 60 秒一轮，
 * 由对话视图负责拉取与刷新，本组件只做展示）。
 * 金额 = ¥ + 去尾零最多 4 位小数；cost 为 null（还没有任何一条对上实际金额）
 * 显示「-」，不按 0 展示。token 有值（输入/输出任一大于 0）时并列显示
 * 「输入 N · 输出 N token」。unbilled_calls > 0 时旁边给一个很轻的悬浮提示；
 * 拉取失败（summary 为 null）整行不渲染，不影响使用。
 */
const props = defineProps<{
  /** 会话费用摘要；null（还没拉到 / 拉取失败）时整行不渲染 */
  summary: ConversationUsageSummary | null
}>()

const { t } = useI18n()

const costText = computed(() => {
  const summary = props.summary
  if (!summary) return ''
  return summary.cost !== null ? `¥${formatCostAmount(summary.cost)}` : t('chat.usageCostNone')
})

/** 输入/输出任一大于 0 才显示 token 段：全新会话不出现「输入 0 · 输出 0」的噪音 */
const tokensText = computed(() => {
  const summary = props.summary
  if (!summary) return ''
  if (summary.inputTokens <= 0 && summary.outputTokens <= 0) return ''
  return t('chat.usageTokens', { input: summary.inputTokens, output: summary.outputTokens })
})
</script>

<template>
  <div
    v-if="summary"
    class="flex items-center gap-1.5 px-4 pt-1 text-11 text-fg-placeholder md:px-6"
    data-testid="usage-cost-line"
  >
    <Icon name="wallet" :size="12" class="shrink-0" />
    <span>{{ t('chat.usageCostLabel', { amount: costText }) }}</span>
    <template v-if="tokensText">
      <span aria-hidden="true">·</span>
      <span data-testid="usage-cost-tokens">{{ tokensText }}</span>
    </template>
    <!-- 待对账提示（很轻）：数量在悬浮说明里，未计价为 0 时不显示 -->
    <span
      v-if="summary.unbilledCalls > 0"
      class="inline-flex items-center gap-1 outline-none focus-visible:ring-2 focus-visible:ring-primary/40"
      :title="t('chat.usagePendingTitle', { count: summary.unbilledCalls })"
      :aria-label="t('chat.usagePendingTitle', { count: summary.unbilledCalls })"
      tabindex="0"
      data-testid="usage-pending-hint"
    >
      <Icon name="info" :size="12" />
    </span>
  </div>
</template>
