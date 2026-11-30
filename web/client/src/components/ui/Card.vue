<script setup lang="ts">
import type { HTMLAttributes } from 'vue'
import { cn } from '@/lib/utils'

// 卡片：面板底 + 大圆角 + 一档阴影
const props = defineProps<{ class?: HTMLAttributes['class'] }>()
</script>

<template>
  <div :class="cn('rounded-card border border-line bg-panel shadow-e1', props.class)">
    <slot />
  </div>
</template>
