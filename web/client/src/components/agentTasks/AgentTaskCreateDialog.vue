<script setup lang="ts">
/**
 * 自主任务新建弹层（T3）：目标（必填，≤ 4000 字）、补充背景（可选）、
 * 智能体下拉（父组件只传本人自建且允许派发的）、时限（分钟，缺省 90，
 * 范围 1–480）、费用上限（元，可选；超限任务暂停待恢复——按已对账费用
 * 判定，对账有延迟，说明里如实写明）。校验与提交体在 agentTaskDisplay.ts
 * （纯函数）；一个可派发的智能体都没有时给出去智能体页开「允许派发」的
 * 指引。提交把入参抛给父组件调接口，父组件负责关闭与跳详情。
 */
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Input, Label, Select, Textarea } from '@/components/ui'
import type { SelectItemOption } from '@/components/ui'
import { RouterLink } from 'vue-router'
import {
  CONTEXT_MAX_LENGTH,
  COST_LIMIT_INPUT_MAX_YUAN,
  GOAL_MAX_LENGTH,
  TIME_LIMIT_MAX,
  TIME_LIMIT_MIN,
  buildCreateBody,
  emptyAgentTaskForm,
  validateAgentTaskForm,
  type AgentTaskFormState,
} from './agentTaskDisplay'

const props = defineProps<{
  open: boolean
  title: string
  submitLabel: string
  /** 提交请求进行中：按钮转圈并防重复提交 */
  busy: boolean
  /** 可派发的智能体（本人自建且 allow_subagent=true） */
  agents: { id: string; name: string }[]
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  submit: [
    input: { agentId: string; goal: string; context?: string; timeLimitMinutes?: number; costLimit?: number },
  ]
}>()

const { t } = useI18n()

const form = ref<AgentTaskFormState>(emptyAgentTaskForm())
/** 校验失败的文案键；null 表示通过 */
const errorKey = ref<string | null>(null)

// 每次打开都重置：上一次的输入不带入下一次下达
watch(
  () => props.open,
  (open) => {
    if (open) {
      form.value = emptyAgentTaskForm()
      errorKey.value = null
    }
  },
)

const agentOptions = computed<SelectItemOption[]>(
  () => props.agents.map((agent) => ({ value: agent.id, label: agent.name })),
)

const timeLimitHint = computed(() =>
  t('agentTasks.field.timeLimitHint', { min: TIME_LIMIT_MIN, max: TIME_LIMIT_MAX, def: 90 }),
)

// 费用上限口径（契约 constraints.cost_limit）：按已对账的累计费用判定，
// 对账有延迟——用量尚未对账出金额时不会因费用暂停，说明里如实写明
const costLimitHint = computed(() => t('agentTasks.field.costLimitHint'))

function submit(): void {
  const key = validateAgentTaskForm(form.value)
  if (key) {
    errorKey.value = key
    return
  }
  errorKey.value = null
  emit('submit', buildCreateBody(form.value))
}

function close(): void {
  if (props.busy) return
  emit('update:open', false)
}
</script>

<template>
  <Dialog
    :open="open"
    :title="title"
    :description="t('agentTasks.formDescription')"
    @update:open="(v) => !busy && emit('update:open', v)"
  >
    <!-- 没有可派发的智能体：给出去开「允许派发」的指引，不放空表单 -->
    <div v-if="agents.length === 0" class="space-y-3" data-testid="agent-task-no-agents">
      <Alert variant="warning" :title="t('agentTasks.noAgentsTitle')" />
      <p class="text-13 leading-6 text-fg-secondary" data-testid="agent-task-no-agents-body">
        {{ t('agentTasks.noAgentsBody') }}
      </p>
      <RouterLink to="/agents" data-testid="agent-task-no-agents-link">
        <Button variant="secondary" size="sm">{{ t('agentTasks.noAgentsAction') }}</Button>
      </RouterLink>
    </div>

    <!-- novalidate：时限的原生约束会拦在 submit 之前弹浏览器气泡，校验交给
         JS 层统一出本地化文案；min/max 只保留给数字步进按钮 -->
    <form v-else class="space-y-4" data-testid="agent-task-form" novalidate @submit.prevent="submit">
      <div class="space-y-1">
        <Label for="agent-task-form-goal">
          {{ t('agentTasks.field.goal') }}
          <span class="text-danger">*</span>
        </Label>
        <Textarea
          id="agent-task-form-goal"
          v-model="form.goal"
          :rows="3"
          :maxlength="GOAL_MAX_LENGTH"
          :placeholder="t('agentTasks.field.goalPlaceholder')"
          :aria-label="t('agentTasks.field.goal')"
          data-testid="agent-task-form-goal"
        />
      </div>

      <div class="space-y-1">
        <Label for="agent-task-form-context">{{ t('agentTasks.field.context') }}</Label>
        <Textarea
          id="agent-task-form-context"
          v-model="form.context"
          :rows="3"
          :maxlength="CONTEXT_MAX_LENGTH"
          :placeholder="t('agentTasks.field.contextPlaceholder')"
          :aria-label="t('agentTasks.field.context')"
          data-testid="agent-task-form-context"
        />
      </div>

      <div class="space-y-1">
        <Label for="agent-task-form-agent">
          {{ t('agentTasks.field.agent') }}
          <span class="text-danger">*</span>
        </Label>
        <Select
          id="agent-task-form-agent"
          :model-value="form.agentId"
          :items="agentOptions"
          :placeholder="t('agentTasks.field.agentPlaceholder')"
          :aria-label="t('agentTasks.field.agent')"
          data-testid="agent-task-form-agent"
          @update:model-value="(v) => (form.agentId = v)"
        />
      </div>

      <div class="space-y-1">
        <Label for="agent-task-form-time-limit">{{ t('agentTasks.field.timeLimit') }}</Label>
        <Input
          id="agent-task-form-time-limit"
          v-model="form.timeLimit"
          type="number"
          :min="TIME_LIMIT_MIN"
          :max="TIME_LIMIT_MAX"
          :maxlength="4"
          :aria-label="t('agentTasks.field.timeLimit')"
          data-testid="agent-task-form-time-limit"
        />
        <p class="text-12 leading-4 text-fg-placeholder">{{ timeLimitHint }}</p>
      </div>

      <div class="space-y-1">
        <Label for="agent-task-form-cost-limit">{{ t('agentTasks.field.costLimit') }}</Label>
        <Input
          id="agent-task-form-cost-limit"
          v-model="form.costLimit"
          type="number"
          :min="0"
          :max="COST_LIMIT_INPUT_MAX_YUAN"
          :step="0.01"
          :placeholder="t('agentTasks.field.costLimitPlaceholder')"
          :aria-label="t('agentTasks.field.costLimit')"
          data-testid="agent-task-form-cost-limit"
        />
        <p class="text-12 leading-4 text-fg-placeholder">{{ costLimitHint }}</p>
      </div>

      <Alert v-if="errorKey" variant="danger" :title="t(errorKey)" data-testid="agent-task-form-error" />

      <div class="flex justify-end gap-2 pt-1">
        <Button variant="secondary" :disabled="busy" data-testid="agent-task-form-cancel" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="agent-task-form-submit">
          {{ submitLabel }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
