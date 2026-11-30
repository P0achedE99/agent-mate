<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Card, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { apiGetAgentFamiliarity, type AgentFamiliarity, type MemoryScope } from '@/api/agents'
import {
  familiarityLevelKey,
  familiarityRingColor,
  familiarityRingDasharray,
  familiaritySummary,
  familiarityTipKey,
  familiarityTipLink,
  RING_RADIUS,
} from '@/components/agents/familiarity'

/**
 * 熟悉度卡片（编辑页）：展示这个智能体有多了解当前用户——记忆本来就在起
 * 作用，这里只是把了解程度可视化。左侧进度环显示分数（环色按等级由浅到深），
 * 右侧等级与人话说明；下方三个小指标与「让它更懂你」建议。只对已保存的
 * 智能体渲染，加载失败可重试，从不影响页面其它部分。
 */
const props = defineProps<{
  agentId: string
  /** 关了记忆就不提「记得多少事」（后端此时记忆分项也为 0） */
  memoryEnabled: boolean
  /** 记得的事按范围取口径：isolated 独立池 / global 全局池 */
  memoryScope: MemoryScope
}>()

const { t } = useI18n()

const loading = ref(true)
const loadError = ref('')
const data = ref<AgentFamiliarity | null>(null)

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    data.value = await apiGetAgentFamiliarity(props.agentId)
  } catch (e) {
    data.value = null
    loadError.value = e instanceof ApiError ? e.message : t('agents.familiarity.loadFailed')
  } finally {
    loading.value = false
  }
}

function retry() {
  void load()
}

onMounted(() => {
  void load()
})

/** 记得的事的口径：独立池显示专属记忆、全局范围显示通用记忆 */
const memoryCount = computed(() => {
  if (!data.value) return 0
  return props.memoryScope === 'isolated'
    ? data.value.metrics.memoriesOwn
    : data.value.metrics.memoriesShared
})

const levelName = computed(() =>
  data.value ? t(familiarityLevelKey(data.value.level)) : '',
)

const summary = computed(() => {
  if (!data.value) return ''
  return familiaritySummary(
    data.value.metrics,
    { memoryEnabled: props.memoryEnabled, memoryCount: memoryCount.value },
    t,
  )
})

const ringColor = computed(() =>
  data.value ? familiarityRingColor(data.value.level) : 'transparent',
)
const ringDasharray = computed(() => familiarityRingDasharray(data.value?.score ?? 0))
const scoreLabel = computed(() =>
  data.value
    ? t('agents.familiarity.scoreAria', { score: data.value.score, level: levelName.value })
    : '',
)
</script>

