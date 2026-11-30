<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { cn } from '@/lib/utils'
import { Icon, type IconName } from '@/components/icons/Icon'

/**
 * 提示条：信息 / 成功 / 警告 / 危险四种。
 * 用语义色的浅底做背景，语义色本身画图标，正文保持中性色。
 */
const props = withDefaults(
  defineProps<{
    variant?: 'info' | 'success' | 'warning' | 'danger'
    title?: string
    class?: HTMLAttributes['class']
  }>(),
  { variant: 'info' },
)

const ICON_MAP: Record<'info' | 'success' | 'warning' | 'danger', IconName> = {
  info: 'info',
  success: 'checkCircle',
  warning: 'alertTriangle',
  danger: 'alertCircle',
}

const ICON_COLOR: Record<'info' | 'success' | 'warning' | 'danger', string> = {
  info: 'text-primary',
  success: 'text-success',
  warning: 'text-warning',
  danger: 'text-danger',
}

const BG: Record<'info' | 'success' | 'warning' | 'danger', string> = {
  info: 'bg-primary-soft',
  success: 'bg-success-soft',
  warning: 'bg-warning-soft',
  danger: 'bg-danger-soft',
}
</script>

<template>
  <div
    role="alert"
    :class="
      cn(
        'flex items-start gap-3 rounded-card border border-line p-4',
        BG[props.variant],
        props.class,
      )
    "
  >
    <Icon
      :name="ICON_MAP[props.variant]"
      :size="18"
      :class="ICON_COLOR[props.variant]"
      class="mt-0.5"
    />
    <div class="min-w-0">
      <p v-if="title" class="text-14 font-medium text-fg">{{ title }}</p>
      <div class="text-13 leading-5 text-fg-secondary">
        <slot />
      </div>
    </div>
  </div>
</template>
