<script setup lang="ts">
import { computed, useAttrs } from 'vue'

/**
 * 多行文本框：外观对齐 Input，可选字数统计（配 maxlength 使用）。
 * 透传 attrs（id、aria 等落在 textarea 元素上，供 label for 关联）。
 */
defineOptions({ inheritAttrs: false })
const attrs = useAttrs()
const props = defineProps<{
  modelValue?: string
  placeholder?: string
  invalid?: boolean
  disabled?: boolean
  rows?: number
  maxlength?: number
  /** 显示「已输入 / 上限」字数统计 */
  showCount?: boolean
}>()

const emit = defineEmits<{ 'update:modelValue': [string] }>()

const count = computed(() => (props.modelValue ?? '').length)
</script>

<template>
  <div class="space-y-1">
    <textarea
      v-bind="attrs"
      :value="modelValue"
      :placeholder="placeholder"
      :disabled="disabled"
      :rows="rows ?? 4"
      :maxlength="maxlength"
      :aria-invalid="invalid || undefined"
      class="w-full resize-y rounded-control border bg-panel p-3 text-14 leading-5 text-fg outline-none transition-colors duration-150 ease-standard placeholder:text-fg-placeholder disabled:cursor-not-allowed disabled:bg-panel-secondary disabled:text-fg-placeholder"
      :class="
        invalid
          ? 'border-danger focus:border-danger focus:ring-2 focus:ring-danger/25'
          : 'border-line hover:border-fg-placeholder/60 focus:border-primary focus:ring-2 focus:ring-primary/25'
      "
      @input="emit('update:modelValue', ($event.target as HTMLTextAreaElement).value)"
    />
    <p v-if="showCount && maxlength" class="text-right text-12 text-fg-placeholder">
      {{ count }} / {{ maxlength }}
    </p>
  </div>
</template>
