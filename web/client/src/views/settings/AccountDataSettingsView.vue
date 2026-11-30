<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { toast } from 'vue-sonner'
import { Button, Card, Checkbox, Dialog, Label, PasswordInput } from '@/components/ui'
import { useAuthStore } from '@/stores/auth'
import { ApiError } from '@/api/client'
import { formatBytes } from '@/lib/chat/document'
import {
  apiClearConversations,
  apiClearStorage,
  apiDeleteAccount,
  apiExportAccountData,
  apiGetStorageSummary,
  type AccountPasswordInput,
  type StorageCategory,
  type StorageSummary,
} from '@/api/account'

/**
 * 账号与数据（数据自主权）：存储空间 / 导出全部数据 / 清空全部对话 / 注销
 * 账号。清除与后三个操作都要求输入当前密码二次确认；注销额外要求勾选
 * 「不可恢复」。
 */
const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()

// ---- 存储空间卡片 ----

const storage = ref<StorageSummary | null>(null)
const storageLoading = ref(false)
const storageError = ref(false)

// 四类别按固定顺序展示（key 同时是文案键与后端类别标识）
const STORAGE_CATEGORIES: StorageCategory[] = [
  'conversation',
  'voice',
  'knowledge_base',
  'avatar',
]

async function loadStorage() {
  storageLoading.value = true
  storageError.value = false
  try {
    storage.value = await apiGetStorageSummary()
  } catch {
    storageError.value = true // 概览是辅助信息，失败给重试入口不刷错误
  } finally {
    storageLoading.value = false
  }
}

/** 已用进度（0-100，封顶 100 防 overflow） */
const storagePercent = computed(() => {
  const s = storage.value
  if (!s || s.limitBytes <= 0) return 0
  return Math.min(100, Math.round((s.usedBytes / s.limitBytes) * 100))
})

/**
 * 进度条宽度：有用量但占比极小时给一个最小可见刻度（2%）——0.2% 的宽度
 * 看起来像没用量，实际口径以「已用 X / 额度」的文字为准
 */
const storageBarWidth = computed(() => {
  const s = storage.value
  if (!s || s.usedBytes <= 0) return 0
  return Math.max(storagePercent.value, 2)
})

/**
 * 存储卡片专用：formatBytes 的整数结果去掉「.0」（额度显示 500 MB 而不是
 * 500.0 MB，界面验收）；带小数的结果（如 12.5 MB）原样保留
 */
function formatStorageBytes(bytes: number | null): string {
  return formatBytes(bytes).replace(/\.0(?= [KMG]B$)/, '')
}

/** 进度条颜色：临近额度（≥ 90%）转警示色 */
const storageTone = computed(() => (storagePercent.value >= 90 ? 'danger' : 'primary'))

// ---- 高危操作的密码对话框 ----

// 当前打开的对话框：'export' | 'clear' | 'delete' | 'storage' | null
const activeAction = ref<'export' | 'clear' | 'delete' | 'storage' | null>(null)
const password = ref('')
const confirmNoRestore = ref(false) // 注销的不可恢复勾选门控
const submitting = ref(false)
const errorMsg = ref<string | null>(null)

const dialogOpen = computed(() => activeAction.value !== null)

// 对话框文案按动作显式取（不用模板拼接：动态键家族绕不过 i18n 静态检查）
const DIALOG_TEXT = {
  export: {
    title: 'settings.accountData.exportDialogTitle',
    desc: 'settings.accountData.exportDialogDesc',
    confirm: 'settings.accountData.exportConfirm',
  },
  clear: {
    title: 'settings.accountData.clearDialogTitle',
    desc: 'settings.accountData.clearDialogDesc',
    confirm: 'settings.accountData.clearConfirm',
  },
  delete: {
    title: 'settings.accountData.deleteDialogTitle',
    desc: 'settings.accountData.deleteDialogDesc',
    confirm: 'settings.accountData.deleteConfirm',
  },
  storage: {
    title: 'settings.accountData.storageClearDialogTitle',
    desc: 'settings.accountData.storageClearDialogDesc',
    confirm: 'settings.accountData.storageClearConfirm',
  },
} as const

const dialogText = computed(() => DIALOG_TEXT[activeAction.value ?? 'export'])
// 注销必须先勾选「已了解不可恢复」才能提交
const canSubmit = computed(() => {
  if (activeAction.value === 'delete') return confirmNoRestore.value && password.value.length > 0
  return password.value.length > 0
})

function open(action: 'export' | 'clear' | 'delete' | 'storage') {
  activeAction.value = action
  password.value = ''
  confirmNoRestore.value = false
  errorMsg.value = null
}

function close() {
  if (submitting.value) return // 请求期间禁用关闭，防半途状态
  activeAction.value = null
  errorMsg.value = null
}

/** 成功后的关闭：先落 submitting 再关，绕过 close 的请求期守卫 */
function closeSuccess() {
  submitting.value = false
  activeAction.value = null
  errorMsg.value = null
}

