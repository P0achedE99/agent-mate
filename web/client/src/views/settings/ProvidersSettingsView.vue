<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Skeleton, Switch } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import {
  apiDeleteProvider,
  apiListProviders,
  apiUpdateProvider,
  type Provider,
  type ProviderSpeechVoice,
  type ProviderStatus,
} from '@/api/providers'
import {
  apiGetUsageBillingStatus,
  type UsageBillingProviderStatus,
} from '@/api/usage'
import ProviderFormDialog, {
  type ProviderPreset,
} from '@/components/providers/ProviderFormDialog.vue'
import ProviderTestDialog from '@/components/providers/ProviderTestDialog.vue'

const { t } = useI18n()
const auth = useAuthStore()

/** 渠道卡片上的「默认音色」小字（未配置不显示）；音色短名与聊天音色菜单共用文案键 */
const SPEECH_VOICE_NAME_KEYS: Record<ProviderSpeechVoice, string> = {
  stella: 'chat.speech.voiceStella',
  tide: 'chat.speech.voiceTide',
}

function speechVoiceLabel(provider: Provider): string | null {
  if (!provider.speechVoice) return null
  return t('providers.speechVoiceCard', {
    voice: t(SPEECH_VOICE_NAME_KEYS[provider.speechVoice]),
  })
}

const providers = ref<Provider[]>([])
const loading = ref(true)
const error = ref<string | null>(null)

/** 渠道全部是用户自己的（全局渠道功能已移除） */
const myProviders = computed(() => providers.value)

/**
 * 系统设置关闭「用户自配渠道」后，普通用户的写操作返回 403/11208：
 * 就地展示服务端文案，并在本次浏览器会话里隐藏「新建」入口（含预置按钮）。
 * 标记放 sessionStorage 并绑定触发时的用户 ID：换人登录 / 登出立即失效，
 * 管理员重新放开后可点「重新检查」立即恢复（不依赖刷新）。
 */
const WRITES_BLOCKED_KEY = 'am.provider-writes-blocked'
const writesBlocked = ref(false)
const writesBlockedNotice = ref<string | null>(null)

interface BlockedMark {
  userId: string
  message: string | null
}

function readBlockedMark(): BlockedMark | null {
  try {
    const raw = sessionStorage.getItem(WRITES_BLOCKED_KEY)
    return raw ? (JSON.parse(raw) as BlockedMark) : null
  } catch {
    return null
  }
}

function writeBlockedMark(mark: BlockedMark | null) {
  try {
    if (mark) sessionStorage.setItem(WRITES_BLOCKED_KEY, JSON.stringify(mark))
    else sessionStorage.removeItem(WRITES_BLOCKED_KEY)
  } catch {
    /* 隐私模式写不进去就只在当前页面生效 */
  }
}

function clearBlockedMark() {
  writesBlocked.value = false
  writesBlockedNotice.value = null
  writeBlockedMark(null)
}

function blockProviderWrites(serverMessage: string | null) {
  writesBlocked.value = true
  if (serverMessage) writesBlockedNotice.value = serverMessage
  const userId = auth.user?.id
  if (userId) writeBlockedMark({ userId, message: serverMessage })
}

function isWritesDisabled(error: unknown): boolean {
  return error instanceof ApiError && error.status === 403 && error.code === '11208'
}

// 挂载时恢复本会话标记；仅当标记属于当前登录用户才生效（换账号登录不继承）
const savedMark = readBlockedMark()
if (savedMark && savedMark.userId && savedMark.userId === auth.user?.id) {
  writesBlocked.value = true
  writesBlockedNotice.value = savedMark.message
} else if (savedMark) {
  writeBlockedMark(null)
}

// 登出（user 变空）或登录成别的用户时，旧标记立即作废
watch(
  () => auth.user?.id,
  (currentId) => {
    if (writesBlocked.value && currentId !== savedMark?.userId) clearBlockedMark()
  },
)

/** 「重新检查」：管理员可能已重新放开自配渠道，清掉标记重新拉列表验证 */
async function recheckWrites() {
  clearBlockedMark()
  await load()
}

