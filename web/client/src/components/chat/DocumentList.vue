<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import type { Attachment } from '@/api/conversations'
import { formatBytes } from '@/lib/chat/document'
import {
  daysUntilMediaExpiry,
  isMediaExpired,
  isMediaExpiringSoon,
} from '@/lib/media-expiry'

/**
 * 消息里的文档附件卡片：图标、文件名、大小与读取状态三态
 * （读取中 → 已读取 · N 页 → 无法读取）。状态来自消息快照的 text_status，
 * 流式期间由 attachment.status 事件写回（ConversationView 按
 * message_id + file_id 更新），收尾以落库消息为准。
 *
 * 文档附件与图片 / 视频同进 7 天保留期体系：已过期显示「已过期」只读呈现
 * （不提供任何打开 / 下载入口，title 里带原因说明）；距过期不足 48 小时在
 * 状态行后附「N 天后过期」提醒。
 */
defineProps<{ attachments: Attachment[] }>()

const { t } = useI18n()

/** 状态文案：textStatus 为 null 表示快照里还没有提取结果（读取中）；已过期优先 */
function statusText(attachment: Attachment): string {
  if (isMediaExpired(attachment)) return t('chat.media.expiredBadge')
  if (attachment.textStatus === 'failed') return t('chat.docReadFailed')
  if (attachment.textStatus === 'ready') {
    return attachment.pageCount !== null
      ? t('chat.docReady', { pages: attachment.pageCount })
      : t('chat.docReadyPlain')
  }
  return t('chat.docReading')
}

/** 行是否已过期：过期行只读展示（title 里带原因说明） */
function expiredOf(attachment: Attachment): boolean {
  return isMediaExpired(attachment)
}

/** 距过期不足 48 小时的提醒文案（与图片 / 视频徽标同一口径） */
function expiryHint(attachment: Attachment): string {
  if (!isMediaExpiringSoon(attachment)) return ''
  const days = daysUntilMediaExpiry(attachment)
  return days !== null && days >= 1
    ? t('chat.media.expiringDays', days)
    : t('chat.media.expiringWithin24h')
}
</script>

<template>
  <div v-if="attachments.length > 0" class="flex flex-wrap gap-2">
    <div
      v-for="attachment in attachments"
      :key="attachment.fileId"
      class="inline-flex max-w-64 items-center gap-2 rounded-card border border-line bg-panel px-3 py-2"
      :class="expiredOf(attachment) && 'opacity-80'"
      data-testid="document-card"
      :data-status="expiredOf(attachment) ? 'expired' : (attachment.textStatus ?? 'pending')"
      :title="expiredOf(attachment) ? t('chat.media.expiredNote') : undefined"
    >
      <Icon name="list" :size="16" class="shrink-0 text-fg-placeholder" />
      <span class="flex min-w-0 flex-col">
        <span class="truncate text-13 leading-4 text-fg" :title="attachment.fileName">
          {{ attachment.fileName }}
        </span>
        <span
          class="truncate text-11 leading-4"
          :class="attachment.textStatus === 'failed' ? 'text-danger' : 'text-fg-placeholder'"
          data-testid="document-card-status"
        >
          {{
            [
              formatBytes(attachment.sizeBytes),
              statusText(attachment),
              expiryHint(attachment),
            ]
              .filter(Boolean)
              .join(' · ')
          }}
        </span>
      </span>
    </div>
  </div>
</template>
