<script setup lang="ts">
import { CheckboxIndicator, CheckboxRoot } from 'reka-ui'
import { Icon } from '@/components/icons/Icon'

/**
 * 复选框（reka-ui Checkbox 封装）：勾选块 + 可选文字标签。
 * 整块可点，方便「能力多选」「工具开关」这类场景直接铺开使用。
 */
defineProps<{
  modelValue?: boolean
  label?: string
  disabled?: boolean
  description?: string
}>()

const emit = defineEmits<{ 'update:modelValue': [boolean] }>()
</script>

<template>
  <label class="group flex cursor-pointer select-none items-start gap-2.5 outline-none">
    <CheckboxRoot
      :model-value="modelValue"
      :disabled="disabled"
      class="mt-0.5 flex size-4.5 shrink-0 items-center justify-center rounded-[6px] border transition-colors duration-150 ease-standard group-focus-visible:ring-2 group-focus-visible:ring-primary/40 data-[state=checked]:border-primary data-[state=checked]:bg-primary data-[state=indeterminate]:border-primary data-[state=indeterminate]:bg-primary"
      :class="modelValue ? 'border-primary' : 'border-line bg-panel hover:border-fg-placeholder/60'"
      @update:model-value="(v) => emit('update:modelValue', v === true)"
    >
      <CheckboxIndicator>
        <Icon name="check" :size="12" class="text-white" stroke-width="3" />
      </CheckboxIndicator>
    </CheckboxRoot>
    <span class="min-w-0">
      <span class="block text-14 text-fg group-has-[[data-disabled]]:opacity-50">
        <slot>{{ label }}</slot>
      </span>
      <span v-if="description" class="mt-0.5 block text-12 text-fg-secondary">
        {{ description }}
      </span>
    </span>
  </label>
</template>
