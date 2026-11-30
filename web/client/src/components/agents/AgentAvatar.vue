<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { agentAccentMix, isThemeColor } from '@/lib/agents/theme'

/**
 * 智能体头像：只在有头像时渲染（预签名临时地址，约 10 分钟有效；加载失败
 * 或地址过期时整体隐藏，调用方重新拉取即可恢复）。用户确认的口径：未设置
 * 头像时不显示任何占位——不回退名字首字或品牌图形，由调用方保证没有头像时
 * 布局仍然整齐。设置了主题色（服务端跟随头像提取，内置智能体为固定值）时
 * 给图片加一圈主题色描边。
 */
const props = withDefaults(
  defineProps<{
    name: string
    avatarUrl?: string | null
    /** 主题色（#rrggbb 小写）：有头像时作为描边色 */
    themeColor?: string | null
    /** 边长（px） */
    size?: number
    /**
     * 无头像但有主题色时画一圈空心主题色圆环（列表行的对齐口径，默认关闭
     * 保持既有调用点行为不变）；都没有时仍不渲染、不占位
     */
    hollowRing?: boolean
  }>(),
  { size: 36 },
)

const failed = ref(false)
watch(
  () => props.avatarUrl,
  () => {
    failed.value = false
  },
)

const showImage = computed(() => Boolean(props.avatarUrl) && !failed.value)
const ringStyle = computed(() => {
  const ring = agentAccentMix(props.themeColor, 70, 'transparent')
  return ring ? { boxShadow: `0 0 0 2px ${ring}` } : undefined
})
/** 空心圆环：无头像（或加载失败）+ 显式开启 + 主题色合法；描边用主题色本色，深浅主题下都清晰 */
const showRing = computed(
  () => props.hollowRing === true && !showImage.value && isThemeColor(props.themeColor),
)
</script>

<template>
  <span
    v-if="showImage"
    class="inline-flex shrink-0 select-none items-center justify-center overflow-hidden rounded-control bg-primary-soft"
    :style="{ width: `${size}px`, height: `${size}px`, ...ringStyle }"
    :aria-hidden="true"
  >
    <img
      :src="avatarUrl ?? undefined"
      :alt="name"
      class="size-full object-cover"
      data-testid="agent-avatar-image"
      @error="failed = true"
    />
  </span>
  <span
    v-else-if="showRing"
    class="inline-block shrink-0 select-none rounded-control"
    :style="{ width: `${size}px`, height: `${size}px`, boxShadow: `0 0 0 2px ${themeColor}` }"
    data-testid="agent-avatar-ring"
    :aria-hidden="true"
  />
</template>
