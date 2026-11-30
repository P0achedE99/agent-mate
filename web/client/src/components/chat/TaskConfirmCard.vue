<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { Button } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiConfirmToolCall, type AgentTaskConfirmCardData } from '@/api/conversations'
import { chatToolNameKey } from '@/lib/builtin-tools'

/**
 * 子 agent 任务敏感操作确认卡（task_confirm 卡片，origin=task）：子 agent
 * 任务因敏感操作等待确认时出现在发起对话里。两个按钮调对话模块既有的确认
 * 接口——注意路径里的会话 ID 用**卡片里的 conversation_id**（待确认调用所在
 * 的无头会话，不是消息所在的发起对话）。请求期间按钮禁用。
 *
 * 状态来源（优先级从高到低）：
 * 1. 卡片的 resolution（服务端回写：approved / rejected / expired）——回答成功
 *    与超时兜底后后端把它写回消息并广播 message.updated，整条替换后以消息为准，
 *    本地即时反馈让位；刷新 / 换设备打开同一会话也能看到只读终态；
 * 2. 本地 answered（提交成功的即时反馈，resolution 回写前的过渡态）；
 * 3. actions 为空且无 resolution——服务端已裁决但形状未知（旧快照），按只读
 *    失效处理。
 *
 * 错误按业务码区分（不按 HTTP 状态一刀切）：409/11520 是重复回答（这个确认
 * 已有人答过）→「已回答」；409/11524 是确认已超时、任务已按拒绝继续 →「已
 * 超时」只读；404 是确认已失效或超时 → 只读失效；其余失败显示后端的中文
 * 说明，按钮保留可重试。批准后任务自动续跑。
 */
const props = defineProps<{ card: AgentTaskConfirmCardData }>()

const { t } = useI18n()

const submitting = ref(false)
/** 提交成功后的本地即时反馈：true 已批准 / false 已拒绝；未提交为 null */
const answered = ref<boolean | null>(null)
/** 提交失败后不再可答（已失效 / 已超时 / 已被别人回答） */
const invalid = ref(false)
/** 失效细分：已被回答（409/11520） */
const answeredElsewhere = ref(false)
/** 失效细分：已超时，任务已按拒绝继续（409/11524） */
const timedOut = ref(false)
/** 可重试失败（网络等）时显示后端中文说明，按钮保留 */
const errorText = ref<string | null>(null)

type CardStatus = 'pending' | 'approved' | 'rejected' | 'timeout' | 'answered' | 'invalid'

/** 服务端回写的 resolution → 卡片终态；未回写为 null */
const resolutionStatus = computed<CardStatus | null>(() => {
  switch (props.card.resolution) {
    case 'approved':
      return 'approved'
    case 'rejected':
      return 'rejected'
    case 'expired':
      return 'timeout'
    default:
      return null
  }
})

const status = computed<CardStatus>(() => {
  // 服务端回写最可信：本地即时反馈、本地失效态都让它位（message.updated
  // 整条替换后以消息为准）
  const fromServer = resolutionStatus.value
  if (fromServer) return fromServer
  // actions 置空说明服务端已裁决（形状未知 / 旧快照）：只读失效
  if (props.card.actions.length === 0) return 'invalid'
  if (invalid.value) {
    if (timedOut.value) return 'timeout'
    if (answeredElsewhere.value) return 'answered'
    return 'invalid'
  }
  if (answered.value === true) return 'approved'
  if (answered.value === false) return 'rejected'
  return 'pending'
})

const readonly = computed(() => status.value !== 'pending')

/** 内置与运行时工具走共享中文名映射（agents.tool.*）；自定义 / MCP 显示原名 */
const toolLabel = computed(() => {
  const key = chatToolNameKey(props.card.toolName)
  return key ? t(`agents.tool.${key}`) : props.card.toolName
})