/** 提交当前动作。密码错误就地提示（15200），可直接重试。 */
async function submit() {
  if (!activeAction.value || !canSubmit.value || submitting.value) return
  submitting.value = true
  errorMsg.value = null
  // 提交开始即清空输入框里的密码（不在内存多留一秒）；请求用局部副本
  const input: AccountPasswordInput = { password: password.value }
  password.value = ''
  try {
    if (activeAction.value === 'export') {
      await apiExportAccountData(input)
      toast.success(t('settings.accountData.exportDone'))
      closeSuccess()
      return
    }
    if (activeAction.value === 'storage') {
      // 分批推进：服务端单次最多处理 5000 个文件（remaining 返回剩余），
      // 同一份密码循环调用直到清完，用户看到累计释放量。上限 10 轮兜底：
      // 对象删除持续失败时 remaining 不会归零，不能无限打接口（每轮 5000
      // 个文件，10 轮 = 5 万，超出真实库存的量级）；整轮零进展（releasedCount
      // 为 0）也跳出——对象存储故障时继续打接口只会空转
      const released = { bytes: 0, count: 0 }
      let remaining = 0
      for (let round = 0; round < 10; round++) {
        const res = await apiClearStorage(input)
        released.bytes += res.releasedBytes
        released.count += res.releasedCount
        remaining = res.remaining
        if (remaining <= 0 || res.releasedCount <= 0) break
      }
      if (remaining > 0) {
        // 仍有剩余就如实说明，不能谎报「已释放」——用户需要知道还得再试
        toast.warning(
          t('settings.accountData.storageClearPartial', {
            count: released.count,
            remaining,
          }),
        )
      } else {
        toast.success(
          t('settings.accountData.storageClearDone', {
            bytes: formatBytes(released.bytes),
            count: released.count,
          }),
        )
      }
      closeSuccess()
      void loadStorage() // 刷新概览（不阻塞提示）
      return
    }
    if (activeAction.value === 'clear') {
      const result = await apiClearConversations(input)
      toast.success(
        t('settings.accountData.clearDone', { count: result.deleted_conversations ?? 0 }),
      )
      closeSuccess()
      // 回主对话：主对话已随清空删除，下次进入会自动重建
      void router.push({ name: 'conversation', params: { conversationId: 'main' } })
      return
    }
    // 注销：服务端已吊销全部登录态；本地清空登录态后整页跳转到登录页
    //（整页加载把内存里的会话缓存 / 组件状态一并清掉），并给一条说明
    await apiDeleteAccount(input)
    auth.resetToGuest()
    toast.info(t('settings.accountData.deleteDone'), { duration: 8000 })
    window.location.assign('/login?deleted=1')
  } catch (e) {
    // 密码不正确（400/15200）与限速（429/15203）都就地展示，可直接重试
    errorMsg.value =
      e instanceof ApiError ? e.message : e instanceof Error ? e.message : t('common.error')
    // 失败路径同样刷新概览：部分批次可能已经清掉，概览要跟上实际存量
    if (activeAction.value === 'storage') void loadStorage()
  } finally {
    submitting.value = false
  }
}

onMounted(loadStorage)
</script>

