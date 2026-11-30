<script setup lang="ts">
import { useI18n } from 'vue-i18n'

/**
 * 分块上下文三段视图：上一块 / 本块 / 下一块。
 * 正文是纯文本（保留换行），不当 Markdown 渲染；检索测试与分块查看器共用。
 */
defineProps<{
  contextBefore: string | null
  content: string
  contextAfter: string | null
}>()

const { t } = useI18n()
</script>

<template>
  <div class="space-y-3" data-testid="chunk-context">
    <div v-if="contextBefore" data-testid="chunk-context-before">
      <p class="mb-1 text-12 font-medium text-fg-placeholder">
        {{ t('knowledge.chunkContext.before') }}
      </p>
      <div
        class="whitespace-pre-wrap rounded-card border border-line bg-panel-secondary p-3 font-mono text-12 leading-5 text-fg-secondary"
      >
        {{ contextBefore }}
      </div>
    </div>
    <div data-testid="chunk-context-current">
      <p class="mb-1 text-12 font-medium text-primary">{{ t('knowledge.chunkContext.current') }}</p>
      <div
        class="whitespace-pre-wrap rounded-card border border-primary/40 bg-panel p-3 font-mono text-13 leading-6 text-fg"
      >
        {{ content }}
      </div>
    </div>
    <div v-if="contextAfter" data-testid="chunk-context-after">
      <p class="mb-1 text-12 font-medium text-fg-placeholder">
        {{ t('knowledge.chunkContext.after') }}
      </p>
      <div
        class="whitespace-pre-wrap rounded-card border border-line bg-panel-secondary p-3 font-mono text-12 leading-5 text-fg-secondary"
      >
        {{ contextAfter }}
      </div>
    </div>
  </div>
</template>
