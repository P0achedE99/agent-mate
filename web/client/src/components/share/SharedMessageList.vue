<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import MarkdownContent from '@/components/chat/MarkdownContent.vue'
import CitationList from '@/components/chat/CitationList.vue'
import type { SharedConversation, SharedMessage } from '@/api/share'

/**
 * 分享页的只读消息列表（B11）：复用会话页的渲染组件（Markdown、引用），
 * 但不带任何交互动作（编辑/重发/反馈/分支切换）。思考过程与工具调用记录
 * 不在分享输出里（创建时固化，这两类私有内容已剔除）。附件只显示文件名
 * ——契约的 SharedAttachment 不给访问地址。
 */
defineProps<{ messages: SharedConversation['messages'] }>()

const { t } = useI18n()

function isUser(message: SharedMessage): boolean {
  return message.role === 'user'
}
</script>

<template>
  <div class="flex flex-col gap-4" data-testid="shared-message-list">
    <div
      v-for="message in messages"
      :key="message.id"
      class="flex w-full flex-col gap-1"
      :class="isUser(message) ? 'items-end' : 'items-start'"
      :data-testid="`shared-message-${message.role}`"
    >
      <!-- 用户消息：纯文本气泡 -->
      <div
        v-if="isUser(message)"
        class="max-w-[85%] rounded-card rounded-br-sm bg-primary-soft px-4 py-2.5 text-14 leading-5 text-fg md:max-w-[70%]"
        style="white-space: pre-wrap"
      >
        {{ message.content }}
      </div>

      <!-- 助手消息：正文 → 引用 -->
      <div v-else class="flex w-full max-w-full flex-col gap-2 md:max-w-[85%]">
        <div class="rounded-card bg-panel px-4 py-3 text-14 leading-5 shadow-e1">
          <MarkdownContent :text="message.content" />
        </div>
        <!-- 匿名访客没有知识库权限：引用卡片不提供「查看上下文」，只看片段 -->
        <CitationList
          v-if="message.citations.length > 0"
          :citations="message.citations"
          :allow-context="false"
        />
      </div>

      <!-- 附件只显示文件名（不给访问地址）；同名附件用序号兜底，避免重复 key -->
      <ul v-if="message.attachments.length > 0" class="flex flex-wrap gap-1.5">
        <li
          v-for="(attachment, index) in message.attachments"
          :key="`${message.id}-${index}`"
          class="inline-flex max-w-52 items-center gap-1.5 rounded-control border border-line bg-panel-secondary px-2 py-1 text-12 text-fg-secondary"
          :title="attachment.name"
        >
          <Icon name="image" :size="12" class="shrink-0 text-fg-placeholder" />
          <span class="truncate">{{ attachment.name }}</span>
          <span class="sr-only">{{ t('share.attachmentOnlyName') }}</span>
        </li>
      </ul>
    </div>
  </div>
</template>
