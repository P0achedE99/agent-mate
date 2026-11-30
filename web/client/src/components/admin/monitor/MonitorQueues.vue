<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Alert, Badge, Card } from '@/components/ui'
import type { AdminMonitorQueues } from '@/api/adminMonitor'

/**
 * 队列积压分区：每个业务队列一行（中文名 + 英文原名小字），待处理 / 消费者 /
 * 重试中 / 死信 / 状态。死信 > 0 标红、重试 > 0 标黄；队列缺失或取数失败在
 * 状态列说明。分区 partial 在列表上方说明，error 整块显示错误。
 */
const props = defineProps<{ queues: AdminMonitorQueues }>()

const { t } = useI18n()

/** 队列原名 → 中文名文案键（全键静态映射；没映射到的原名直出） */
const NAME_KEYS: Record<string, string> = {
  'agentmate.title': 'adminMonitor.queues.names.title',
  'agentmate.ingest': 'adminMonitor.queues.names.ingest',
  'agentmate.automation.run': 'adminMonitor.queues.names.automationRun',
  'agentmate.agenttask': 'adminMonitor.queues.names.agentTask',
  'agentmate.memory': 'adminMonitor.queues.names.memory',
  'agentmate.summary': 'adminMonitor.queues.names.summary',
  'agentmate.attachment.summary': 'adminMonitor.queues.names.attachmentSummary',
  'agentmate.account.purge': 'adminMonitor.queues.names.accountPurge',
}

/** 中文名；没映射到返回 null，模板里直接显示原名 */
function displayName(name: string): string | null {
  const key = NAME_KEYS[name]
  return key ? t(key) : null
}
</script>

<template>
  <section class="space-y-3" data-testid="admin-monitor-queues">
    <h2 class="text-15 font-medium text-fg">{{ t('adminMonitor.sectionQueues') }}</h2>

    <Alert
      v-if="props.queues.status === 'error'"
      variant="danger"
      :title="props.queues.error ?? t('common.error')"
      data-testid="admin-monitor-queues-error"
    />
    <template v-else>
      <!-- partial：个别队列缺失或取数失败，取到的照常展示，说明放列表上方 -->
      <Alert
        v-if="props.queues.status === 'partial' && props.queues.error"
        variant="warning"
        :title="props.queues.error"
        data-testid="admin-monitor-queues-partial"
      />
      <Card v-if="props.queues.items.length === 0" class="p-6 text-center">
        <p class="text-13 text-fg-secondary">{{ t('adminMonitor.queues.empty') }}</p>
      </Card>
      <div v-else class="overflow-x-auto">
        <table class="w-full min-w-[640px] text-13" data-testid="admin-monitor-queues-table">
          <thead>
            <tr class="border-b border-line text-left text-12 text-fg-placeholder">
              <th scope="col" class="py-2 pr-3 font-medium">{{ t('adminMonitor.queues.colQueue') }}</th>
              <th scope="col" class="py-2 pr-3 text-right font-medium">{{ t('adminMonitor.queues.colReady') }}</th>
              <th scope="col" class="py-2 pr-3 text-right font-medium">{{ t('adminMonitor.queues.colConsumers') }}</th>
              <th scope="col" class="py-2 pr-3 text-right font-medium">{{ t('adminMonitor.queues.colRetry') }}</th>
              <th scope="col" class="py-2 pr-3 text-right font-medium">{{ t('adminMonitor.queues.colDead') }}</th>
              <th scope="col" class="py-2 font-medium">{{ t('adminMonitor.queues.colStatus') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="queue in props.queues.items"
              :key="queue.name"
              class="border-b border-line/60 last:border-0"
              :data-testid="`admin-monitor-queue-${queue.name}`"
            >
              <td class="py-2.5 pr-3">
                <p class="font-medium text-fg">{{ displayName(queue.name) ?? queue.name }}</p>
                <!-- 中文名与原名不同时才补小字原名 -->
                <p v-if="displayName(queue.name)" class="text-11 text-fg-placeholder">
                  {{ queue.name }}
                </p>
              </td>
              <td class="py-2.5 pr-3 text-right text-fg-secondary tabular-nums">
                {{ queue.messages_ready }}
              </td>
              <td class="py-2.5 pr-3 text-right text-fg-secondary tabular-nums">
                {{ queue.consumers }}
              </td>
              <td
                class="py-2.5 pr-3 text-right tabular-nums"
                :class="queue.retry > 0 ? 'font-medium text-warning' : 'text-fg-secondary'"
              >
                {{ queue.retry }}
              </td>
              <td
                class="py-2.5 pr-3 text-right tabular-nums"
                :class="queue.dead > 0 ? 'font-medium text-danger' : 'text-fg-secondary'"
              >
                {{ queue.dead }}
              </td>
              <td class="py-2.5">
                <Badge v-if="queue.missing" variant="danger">
                  {{ t('adminMonitor.queues.missing') }}
                </Badge>
                <template v-else-if="queue.error">
                  <Badge variant="danger">{{ t('adminMonitor.queues.error') }}</Badge>
                  <p class="mt-1 text-12 text-danger">{{ queue.error }}</p>
                </template>
                <span v-else class="text-fg-placeholder">—</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </section>
</template>
