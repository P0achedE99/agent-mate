<script setup lang="ts">
/**
 * 流水编辑对话框：字段与新建卡共用（ExpenseFields），提交时按「相对原流水
 * 的变化」产出修改入参抛给父组件调接口。没有任何字段变化时直接关闭——
 * 后端对空 patch 会 422，没必要发一次注定失败的请求。
 */
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Alert, Button, Dialog } from '@/components/ui'
import type { ExpenseItem, ExpenseUpdateInput } from '@/api/finance'
import {
  applyFormPatch,
  emptyExpenseForm,
  errorFieldOf,
  expenseItemToForm,
  formToUpdatePatch,
  validateExpenseForm,
  type ExpenseFormState,
} from './expenseForm'
import ExpenseFields from './ExpenseFields.vue'

const props = defineProps<{
  open: boolean
  /** 被编辑的流水（原值，用于产出最小 patch） */
  item: ExpenseItem | null
  title: string
  busy: boolean
}>()

const emit = defineEmits<{
  'update:open': [boolean]
  submit: [patch: ExpenseUpdateInput]
}>()

const { t } = useI18n()

/** item 尚未就绪时的占位空表单（对话框不会在这种状态下提交） */
const form = ref<ExpenseFormState>(emptyExpenseForm())
const errorKey = ref<string | null>(null)
/** 校验错误标红到对应字段，而不是一律标红金额框 */
const errorField = computed(() => (errorKey.value ? errorFieldOf(errorKey.value) : null))

// 每次打开都按被编辑的流水重置，编辑不同行互不串味
watch(
  () => props.open,
  (open) => {
    if (open && props.item) {
      form.value = expenseItemToForm(props.item)
      errorKey.value = null
    }
  },
)

function submit() {
  const item = props.item
  if (!item) return
  const key = validateExpenseForm(form.value)
  if (key) {
    errorKey.value = key
    return
  }
  const patch = formToUpdatePatch(form.value, item)
  if (Object.keys(patch).length === 0) {
    emit('update:open', false)
    return
  }
  errorKey.value = null
  emit('submit', patch)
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
    :description="item ? t('finance.editDescription') : ''"
    @update:open="(v) => !busy && emit('update:open', v)"
  >
    <form class="space-y-4" data-testid="expense-edit-form" @submit.prevent="submit">
      <ExpenseFields
        :form="form"
        prefix="expense-edit"
        :invalid-amount="errorField === 'amount'"
        :invalid-category="errorField === 'category'"
        :invalid-note="errorField === 'note'"
        @change="applyFormPatch(form, $event)"
      />
      <Alert v-if="errorKey" variant="danger" :title="t(errorKey)" data-testid="expense-edit-error" />
      <div class="flex justify-end gap-2 pt-1">
        <Button variant="secondary" :disabled="busy" data-testid="expense-edit-cancel" @click="close">
          {{ t('common.cancel') }}
        </Button>
        <Button type="submit" :loading="busy" data-testid="expense-edit-submit">
          {{ t('common.save') }}
        </Button>
      </div>
    </form>
  </Dialog>
</template>