<template>
  <Card class="p-4" data-testid="agent-familiarity">
    <!-- 加载中 -->
    <template v-if="loading">
      <div class="flex items-center gap-4">
        <Skeleton class="h-20 w-20 shrink-0 rounded-full" />
        <div class="min-w-0 flex-1 space-y-2">
          <Skeleton class="h-5 w-24" />
          <Skeleton class="h-4 w-full max-w-sm" />
        </div>
      </div>
      <div class="mt-4 grid gap-2 sm:grid-cols-3">
        <Skeleton v-for="i in 3" :key="i" class="h-14 w-full" />
      </div>
    </template>

    <!-- 加载失败：可重试 -->
    <Alert v-else-if="loadError" variant="danger" :title="loadError" data-testid="familiarity-error">
      <button
        type="button"
        class="font-medium text-link hover:underline"
        data-testid="familiarity-retry"
        @click="retry"
      >
        {{ t('common.retry') }}
      </button>
    </Alert>

    <!-- 主体：进度环 + 等级说明 + 指标 + 建议 -->
    <template v-else-if="data">
      <div class="flex items-center gap-4">
        <!-- 环与分数对读屏是一句话（aria-label），内部圆形不加语义 -->
        <svg
          viewBox="0 0 72 72"
          class="h-20 w-20 shrink-0"
          role="img"
          :aria-label="scoreLabel"
        >
          <circle
            :cx="36"
            :cy="36"
            :r="RING_RADIUS"
            fill="none"
            stroke="var(--am-border)"
            stroke-width="6"
          />
          <circle
            :cx="36"
            :cy="36"
            :r="RING_RADIUS"
            fill="none"
            :stroke="ringColor"
            stroke-width="6"
            stroke-linecap="round"
            :stroke-dasharray="ringDasharray"
            transform="rotate(-90 36 36)"
          />
          <text
            x="36"
            y="41"
            text-anchor="middle"
            fill="currentColor"
            class="text-18 font-semibold tabular-nums text-fg"
            data-testid="familiarity-score"
          >
            {{ data.score }}
          </text>
        </svg>
        <div class="min-w-0">
          <p class="text-12 text-fg-secondary">{{ t('agents.familiarity.title') }}</p>
          <p class="text-16 font-semibold text-fg" data-testid="familiarity-level">
            {{ levelName }}
          </p>
          <p class="mt-0.5 text-13 leading-5 text-fg-secondary" data-testid="familiarity-summary">
            {{ summary }}
          </p>
        </div>
      </div>

      <div class="mt-4 grid gap-2 sm:grid-cols-3">
        <div class="rounded-lg border border-line p-3" data-testid="familiarity-metric-chat">
          <p class="text-12 text-fg-secondary">{{ t('agents.familiarity.metricChat') }}</p>
          <p class="mt-1 text-13 font-medium text-fg">
            {{
              t('agents.familiarity.chatValue', {
                conversations: data.metrics.conversations,
                messages: data.metrics.messages,
              })
            }}
          </p>
        </div>
        <div class="rounded-lg border border-line p-3" data-testid="familiarity-metric-memory">
          <p class="text-12 text-fg-secondary">{{ t('agents.familiarity.metricMemory') }}</p>
          <p class="mt-1 text-13 font-medium text-fg">
            {{
              props.memoryScope === 'isolated'
                ? t('agents.familiarity.memoryOwnValue', { count: data.metrics.memoriesOwn })
                : t('agents.familiarity.memorySharedValue', { count: data.metrics.memoriesShared })
            }}
          </p>
        </div>
        <div class="rounded-lg border border-line p-3" data-testid="familiarity-metric-profile">
          <p class="text-12 text-fg-secondary">{{ t('agents.familiarity.metricProfile') }}</p>
          <p class="mt-1 text-13 font-medium text-fg">
            {{
              data.metrics.profileReady
                ? t('agents.familiarity.profileReady')
                : t('agents.familiarity.profileMissing')
            }}
          </p>
        </div>
      </div>

      <!-- 建议：tips 非空才出现；能链的做成链接（完善画像 → 记忆页） -->
      <div
        v-if="data.tips.length"
        class="mt-4 border-t border-line pt-3"
        data-testid="familiarity-tips"
      >
        <p class="text-13 font-medium text-fg">{{ t('agents.familiarity.tipsTitle') }}</p>
        <ul class="mt-2 space-y-1.5">
          <li
            v-for="tip in data.tips"
            :key="tip"
            class="flex items-start gap-1.5 text-13 text-fg-secondary"
          >
            <Icon name="sparkles" :size="14" class="mt-0.5 shrink-0 text-primary" />
            <RouterLink
              v-if="familiarityTipLink(tip)"
              :to="familiarityTipLink(tip)!"
              class="font-medium text-link hover:underline"
              :data-testid="`familiarity-tip-${tip}`"
            >
              {{ t(familiarityTipKey(tip)) }}
            </RouterLink>
            <span v-else :data-testid="`familiarity-tip-${tip}`">
              {{ t(familiarityTipKey(tip)) }}
            </span>
          </li>
        </ul>
      </div>
    </template>
  </Card>
</template>
