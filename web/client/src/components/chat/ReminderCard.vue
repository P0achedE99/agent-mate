<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Button } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { apiCompleteTask, apiSnoozeTask } from '@/api/todos'
import type { ReminderAction, ReminderCardData } from '@/api/conversations'
import {
  minutesUntilTomorrowSameTime,
  reminderCardActions,
} from '@/lib/chat/proactive'
import { formatDateTime } from '@/lib/datetime'
import { apiErrorMessage } from '@/lib/api-error'

/**
 * 到期提醒卡片（T1）：随主动提醒消息出现在气泡下方。标题 + 是否「错过的
 * 提醒」+ 原定时间，三个动作走待办接口——完成（complete）、推迟 1 小时
 * （snooze minutes=60）、推迟到明天（snooze 到明天同一时刻的分钟数）。
 * 成功后整卡按钮置灰并给轻提示；失败把后端的中文原因弹出来，按钮保留可重试。
 */
const props = defineProps<{ card: ReminderCardData }>()

const { t } = useI18n()

const actions = computed(() => reminderCardActions(props.card))
const dueLabel = computed(() => formatDateTime(props.card.dueAt))

/** 已成功处理过任一动作：按钮全部置灰（幂等接口，重复点击无意义） */
const acted = ref(false)
/** 在途动作；null 表示空闲（同一时刻只允许一个动作在途） */
const busy = ref<ReminderAction | null>(null)

async function run(action: ReminderAction) {
  if (acted.value || busy.value !== null) return
  busy.value = action
  try {
    if (action === 'complete') {
      await apiCompleteTask(props.card.taskId)
      toast.success(t('chat.reminderCompletedToast'))
    } else {
      const minutes =
        action === 'snooze_1h'
          ? 60
          : minutesUntilTomorrowSameTime({ now: new Date(), base: props.card.dueAt })
      await apiSnoozeTask(props.card.taskId, minutes)
      toast.success(t('chat.reminderSnoozedToast'))
    }
    acted.value = true
  } catch (error) {
    // 后端的中文原因（422 没有提醒时间 / 409 状态不允许等）就地可读，可重试
    toast.error(apiErrorMessage(error, t('common.error')))
  } finally {
    busy.value = null
  }
}

function actionLabel(action: ReminderAction): string {
  switch (action) {
    case 'complete':
      return t('chat.reminderActionComplete')
    case 'snooze_1h':
      return t('chat.reminderSnooze1h')
    case 'snooze_tomorrow':
      return t('chat.reminderSnoozeTomorrow')
  }
}
</script>

<template>
  <div
    class="w-full max-w-md rounded-card border border-primary/30 bg-primary-soft/60 px-3.5 py-3"
    data-testid="reminder-card"
  >
    <div class="flex items-center gap-2">
      <Icon name="alertCircle" :size="15" class="shrink-0 text-primary" />
      <span class="min-w-0 flex-1 truncate text-14 font-medium text-fg" data-testid="reminder-card-title">
        {{ card.title }}
      </span>
      <span
        v-if="card.missed"
        class="shrink-0 rounded-full border border-danger/40 bg-danger/10 px-2 py-0.5 text-11 text-danger"
        data-testid="reminder-card-missed"
      >
        {{ t('chat.reminderMissed') }}
      </span>
    </div>
    <p v-if="dueLabel" class="mt-1 pl-6 text-12 text-fg-secondary" data-testid="reminder-card-due">
      {{ t('chat.reminderDue', { time: dueLabel }) }}
    </p>
    <div v-if="actions.length > 0" class="mt-2.5 flex flex-wrap gap-2 pl-6">
      <Button
        v-for="action in actions"
        :key="action"
        size="sm"
        :variant="action === 'complete' ? 'primary' : 'secondary'"
        :disabled="acted || busy !== null"
        :data-testid="`reminder-action-${action}`"
        @click="run(action)"
      >
        {{ actionLabel(action) }}
      </Button>
    </div>
  </div>
</template>
