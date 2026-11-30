<script setup lang="ts">
import { SliderRange, SliderRoot, SliderThumb, SliderTrack } from 'reka-ui'

/**
 * 滑块（reka-ui Slider 封装）：单值范围选择，值变化即时上报。
 * 温度、Top-P 这类模型参数用。
 */
const props = withDefaults(
  defineProps<{
    modelValue: number
    min?: number
    max?: number
    step?: number
    disabled?: boolean
    ariaLabel?: string
  }>(),
  { min: 0, max: 1, step: 0.1 },
)

const emit = defineEmits<{ 'update:modelValue': [number] }>()

function onUpdate(value: number[] | undefined) {
  const next = value?.[0]
  if (next !== undefined && next !== props.modelValue) emit('update:modelValue', next)
}
</script>

<template>
  <SliderRoot
    :model-value="[modelValue]"
    :min="min"
    :max="max"
    :step="step"
    :disabled="disabled"
    :aria-label="ariaLabel"
    class="relative flex h-5 w-full touch-none select-none items-center outline-none"
    @update:model-value="onUpdate"
  >
    <SliderTrack class="relative h-1.5 w-full grow rounded-full bg-panel-secondary">
      <SliderRange class="absolute h-full rounded-full bg-primary" />
    </SliderTrack>
    <SliderThumb
      class="block size-4 rounded-full border border-line bg-white shadow-e1 outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40 disabled:cursor-not-allowed"
      :aria-label="ariaLabel"
    />
  </SliderRoot>
</template>
