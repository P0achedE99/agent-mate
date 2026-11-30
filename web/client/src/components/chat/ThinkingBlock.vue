<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { cn } from '@/lib/utils'
import type { StreamPhase } from '@/lib/chat/stream-status'

/**
 * 思考过程区（B4）：生成中默认折叠，折叠头就是状态行（「思考中 / 调用工具中
 * · 已用 N 秒」），有思考文字时给展开箭头、点击可实时查看，再点收起；正文
 * 首字到达后状态秒数撤下、标题退为「思考过程」；完成后保持折叠、可展开回看。
 */
const props = defineProps<{
  content: string
  /** 流式未结束（回答仍在生成） */
  active: boolean
  /** 状态行阶段：流式中且无正文时非空；正文开始后为 null（折叠头退为「思考过程」） */
  status: StreamPhase | null
  /** 状态行已用秒数（从 message.start 起算，整条消息累计） */
  elapsedSeconds: number
}>()

const { t } = useI18n()

// 生成中默认折叠（展开只由用户点击驱动）；完成时自动收起（用户可再展开）
const open = ref(false)
watch(
  () => props.active,
  (active) => {
    if (!active) open.value = false
  },
)

/** 折叠头文案：状态行阶段显示「阶段 · 已用 N 秒」，其余统一「思考过程」 */
const label = computed(() => {
  if (props.active && props.status) {
    const phase = props.status === 'tooling' ? t('chat.streamTooling') : t('chat.streamThinking')
    return `${phase} · ${t('chat.elapsedSeconds', props.elapsedSeconds)}`
  }
  return t('chat.thinkingDone')
})
</script>

<template>
  <div
    class="overflow-hidden rounded-card border border-line bg-panel-secondary"
    data-testid="thinking-block"
  >
    <!-- 无思考文字时折叠头没有可展开的内容：渲染为纯状态行，不出按钮与箭头 -->
    <button
      v-if="content"
      type="button"
      class="flex w-full items-center gap-2 px-3 py-2 text-13 font-medium text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary/40"
      :aria-expanded="open"
      data-testid="thinking-toggle"
      @click="open = !open"
    >
      <Icon v-if="active" name="sparkles" :size="14" class="animate-pulse text-primary" />
      <Icon v-else name="sparkles" :size="14" />
      <span data-testid="thinking-label">{{ label }}</span>
      <Icon
        name="chevronDown"
        :size="14"
        :class="cn('ml-auto transition-transform duration-200', open ? '' : '-rotate-90')"
      />
    </button>
    <div
      v-else
      class="flex items-center gap-2 px-3 py-2 text-13 font-medium text-fg-secondary"
      data-testid="thinking-label"
    >
      <Icon v-if="active" name="sparkles" :size="14" class="animate-pulse text-primary" />
      <Icon v-else name="sparkles" :size="14" />
      <span>{{ label }}</span>
    </div>
    <div v-if="open && content" class="border-t border-line px-3 py-2">
      <p class="whitespace-pre-wrap text-13 leading-5 text-fg-secondary">{{ content }}</p>
    </div>
  </div>
</template>
