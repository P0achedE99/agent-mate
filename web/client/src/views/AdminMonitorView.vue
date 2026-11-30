<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Badge, Button, Card, Skeleton } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiGetAdminMonitor, type AdminMonitorSnapshot } from '@/api/adminMonitor'
import MonitorServices from '@/components/admin/monitor/MonitorServices.vue'
import MonitorWorker from '@/components/admin/monitor/MonitorWorker.vue'
import MonitorQueues from '@/components/admin/monitor/MonitorQueues.vue'
import MonitorGenerations from '@/components/admin/monitor/MonitorGenerations.vue'
import MonitorFailures from '@/components/admin/monitor/MonitorFailures.vue'

/**
 * 运行监控（仅管理员）：轮询 GET /admin/monitor 展示一次全量快照的五个分区。
 * 页面可见时每 10 秒刷新一次，隐藏即停、回前台立即补一次；上一轮未返回时不
 * 叠加新请求。请求失败保留上一次快照但整体置灰并标注可能过期；首次加载给骨架。
 */
const { t } = useI18n()

const POLL_INTERVAL_MS = 10_000

const snapshot = ref<AdminMonitorSnapshot | null>(null)
/** 首次加载（还没有任何快照）才显示骨架；后续刷新静默进行 */
const loading = ref(true)
/** 最近一次请求失败的可展示原因；非空时快照置灰并标注可能过期 */
const fetchError = ref<string | null>(null)
/** 在途守卫：上一轮未返回时不叠加新请求，也兼作手动刷新按钮的 loading */
const inFlight = ref(false)
/** 相对时间的基准：每次成功刷新后更新，Worker 心跳与失败时间随之刷新 */
const nowTick = ref(Date.now())

async function refresh(): Promise<void> {
  if (inFlight.value) return
  inFlight.value = true
  try {
    const data = await apiGetAdminMonitor()
    snapshot.value = data
    nowTick.value = Date.now()
    fetchError.value = null
  } catch (e) {
    // 保留上一次快照：只记错误原因，等下一次轮询或手动重试
    fetchError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    inFlight.value = false
    loading.value = false
  }
}

// ---- 轮询：页面可见时每 10 秒一次；隐藏即停，回前台立即补一次 ----
const pageVisible = ref(document.visibilityState === 'visible')
let pollTimer: ReturnType<typeof setInterval> | null = null

function stopPolling(): void {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

function startPolling(): void {
  if (pollTimer) return
  pollTimer = setInterval(() => void refresh(), POLL_INTERVAL_MS)
}

watch(pageVisible, (visible) => {
  if (visible) startPolling()
  else stopPolling()
})

function onVisibilityChange(): void {
  pageVisible.value = document.visibilityState === 'visible'
  // 回到页面立即刷一次，不等下个周期
  if (pageVisible.value) void refresh()
}

onMounted(() => {
  void refresh()
  startPolling()
  document.addEventListener('visibilitychange', onVisibilityChange)
})

onBeforeUnmount(() => {
  stopPolling()
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

// ---- 总览条：一切正常 / 有 N 处需要关注 ----
const attentionCount = computed(() => {
  const data = snapshot.value
  if (!data) return 0
  let count = 0
  count += data.services.items.filter((item) => !item.healthy).length
  if (data.worker.status !== 'ok') count += 1
  count += data.queues.items.filter((item) => item.dead > 0).length
  count += data.recent_failures.items.length
  return count
})

const allGood = computed(() => attentionCount.value === 0)

/** 快照采集时刻（HH:mm:ss） */
const collectedAt = computed(() => {
  const data = snapshot.value
  if (!data) return ''
  const time = new Date(data.collected_at).getTime()
  return Number.isFinite(time) ? new Date(time).toLocaleTimeString() : ''
})
</script>

<template>
  <div class="mx-auto w-full max-w-5xl space-y-5 px-4 py-6 md:px-6" data-testid="admin-monitor-view">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('adminMonitor.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('adminMonitor.subtitle') }}</p>
      </div>
      <Button
        variant="secondary"
        :loading="inFlight"
        data-testid="admin-monitor-refresh"
        @click="refresh"
      >
        {{ t('common.refresh') }}
      </Button>
    </div>

    <!-- 请求失败：错误条 + 重试；上一次的快照保留但置灰（模板下方统一降透明度） -->
    <div v-if="fetchError" class="flex items-center gap-3" data-testid="admin-monitor-error">
      <Alert variant="danger" :title="fetchError" class="flex-1" />
      <Button variant="secondary" data-testid="admin-monitor-retry" @click="refresh">
        {{ t('common.retry') }}
      </Button>
    </div>

    <!-- 首次加载：骨架占位，不留白 -->
    <div v-if="loading" class="space-y-3" data-testid="admin-monitor-loading">
      <Skeleton v-for="i in 3" :key="i" class="h-28 w-full" />
    </div>

    <template v-else-if="snapshot">
      <!-- 快照整体：请求失败时置灰并标注可能过期，旧数据仍可读但不能误当实时 -->
      <div class="space-y-5 transition-opacity" :class="fetchError ? 'opacity-50' : ''">
        <Card class="flex flex-wrap items-center gap-x-4 gap-y-2 p-4" data-testid="admin-monitor-overview">
          <Badge
            :variant="allGood ? 'success' : 'warning'"
            data-testid="admin-monitor-overview-state"
          >
            {{
              allGood
                ? t('adminMonitor.allGood')
                : t('adminMonitor.issuesCount', { count: attentionCount })
            }}
          </Badge>
          <p class="text-12 text-fg-secondary">
            {{ t('adminMonitor.updatedAt', { time: collectedAt }) }}
          </p>
          <Badge v-if="fetchError" variant="warning" data-testid="admin-monitor-stale">
            {{ t('adminMonitor.staleData') }}
          </Badge>
        </Card>

        <MonitorServices :services="snapshot.services" />
        <MonitorWorker :worker="snapshot.worker" :now="nowTick" />
        <MonitorQueues :queues="snapshot.queues" />
        <MonitorGenerations :generations="snapshot.generations" />
        <MonitorFailures :failures="snapshot.recent_failures" :now="nowTick" />
      </div>
    </template>
  </div>
</template>
