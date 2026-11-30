<script setup lang="ts">
import { computed } from 'vue'
import { cn } from '@/lib/utils'

/**
 * 星环品牌标志的统一入口：
 * - plate（默认）：深藏青圆角底板上放标志，直接用导出的底板图标，亮暗主题共用；
 * - mark：只有透明底的标志本体，白色星芒在亮色背景上不可见，仅限深色背景使用。
 * 底板颜色与圆角是品牌令牌（tokens.json 的 brand.logoPlate* / radius.logoPlate），
 * 已烘焙进导出图标本身，这里不再写死任何颜色值。
 */
const props = withDefaults(
  defineProps<{
    /** 形态：plate=深藏青底板（默认）；mark=透明底本体，仅用于深色背景 */
    variant?: 'plate' | 'mark'
    /** 边长（px） */
    size?: number
    /** 是否显示「AgentMate」文字标识 */
    wordmark?: boolean
    /** 文字标识字号档位：sm=15 号（侧栏），lg=20 号（登录页品牌区） */
    wordmarkSize?: 'sm' | 'lg'
    /** 附加到文字标识上的类，便于调用方按折叠状态控制显隐 */
    wordmarkClass?: unknown
  }>(),
  { variant: 'plate', size: 36, wordmark: false, wordmarkSize: 'sm', wordmarkClass: undefined },
)

/** 文字标识的令牌字号档位 */
const WORDMARK_CLASS = { sm: 'text-15', lg: 'text-20' } as const

/** 导出的底板图标尺寸档位，按目标边长就近向上取，避免小图放大发虚 */
const PLATE_SIZES = [32, 48, 64, 192, 256, 512]

const src = computed(() => {
  if (props.variant === 'mark') return '/icons/mark-256.png'
  const target = PLATE_SIZES.find((s) => s >= props.size) ?? PLATE_SIZES[PLATE_SIZES.length - 1]
  return `/icons/icon-${target}.png`
})
</script>

<template>
  <span class="inline-flex shrink-0 items-center gap-2.5">
    <img
      :src="src"
      :width="size"
      :height="size"
      alt="AgentMate"
      class="block select-none"
      draggable="false"
    />
    <span
      v-if="wordmark"
      :class="cn(WORDMARK_CLASS[wordmarkSize], 'font-semibold text-fg', wordmarkClass)"
    >
      AgentMate
    </span>
  </span>
</template>
