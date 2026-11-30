<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import {
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'
import { Icon } from '@/components/icons/Icon'

/**
 * 对话框（reka-ui Dialog 封装）：遮罩 + 居中面板，标题、正文与底部操作区插槽。
 * open 走 v-model:open；Esc 与点遮罩关闭由 reka-ui 处理。
 */
const { t } = useI18n()

defineProps<{
  open: boolean
  title: string
  description?: string
}>()

const emit = defineEmits<{ 'update:open': [boolean] }>()
</script>

<template>
  <DialogRoot :open="open" @update:open="(v) => emit('update:open', v)">
    <DialogPortal>
      <DialogOverlay class="fixed inset-0 z-50 bg-black/40" />
      <DialogContent
        class="fixed left-1/2 top-1/2 z-50 flex w-[calc(100vw-32px)] max-w-lg -translate-x-1/2 -translate-y-1/2 flex-col max-h-[85dvh] overflow-y-auto rounded-card border border-line bg-panel shadow-e3 focus:outline-none"
      >
        <div class="flex items-start justify-between gap-3 p-5 pb-0">
          <div class="min-w-0">
            <DialogTitle class="text-17 font-semibold text-fg">{{ title }}</DialogTitle>
            <DialogDescription v-if="description" class="mt-1 text-13 text-fg-secondary">
              {{ description }}
            </DialogDescription>
          </div>
          <DialogClose
            class="inline-flex size-8 shrink-0 items-center justify-center rounded-control text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
          >
            <Icon name="x" :size="16" />
            <span class="sr-only">{{ t('common.close') }}</span>
          </DialogClose>
        </div>
        <div class="min-w-0 flex-1 p-5">
          <slot />
        </div>
        <div v-if="$slots.footer" class="flex justify-end gap-2 border-t border-line p-4">
          <slot name="footer" />
        </div>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
