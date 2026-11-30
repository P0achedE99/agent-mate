<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Dialog, Spinner } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import {
  apiCreateShare,
  apiGetShare,
  apiRevokeShare,
  type Share,
  type ShareExpiresDays,
  type ShareInfo,
} from '@/api/share'

/**
 * 分享对话框（B11）：挂载在会话列表里。
 *
 * - 打开时先查当前分享状态（404 = 未分享，显示创建表单）；
 * - 已有分享展示创建时间与有效期，可撤销、可重新生成（旧链接立即失效）；
 * - 链接只在创建成功的那一次显示（token 无法再取回），并明确提示保存。
 *
 * 确认步骤（重新生成 / 撤销）用同一对话框内的阶段切换实现；
 * 阶段切换后把焦点移进新阶段的内容（reka-ui 只管整框打开时的初始焦点）。
 */
const props = defineProps<{
  open: boolean
  conversationId: string | null
}>()

const emit = defineEmits<{ 'update:open': [boolean] }>()

const { t } = useI18n()

type Phase =
  | 'loading' // 查询分享状态中
  | 'load-error' // 查询失败（网络等），可重试
  | 'form' // 未分享：有效期选择 + 生成
  | 'status' // 已有有效分享：状态展示 + 撤销/重新生成
  | 'confirm-regenerate' // 重新生成确认（旧链接立即失效）
  | 'confirm-revoke' // 撤销确认
  | 'created' // 刚创建成功：链接只显示这一次

const phase = ref<Phase>('loading')
const loadError = ref<string | null>(null)
const actionError = ref<string | null>(null)
const current = ref<ShareInfo | null>(null)
/** 创建成功的完整链接；只在 created 阶段存在 */
const createdLink = ref('')

const expiresIn = ref<ShareExpiresDays>(7)
const generating = ref(false)
const revoking = ref(false)
/** 链接输入框：剪贴板不可用时选中全文让用户手动复制 */
const linkInputEl = ref<HTMLInputElement | null>(null)

const DAY_OPTIONS: ShareExpiresDays[] = [1, 7, 30, 0]

function errorMessage(error: unknown): string {
  return error instanceof ApiError ? error.message : t('common.error')
}

/** 请求序号：关闭或换会话后让在途响应失效，慢响应不得覆盖新会话的状态 */
let loadSeq = 0

async function loadStatus() {
  if (!props.conversationId) return
  const seq = ++loadSeq
  phase.value = 'loading'
  loadError.value = null
  actionError.value = null
  try {
    const info = await apiGetShare(props.conversationId)
    if (seq !== loadSeq) return // 已被更新的一次打开/关闭取代：丢弃过期响应
    if (info) {
      current.value = info
      phase.value = 'status'
    } else {
      current.value = null
      phase.value = 'form'
    }
  } catch (error) {
    if (seq !== loadSeq) return
    loadError.value = errorMessage(error)
    phase.value = 'load-error'
  }
}

// 每次打开都重新查一次：分享可能在别处被撤销/过期
watch(
  () => [props.open, props.conversationId],
  ([open]) => {
    if (open) void loadStatus()
    else loadSeq += 1 // 关闭即失效在途请求
  },
  { immediate: true },
)

function close() {
  emit('update:open', false)
}

// ---- 创建 / 重新生成 ----

/** 契约：path 固定形如 /share/{token}，把 {token} 替换后拼成完整链接 */
function shareLinkOf(share: Share): string {
  return `${window.location.origin}${share.path.replace('{token}', encodeURIComponent(share.token))}`
}

async function generate() {
  if (!props.conversationId || generating.value) return
  generating.value = true
  actionError.value = null
  try {
    const share = await apiCreateShare(props.conversationId, expiresIn.value)
    createdLink.value = shareLinkOf(share)
    current.value = share
    phase.value = 'created'
  } catch (error) {
    // 失败把后端的中文说明显示出来，留在当前阶段可重试
    actionError.value = errorMessage(error)
  } finally {
    generating.value = false
  }
}

// ---- 链接复制：不可用时退回选中文本让用户手动复制 ----

