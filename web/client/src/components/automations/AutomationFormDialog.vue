<script setup lang="ts">
/**
 * 自动化新建/编辑表单对话框（H1–H2）：一句话起草预填、名称/描述/智能体/
 * 提示词、触发器（定时预设 + cron 输入 + 人话翻译与下次运行预览）、三个
 * 开关式动作。字段约束与校验在 automationForm.ts（纯函数）；起草调用
 * /automations/parse（失败保留原文给重试/手动填写）。提交经校验后把入参
 * 抛给父组件调接口，父组件负责关闭、刷新与一次性令牌的展示。
 */
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Button, Dialog, Input, Label, Select, Switch, Textarea } from '@/components/ui'
import type { SelectItemOption } from '@/components/ui'
import { apiErrorMessage } from '@/lib/api-error'
import { apiParseAutomation } from '@/api/automations'
import { formatDateTime } from '@/lib/datetime'
import { describeCron, nextCronRun } from './cronDescribe'
import { cronDescriptorText } from './cronText'
import {
  CRON_PRESETS,
  draftToForm,
  formToCreateInput,
  localInputToIso,
  validateAutomationForm,
  type AutomationFormState,
  type AutomationFormSubmit,
} from './automationForm'

const props = defineProps<{
  open: boolean
  /** 打开时的初始表单（新建为空表、编辑与起草回填各一份） */
  initial: AutomationFormState
  title: string
  submitLabel: string
  /** 提交请求进行中：按钮转圈并防重复提交 */
  busy: boolean
  /** 可选的智能体清单（本人智能体 + 内置） */
  agents: { id: string; name: string }[]
  /** 只在新建时显示一句话起草（编辑时预填会覆盖已有配置） */
  allowDraft: boolean
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  submit: [input: AutomationFormSubmit]
}>()

const { t } = useI18n()

const form = ref<AutomationFormState>({ ...props.initial })
/** 校验失败的文案键；null 表示通过 */
const errorKey = ref<string | null>(null)

// 每次打开都按父组件给的初始值重置：新建、编辑、起草回填互不串味
watch(
  () => props.open,
  (open) => {
    if (open) {
      form.value = { ...props.initial }
      errorKey.value = null
      draftText.value = ''
      draftFailed.value = false
      draftParsing.value = false
    }
  },
)

// ---- 一句话起草：结果整体预填表单，失败保留原文并给重试/手动填写 ----
/** 建待办标题模板可用的输出占位符（文案经参数传入，避免模板歧义） */
const outputPlaceholder = '{{output}}'
const draftText = ref('')
const draftParsing = ref(false)
const draftFailed = ref(false)

async function applyDraft(): Promise<void> {
  const text = draftText.value.trim()
  if (!text || draftParsing.value) return
  draftParsing.value = true
  draftFailed.value = false
  try {
    const draft = await apiParseAutomation(text)
    form.value = draftToForm(draft, form.value)
    toast.success(t('automations.draft.filledToast'))
  } catch (e) {
    // 起草是模型调用，失败常见且可重试：保留输入原文，就地给重试入口
    errorKey.value = null
    draftFailed.value = true
    toast.error(apiErrorMessage(e, t('automations.draft.failed')))
  } finally {
    draftParsing.value = false
  }
}

// ---- 触发器：预设与 cron 输入联动；cron 手改后落到自定义 ----
const presetOptions = computed<SelectItemOption[]>(() => [
  ...CRON_PRESETS.map((preset) => ({
    value: preset.key,
    label: t(`automations.cron.preset.${preset.key}`),
  })),
  { value: 'custom', label: t('automations.cron.preset.custom') },
])

function selectPreset(key: string): void {
  form.value.cronPreset = key
  const preset = CRON_PRESETS.find((p) => p.key === key)
  if (preset) form.value.cron = preset.cron
}

function editCron(value: string): void {
  form.value.cron = value
  // 手改后不再匹配预设：回填编辑时命中预设的 cron 也会因再次手改落到自定义
  const preset = CRON_PRESETS.find((p) => p.cron === value.trim())
  form.value.cronPreset = preset ? preset.key : 'custom'
}

