<script setup lang="ts">
/**
 * 记账表单字段（金额 / 方向 / 分类 / 发生时间 / 备注）：新建卡与编辑对话框共用。
 * 字段组件不改 props（vue/no-mutating-props）：控件变化以局部更新经 change
 * 事件抛出，由父组件 applyFormPatch 落回自己持有的表单状态。
 * 分类下拉随方向联动，只列当前方向的固定清单，显示本地化分类名。
 */
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Input, Label, Select, Textarea, type SelectItemOption } from '@/components/ui'
import { categoriesOf, type ExpenseDirection } from '@/api/finance'
import type { ExpenseFormPatch } from './expenseForm'

const props = defineProps<{
  /** 父组件持有的表单状态（只读展示；变更经 change 事件上抛） */
  form: {
    amount: string
    direction: ExpenseDirection
    category: string
    occurredAt: string
    note: string
  }
  /** 金额校验未过时红框提示（错误文案由父组件的 Alert 展示） */
  invalidAmount?: boolean
  /** 分类与方向不匹配时红框提示 */
  invalidCategory?: boolean
  /** 备注超长时红框提示 */
  invalidNote?: boolean
  /** testid 与控件 id 前缀：新建卡与编辑对话框同屏时互不串 */
  prefix?: string
}>()

const emit = defineEmits<{ change: [patch: ExpenseFormPatch] }>()

const { t } = useI18n()

const prefix = computed(() => props.prefix ?? 'expense-form')

const directionOptions = computed<SelectItemOption[]>(() => [
  { value: 'expense', label: t('finance.direction.expense') },
  { value: 'income', label: t('finance.direction.income') },
])

const categoryOptions = computed<SelectItemOption[]>(() =>
  categoriesOf(props.form.direction).map((key) => ({
    value: key,
    label: t(`finance.category.${props.form.direction}.${key}`),
  })),
)
</script>

<template>
  <div class="space-y-4">
    <div class="grid gap-4 sm:grid-cols-2">
      <div class="space-y-1">
        <Label :for="`${prefix}-amount`">{{ t('finance.fieldAmount') }}</Label>
        <Input
          :id="`${prefix}-amount`"
          :model-value="form.amount"
          type="text"
          inputmode="decimal"
          placeholder="0.00"
          :invalid="invalidAmount"
          :aria-label="t('finance.fieldAmount')"
          :data-testid="`${prefix}-amount`"
          @update:model-value="(v) => emit('change', { amount: v })"
        />
      </div>
      <div class="space-y-1">
        <Label>{{ t('finance.fieldDirection') }}</Label>
        <!-- Select 的 attrs 落不到 reka-ui 触发器上，可访问名称走 aria-label，Label 不挂 for -->
        <Select
          :model-value="form.direction"
          :items="directionOptions"
          :aria-label="t('finance.fieldDirection')"
          @update:model-value="(v) => emit('change', { direction: v as ExpenseDirection })"
        />
      </div>
    </div>

    <div class="grid gap-4 sm:grid-cols-2">
      <div class="space-y-1">
        <Label>{{ t('finance.fieldCategory') }}</Label>
        <Select
          :model-value="form.category"
          :items="categoryOptions"
          :invalid="invalidCategory"
          :aria-label="t('finance.fieldCategory')"
          @update:model-value="(v) => emit('change', { category: v })"
        />
      </div>
      <div class="space-y-1">
        <Label :for="`${prefix}-occurred`">{{ t('finance.fieldOccurredAt') }}</Label>
        <Input
          :id="`${prefix}-occurred`"
          :model-value="form.occurredAt"
          type="datetime-local"
          :aria-label="t('finance.fieldOccurredAt')"
          :data-testid="`${prefix}-occurred`"
          @update:model-value="(v) => emit('change', { occurredAt: v })"
        />
      </div>
    </div>

    <div class="space-y-1">
      <Label :for="`${prefix}-note`">{{ t('finance.fieldNote') }}</Label>
      <Textarea
        :id="`${prefix}-note`"
        :model-value="form.note"
        :rows="2"
        :maxlength="500"
        :placeholder="t('finance.notePlaceholder')"
        :invalid="invalidNote"
        :aria-label="t('finance.fieldNote')"
        :data-testid="`${prefix}-note`"
        @update:model-value="(v) => emit('change', { note: v })"
      />
    </div>
  </div>
</template>
