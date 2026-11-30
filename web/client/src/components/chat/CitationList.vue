<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons/Icon'
import { isSafeHttpUrl } from '@/lib/url'
import CitationChunkDialog from './CitationChunkDialog.vue'
import type { Citation } from '@/api/conversations'

/**
 * 引用来源卡片（F2/F3）：联网引用保持原样（标题、域名、摘录，有链接的
 * 点开新标签）；知识库引用展示文档标题、页码与片段首行，点卡片打开原文
 * 弹层。附件引用（fileId 非空）同样点卡片看片段：标题是文件名，弹层里没有
 * 「查看上下文」（没有知识库归属，弹层按此自动隐藏入口）。
 * 序号一律是列表下标 + 1，与正文 [n] 标注一致。
 * 联网来源归到「参考网页」一组：默认只显示第一条（序号仍是全局编号），
 * 其余收进「展开其余 N 个来源」，点击再展开——多条搜索结果不再堆一屏；
 * 知识库与附件引用的显示不受影响。展开状态只在组件内记（切会话回到默认收起）。
 * allowContext=false（公开分享页）时知识库卡片不提供「查看上下文」。
 */
const props = withDefaults(defineProps<{ citations: Citation[]; allowContext?: boolean }>(), {
  allowContext: true,
})

const { t } = useI18n()

/** 当前打开原文弹层的引用；null 表示没有弹层 */
const dialogCitation = ref<Citation | null>(null)

/** 参考网页组是否展开：组件内 ref，切会话重建组件即回到默认收起 */
const webExpanded = ref(false)

const domainOf = (url: string | null): string => {
  if (!url) return ''
  try {
    return new URL(url).hostname.replace(/^www\./, '')
  } catch {
    return ''
  }
}

/** 片段首行：知识库片段可能多行，卡片里只露第一行 */
const firstLineOf = (snippet: string | null): string => snippet?.split('\n')[0]?.trim() ?? ''

const items = computed(() =>
  props.citations.map((c, index) => {
    // 有知识库归属（且能定位到分块）的引用走知识库卡片；附件引用（fileId
    // 非空）走文件卡片，同样点开原文弹层；其余按联网引用渲染
    const knowledge = c.knowledgeBaseId !== null && c.chunkId !== null
    const file = c.fileId !== null
    return {
      citation: c,
      knowledge,
      file,
      // 联网来源 = 既非知识库也非附件引用的条目（与渲染分支同口径）
      web: !knowledge && !file,
      url: c.url && isSafeHttpUrl(c.url) ? c.url : null,
      ordinal: index + 1,
      domain: domainOf(c.url),
      firstLine: firstLineOf(c.snippet),
    }
  }),
)

/** 第一条联网来源在列表中的下标；没有联网来源为 -1 */
const firstWebIndex = computed(() => items.value.findIndex((item) => item.web))

/** 收进展开按钮里的联网来源数（第一条之外的全部） */
const hiddenWebCount = computed(() =>
  Math.max(items.value.filter((item) => item.web).length - 1, 0),
)

/** 是否列表里第一条联网来源（分组标题与展开按钮都挂在它身上） */
const isFirstWeb = (item: (typeof items.value)[number]): boolean =>
  item.web && item.ordinal - 1 === firstWebIndex.value

/** 默认只显示第一条联网来源，其余等展开；知识库 / 附件引用始终显示 */
const isVisible = (item: (typeof items.value)[number]): boolean =>
  !item.web || item.ordinal - 1 === firstWebIndex.value || webExpanded.value

function openDialog(citation: Citation) {
  dialogCitation.value = citation
}

function closeDialog() {
  dialogCitation.value = null
}

function onKeydown(event: KeyboardEvent) {
  // 仅在弹层打开时消费 Esc（与图片预览同款）：拦截事件再关闭。否则回调返回后
  // Vue 先把对话框节点移掉，事件冒泡到 window 时「有无弹层」的检查已是假，
  // 生成中的回答会被全局快捷键顺手停掉
  if (event.key === 'Escape' && dialogCitation.value) {
    event.preventDefault()
    event.stopPropagation()
    closeDialog()
  }
}

