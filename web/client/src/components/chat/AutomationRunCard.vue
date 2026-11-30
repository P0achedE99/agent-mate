<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { Badge, Button } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import type { AutomationRunCardData } from '@/api/conversations'

/**
 * 自动化运行结果卡片（随 message.appended、origin=automation 的消息出现在
 * 气泡下方）：自动化名称 + 运行状态徽标（复用 automations.status.* 的文案
 * 与配色）+「查看运行记录」入口。自动化页目前不支持按参数定位某个自动化，
 * 按钮整页跳到 /automations。
 */
const props = defineProps<{ card: AutomationRunCardData }>()

const { t } = useI18n()
const router = useRouter()

/** 状态徽标配色：与自动化页运行记录的 STATUS_VARIANT 同口径 */
const STATUS_VARIANT: Record<string, 'neutral' | 'primary' | 'success' | 'warning' | 'danger'> = {
  success: 'success',
  failed: 'danger',
  timeout: 'warning',
  queued: 'neutral',
  running: 'primary',
  skipped: 'neutral',
}

/** 状态文案：已知取值走 automations.status.*；未知取值原样展示（契约开放字符串兜底） */
const statusText = computed(() =>
  props.card.status in STATUS_VARIANT
    ? t(`automations.status.${props.card.status}`)
    : props.card.status,
)

const statusVariant = computed(() => STATUS_VARIANT[props.card.status] ?? 'neutral')

function openRuns(): void {
  void router.push('/automations')
}
</script>

<template>
  <div
    class="w-full max-w-md rounded-card border border-primary/30 bg-primary-soft/60 px-3.5 py-3"
    data-testid="automation-run-card"
  >
    <div class="flex items-center gap-2">
      <Icon name="zap" :size="15" class="shrink-0 text-primary" />
      <span
        class="min-w-0 flex-1 truncate text-14 font-medium text-fg"
        data-testid="automation-run-card-name"
      >
        {{ card.automationName || t('chat.automationRunUnnamed') }}
      </span>
      <Badge v-if="statusText" :variant="statusVariant" data-testid="automation-run-card-status">
        {{ statusText }}
      </Badge>
    </div>
    <div class="mt-2.5 flex flex-wrap gap-2 pl-6">
      <Button size="sm" variant="secondary" data-testid="automation-run-card-open" @click="openRuns">
        {{ t('chat.automationRunViewRuns') }}
        <Icon name="chevronRight" :size="14" />
      </Button>
    </div>
  </div>
</template>
