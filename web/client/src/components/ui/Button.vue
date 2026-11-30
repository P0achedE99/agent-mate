<script setup lang="ts">
import { cva, type VariantProps } from 'class-variance-authority'
import Spinner from './Spinner.vue'

/**
 * 按钮（主要 / 次要 / 幽灵 / 危险，三档尺寸）。
 * 颜色全部来自设计令牌映射的工具类，不写字面量色值。
 */
const buttonVariants = cva(
  'inline-flex select-none items-center justify-center gap-2 whitespace-nowrap rounded-control font-medium outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-55',
  {
    variants: {
      variant: {
        primary: 'bg-primary text-white hover:bg-primary-hover',
        secondary: 'border border-line bg-panel text-fg hover:bg-panel-secondary',
        ghost: 'text-fg-secondary hover:bg-panel-secondary hover:text-fg',
        danger: 'bg-danger text-white hover:opacity-90',
      },
      size: {
        sm: 'h-8 px-3 text-13',
        md: 'h-10 px-4 text-14',
        lg: 'h-11 px-5 text-15',
      },
    },
    defaultVariants: {
      variant: 'primary',
      size: 'md',
    },
  },
)

export type ButtonVariants = VariantProps<typeof buttonVariants>

withDefaults(
  defineProps<{
    variant?: ButtonVariants['variant']
    size?: ButtonVariants['size']
    type?: 'button' | 'submit'
    disabled?: boolean
    loading?: boolean
  }>(),
  { type: 'button' },
)
</script>

<template>
  <button
    :type="type"
    :class="buttonVariants({ variant, size })"
    :disabled="disabled || loading"
    :aria-busy="loading || undefined"
  >
    <Spinner v-if="loading" :size="14" />
    <slot />
  </button>
</template>
