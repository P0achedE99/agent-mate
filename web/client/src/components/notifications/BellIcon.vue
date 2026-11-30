<script setup lang="ts">
/**
 * 铃铛图标（顶栏通知入口与通知页空态共用）。
 * 不进 components/icons 的公共图标表：目前只有通知功能用到，收敛在本目录，
 * 避免给全局 IconName 增项。描边风格与全局 Icon 一致（24x24、stroke 2）。
 */
withDefaults(defineProps<{ size?: number | string }>(), { size: 18 })
</script>

<template>
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 24 24"
    :width="size"
    :height="size"
    fill="none"
    stroke="currentColor"
    stroke-width="2"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
    class="shrink-0"
  >
    <path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9" />
    <path d="M10.3 21a1.94 1.94 0 0 0 3.4 0" />
  </svg>
</template>