async function copyLink() {
  if (!createdLink.value) return
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(createdLink.value)
      toast.success(t('share.linkCopied'))
      return
    }
  } catch {
    /* 剪贴板不可用/被拒：退回选中文本 */
  }
  selectLinkText()
}

function selectLinkText() {
  const input = linkInputEl.value
  if (input) {
    input.focus()
    input.select()
  }
  toast.info(t('share.linkSelectHint'))
}

// ---- 撤销 ----

async function revoke() {
  if (!props.conversationId || revoking.value) return
  revoking.value = true
  actionError.value = null
  try {
    await apiRevokeShare(props.conversationId)
    current.value = null
    phase.value = 'form'
    toast.success(t('share.revoked'))
  } catch (error) {
    actionError.value = errorMessage(error)
  } finally {
    revoking.value = false
  }
}

function enterConfirmRegenerate() {
  actionError.value = null
  // 原本「永久」的分享重新生成时保持永久，而不是静默回落到 7 天
  if (current.value?.expiresAt === null) expiresIn.value = 0
  phase.value = 'confirm-regenerate'
}

function enterConfirmRevoke() {
  actionError.value = null
  phase.value = 'confirm-revoke'
}

function confirmRegenerate() {
  actionError.value = null
  void generate()
}

const expiryText = computed(() =>
  current.value?.expiresAt
    ? new Date(current.value.expiresAt).toLocaleString()
    : t('share.neverExpires'),
)

const createdAtText = computed(() =>
  current.value ? new Date(current.value.createdAt).toLocaleString() : ''
)

/** 固化时刻：旧分享（快照功能上线前）尚未被读取过时还没有快照，给兜底文案 */
const snapshotAtText = computed(() => {
  if (!current.value) return ''
  return current.value.snapshotAt
    ? new Date(current.value.snapshotAt).toLocaleString()
    : t('share.snapshotPending')
})

function optionLabel(days: ShareExpiresDays): string {
  return days === 0 ? t('share.forever') : t('share.days', { count: days })
}

/**
 * 标题下的通用说明只留给「还没分享」的阶段：状态页、重新生成确认、撤销确认
 * 有各自的正文，通用句每阶段重复一遍既占地方又与按钮叫法对不上（界面验收）。
 */
const dialogDescription = computed(() =>
  phase.value === 'form' || phase.value === 'loading' || phase.value === 'load-error'
    ? t('share.dialogDescription')
    : '',
)

// ---- 焦点管理：阶段切换后把焦点落进新阶段的内容 ----

/** 各阶段内容由函数 ref 登记到这里；卸载时回 null 不误聚焦 */
const phaseFocusEl = ref<HTMLElement | null>(null)

function setPhaseFocus(el: unknown) {
  phaseFocusEl.value = el instanceof HTMLElement ? el : null
}

watch(phase, async () => {
  await nextTick()
  phaseFocusEl.value?.focus()
})
</script>

