<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { Button } from '@/components/ui'
import { ApiError } from '@/api/client'
import {
  apiConfirmToolCall,
  type ToolCallConfirmState,
  type ToolCallRecord,
} from '@/api/conversations'
import { chatToolNameKey } from '@/lib/builtin-tools'
import { CONFIRM_WINDOW_MS } from '@/lib/chat/stream-state'

/**
 * 敏感操作确认卡（confirm.required）：流式中被标记为敏感的工具（自定义工具、
 * MCP 服务器的工具）执行前展示，由用户点「允许一次 / 拒绝」并经确认接口提交。
 * 确认态挂在工具调用记录上（ToolCallRecord.confirm），tool.result 到达后记录
 * 被 stream-state 清掉、本卡随之收起为普通过程行；提交后的回答结果要回写到
 * 该确认态（与流式草稿共用同一对象引用），停止生成时 markConfirmsStopped
 * 读的是草稿，已回答的卡片才不会被翻成「已停止」。
 */
const props = defineProps<{
  /** 带确认态的工具调用（MessageItem 已按 confirm 非空过滤） */
  call: ToolCallRecord
  conversationId: string
}>()

const { t } = useI18n()

const confirm = computed(() => props.call.confirm)
const root = ref<HTMLElement | null>(null)

// ---- 提交后的本地覆盖态：后端 204 → 已允许/已拒绝；409/404 → 已失效 ----
// 本地态只管本组件的即时反馈，草稿侧同步靠 writeBackConfirm；
// 提交失败说明不设本地副本，直接读 confirm.error（writeBackConfirm 回写的
// 同一字段），避免出现只写不读的死字段（P3）

const submitting = ref(false)
const answered = ref<boolean | null>(null)
const invalid = ref(false)

const readonly = computed(() => confirm.value?.readonly ?? false)

type CardStatus = 'pending' | 'allowed' | 'rejected' | 'invalid' | 'stopped'

const status = computed<CardStatus>(() => {
  if (invalid.value || confirm.value?.status === 'invalid') return 'invalid'
  if (confirm.value?.status === 'stopped') return 'stopped'
  if (answered.value !== null) return answered.value ? 'allowed' : 'rejected'
  if (confirm.value?.status === 'answered') return confirm.value.approved ? 'allowed' : 'rejected'
  return 'pending'
})

/** 把提交结果同步回草稿里的确认态：confirm 对象与 stream-state 草稿共用
 * 引用，这里就地合并即可让视图外的消费方（如停止生成的收尾）看到已回答 */
function writeBackConfirm(patch: Partial<ToolCallConfirmState>) {
  const state = confirm.value
  if (state) Object.assign(state, patch)
}

// ---- 倒计时：按收到 confirm.required 的时刻起算，5 分钟与服务端窗口对齐 ----

const now = ref(Date.now())
let timer: ReturnType<typeof setInterval> | null = null

/** 后台标签页的定时器被浏览器节流（最长约 1 分钟才走一格），回到前台时
 * 立即刷新 now，避免剩余时间在几十秒里偏多 */
function refreshNow() {
  if (document.visibilityState === 'visible') now.value = Date.now()
}

onMounted(() => {
  timer = setInterval(() => {
    now.value = Date.now()
  }, 1000)
  document.addEventListener('visibilitychange', refreshNow)
  // 确认窗口只有 5 分钟且超时按拒绝：会话超过一屏时卡片落在视口外，
  // 用户点不到按钮就被动超时——待确认且本机可回答时把卡片滚进视口
  // （可选调用：jsdom 等测试环境没实现 scrollIntoView，缺方法时静默跳过）
  if (status.value === 'pending' && !readonly.value) {
    root.value?.scrollIntoView?.({ block: 'nearest' })
  }
})
onBeforeUnmount(() => {
  if (timer !== null) clearInterval(timer)
  document.removeEventListener('visibilitychange', refreshNow)
})

