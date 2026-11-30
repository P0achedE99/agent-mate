<script setup lang="ts">
defineProps<{ size?: number | string }>()
</script>

<template>
  <!-- 加载指示：颜色跟随 currentColor，便于嵌进按钮或文字 -->
  <svg
    class="animate-spin"
    viewBox="0 0 24 24"
    fill="none"
    :width="size ?? 16"
    :height="size ?? 16"
    aria-hidden="true"
  >
    <circle cx="12" cy="12" r="9" stroke="currentColor" stroke-opacity="0.25" stroke-width="2.5" />
    <path
      d="M21 12a9 9 0 0 0-9-9"
      stroke="currentColor"
      stroke-width="2.5"
      stroke-linecap="round"
    />
  </svg>
</template>