async function answer(approve: boolean) {
  if (submitting.value || readonly.value) return
  submitting.value = true
  errorText.value = null
  try {
    // 确认接口用的是卡片里的 conversation_id（无头会话），不是消息所在会话
    await apiConfirmToolCall(props.card.conversationId, props.card.callId, approve)
    answered.value = approve
  } catch (err) {
    if (err instanceof ApiError) {
      // 按业务码区分：11520 重复回答（已有人答过）；11524 确认已超时，任务
      // 已按拒绝继续（任务侧兜底后的晚到回答）；404 确认已失效或超时。
      // 三种都变只读不再可答；其余失败显示后端中文说明，按钮保留可重试
      if (err.code === '11520') {
        answeredElsewhere.value = true
        invalid.value = true
      } else if (err.code === '11524') {
        timedOut.value = true
        invalid.value = true
      } else if (err.status === 404) {
        answeredElsewhere.value = false
        timedOut.value = false
        invalid.value = true
      } else {
        errorText.value = err.message || t('common.error')
      }
    } else {
      errorText.value = t('common.error')
    }
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div
    class="rounded-card border bg-panel px-3 py-2.5"
    :class="status === 'pending' ? 'border-danger/40' : 'border-line'"
    data-testid="task-confirm-card"
    :data-confirm-status="status"
  >
    <div class="flex items-center gap-2 text-13">
      <Icon
        name="alertTriangle"
        :size="15"
        :class="status === 'pending' ? 'shrink-0 text-danger' : 'shrink-0 text-fg-placeholder'"
      />
      <span class="font-medium text-fg">{{ t('chat.taskConfirm.title') }}</span>
      <span class="min-w-0 truncate text-fg-secondary">{{ toolLabel }}</span>
    </div>

    <!-- 待确认操作的摘要（后端截断到 200 字）；没有为 null 不渲染 -->
    <p
      v-if="card.summary"
      class="mt-1.5 whitespace-pre-wrap break-all text-12 leading-5 text-fg-secondary"
      data-testid="task-confirm-summary"
    >
      {{ card.summary }}
    </p>

    <!-- 可重试失败：后端中文说明，按钮保留可重试 -->
    <p
      v-if="errorText"
      class="mt-1.5 text-12 text-danger"
      role="alert"
      data-testid="task-confirm-error"
    >
      {{ errorText }}
    </p>

    <!-- 终态与失效提示（读屏即时播报状态变化） -->
    <p
      v-if="status === 'approved'"
      class="mt-1.5 text-12 text-fg-secondary"
      aria-live="polite"
      data-testid="task-confirm-approved"
    >
      {{ t('chat.taskConfirm.approved') }}
    </p>
    <p
      v-else-if="status === 'rejected'"
      class="mt-1.5 text-12 text-fg-secondary"
      aria-live="polite"
      data-testid="task-confirm-rejected"
    >
      {{ t('chat.taskConfirm.rejected') }}
    </p>
    <p
      v-else-if="status === 'timeout'"
      class="mt-1.5 text-12 text-fg-secondary"
      aria-live="polite"
      data-testid="task-confirm-timeout"
    >
      {{ t('chat.taskConfirm.expired') }}
    </p>
    <p
      v-else-if="status === 'answered'"
      class="mt-1.5 text-12 text-danger"
      role="alert"
      data-testid="task-confirm-answered"
    >
      {{ t('chat.taskConfirm.answered') }}
    </p>
    <p
      v-else-if="status === 'invalid'"
      class="mt-1.5 text-12 text-danger"
      role="alert"
      data-testid="task-confirm-invalid"
    >
      {{ t('chat.taskConfirm.invalid') }}
    </p>

    <div v-if="status === 'pending'" class="mt-2 flex justify-end gap-2">
      <Button
        size="sm"
        variant="secondary"
        data-testid="task-confirm-reject"
        :disabled="submitting"
        @click="answer(false)"
      >
        {{ t('chat.taskConfirm.reject') }}
      </Button>
      <Button
        size="sm"
        data-testid="task-confirm-approve"
        :loading="submitting"
        @click="answer(true)"
      >
        {{ t('chat.taskConfirm.approve') }}
      </Button>
    </div>
  </div>
</template>
