<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiGetAgentFamiliarity, type AgentFamiliarity } from '@/api/agents'
import { familiarityLevelKey } from '@/components/agents/familiarity'

/**
 * 熟悉度小徽标（智能体列表卡片右上角）：等级名 + 分数，让用户一眼看到哪个
 * 智能体最懂自己。每个徽标独立加载自己的数据，不阻塞列表本身；加载中与
 * 失败都静默不显示（失败常见于该智能体暂不可查，不值得打扰用户）。
 */
const props = defineProps<{ agentId: string }>()

const { t } = useI18n()

const data = ref<AgentFamiliarity | null>(null)

onMounted(async () => {
  try {
    data.value = await apiGetAgentFamiliarity(props.agentId)
  } catch {
    // 静默：徽标是锦上添花的信息，失败就当没有
  }
})
</script>

<template>
  <span
    v-if="data"
    class="inline-flex shrink-0 items-center gap-1 rounded-full border border-line px-2 py-0.5 text-11 font-medium text-fg-secondary"
    :data-testid="`familiarity-badge-${data.level}`"
    :title="t('agents.familiarity.title')"
  >
    <span>{{ t(familiarityLevelKey(data.level)) }}</span>
    <span class="tabular-nums">{{ data.score }}</span>
  </span>
</template>