/** cron 的人话翻译与「下次运行」预览（最终以后端 13802 的说明为准） */
const cronPreview = computed(() => {
  if (form.value.triggerType !== 'schedule') return null
  const expr = form.value.cron.trim()
  if (!expr) return null
  // 翻译不出（复杂组合）不显示译文行，与卡片「回显原表达式」不同：表单让用户自己判断
  const descriptor = describeCron(expr)
  const label = descriptor ? cronDescriptorText(descriptor, t) : null
  const next = nextCronRun(expr, new Date())
  return { label, next, valid: next !== null }
})

/** once 的运行时间预览：本地图值合法时按本机时区回显；未填或非法不显示 */
const oncePreview = computed(() => {
  if (form.value.triggerType !== 'once') return null
  const iso = localInputToIso(form.value.runAtLocal)
  return iso ? formatDateTime(iso) : null
})

// ---- 提交 ----
function submit(): void {
  const key = validateAutomationForm(form.value)
  if (key) {
    errorKey.value = key
    return
  }
  errorKey.value = null
  emit('submit', formToCreateInput(form.value))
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
    :description="t('automations.formDescription')"
    @update:open="(v) => !busy && emit('update:open', v)"
  >
    <form class="space-y-4" data-testid="automation-form" @submit.prevent="submit">
      <!-- 一句话起草：成功后整体预填表单；编辑时不显示（避免覆盖已有配置） -->
      <div
        v-if="allowDraft"
        class="space-y-2 rounded-card border border-line p-3"
        data-testid="automation-draft-bar"
      >
        <Label for="automation-draft-input">{{ t('automations.draft.label') }}</Label>
        <!-- 表单对话框里不能嵌套 form：回车经 keydown 提交，按钮保持独立 -->
        <div class="flex gap-2">
          <Input
            id="automation-draft-input"
            v-model="draftText"
            :placeholder="t('automations.draft.placeholder')"
            :maxlength="500"
            :aria-label="t('automations.draft.label')"
            data-testid="automation-draft-input"
            @keydown.enter.prevent="applyDraft"
          />
          <Button
            variant="secondary"
            size="sm"
            type="button"
            :loading="draftParsing"
            :disabled="!draftText.trim()"
            data-testid="automation-draft-submit"
            @click="applyDraft"
          >
            {{ t('automations.draft.submit') }}
          </Button>
        </div>
        <Alert
          v-if="draftFailed"
          variant="warning"
          :title="t('automations.draft.failed')"
          data-testid="automation-draft-failed"
        >
          <div class="flex gap-2 pt-1">
            <Button
              variant="secondary"
              size="sm"
              data-testid="automation-draft-retry"
              @click="applyDraft"
            >
              {{ t('common.retry') }}
            </Button>
            <Button
              variant="ghost"
              size="sm"
              data-testid="automation-draft-manual"
              @click="draftFailed = false"
            >
              {{ t('automations.draft.manual') }}
            </Button>
          </div>
        </Alert>
      </div>

      <div class="space-y-1">
        <Label for="automation-form-name">
          {{ t('automations.field.name') }}
          <span class="text-danger">*</span>
        </Label>
        <Input
          id="automation-form-name"
          v-model="form.name"
          :placeholder="t('automations.field.namePlaceholder')"
          :maxlength="64"
          :aria-label="t('automations.field.name')"
          data-testid="automation-form-name"
        />
      </div>

      <div class="space-y-1">
        <Label for="automation-form-description">{{ t('automations.field.description') }}</Label>
        <Textarea
          id="automation-form-description"
          v-model="form.description"
          :rows="2"
          :maxlength="1024"
          :placeholder="t('automations.field.descriptionPlaceholder')"
          :aria-label="t('automations.field.description')"
          data-testid="automation-form-description"
        />
      </div>

      <div class="space-y-1">
        <Label for="automation-form-agent">
          {{ t('automations.field.agent') }}
          <span class="text-danger">*</span>
        </Label>
        <Select
          id="automation-form-agent"
          :model-value="form.agentId"
          :items="agents.map((agent) => ({ value: agent.id, label: agent.name }))"
          :placeholder="t('automations.field.agentPlaceholder')"
          :aria-label="t('automations.field.agent')"
          data-testid="automation-form-agent"
          @update:model-value="(v) => (form.agentId = v)"
        />
      </div>

      <div class="space-y-1">
        <Label for="automation-form-prompt">
          {{ t('automations.field.prompt') }}
          <span class="text-danger">*</span>
        </Label>
        <Textarea
          id="automation-form-prompt"
          v-model="form.prompt"
          :rows="3"
          :maxlength="8000"
          :placeholder="t('automations.field.promptPlaceholder')"
          :aria-label="t('automations.field.prompt')"
          data-testid="automation-form-prompt"
        />
      </div>

      <!-- 触发器：定时 / 只跑一次 / 外部触发，三选一 -->
      <div class="space-y-2">
        <Label>{{ t('automations.field.trigger') }}</Label>
        <div
          class="flex items-center gap-1 rounded-card border border-line bg-panel p-1"
          role="group"
          :aria-label="t('automations.field.trigger')"
        >
          <button
            v-for="triggerType in ['schedule', 'once', 'webhook'] as const"
            :key="triggerType"
            type="button"
            class="h-8 flex-1 rounded-control px-3 text-13 font-medium outline-none transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              form.triggerType === triggerType
                ? 'bg-primary-soft text-primary'
                : 'text-fg-secondary hover:bg-panel-secondary hover:text-fg'
            "
            :aria-pressed="form.triggerType === triggerType"
            :data-testid="`automation-trigger-${triggerType}`"
            @click="form.triggerType = triggerType"
          >
            {{ t(`automations.triggerType.${triggerType}`) }}
          </button>
        </div>

        <template v-if="form.triggerType === 'schedule'">
          <div class="grid gap-3 sm:grid-cols-2">
            <div class="space-y-1">
              <Label for="automation-form-preset">{{ t('automations.cron.presetLabel') }}</Label>
              <Select
                id="automation-form-preset"
                :model-value="form.cronPreset"
                :items="presetOptions"
                :aria-label="t('automations.cron.presetLabel')"
                data-testid="automation-form-preset"
                @update:model-value="selectPreset"
              />
            </div>
            <div class="space-y-1">
              <Label for="automation-form-cron">{{ t('automations.cron.fieldLabel') }}</Label>
              <Input
                id="automation-form-cron"
                :model-value="form.cron"
                :placeholder="t('automations.cron.fieldPlaceholder')"
                :maxlength="128"
                :aria-label="t('automations.cron.fieldLabel')"
                data-testid="automation-form-cron"
                @update:model-value="editCron"
              />
            </div>
          </div>
          <p class="text-12 leading-4 text-fg-placeholder">{{ t('automations.cron.hint') }}</p>
          <!-- 人话翻译与下次运行（前端只做提示，最终以后端校验为准） -->
          <p
            v-if="cronPreview && cronPreview.label"
            class="text-12 font-medium text-fg-secondary"
            data-testid="automation-cron-label"
          >
            {{ cronPreview.label }}
          </p>
          <p
            v-if="cronPreview && cronPreview.next"
            class="text-12 text-fg-secondary"
            data-testid="automation-cron-next"
          >
            {{ t('automations.cron.nextRunPrefix') }} {{ formatDateTime(cronPreview.next.toISOString()) }}
          </p>
          <p
            v-if="cronPreview && !cronPreview.valid"
            class="text-12 text-warning"
            data-testid="automation-cron-invalid"
          >
            {{ t('automations.cron.invalid') }}
          </p>
          <p class="text-12 leading-4 text-fg-placeholder">{{ t('automations.triggerScheduleHint') }}</p>
        </template>

        <!-- 只跑一次：选一个日期时间，到点运行一次后自动停用 -->
        <template v-else-if="form.triggerType === 'once'">
          <div class="space-y-1">
            <Label for="automation-form-run-at">{{ t('automations.onceFieldLabel') }}</Label>
            <Input
              id="automation-form-run-at"
              v-model="form.runAtLocal"
              type="datetime-local"
              :aria-label="t('automations.onceFieldLabel')"
              data-testid="automation-form-run-at"
            />
          </div>
          <p
            v-if="oncePreview"
            class="text-12 text-fg-secondary"
            data-testid="automation-once-preview"
          >
            {{ t('automations.oncePreviewPrefix') }} {{ oncePreview }}{{ t('automations.localTimeNote') }}
          </p>
          <p class="text-12 leading-4 text-fg-placeholder">{{ t('automations.triggerOnceHint') }}</p>
        </template>

        <p v-else class="text-12 leading-4 text-fg-placeholder">{{ t('automations.triggerWebhookHint') }}</p>
      </div>

      <!-- 动作：三个开关式条目 -->
      <div class="space-y-2 rounded-card border border-line p-3">
        <Label>{{ t('automations.actionTitle') }}</Label>

        <div class="flex items-start justify-between gap-4">
          <span class="min-w-0">
            <Label for="automation-action-notify">{{ t('automations.actionNotify') }}</Label>
            <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('automations.actionNotifyHint') }}</p>
          </span>
          <Switch
            id="automation-action-notify"
            :model-value="form.notifyEnabled"
            data-testid="automation-action-notify"
            @update:checked="form.notifyEnabled = $event"
          />
        </div>

        <div class="space-y-2 border-t border-line pt-2">
          <div class="flex items-start justify-between gap-4">
            <span class="min-w-0">
              <Label for="automation-action-todo">{{ t('automations.actionTodo') }}</Label>
              <!-- 占位符含双花括号：写在脚本里再传入，避免模板表达式解析歧义 -->
              <p class="mt-0.5 text-12 leading-4 text-fg-secondary">
                {{ t('automations.actionTodoHint', { placeholder: outputPlaceholder }) }}
              </p>
            </span>
            <Switch
              id="automation-action-todo"
              :model-value="form.todoEnabled"
              data-testid="automation-action-todo"
              @update:checked="form.todoEnabled = $event"
            />
          </div>
          <div v-if="form.todoEnabled" class="space-y-1">
            <Input
              v-model="form.todoTitleTemplate"
              :placeholder="t('automations.actionTodoTitle')"
              :maxlength="500"
              :aria-label="t('automations.actionTodoTitle')"
              data-testid="automation-action-todo-title"
            />
          </div>
        </div>

        <div class="space-y-2 border-t border-line pt-2">
          <div class="flex items-start justify-between gap-4">
            <span class="min-w-0">
              <Label for="automation-action-webhook">{{ t('automations.actionWebhook') }}</Label>
              <p class="mt-0.5 text-12 leading-4 text-fg-secondary">{{ t('automations.actionWebhookHint') }}</p>
            </span>
            <Switch
              id="automation-action-webhook"
              :model-value="form.webhookEnabled"
              data-testid="automation-action-webhook"
              @update:checked="form.webhookEnabled = $event"
            />
          </div>
          <div v-if="form.webhookEnabled" class="space-y-2">
            <Input
              v-model="form.webhookUrl"
              :placeholder="t('automations.actionWebhookUrlPlaceholder')"
              :maxlength="2048"
              :aria-label="t('automations.actionWebhookUrl')"
              data-testid="automation-action-webhook-url"
            />
            <Input
              v-model="form.webhookSecret"
              type="password"
              :maxlength="1024"
              :placeholder="
                form.webhookSecretSet
                  ? t('automations.actionWebhookSecretKeep')
                  : t('automations.actionWebhookSecretPlaceholder')
              "
              :aria-label="t('automations.actionWebhookSecret')"
              data-testid="automation-action-webhook-secret"
            />
            <p class="text-12 text-fg-placeholder" data-testid="automation-action-webhook-secret-hint">
              {{
                form.webhookSecretSet
                  ? t('automations.actionWebhookSecretSet', { masked: form.webhookSecretMasked ?? '' })
                  : t('automations.actionWebhookSecretNone')
              }}
            </p>
          </div>
        </div>
      </div>

      <Alert v-if="errorKey" variant="danger" :title="t(errorKey)" data-testid="automation-form-error" />

      <div class="flex justify-end gap-2 pt-1">
        <Button variant="secondary" :disabled="busy" data-testid="automation-form-cancel" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="automation-form-submit">
          {{ submitLabel }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
