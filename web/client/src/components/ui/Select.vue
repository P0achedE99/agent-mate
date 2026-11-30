<script setup lang="ts">
import {
  SelectContent,
  SelectItem,
  SelectItemIndicator,
  SelectItemText,
  SelectPortal,
  SelectRoot,
  SelectTrigger,
  SelectValue,
  SelectViewport,
} from 'reka-ui'
import { Icon } from '@/components/icons/Icon'

/**
 * 下拉选择（reka-ui Select 封装）。
 * items 为「值 → 中文标签」的扁平列表；触发器外观对齐 Input。
 */
export interface SelectItemOption {
  value: string
  label: string
  disabled?: boolean
}

defineProps<{
  modelValue?: string
  items: SelectItemOption[]
  placeholder?: string
  disabled?: boolean
  invalid?: boolean
  /** 无障碍：触发器的可访问名称（配合外部 Label） */
  ariaLabel?: string
}>()

const emit = defineEmits<{ 'update:modelValue': [string] }>()
</script>

<template>
  <SelectRoot
    :model-value="modelValue"
    :disabled="disabled"
    @update:model-value="(v) => emit('update:modelValue', v as string)"
  >
    <SelectTrigger
      :aria-label="ariaLabel"
      :aria-invalid="invalid || undefined"
      class="flex h-10 w-full items-center justify-between gap-2 rounded-control border bg-panel px-3 text-14 text-fg outline-none transition-colors duration-150 ease-standard data-[placeholder]:text-fg-placeholder disabled:cursor-not-allowed disabled:bg-panel-secondary disabled:text-fg-placeholder"
      :class="
        invalid
          ? 'border-danger focus:border-danger focus:ring-2 focus:ring-danger/25'
          : 'border-line hover:border-fg-placeholder/60 focus:border-primary focus:ring-2 focus:ring-primary/25 data-[state=open]:border-primary'
      "
    >
      <SelectValue :placeholder="placeholder" class="min-w-0 truncate" />
      <Icon name="chevronDown" :size="16" class="shrink-0 text-fg-secondary" />
    </SelectTrigger>
    <SelectPortal>
      <SelectContent
        position="popper"
        :side-offset="6"
        class="z-50 max-h-72 min-w-[var(--reka-select-trigger-width)] overflow-y-auto rounded-card border border-line bg-panel shadow-e3"
      >
        <SelectViewport class="p-1">
          <SelectItem
            v-for="item in items"
            :key="item.value"
            :value="item.value"
            :disabled="item.disabled"
            class="flex cursor-default select-none items-center justify-between gap-2 rounded-control px-3 py-2 text-14 text-fg outline-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50 data-[highlighted]:bg-panel-secondary"
          >
            <SelectItemText>{{ item.label }}</SelectItemText>
            <SelectItemIndicator class="shrink-0">
              <Icon name="check" :size="14" class="text-primary" />
            </SelectItemIndicator>
          </SelectItem>
        </SelectViewport>
      </SelectContent>
    </SelectPortal>
  </SelectRoot>
</template>
