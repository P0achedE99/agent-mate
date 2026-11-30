<script setup lang="ts">
/**
 * 待办新建/编辑表单对话框：标题、备注、截止时间、提醒时间与重复规则。
 * 字段约束与校验在 taskForm.ts（纯函数）；这里只做控件绑定与错误展示，
 * 提交经校验后把入参抛给父组件调接口，父组件负责关闭与刷新。
 */
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog, Input, Label, Select, Textarea } from '@/components/ui'
import type { SelectItemOption } from '@/components/ui'
import type { RepeatFreq } from '@/api/todos'
import {
  emptyTaskForm,
  formToTaskInput,
  validateTaskForm,
  type TaskFormState,
} from './taskForm'
import type { TaskCreateInput } from '@/api/todos'

const props = defineProps<{
  open: boolean
  /** 打开时的初始表单（新建为空表，编辑/解析回填各一份） */
  initial: TaskFormState
  title: string
  submitLabel: string
  /** 提交请求进行中：按钮转圈并防重复提交 */
  busy: boolean
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  submit: [input: TaskCreateInput]
}>()

const { t } = useI18n()

const form = ref<TaskFormState>(emptyTaskForm())
/** 校验失败的文案键；null 表示通过 */
const errorKey = ref<string | null>(null)

// 每次打开都按父组件给的初始值重置：编辑不同任务、解析回填互不串味
watch(
  () => props.open,
  (open) => {
    if (open) {
      form.value = { ...props.initial }
      errorKey.value = null
    }
  },
)

// 文案项用 computed：切换语言时下拉标签跟着变。
// reka-ui 的 SelectItem 不允许空串 value，「不重复」用 'none' 哨兵值，
// 进出下拉时与表单的空串互转。
const freqOptions = computed<SelectItemOption[]>(() => [
  { value: 'none', label: t('todos.repeat.none') },
  { value: 'daily', label: t('todos.repeat.daily') },
  { value: 'weekly', label: t('todos.repeat.weekly') },
  { value: 'monthly', label: t('todos.repeat.monthly') },
  { value: 'yearly', label: t('todos.repeat.yearly') },
])

const endModeOptions = computed<SelectItemOption[]>(() => [
  { value: 'none', label: t('todos.repeat.endNever') },
  { value: 'until', label: t('todos.repeat.endUntil') },
  { value: 'count', label: t('todos.repeat.endCount') },
])

function submit() {
  const key = validateTaskForm(form.value)
  if (key) {
    errorKey.value = key
    return
  }
  errorKey.value = null
  emit('submit', formToTaskInput(form.value))
}

function close() {
  if (props.busy) return
  emit('update:open', false)
}
</script>

<template>
  <Dialog
    :open="open"
    :title="title"
    :description="t('todos.formDescription')"
    @update:open="(v) => !busy && emit('update:open', v)"
  >
    <form class="space-y-4" data-testid="todo-form" @submit.prevent="submit">
      <div class="space-y-1">
        <Label for="todo-form-title">
          {{ t('todos.fieldTitle') }}
          <span class="text-danger">*</span>
        </Label>
        <Input
          id="todo-form-title"
          v-model="form.title"
          :placeholder="t('todos.titlePlaceholder')"
          :invalid="errorKey === 'todos.errorTitleRequired' || errorKey === 'todos.errorTitleTooLong'"
          :aria-label="t('todos.fieldTitle')"
          maxlength="200"
          data-testid="todo-form-title"
        />
      </div>

      <div class="space-y-1">
        <Label for="todo-form-notes">{{ t('todos.fieldNotes') }}</Label>
        <Textarea
          id="todo-form-notes"
          v-model="form.notes"
          :placeholder="t('todos.notesPlaceholder')"
          :rows="3"
          :maxlength="2000"
          :aria-label="t('todos.fieldNotes')"
          data-testid="todo-form-notes"
        />
      </div>

      <div class="grid gap-4 sm:grid-cols-2">
        <div class="space-y-1">
          <Label for="todo-form-due">{{ t('todos.fieldDueAt') }}</Label>
          <Input
            id="todo-form-due"
            v-model="form.dueAt"
            type="datetime-local"
            :aria-label="t('todos.fieldDueAt')"
            data-testid="todo-form-due"
          />
        </div>
        <div class="space-y-1">
          <Label for="todo-form-remind">{{ t('todos.fieldRemindAt') }}</Label>
          <Input
            id="todo-form-remind"
            v-model="form.remindAt"
            type="datetime-local"
            :aria-label="t('todos.fieldRemindAt')"
            data-testid="todo-form-remind"
          />
        </div>
      </div>

      <div class="space-y-2 rounded-card border border-line p-3">
        <div class="grid gap-3 sm:grid-cols-2">
          <div class="space-y-1">
            <!-- Select 的 attrs 落不到 reka-ui 触发器上，可访问名称走 aria-label，Label 不挂 for -->
            <Label>{{ t('todos.fieldRepeat') }}</Label>
            <Select
              :model-value="form.repeatFreq || 'none'"
              :items="freqOptions"
              :aria-label="t('todos.fieldRepeat')"
              @update:model-value="
                (v) => (form.repeatFreq = v === 'none' ? '' : (v as RepeatFreq))
              "
            />
          </div>
          <div v-if="form.repeatFreq" class="space-y-1">
            <Label for="todo-form-interval">{{ t('todos.fieldRepeatInterval') }}</Label>
            <Input
              id="todo-form-interval"
              v-model="form.repeatInterval"
              type="number"
              min="1"
              max="12"
              :aria-label="t('todos.fieldRepeatInterval')"
              data-testid="todo-form-interval"
            />
          </div>
        </div>

        <template v-if="form.repeatFreq">
          <div class="grid gap-3 sm:grid-cols-2">
            <div class="space-y-1">
              <!-- 同上：Select 收不到 attrs，可访问名称走 aria-label -->
              <Label>{{ t('todos.fieldRepeatEnd') }}</Label>
              <Select
                :model-value="form.repeatEndMode"
                :items="endModeOptions"
                :aria-label="t('todos.fieldRepeatEnd')"
                @update:model-value="(v) => (form.repeatEndMode = v as TaskFormState['repeatEndMode'])"
              />
            </div>
            <div v-if="form.repeatEndMode === 'until'" class="space-y-1">
              <Label for="todo-form-until">{{ t('todos.fieldRepeatUntil') }}</Label>
              <Input
                id="todo-form-until"
                v-model="form.repeatUntil"
                type="datetime-local"
                :aria-label="t('todos.fieldRepeatUntil')"
                data-testid="todo-form-until"
              />
            </div>
            <div v-if="form.repeatEndMode === 'count'" class="space-y-1">
              <Label for="todo-form-count">{{ t('todos.fieldRepeatCount') }}</Label>
              <Input
                id="todo-form-count"
                v-model="form.repeatCount"
                type="number"
                min="1"
                max="365"
                :aria-label="t('todos.fieldRepeatCount')"
                data-testid="todo-form-count"
              />
            </div>
          </div>
          <p class="text-12 text-fg-placeholder">{{ t('todos.repeatHint') }}</p>
        </template>
      </div>

      <Alert v-if="errorKey" variant="danger" :title="t(errorKey)" data-testid="todo-form-error" />

      <div class="flex justify-end gap-2 pt-1">
        <Button variant="secondary" :disabled="busy" data-testid="todo-form-cancel" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="todo-form-submit">
          {{ submitLabel }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