onMounted(() => document.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => document.removeEventListener('keydown', onKeydown))
</script>

<template>
  <div v-if="items.length > 0" class="flex flex-col gap-1" data-testid="citation-list">
    <p class="text-12 font-medium text-fg-placeholder">{{ $t('chat.citationsTitle') }}</p>
    <template v-for="item in items" :key="`${item.ordinal}-${item.citation.title}`">
      <template v-if="isVisible(item)">
        <!-- 参考网页分组标题：挂在第一条联网来源上 -->
        <p
          v-if="isFirstWeb(item)"
          class="text-12 font-medium text-fg-placeholder"
          data-testid="citation-web-title"
        >
          {{ $t('chat.webCitationsTitle') }}
        </p>
        <!-- 知识库 / 附件引用：点卡片看原文（附件引用的弹层没有「查看上下文」） -->
        <button
          v-if="item.knowledge || item.file"
          type="button"
          class="rounded-card border border-line bg-panel px-3 py-2 text-left text-13 outline-none transition-colors duration-150 hover:border-primary/40 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40"
          data-testid="citation-card"
          @click="openDialog(item.citation)"
        >
          <div class="flex items-center gap-1.5">
            <span
              class="inline-flex size-4 shrink-0 items-center justify-center rounded-full bg-primary-soft text-11 font-medium text-primary"
            >
              {{ item.ordinal }}
            </span>
            <span class="truncate font-medium text-fg">{{ item.citation.title }}</span>
            <span
              v-if="item.citation.pageNumber !== null"
              class="shrink-0 text-11 text-fg-placeholder"
              data-testid="citation-page"
            >
              {{ t('chat.citationPage', { page: item.citation.pageNumber }) }}
            </span>
            <Icon name="eye" :size="12" class="shrink-0 text-fg-placeholder" />
          </div>
          <p v-if="item.firstLine" class="mt-1 truncate text-12 leading-4 text-fg-secondary">
            {{ item.firstLine }}
          </p>
        </button>

        <!-- 联网引用：保持原样 -->
        <component
          :is="item.url ? 'a' : 'div'"
          v-else
          :href="item.url ?? undefined"
          :target="item.url ? '_blank' : undefined"
          :rel="item.url ? 'noopener noreferrer' : undefined"
          class="rounded-card border border-line bg-panel px-3 py-2 text-13 transition-colors duration-150"
          :class="
            item.url
              ? 'outline-none hover:border-primary/40 hover:bg-panel-secondary focus-visible:ring-2 focus-visible:ring-primary/40'
              : ''
          "
          data-testid="citation-card"
        >
          <div class="flex items-center gap-1.5">
            <span
              class="inline-flex size-4 shrink-0 items-center justify-center rounded-full bg-primary-soft text-11 font-medium text-primary"
            >
              {{ item.ordinal }}
            </span>
            <span class="truncate font-medium text-fg">{{ item.citation.title }}</span>
            <Icon v-if="item.url" name="eye" :size="12" class="shrink-0 text-fg-placeholder" />
          </div>
          <p
            v-if="item.citation.snippet"
            class="mt-1 line-clamp-2 text-12 leading-4 text-fg-secondary"
          >
            {{ item.citation.snippet }}
          </p>
          <p v-if="item.domain" class="mt-0.5 text-11 text-fg-placeholder">{{ item.domain }}</p>
        </component>

        <!-- 参考网页展开 / 收起：同样挂在第一条联网来源上（其余条目默认不渲染） -->
        <button
          v-if="isFirstWeb(item) && hiddenWebCount > 0"
          type="button"
          class="self-start rounded-control px-1 py-0.5 text-12 text-fg-secondary outline-none transition-colors duration-150 hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
          data-testid="citation-web-toggle"
          :aria-expanded="webExpanded"
          @click="webExpanded = !webExpanded"
        >
          {{
            webExpanded
              ? $t('chat.citationsCollapse')
              : $t('chat.citationsExpandMore', { count: hiddenWebCount })
          }}
        </button>
      </template>
    </template>

    <CitationChunkDialog
      :citation="dialogCitation"
      :allow-context="allowContext"
      @close="closeDialog"
    />
  </div>
</template>
