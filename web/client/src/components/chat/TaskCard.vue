<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { Badge } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import type { AgentTaskCardData } from '@/api/conversations'
import type { AgentTaskStatus } from '@/api/agentTasks'
import { onSyncAgentTaskProgress } from '@/stores/sync'
import { statusBadgeVariant, statusText } from '@/components/agentTasks/agentTaskDisplay'

/**
 * 子 agent 任务汇报卡片（随 origin=task 的消息出现在气泡下方）：状态徽标 +
 * 任务目标摘要，整卡可点，进入 /tasks/{task_id} 任务详情。卡片上的终态是
 * 派发时刻的快照；agent_task.progress 同步事件命中同一任务时就地覆盖显示
 * 的状态（比如汇报已发出但随后任务被恢复重跑），不刷新页面。
 */
const props = defineProps<{ card: AgentTaskCardData }>()

const { t } = useI18n()
const router = useRouter()

/** 同步事件覆盖的实时状态；没有事件到达时为 null（显示卡片自带终态） */
const liveStatus = ref<AgentTaskStatus | null>(null)

const status = computed<AgentTaskStatus>(() => liveStatus.value ?? props.card.status)

let unsubscribe: (() => void) | null = null

onMounted(() => {
  unsubscribe = onSyncAgentTaskProgress((event) => {
    if (event.taskId === props.card.taskId) liveStatus.value = event.status
  })
})

onBeforeUnmount(() => {
  unsubscribe?.()
  unsubscribe = null
})

function openDetail(): void {
  void router.push(`/tasks/${props.card.taskId}`)
}
</script>

<template>
  <button
    type="button"
    class="block w-full max-w-md rounded-card border border-primary/30 bg-primary-soft/60 px-3.5 py-3 text-left outline-none transition-colors duration-150 hover:border-primary/50 focus-visible:ring-2 focus-visible:ring-primary/40"
    data-testid="task-card"
    :data-task-status="status"
    @click="openDetail"
  >
    <div class="flex items-center gap-2">
      <Icon name="layers" :size="15" class="shrink-0 text-primary" />
      <span
        class="min-w-0 flex-1 truncate text-14 font-medium text-fg"
        data-testid="task-card-title"
      >
        {{ card.title }}
      </span>
      <Badge :variant="statusBadgeVariant(status)" data-testid="task-card-status">
        {{ statusText(status, t) }}
      </Badge>
      <Icon name="chevronRight" :size="14" class="shrink-0 text-fg-placeholder" />
    </div>
  </button>
</template>
