<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { Button, Card, Spinner } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { apiGetSharedConversation, type SharedConversation } from '@/api/share'
import SharedMessageList from '@/components/share/SharedMessageList.vue'

/**
 * 公开分享页（B11）：/share/:token，不需要登录。
 *
 * - 请求不带登录头，401 不触发全站的登录跳转（anonymous 选项）；
 * - 404（不存在）与 410（已过期/已撤销）是预期结果，各自给出明确提示；
 * - 网络错误可重试；主题跟随站点（亮暗由根元素的令牌切换驱动，见 stores/theme）。
 */
const route = useRoute()
const { t } = useI18n()

const conversation = ref<SharedConversation | null>(null)
type PageState = 'loading' | 'ready' | 'not-found' | 'gone' | 'error'
const state = ref<PageState>('loading')
const errorMsg = ref('')

const token = computed(() => String(route.params.token ?? ''))

async function load() {
  state.value = 'loading'
  errorMsg.value = ''
  try {
    conversation.value = await apiGetSharedConversation(token.value)
    state.value = 'ready'
  } catch (error) {
    if (error instanceof ApiError) {
      // 按状态码区分：404 不存在；410 已过期或已撤销（都是预期结果，不报错样式）
      if (error.status === 404) {
        state.value = 'not-found'
        return
      }
      if (error.status === 410) {
        state.value = 'gone'
        return
      }
      errorMsg.value = error.message
    } else {
      errorMsg.value = t('common.error')
    }
    state.value = 'error'
  }
}

onMounted(load)

const createdAtText = computed(() =>
  conversation.value ? new Date(conversation.value.createdAt).toLocaleString() : '',
)

const expiryText = computed(() =>
  conversation.value?.expiresAt
    ? t('share.page.expiresAt', { time: new Date(conversation.value.expiresAt).toLocaleString() })
    : t('share.page.neverExpires'),
)

// 快照说明：有固化时刻显示日期（存量分享是首次访问时固化的）；没有时刻
// （理论上的兜底）退回不带日期的通用说明
const snapshotText = computed(() =>
  conversation.value?.snapshotAt
    ? t('share.page.snapshotAt', { time: new Date(conversation.value.snapshotAt).toLocaleString() })
    : t('share.page.snapshot'),
)
</script>

<template>
  <div class="flex min-h-dvh flex-col bg-app text-fg" data-testid="share-page">
    <main class="mx-auto w-full max-w-3xl flex-1 space-y-5 px-4 py-8 md:px-6">
      <!-- 加载中 -->
      <div v-if="state === 'loading'" class="flex justify-center py-20" data-testid="share-page-loading">
        <Spinner :size="24" />
      </div>

      <!-- 不存在 -->
      <Card v-else-if="state === 'not-found'" class="p-8 text-center" data-testid="share-page-not-found">
        <Icon name="info" :size="28" class="mx-auto text-fg-placeholder" />
        <h1 class="mt-3 text-17 font-semibold text-fg">{{ t('share.page.notFoundTitle') }}</h1>
        <p class="mt-2 text-14 text-fg-secondary">{{ t('share.page.notFoundBody') }}</p>
      </Card>

      <!-- 已过期 / 已撤销 -->
      <Card v-else-if="state === 'gone'" class="p-8 text-center" data-testid="share-page-gone">
        <Icon name="info" :size="28" class="mx-auto text-fg-placeholder" />
        <h1 class="mt-3 text-17 font-semibold text-fg">{{ t('share.page.goneTitle') }}</h1>
        <p class="mt-2 text-14 text-fg-secondary">{{ t('share.page.goneBody') }}</p>
      </Card>

      <!-- 网络错误：可重试 -->
      <Card v-else-if="state === 'error'" class="p-8 text-center" data-testid="share-page-error">
        <Icon name="alertCircle" :size="28" class="mx-auto text-danger" />
        <h1 class="mt-3 text-17 font-semibold text-fg">{{ t('share.page.errorTitle') }}</h1>
        <p class="mt-2 text-14 text-fg-secondary">{{ errorMsg }}</p>
        <Button class="mt-4" variant="secondary" data-testid="share-page-retry" @click="load">
          {{ t('common.retry') }}
        </Button>
      </Card>

      <!-- 正常内容 -->
      <template v-else-if="conversation">
        <header class="space-y-1.5" data-testid="share-page-header">
          <h1 class="text-22 font-semibold text-fg">{{ conversation.title }}</h1>
          <p class="text-13 text-fg-secondary">
            <span>{{ conversation.agentName }}</span>
            <span class="mx-1.5 text-fg-placeholder">·</span>
            <span>{{ t('share.page.createdAt', { time: createdAtText }) }}</span>
          </p>
          <p class="text-13 text-fg-secondary">{{ expiryText }}</p>
          <p class="text-12 text-fg-placeholder" data-testid="share-page-snapshot-note">
            {{ snapshotText }}
          </p>
        </header>

        <!-- 空会话的分享也要给空态：只有标题和说明会让访客以为内容没加载出来 -->
        <p
          v-if="conversation.messages.length === 0"
          class="rounded-card border border-line bg-panel px-4 py-8 text-center text-14 text-fg-secondary"
          data-testid="share-page-empty"
        >
          {{ t('share.page.emptyMessages') }}
        </p>
        <SharedMessageList v-else :messages="conversation.messages" />
      </template>
    </main>

    <footer class="border-t border-line py-4 text-center text-12 text-fg-placeholder">
      {{ t('share.page.footer') }}
    </footer>
  </div>
</template>
