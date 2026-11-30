<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Badge, Card } from '@/components/ui'
import { formatDateTime } from '@/lib/datetime'
import { formatRelativeTime, type RelativeTimeLabels } from './relative-time'
import type { AdminMonitorWorker } from '@/api/adminMonitor'

/**
 * Worker 心跳分区：状态徽标（正常 / 没有存活 / 读不到心跳）+ 实例表格。
 * 最近心跳用相对时间展示，now 由父组件每次轮询后更新，表格随之刷新。
 */
const props = defineProps<{ worker: AdminMonitorWorker; now: number }>()

const { t } = useI18n()

const labels = computed<RelativeTimeLabels>(() => ({
  justNow: t('adminMonitor.relative.justNow'),
  secondsAgo: (n) => t('adminMonitor.relative.secondsAgo', { n }),
  minutesAgo: (n) => t('adminMonitor.relative.minutesAgo', { n }),
  hoursAgo: (n) => t('adminMonitor.relative.hoursAgo', { n }),
  daysAgo: (n) => t('adminMonitor.relative.daysAgo', { n }),
}))

function heartbeatText(iso: string): string {
  return formatRelativeTime(iso, props.now, labels.value)
}

const badge = computed(() => {
  switch (props.worker.status) {
    case 'ok':
      return {
        variant: 'success' as const,
        text: t('adminMonitor.worker.statusOk', { count: props.worker.instances.length }),
      }
    case 'down':
      return { variant: 'danger' as const, text: t('adminMonitor.worker.statusDown') }
    default:
      return { variant: 'warning' as const, text: t('adminMonitor.worker.statusError') }
  }
})
</script>

<template>
  <section class="space-y-3" data-testid="admin-monitor-worker">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2">
        <h2 class="text-15 font-medium text-fg">{{ t('adminMonitor.sectionWorker') }}</h2>
        <Badge :variant="badge.variant" data-testid="admin-monitor-worker-badge">
          {{ badge.text }}
        </Badge>
      </div>
      <p class="text-12 text-fg-placeholder">
        {{ t('adminMonitor.worker.staleHint', { seconds: props.worker.stale_after_s }) }}
      </p>
    </div>

    <!-- 读不到心跳：说明原因（例如 Redis 不可用），黄徽标已在上方 -->
    <Alert
      v-if="props.worker.status === 'error'"
      variant="warning"
      :title="props.worker.error ?? t('common.error')"
      data-testid="admin-monitor-worker-error"
    />
    <Card v-else-if="props.worker.instances.length === 0" class="p-6 text-center">
      <p class="text-13 text-fg-secondary">{{ t('adminMonitor.worker.empty') }}</p>
    </Card>
    <!-- 窄屏（375px）放不下五列表格：外层横向滚动，表格保持可读宽度 -->
    <div v-else class="overflow-x-auto">
      <table class="w-full min-w-[560px] text-13" data-testid="admin-monitor-worker-table">
        <thead>
          <tr class="border-b border-line text-left text-12 text-fg-placeholder">
            <th scope="col" class="py-2 pr-3 font-medium">{{ t('adminMonitor.worker.colHostname') }}</th>
            <th scope="col" class="py-2 pr-3 font-medium">{{ t('adminMonitor.worker.colPid') }}</th>
            <th scope="col" class="py-2 pr-3 font-medium">{{ t('adminMonitor.worker.colStartedAt') }}</th>
            <th scope="col" class="py-2 pr-3 font-medium">{{ t('adminMonitor.worker.colHeartbeat') }}</th>
            <th scope="col" class="py-2 font-medium">{{ t('adminMonitor.worker.colVersion') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="instance in props.worker.instances"
            :key="instance.instance_id"
            class="border-b border-line/60 last:border-0"
            :data-testid="`admin-monitor-worker-${instance.instance_id}`"
          >
            <td class="py-2.5 pr-3 font-medium text-fg">{{ instance.hostname }}</td>
            <td class="py-2.5 pr-3 text-fg-secondary tabular-nums">{{ instance.pid }}</td>
            <td class="py-2.5 pr-3 text-fg-secondary">{{ formatDateTime(instance.started_at) }}</td>
            <td
              class="py-2.5 pr-3 text-fg-secondary"
              :title="formatDateTime(instance.last_heartbeat_at)"
            >
              {{ heartbeatText(instance.last_heartbeat_at) }}
            </td>
            <td class="py-2.5 text-fg-secondary">
              <code class="rounded bg-panel-secondary px-1.5 py-0.5 font-mono text-12">
                {{ instance.version }}
              </code>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
