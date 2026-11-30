<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Alert, Card } from '@/components/ui'
import type { AdminMonitorServices } from '@/api/adminMonitor'

/**
 * 服务健康分区：四个基础依赖各一张卡片，健康显示绿点与探测耗时，
 * 不健康显示红点与服务端说明。分区 status=error 时整块显示错误说明。
 */
const props = defineProps<{ services: AdminMonitorServices }>()

const { t } = useI18n()

/** 服务名 → 展示名文案键（全键静态映射，未知服务名回退原名） */
const NAME_KEYS: Record<string, string> = {
  database: 'adminMonitor.services.database',
  redis: 'adminMonitor.services.redis',
  rabbitmq: 'adminMonitor.services.rabbitmq',
  minio: 'adminMonitor.services.minio',
}

function nameKey(name: string): string {
  return NAME_KEYS[name] ?? name
}
</script>

<template>
  <section class="space-y-3" data-testid="admin-monitor-services">
    <h2 class="text-15 font-medium text-fg">{{ t('adminMonitor.sectionServices') }}</h2>

    <!-- 探测没跑完：整块显示服务端说明，不渲染半套卡片误导人 -->
    <Alert
      v-if="props.services.status === 'error'"
      variant="danger"
      :title="props.services.error ?? t('common.error')"
      data-testid="admin-monitor-services-error"
    />
    <div v-else class="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
      <Card v-if="props.services.items.length === 0" class="p-6 text-center">
        <p class="text-13 text-fg-secondary">{{ t('adminMonitor.services.empty') }}</p>
      </Card>
      <Card
        v-for="item in props.services.items"
        :key="item.name"
        class="p-4"
        :data-testid="`admin-monitor-service-${item.name}`"
      >
        <div class="flex items-center gap-2">
          <!-- 健康状态点：语义色由 design tokens 决定，不写死颜色值 -->
          <span
            class="h-2 w-2 shrink-0 rounded-full"
            :class="item.healthy ? 'bg-success' : 'bg-danger'"
            aria-hidden="true"
          />
          <p class="truncate text-14 font-medium text-fg">{{ t(nameKey(item.name)) }}</p>
        </div>
        <p v-if="item.healthy" class="mt-1.5 text-12 text-fg-secondary tabular-nums">
          {{ t('adminMonitor.services.latency', { ms: item.latency_ms }) }}
        </p>
        <p v-else class="mt-1.5 text-12 text-danger">{{ item.message }}</p>
      </Card>
    </div>
  </section>
</template>
