<script setup lang="ts">
import { SwitchRoot, SwitchThumb } from 'reka-ui'

// 开关：reka-ui 无样式组件 + 令牌化样式。
// 视觉高度 24px 低于触控下限，用 ::before 外扩 8px 命中区（40px+）而不改视觉尺寸
defineProps<{
  modelValue?: boolean
  disabled?: boolean
}>()

const emit = defineEmits<{ 'update:checked': [boolean] }>()
</script>

<template>
  <SwitchRoot
    :model-value="modelValue"
    :disabled="disabled"
    class="relative inline-flex h-6 w-11 shrink-0 cursor-pointer items-center rounded-full border border-transparent outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40 before:absolute before:-inset-2 before:content-[''] data-[state=checked]:bg-primary data-[state=unchecked]:bg-line data-[disabled]:cursor-not-allowed data-[disabled]:opacity-60"
    @update:model-value="emit('update:checked', Boolean($event))"
  >
    <SwitchThumb
      class="pointer-events-none block size-5 rounded-full bg-white shadow-e1 transition-transform duration-150 ease-emphasized data-[state=checked]:translate-x-[22px] data-[state=unchecked]:translate-x-0.5"
    />
  </SwitchRoot>
</template>
