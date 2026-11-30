<script setup lang="ts">
import StreamCursor from './StreamCursor.vue'

// 对话气泡：用户右侧主色底，助手左侧面板底；角部半径做非对称处理
defineProps<{
  role: 'user' | 'assistant'
  streaming?: boolean
}>()
</script>

<template>
  <div class="flex w-full" :class="role === 'user' ? 'justify-end' : 'justify-start'">
    <div
      class="max-w-[85%] px-4 py-2.5 text-15 leading-6"
      :class="
        role === 'user'
          ? 'rounded-bubble rounded-br-[7px] bg-primary text-white'
          : 'rounded-bubble rounded-bl-[7px] border border-line bg-panel text-fg'
      "
    >
      <slot />
      <StreamCursor v-if="streaming" />
    </div>
  </div>
</template>
