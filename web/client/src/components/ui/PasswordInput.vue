<script setup lang="ts">
import { ref } from 'vue'
import { Icon } from '@/components/icons/Icon'
import Input from './Input.vue'

// 密码输入：内置显示/隐藏切换。标签文案由调用方传入，组件保持无 i18n 依赖
defineProps<{
  modelValue?: string
  placeholder?: string
  invalid?: boolean
  disabled?: boolean
  showLabel?: string
  hideLabel?: string
  /** 供外部 Label 的 for 关联 */
  id?: string
  /** 无障碍名称（无法用可见 Label 关联时） */
  ariaLabel?: string
}>()

const emit = defineEmits<{ 'update:modelValue': [string] }>()

const visible = ref(false)
</script>

<template>
  <div class="relative">
    <Input
      :id="id"
      :model-value="modelValue"
      :type="visible ? 'text' : 'password'"
      :placeholder="placeholder"
      :invalid="invalid"
      :disabled="disabled"
      :aria-label="ariaLabel"
      class="pr-11"
      @update:model-value="emit('update:modelValue', $event)"
    />
    <button
      type="button"
      class="absolute inset-y-0 right-1 my-1 inline-flex w-9 items-center justify-center rounded-[7px] text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      :aria-label="visible ? hideLabel : showLabel"
      :title="visible ? hideLabel : showLabel"
      @click="visible = !visible"
    >
      <Icon :name="visible ? 'eyeOff' : 'eye'" :size="16" />
    </button>
  </div>
</template>
