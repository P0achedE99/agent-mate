<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Alert, Card } from '@/components/ui'
import { formatDateTime } from '@/lib/datetime'
import type { AdminMonitorGenerations } from '@/api/adminMonitor'

/**
 * 进行中的对话生成分区：大数字 + 最早开始时刻 + 统计口径说明。
 * 统计只覆盖处理本次请求的接口进程；分区出错时契约没有 error 字段，用固定文案。
 */
const props = defineProps<{ generations: AdminMonitorGenerations }>()

const { t } = useI18n()
</script>

<template>
  <section class="space-y-3" data-testid="admin-monitor-generations">
    <h2 class="text-15 font-medium text-fg">{{ t('adminMonitor.sectionGenerations') }}</h2>

    <Alert
      v-if="props.generations.status === 'error'"
      variant="danger"
      :title="t('adminMonitor.generations.statusError')"
      data-testid="admin-monitor-generations-error"
    />
    <Card v-else class="p-5">
      <div class="flex flex-wrap items-end gap-x-6 gap-y-2">
        <p class="text-32 font-semibold leading-none text-fg tabular-nums">
          {{ props.generations.in_flight }}
        </p>
        <p class="text-13 text-fg-secondary" data-testid="admin-monitor-generations-oldest">
          <template v-if="props.generations.oldest_started_at">
            {{
              t('adminMonitor.generations.oldestStartedAt', {
                time: formatDateTime(props.generations.oldest_started_at),
              })
            }}
          </template>
          <template v-else>—</template>
        </p>
      </div>
      <p class="mt-3 text-12 text-fg-placeholder">
        {{ t('adminMonitor.generations.scopeHint') }}
      </p>
    </Card>
  </section>
</template>