/** 渠道对账状态（provider_id → 状态）；拉取失败静默为空，不挡渠道管理 */
const billingStatus = ref<Record<string, UsageBillingProviderStatus>>({})

const formOpen = ref(false)
const editingProvider = ref<Provider | null>(null)
const preset = ref<ProviderPreset | null>(null)
const testingProvider = ref<Provider | null>(null)
const deletingProvider = ref<Provider | null>(null)
const deleting = ref(false)

/** 空状态的预置渠道：只预填地址与能力，密钥留空给用户自己填 */
const PRESETS: ProviderPreset[] = [
  {
    name: '智谱 GLM',
    type: 'openai_compatible',
    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
    capabilities: ['chat', 'embedding'],
  },
  {
    name: 'DeepSeek 工具',
    type: 'deepseek_tools',
    baseUrl: 'https://api.deepseek.com/v1',
    capabilities: ['asr', 'tts', 'search', 'fetch', 'ocr'],
  },
  {
    name: '硅基流动',
    type: 'openai_compatible',
    baseUrl: 'https://api.siliconflow.cn/v1',
    capabilities: ['chat', 'embedding'],
  },
  {
    name: 'OpenAI 兼容',
    type: 'openai_compatible',
    baseUrl: 'https://api.openai.com/v1',
    capabilities: ['chat', 'embedding', 'image_generation'],
  },
]