<template>
  <section class="flex flex-col gap-4" data-testid="account-data">
    <h2 class="text-20 font-semibold text-fg">{{ t('settings.accountData.title') }}</h2>
    <p class="text-14 text-fg-secondary">{{ t('settings.accountData.intro') }}</p>

    <!-- 存储空间：已用进度条 + 四类别小计 + 一键清除入口 -->
    <Card class="flex flex-col gap-3 p-4" data-testid="card-storage">
      <div class="flex items-baseline justify-between gap-2">
        <h3 class="text-16 font-semibold text-fg">{{ t('settings.accountData.storageTitle') }}</h3>
        <span class="text-13 text-fg-secondary" data-testid="storage-usage">
          {{
            t('settings.accountData.storageUsage', {
              used: formatStorageBytes(storage?.usedBytes ?? 0),
              limit: formatStorageBytes(storage?.limitBytes ?? 0),
            })
          }}
        </span>
      </div>
      <!-- 进度条：已用 / 额度；宽度极小时给最小可见刻度（见 storageBarWidth），临近额度转警示色 -->
      <div
        class="h-2 overflow-hidden rounded-full bg-panel-secondary"
        role="progressbar"
        :aria-valuenow="storagePercent"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-label="t('settings.accountData.storageTitle')"
      >
        <div
          class="h-full rounded-full transition-[width] duration-300"
          :class="storageTone === 'danger' ? 'bg-danger' : 'bg-primary'"
          :style="{ width: `${storageBarWidth}%` }"
          data-testid="storage-progress"
        ></div>
      </div>
      <!-- 四类别小计；加载失败给重试入口 -->
      <div v-if="storageError" class="flex items-center gap-2">
        <span class="text-13 text-fg-secondary">{{ t('settings.accountData.storageLoadFailed') }}</span>
        <Button variant="ghost" class="px-2 py-0.5 text-13" data-testid="storage-retry" @click="loadStorage">
          {{ t('common.retry') }}
        </Button>
      </div>
      <dl v-else class="grid grid-cols-2 gap-x-6 gap-y-1 text-13 sm:grid-cols-4">
        <div
          v-for="category in STORAGE_CATEGORIES"
          :key="category"
          class="flex min-w-0 flex-col"
          :data-testid="`storage-${category}`"
        >
          <dt class="text-fg-secondary">{{ t(`settings.accountData.storageCat.${category}`) }}</dt>
          <dd class="truncate text-fg">
            {{ formatStorageBytes(storage?.categories[category]?.bytes ?? 0) }}
            <span class="text-fg-placeholder">
              {{ t('settings.accountData.storageCount', { count: storage?.categories[category]?.count ?? 0 }) }}
            </span>
          </dd>
        </div>
      </dl>
      <p class="text-13 text-fg-placeholder">{{ t('settings.accountData.storageHint') }}</p>
      <div>
        <Button variant="secondary" data-testid="btn-storage-clear" @click="open('storage')">
          {{ t('settings.accountData.storageClearAction') }}
        </Button>
      </div>
    </Card>

    <!-- 导出全部数据 -->
    <Card class="flex flex-col gap-2 p-4" data-testid="card-export">
      <h3 class="text-16 font-semibold text-fg">{{ t('settings.accountData.exportTitle') }}</h3>
      <p class="text-14 text-fg-secondary">{{ t('settings.accountData.exportDesc') }}</p>
      <div>
        <Button variant="secondary" data-testid="btn-export" @click="open('export')">
          {{ t('settings.accountData.exportAction') }}
        </Button>
      </div>
    </Card>

    <!-- 清空全部对话 -->
    <Card class="flex flex-col gap-2 p-4" data-testid="card-clear">
      <h3 class="text-16 font-semibold text-fg">{{ t('settings.accountData.clearTitle') }}</h3>
      <p class="text-14 text-fg-secondary">{{ t('settings.accountData.clearDesc') }}</p>
      <div>
        <Button variant="secondary" data-testid="btn-clear" @click="open('clear')">
          {{ t('settings.accountData.clearAction') }}
        </Button>
      </div>
    </Card>

    <!-- 注销账号 -->
    <Card class="flex flex-col gap-2 border-danger/40 p-4" data-testid="card-delete">
      <h3 class="text-16 font-semibold text-fg">{{ t('settings.accountData.deleteTitle') }}</h3>
      <p class="text-14 text-fg-secondary">{{ t('settings.accountData.deleteDesc') }}</p>
      <div>
        <Button variant="danger" data-testid="btn-delete" @click="open('delete')">
          {{ t('settings.accountData.deleteAction') }}
        </Button>
      </div>
    </Card>

    <!-- 密码二次确认对话框 -->
    <Dialog
      :open="dialogOpen"
      :title="t(dialogText.title)"
      :description="t(dialogText.desc)"
      @update:open="(v: boolean) => (v ? undefined : close())"
    >
      <form class="flex flex-col gap-4" data-testid="password-dialog" @submit.prevent="submit">
        <div class="flex flex-col gap-1.5">
          <Label for="account-data-password">{{ t('settings.accountData.passwordLabel') }}</Label>
          <PasswordInput
            id="account-data-password"
            v-model="password"
            :invalid="!!errorMsg"
            :disabled="submitting"
            :show-label="t('settings.accountData.showPassword')"
            :hide-label="t('settings.accountData.hidePassword')"
            :aria-label="t('settings.accountData.passwordLabel')"
          />
        </div>
        <!-- 注销专属：不可恢复勾选门控 -->
        <label v-if="activeAction === 'delete'" class="flex items-start gap-2">
          <Checkbox
            v-model="confirmNoRestore"
            :disabled="submitting"
            data-testid="chk-no-restore"
          />
          <span class="text-14 text-fg-secondary">
            {{ t('settings.accountData.confirmNoRestore') }}
          </span>
        </label>
        <!-- 错误就地提示：密码不正确可直接重试（用错误色文字，只红输入框边框不够醒目） -->
        <p v-if="errorMsg" class="text-14 text-danger" data-testid="dialog-error" role="alert">
          {{ errorMsg }}
        </p>
        <div class="flex justify-end gap-2">
          <Button type="button" variant="ghost" :disabled="submitting" @click="close">
            {{ t('common.cancel') }}
          </Button>
          <Button
            type="submit"
            :variant="activeAction === 'delete' ? 'danger' : 'primary'"
            :disabled="!canSubmit || submitting"
            data-testid="btn-confirm"
          >
            {{ submitting ? t('common.submitting') : t(dialogText.confirm) }}
          </Button>
        </div>
      </form>
    </Dialog>
  </section>
</template>
