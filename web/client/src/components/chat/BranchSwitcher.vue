<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'

/**
 * 分支切换器：同一父节点下有多条消息时显示「‹ 2/3 ›」。
 * 切换只改本地视图（见 message-tree.ts），不产生请求。
 */
const props = defineProps<{
  /** 当前兄弟序号（从 1 开始） */
  index: number
  count: number
}>()

const emit = defineEmits<{ prev: []; next: [] }>()

const { t } = useI18n()
const disabledPrev = props.index <= 1
const disabledNext = props.index >= props.count
</script>

<template>
  <div
    class="inline-flex items-center gap-0.5 rounded-control border border-line bg-panel text-12 text-fg-secondary"
    data-testid="branch-switcher"
  >
    <button
      type="button"
      class="inline-flex size-6 items-center justify-center rounded-control outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-40"
      :aria-label="t('chat.prevBranch')"
      :disabled="disabledPrev"
      @click="emit('prev')"
    >
      <Icon name="chevronLeft" :size="13" />
    </button>
    <span class="min-w-8 text-center tabular-nums" :aria-label="t('chat.branchPosition')">
      {{ index }}/{{ count }}
    </span>
    <button
      type="button"
      class="inline-flex size-6 items-center justify-center rounded-control outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40 disabled:opacity-40"
      :aria-label="t('chat.nextBranch')"
      :disabled="disabledNext"
      @click="emit('next')"
    >
      <Icon name="chevronRight" :size="13" />
    </button>
  </div>
</template>