async function load() {
  loading.value = true
  error.value = null
  void loadBillingStatus()
  try {
    const page = await apiListProviders({ page: 1, pageSize: 100 })
    providers.value = page.list
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

/** 渠道对账状态：supported null=未探测（不显示）/ false=不支持 / true=已接入 */
async function loadBillingStatus() {
  try {
    const list = await apiGetUsageBillingStatus()
    const map: Record<string, UsageBillingProviderStatus> = {}
    for (const entry of list) map[entry.providerId] = entry
    billingStatus.value = map
  } catch {
    billingStatus.value = {}
  }
}

function billingEntry(providerId: string): UsageBillingProviderStatus | undefined {
  return billingStatus.value[providerId]
}

/** 未探测过（supported=null）且没有待对账调用时整个状态区不显示 */
function billingShown(entry: UsageBillingProviderStatus | undefined): boolean {
  return Boolean(entry && (entry.supported !== null || entry.pendingCalls > 0))
}

onMounted(load)

function openCreate() {
  editingProvider.value = null
  preset.value = null
  formOpen.value = true
}

function openPreset(item: ProviderPreset) {
  editingProvider.value = null
  preset.value = item
  formOpen.value = true
}

function openEdit(provider: Provider) {
  editingProvider.value = provider
  preset.value = null
  formOpen.value = true
}

function onSaved() {
  load()
}

/** 表单保存失败：403/11208 表示管理员关闭了自配渠道，本次会话隐藏新建入口 */
function onFormSaveError(e: unknown) {
  if (isWritesDisabled(e)) blockProviderWrites(e instanceof ApiError ? e.message : null)
}

// ---- 启停与设为默认 ----
const togglingId = ref<string | null>(null)

async function toggleStatus(provider: Provider) {
  if (togglingId.value) return
  const next: ProviderStatus = provider.status === 'enabled' ? 'disabled' : 'enabled'
  togglingId.value = provider.id
  try {
    const updated = await apiUpdateProvider(provider.id, { status: next })
    providers.value = providers.value.map((p) => (p.id === updated.id ? updated : p))
  } catch (e) {
    if (isWritesDisabled(e)) blockProviderWrites(e instanceof ApiError ? e.message : null)
    else toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    togglingId.value = null
  }
}

async function setDefault(provider: Provider) {
  if (togglingId.value) return
  togglingId.value = provider.id
  try {
    await apiUpdateProvider(provider.id, { isDefault: true })
    toast.success(t('providers.setDefaultSuccess'))
    // 设默认会清掉原默认渠道的标记，而响应只含这一条——全量刷新才能让
    // 原默认渠道的徽标消失、「设为默认」按钮回来
    await load()
  } catch (e) {
    if (isWritesDisabled(e)) blockProviderWrites(e instanceof ApiError ? e.message : null)
    else toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    togglingId.value = null
  }
}

async function confirmDelete() {
  if (!deletingProvider.value) return
  deleting.value = true
  try {
    await apiDeleteProvider(deletingProvider.value.id)
    toast.success(t('providers.deleteSuccess'))
    deletingProvider.value = null
    await load()
  } catch (e) {
    if (isWritesDisabled(e)) {
      blockProviderWrites(e instanceof ApiError ? e.message : null)
      deletingProvider.value = null
    } else {
      error.value = e instanceof ApiError ? e.message : t('common.error')
      deletingProvider.value = null
    }
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <div class="space-y-5">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h2 class="text-17 font-semibold text-fg">{{ t('providers.listTitle') }}</h2>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('providers.listSubtitle') }}</p>
      </div>
      <!-- 管理员关闭「用户自配渠道」后（403/11208），本次会话不再显示新建入口 -->
      <Button v-if="!writesBlocked" data-testid="provider-create" @click="openCreate">
        {{ t('providers.create') }}
      </Button>
    </div>

    <Alert v-if="error" variant="danger" :title="error" />

    <!-- 关闭自配渠道的就地提示：优先展示服务端返回的文案；管理员放开后可即时恢复 -->
    <div v-if="writesBlocked" class="flex items-center gap-3">
      <Alert
        variant="warning"
        :title="writesBlockedNotice ?? t('providers.writesBlockedFallback')"
        class="flex-1"
        data-testid="provider-writes-blocked"
      />
      <Button
        variant="secondary"
        size="sm"
        :loading="loading"
        data-testid="provider-writes-recheck"
        @click="recheckWrites"
      >
        {{ t('providers.writesRecheck') }}
      </Button>
    </div>

    <div v-if="loading" class="space-y-3">
      <Skeleton v-for="i in 2" :key="i" class="h-28 w-full" />
    </div>

    <template v-else>
      <!-- 我的渠道 -->
      <section class="space-y-3">
        <h3 class="text-15 font-semibold text-fg">{{ t('providers.mySection') }}</h3>

        <!-- 空状态：解释渠道是什么 + 预置按钮（自配被关闭时按钮一并隐藏） -->
        <Card v-if="myProviders.length === 0" class="p-6 text-center">
          <h4 class="text-17 font-semibold text-fg">{{ t('providers.emptyTitle') }}</h4>
          <p class="mx-auto mt-2 max-w-md text-14 text-fg-secondary">
            {{ t('providers.emptyDescription') }}
          </p>
          <div v-if="!writesBlocked" class="mt-5 flex flex-wrap justify-center gap-2">
            <Button
              v-for="item in PRESETS"
              :key="item.name"
              variant="secondary"
              @click="openPreset(item)"
            >
              {{ item.name }}
            </Button>
          </div>
          <p v-if="!writesBlocked" class="mt-3 text-12 text-fg-placeholder">
            {{ t('providers.emptyPresetHint') }}
          </p>
        </Card>

        <!-- 渠道卡片列表 -->
        <ul v-else class="grid gap-3 md:grid-cols-2" data-testid="my-provider-list">
          <li v-for="provider in myProviders" :key="provider.id">
            <Card class="flex h-full flex-col gap-3 p-4" :data-testid="`my-provider-${provider.id}`">
              <div class="flex items-start justify-between gap-2">
                <div class="min-w-0">
                  <div class="flex items-center gap-2">
                    <h4 class="truncate text-15 font-medium text-fg">{{ provider.name }}</h4>
                    <Badge v-if="provider.isDefault" variant="success" data-testid="provider-default-badge">
                      {{ t('providers.defaultBadge') }}
                    </Badge>
                  </div>
                  <p class="mt-0.5 truncate text-12 text-fg-secondary">{{ provider.baseUrl }}</p>
                </div>
                <Badge variant="primary">{{ t(`providers.type.${provider.type}`) }}</Badge>
              </div>

              <div class="flex flex-wrap gap-1.5">
                <Badge v-for="cap in provider.capabilities" :key="cap">
                  {{ t(`providers.capability.${cap}`) }}
                </Badge>
              </div>

              <!-- 对账状态（usage-billing）：未探测过不显示；待对账 > 0 时追加 -->
              <div
                v-if="billingShown(billingEntry(provider.id))"
                class="flex flex-wrap items-center gap-2 text-12"
                :data-testid="`provider-billing-${provider.id}`"
              >
                <span
                  v-if="billingEntry(provider.id)!.supported === true"
                  class="inline-flex items-center gap-1 text-fg-secondary"
                >
                  <Icon name="checkCircle" :size="13" class="text-success" />
                  {{ t('providers.billingSupported') }}
                </span>
                <span
                  v-else-if="billingEntry(provider.id)!.supported === false"
                  class="inline-flex items-center gap-1 text-fg-placeholder"
                >
                  <Icon name="info" :size="13" />
                  {{ t('providers.billingUnsupported') }}
                </span>
                <span
                  v-if="billingEntry(provider.id)!.pendingCalls > 0"
                  class="text-fg-placeholder"
                  :data-testid="`provider-billing-pending-${provider.id}`"
                >
                  {{ t('providers.billingPending', { count: billingEntry(provider.id)!.pendingCalls }) }}
                </span>
              </div>

              <div class="flex items-center gap-3 text-12 text-fg-secondary">
                <span class="inline-flex items-center gap-1">
                  {{ t('providers.apiKeyMasked') }}
                  <code class="rounded bg-panel-secondary px-1.5 py-0.5 font-mono">
                    {{ provider.apiKeyMasked }}
                  </code>
                </span>
                <span>{{ t('providers.modelCount', { count: provider.models.length }) }}</span>
                <span
                  v-if="speechVoiceLabel(provider)"
                  :data-testid="`provider-speech-voice-${provider.id}`"
                >
                  {{ speechVoiceLabel(provider) }}
                </span>
              </div>

              <div class="flex items-center gap-2 text-12 text-fg-secondary">
                <Switch
                  :model-value="provider.status === 'enabled'"
                  :disabled="togglingId === provider.id"
                  :aria-label="t('providers.toggleStatusAria')"
                  :data-testid="`provider-status-${provider.id}`"
                  @update:checked="toggleStatus(provider)"
                />
                <span>{{ t(`providers.status.${provider.status}`) }}</span>
              </div>

              <div class="mt-auto flex flex-wrap justify-end gap-2 border-t border-line pt-3">
                <Button variant="secondary" size="sm" @click="testingProvider = provider">
                  {{ t('providers.test') }}
                </Button>
                <Button
                  v-if="!provider.isDefault"
                  variant="secondary"
                  size="sm"
                  :loading="togglingId === provider.id"
                  :data-testid="`provider-set-default-${provider.id}`"
                  @click="setDefault(provider)"
                >
                  {{ t('providers.setDefault') }}
                </Button>
                <Button variant="secondary" size="sm" @click="openEdit(provider)">
                  {{ t('common.edit') }}
                </Button>
                <Button variant="ghost" size="sm" @click="deletingProvider = provider">
                  {{ t('common.delete') }}
                </Button>
              </div>
            </Card>
          </li>
        </ul>
      </section>

    </template>

    <ProviderFormDialog
      :open="formOpen"
      :provider="editingProvider"
      :preset="preset"
      @update:open="(v) => (formOpen = v)"
      @saved="onSaved"
      @save-error="onFormSaveError"
    />

    <ProviderTestDialog
      v-if="testingProvider"
      :open="testingProvider !== null"
      :provider="testingProvider"
      @update:open="(v) => (v ? null : (testingProvider = null))"
    />

    <Dialog
      :open="deletingProvider !== null"
      :title="t('providers.deleteConfirmTitle')"
      :description="
        deletingProvider ? t('providers.deleteConfirmBody', { name: deletingProvider.name }) : ''
      "
      @update:open="(v) => (v ? null : (deletingProvider = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="deleting" @click="deletingProvider = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="deleting"
          data-testid="provider-delete-confirm"
          @click="confirmDelete"
        >
          {{ t('common.delete') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