<template>
  <Dialog
    :open="props.open"
    :title="t('share.dialogTitle')"
    :description="dialogDescription"
    @update:open="(open) => (open ? null : close())"
  >
    <!-- 查询分享状态中 -->
    <div v-if="phase === 'loading'" class="flex justify-center py-6" data-testid="share-loading">
      <Spinner :size="20" />
    </div>

    <!-- 查询失败：显示原因并可重试 -->
    <!-- 包一层 tabindex="-1" 的容器：阶段切换后焦点落进来（见 watch(phase)） -->
    <div v-else-if="phase === 'load-error'" :ref="setPhaseFocus" tabindex="-1" class="outline-none">
      <Alert variant="danger" :title="loadError ?? t('common.error')" />
      <div class="mt-4 flex justify-end gap-2">
        <Button variant="ghost" @click="close">{{ t('common.close') }}</Button>
        <Button variant="secondary" data-testid="share-load-retry" @click="loadStatus">
          {{ t('common.retry') }}
        </Button>
      </div>
    </div>

    <!-- 未分享：创建表单 -->
    <div v-else-if="phase === 'form'" :ref="setPhaseFocus" tabindex="-1" class="outline-none">
      <fieldset class="space-y-2">
        <legend class="text-13 font-medium text-fg-secondary">{{ t('share.expiresLabel') }}</legend>
        <div class="grid grid-cols-2 gap-2">
          <label
            v-for="days in DAY_OPTIONS"
            :key="days"
            class="flex min-h-10 cursor-pointer items-center gap-2 rounded-control border border-line px-3 py-2 text-14 text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-within:ring-2 focus-within:ring-primary/40 has-[:checked]:border-primary has-[:checked]:bg-primary-soft"
            data-testid="share-expiry-option"
          >
            <input
              v-model="expiresIn"
              type="radio"
              name="share-expiry"
              :value="days"
              class="accent-[var(--am-color-primary)]"
            />
            <span>{{ optionLabel(days) }}</span>
          </label>
        </div>
      </fieldset>
      <!-- 「任何拿到链接的人…」的说明由标题下方的通用说明承担，不再重复一份 -->

      <Alert v-if="actionError" class="mt-3" variant="danger" :title="actionError" />

      <div class="mt-4 flex justify-end gap-2">
        <Button variant="ghost" @click="close">{{ t('common.cancel') }}</Button>
        <Button :loading="generating" data-testid="share-generate" @click="generate">
          {{ t('share.generate') }}
        </Button>
      </div>
    </div>

    <!-- 已有有效分享：状态展示 -->
    <div v-else-if="phase === 'status'" :ref="setPhaseFocus" tabindex="-1" class="outline-none">
      <dl class="space-y-2 text-14" data-testid="share-status">
        <div class="flex justify-between gap-3">
          <dt class="text-fg-secondary">{{ t('share.createdAtLabel') }}</dt>
          <dd class="text-fg">{{ createdAtText }}</dd>
        </div>
        <div class="flex justify-between gap-3">
          <dt class="text-fg-secondary">{{ t('share.expiresLabelShort') }}</dt>
          <dd class="text-fg">{{ expiryText }}</dd>
        </div>
        <div class="flex justify-between gap-3">
          <dt class="text-fg-secondary">{{ t('share.snapshotAtLabel') }}</dt>
          <dd class="text-fg" data-testid="share-snapshot-at">{{ snapshotAtText }}</dd>
        </div>
        <div class="flex justify-between gap-3">
          <dt class="text-fg-secondary">{{ t('share.messageCountLabel') }}</dt>
          <dd class="text-fg" data-testid="share-message-count">
            {{ t('share.messageCountValue', { count: current?.messageCount ?? 0 }) }}
          </dd>
        </div>
      </dl>
      <p class="mt-2 text-12 text-fg-placeholder">{{ t('share.statusHint') }}</p>

      <Alert v-if="actionError" class="mt-3" variant="danger" :title="actionError" />

      <div class="mt-4 flex justify-end gap-2">
        <Button variant="ghost" @click="close">{{ t('common.close') }}</Button>
        <Button
          variant="secondary"
          :disabled="generating"
          data-testid="share-regenerate"
          @click="enterConfirmRegenerate"
        >
          <Icon name="refresh" :size="14" />
          {{ t('share.regenerate') }}
        </Button>
        <Button
          variant="danger"
          :disabled="generating"
          data-testid="share-revoke"
          @click="enterConfirmRevoke"
        >
          {{ t('share.revoke') }}
        </Button>
      </div>
    </div>

    <!-- 重新生成确认：旧链接会立即失效；有效期可见可改（默认沿用原分享） -->
    <div
      v-else-if="phase === 'confirm-regenerate'"
      :ref="setPhaseFocus"
      tabindex="-1"
      class="outline-none"
    >
      <Alert variant="warning" :title="t('share.regenerateConfirmTitle')">
        {{ t('share.regenerateConfirmBody') }}
      </Alert>
      <fieldset class="mt-3 space-y-2">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('share.regenerateExpiresLabel') }}
        </legend>
        <div class="grid grid-cols-2 gap-2">
          <label
            v-for="days in DAY_OPTIONS"
            :key="days"
            class="flex min-h-10 cursor-pointer items-center gap-2 rounded-control border border-line px-3 py-2 text-14 text-fg outline-none transition-colors duration-150 hover:bg-panel-secondary focus-within:ring-2 focus-within:ring-primary/40 has-[:checked]:border-primary has-[:checked]:bg-primary-soft"
            data-testid="share-confirm-expiry-option"
          >
            <input
              v-model="expiresIn"
              type="radio"
              name="share-confirm-expiry"
              :value="days"
              class="accent-[var(--am-color-primary)]"
            />
            <span>{{ optionLabel(days) }}</span>
          </label>
        </div>
      </fieldset>

      <Alert v-if="actionError" class="mt-3" variant="danger" :title="actionError" />

      <div class="mt-4 flex justify-end gap-2">
        <Button variant="ghost" data-testid="share-regenerate-cancel" @click="phase = 'status'">
          {{ t('common.cancel') }}
        </Button>
        <Button
          :loading="generating"
          data-testid="share-regenerate-confirm"
          @click="confirmRegenerate"
        >
          {{ t('share.regenerate') }}
        </Button>
      </div>
    </div>

    <!-- 撤销确认 -->
    <div
      v-else-if="phase === 'confirm-revoke'"
      :ref="setPhaseFocus"
      tabindex="-1"
      class="outline-none"
    >
      <Alert variant="warning" :title="t('share.revokeConfirmTitle')">
        {{ t('share.revokeConfirmBody') }}
      </Alert>

      <Alert v-if="actionError" class="mt-3" variant="danger" :title="actionError" />

      <div class="mt-4 flex justify-end gap-2">
        <Button variant="ghost" data-testid="share-revoke-cancel" @click="phase = 'status'">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="revoking" data-testid="share-revoke-confirm" @click="revoke">
          {{ t('share.revoke') }}
        </Button>
      </div>
    </div>

    <!-- 创建成功：链接只显示这一次；固化口径与状态页一致（D4）：
         到期时间带标注、显示固化时刻与条数 -->
    <div v-else-if="phase === 'created'" :ref="setPhaseFocus" tabindex="-1" class="outline-none">
      <Alert variant="warning" :title="t('share.linkOnceTitle')">
        {{ t('share.linkOnceBody') }}
      </Alert>
      <div class="mt-3 space-y-2">
        <!-- 原生只读输入框：便于一键选中全文手动复制 -->
        <input
          ref="linkInputEl"
          :value="createdLink"
          readonly
          :aria-label="t('share.linkLabel')"
          class="h-10 w-full rounded-control border border-line bg-panel px-3 text-13 text-fg outline-none transition-colors duration-150 focus:border-primary focus:ring-2 focus:ring-primary/25"
          data-testid="share-link"
        />
        <div class="flex items-center justify-between gap-2">
          <!-- 默认尺寸（h-10 = 40px）：触控目标下限 -->
          <Button variant="secondary" data-testid="share-copy" @click="copyLink">
            <Icon name="copy" :size="14" />
            {{ t('share.copy') }}
          </Button>
        </div>
        <dl class="space-y-1 text-13" data-testid="share-created-facts">
          <div class="flex justify-between gap-3">
            <dt class="text-fg-secondary">{{ t('share.expiresAtLabel') }}</dt>
            <dd class="text-fg">{{ expiryText }}</dd>
          </div>
          <div class="flex justify-between gap-3">
            <dt class="text-fg-secondary">{{ t('share.snapshotAtLabel') }}</dt>
            <dd class="text-fg" data-testid="share-created-snapshot-at">{{ snapshotAtText }}</dd>
          </div>
          <div class="flex justify-between gap-3">
            <dt class="text-fg-secondary">{{ t('share.messageCountLabel') }}</dt>
            <dd class="text-fg" data-testid="share-created-message-count">
              {{ t('share.messageCountValue', { count: current?.messageCount ?? 0 }) }}
            </dd>
          </div>
        </dl>
        <!-- 内容在创建那一刻已固化：之后的新消息不会出现在链接里 -->
        <p class="text-12 text-fg-placeholder" data-testid="share-snapshot-count">
          {{ t('share.snapshotCount', { count: current?.messageCount ?? 0 }) }}
        </p>
      </div>
      <div class="mt-4 flex justify-end">
        <Button data-testid="share-done" @click="close">{{ t('common.close') }}</Button>
      </div>
    </div>
  </Dialog>
</template>