const remainingSeconds = computed(() => {
  const requestedAt = confirm.value?.requestedAt ?? now.value
  return Math.max(0, Math.ceil((requestedAt + CONFIRM_WINDOW_MS - now.value) / 1000))
})
const expired = computed(() => remainingSeconds.value <= 0)
const countdownText = computed(() => {
  const total = remainingSeconds.value
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`
})

// ---- 显示名与参数 ----

/** 内置与运行时工具走共享中文名映射（agents.tool.*）；自定义 / MCP 显示原名 */
const toolLabel = computed(() => {
  const key = chatToolNameKey(props.call.toolName)
  return key ? t(`agents.tool.${key}`) : props.call.toolName
})

const argsText = computed(() => JSON.stringify(props.call.arguments ?? {}, null, 2))
/** 长参数默认折叠（行数或字符数超限），短参数直接展示 */
const argsLong = computed(
  () => argsText.value.length > 200 || argsText.value.split('\n').length > 6,
)
const argsExpanded = ref(false)

const buttonsVisible = computed(
  () => status.value === 'pending' && !readonly.value && !expired.value,
)

async function answer(approve: boolean) {
  if (submitting.value || status.value !== 'pending' || readonly.value) return
  submitting.value = true
  try {
    await apiConfirmToolCall(props.conversationId, props.call.callId, approve)
    answered.value = approve
    writeBackConfirm({ status: 'answered', approved: approve, error: null })
  } catch (err) {
    // 409 已被回答过 / 404 已失效（超时、生成结束等）：统一按失效展示，不再可答
    if (err instanceof ApiError && (err.status === 409 || err.status === 404)) {
      invalid.value = true
      writeBackConfirm({ status: 'invalid', error: null })
    } else {
      const message = err instanceof ApiError && err.message ? err.message : t('common.error')
      // 可重试的失败不改回答状态，错误说明回写草稿（模板读同一字段），两边的
      // 展示口径一致
      writeBackConfirm({ error: message })
    }
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div
    ref="root"
    data-testid="tool-confirm-card"
    class="rounded-card border bg-panel px-3 py-2.5"
    :class="status === 'pending' ? 'border-danger/40' : 'border-line'"
    :data-confirm-status="status"
  >
    <div class="flex items-center gap-2 text-13">
      <Icon
        name="alertTriangle"
        :size="15"
        :class="status === 'pending' ? 'shrink-0 text-danger' : 'shrink-0 text-fg-placeholder'"
      />
      <span class="font-medium text-fg">{{ t('chat.confirm.title') }}</span>
      <span class="min-w-0 truncate text-fg-secondary">{{ toolLabel }}</span>
      <!-- 只读卡（旁观接入时重放出来的确认）没有可靠的起点时间，倒计时从
           5:00 重算会偏长，所以不显示，避免给出错误的剩余时间 -->
      <span
        v-if="status === 'pending' && !expired && !readonly"
        class="ml-auto shrink-0 font-mono text-12 text-fg-secondary"
        data-testid="confirm-countdown"
      >
        {{ t('chat.confirm.countdown', { time: countdownText }) }}
      </span>
      <span
        v-else-if="status === 'pending' && expired"
        class="ml-auto shrink-0 text-12 text-danger"
        data-testid="confirm-expired"
      >
        {{ t('chat.confirm.expired') }}
      </span>
    </div>

    <!-- 风险提示（待确认时） -->
    <p v-if="status === 'pending'" class="mt-1 text-12 text-fg-secondary">
      {{ t('chat.confirm.riskHint') }}
    </p>

    <!-- 参数：JSON 文本插值，不渲染 HTML；长参数默认折叠 -->
    <div v-if="argsText !== '{}'" class="mt-1.5">
      <button
        v-if="argsLong"
        type="button"
        class="text-12 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
        data-testid="confirm-args-toggle"
        @click="argsExpanded = !argsExpanded"
      >
        {{ argsExpanded ? t('chat.confirm.argsToggleHide') : t('chat.confirm.argsToggleShow') }}
      </button>
      <pre
        class="mt-1 whitespace-pre-wrap break-all text-12 text-fg-secondary"
        :class="argsLong && !argsExpanded ? 'max-h-8 overflow-hidden' : 'max-h-40 overflow-y-auto'"
        data-testid="confirm-args"
        >{{ argsText }}</pre>
    </div>

    <!-- 提交失败：后端中文说明（writeBackConfirm 回写到 confirm.error），可重试（按钮仍在） -->
    <p v-if="confirm?.error" class="mt-1.5 text-12 text-danger" data-testid="confirm-error">
      {{ confirm.error }}
    </p>

    <!-- 终态与只读提示 -->
    <p
      v-if="status === 'allowed'"
      class="mt-1.5 text-12 text-fg-secondary"
      data-testid="confirm-allowed"
    >
      {{ t('chat.confirm.allowed') }}
    </p>
    <p
      v-else-if="status === 'rejected'"
      class="mt-1.5 text-12 text-fg-secondary"
      data-testid="confirm-rejected"
    >
      {{ t('chat.confirm.rejected') }}
    </p>
    <p
      v-else-if="status === 'invalid'"
      class="mt-1.5 text-12 text-danger"
      data-testid="confirm-invalid"
    >
      {{ t('chat.confirm.invalid') }}
    </p>
    <p
      v-else-if="status === 'stopped'"
      class="mt-1.5 text-12 text-fg-placeholder"
      data-testid="confirm-stopped"
    >
      {{ t('chat.confirm.stopped') }}
    </p>
    <p
      v-else-if="readonly"
      class="mt-1.5 text-12 text-fg-placeholder"
      data-testid="confirm-readonly-hint"
    >
      {{ t('chat.confirm.readonlyHint') }}
    </p>

    <div v-if="buttonsVisible" class="mt-2 flex justify-end gap-2">
      <Button
        size="sm"
        variant="secondary"
        data-testid="confirm-reject"
        :disabled="submitting"
        @click="answer(false)"
      >
        {{ t('chat.confirm.reject') }}
      </Button>
      <Button size="sm" data-testid="confirm-approve" :loading="submitting" @click="answer(true)">
        {{ t('chat.confirm.allowOnce') }}
      </Button>
    </div>
  </div>
</template>
