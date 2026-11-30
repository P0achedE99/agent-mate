<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Badge, Card } from '@/components/ui'
import { formatDateTime } from '@/lib/datetime'
import { formatRelativeTime, type RelativeTimeLabels } from './relative-time'
import type { AdminMonitorFailure, AdminMonitorFailures } from '@/api/adminMonitor'

/**
 * 最近 24 小时失败分区：按时间倒序的失败记录列表。时间用相对时间（悬浮显示
 * 绝对时间），类别用徽标，用户显示易读标识（回退 user_id 前 8 位，再回退 —），
 * 原因一行截断、点击展开全文。空列表给明确文案，partial 在列表上方说明。
 */
const props = defineProps<{ failures: AdminMonitorFailures; now: number }>()

const { t } = useI18n()

const labels = computed<RelativeTimeLabels>(() => ({
  justNow: t('adminMonitor.relative.justNow'),
  secondsAgo: (n) => t('adminMonitor.relative.secondsAgo', { n }),
  minutesAgo: (n) => t('adminMonitor.relative.minutesAgo', { n }),
  hoursAgo: (n) => t('adminMonitor.relative.hoursAgo', { n }),
  daysAgo: (n) => t('adminMonitor.relative.daysAgo', { n }),
}))

function timeText(iso: string): string {
  return formatRelativeTime(iso, props.now, labels.value)
}

/** 失败来源 → 类别徽标文案键（全键静态映射；未知来源回退服务端的类别名） */
const SOURCE_KEYS: Record<string, string> = {
  image_job: 'adminMonitor.failures.sourceImageJob',
  video_job: 'adminMonitor.failures.sourceVideoJob',
  automation_run: 'adminMonitor.failures.sourceAutomationRun',
  agent_task: 'adminMonitor.failures.sourceAgentTask',
  chat_message: 'adminMonitor.failures.sourceChatMessage',
  worker_job: 'adminMonitor.failures.sourceWorkerJob',
  queue_consumer: 'adminMonitor.failures.sourceQueueConsumer',
}

function sourceLabel(item: AdminMonitorFailure): string {
  const key = SOURCE_KEYS[item.source]
  return key ? t(key) : item.kind
}

/** 用户列：易读标识 → user_id 前 8 位 → — */
function userDisplay(item: AdminMonitorFailure): string {
  if (item.user_label) return item.user_label
  if (item.user_id) return item.user_id.slice(0, 8)
  return '—'
}

/** 原因全文展开状态（按记录 id 记；点击切换，展开后再点收起） */
const expanded = ref<Record<string, boolean>>({})

function toggleExpanded(id: string): void {
  expanded.value = { ...expanded.value, [id]: !expanded.value[id] }
}
</script>

<template>
  <section class="space-y-3" data-testid="admin-monitor-failures">
    <h2 class="text-15 font-medium text-fg">
      {{ t('adminMonitor.failures.title', { hours: props.failures.window_hours }) }}
    </h2>

    <Alert
      v-if="props.failures.status === 'error'"
      variant="danger"
      :title="props.failures.error ?? t('adminMonitor.failures.statusError')"
      data-testid="admin-monitor-failures-error"
    />
    <template v-else>
      <!-- partial：部分来源取数失败，取到的照常展示，说明放列表上方 -->
      <Alert
        v-if="props.failures.status === 'partial' && props.failures.error"
        variant="warning"
        :title="props.failures.error"
        data-testid="admin-monitor-failures-partial"
      />
      <Card v-if="props.failures.items.length === 0" class="p-6 text-center">
        <p class="text-13 text-fg-secondary" data-testid="admin-monitor-failures-empty">
          {{ t('adminMonitor.failures.empty', { hours: props.failures.window_hours }) }}
        </p>
      </Card>
      <ul v-else class="space-y-2" data-testid="admin-monitor-failures-list">
        <li v-for="item in props.failures.items" :key="item.id">
          <Card class="p-3" :data-testid="`admin-monitor-failure-${item.id}`">
            <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span
                class="text-12 text-fg-secondary tabular-nums"
                :title="formatDateTime(item.failed_at)"
              >
                {{ timeText(item.failed_at) }}
              </span>
              <Badge variant="neutral">{{ sourceLabel(item) }}</Badge>
              <span class="truncate text-12 text-fg-secondary">
                {{ userDisplay(item) }}
              </span>
            </div>
            <!-- 原因一行截断；点击展开全文，再点收起 -->
            <button
              type="button"
              class="mt-1 block w-full cursor-pointer text-left text-13 text-fg"
              :class="expanded[item.id] ? 'whitespace-normal break-words' : 'truncate'"
              :data-testid="`admin-monitor-failure-reason-${item.id}`"
              @click="toggleExpanded(item.id)"
            >
              {{ item.error_message }}
            </button>
          </Card>
        </li>
      </ul>
    </template>
  </section>
</template>
