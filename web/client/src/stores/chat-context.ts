/**
 * 右侧上下文面板的数据桥（W1 / E4）。
 *
 * 面板挂载在布局壳里，而数据（当前会话、智能体、引用来源）在对话视图里；
 * 用这个轻量 store 解耦：对话视图写入，面板只读。
 */
import { defineStore } from 'pinia'
import type { Citation, Conversation } from '@/api/conversations'

export const useChatContextStore = defineStore('chat-context', {
  state: () => ({
    conversation: null as Conversation | null,
    /** 当前展示路径上所有助手消息的引用汇总 */
    citations: [] as Citation[],
    /** 当前路径的消息数 */
    messageCount: 0,
    /** 本会话是否正在生成（面板据此禁用切换智能体） */
    generating: false,
  }),

  actions: {
    setConversation(conversation: Conversation | null) {
      this.conversation = conversation
    },
    setCitations(citations: Citation[]) {
      this.citations = citations
    },
    setMeta(messageCount: number, generating: boolean) {
      this.messageCount = messageCount
      this.generating = generating
    },
    clear() {
      this.conversation = null
      this.citations = []
      this.messageCount = 0
      this.generating = false
    },
  },
})
