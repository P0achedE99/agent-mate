<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Icon } from '@/components/icons/Icon'
import type { Attachment } from '@/api/conversations'
import { apiDownloadFileContent } from '@/api/files'
import { downloadBlob } from '@/lib/download'
import { apiErrorMessage } from '@/lib/api-error'
import { ApiError } from '@/api/client'
import { formatDateTime } from '@/lib/datetime'
import {
  datedFallbackFilename,
  daysUntilMediaExpiry,
  isMediaExpired,
  isMediaExpiringSoon,
  parseExpiryAt,
} from '@/lib/media-expiry'
import { useMediaDownload } from '@/lib/media-download'
import { getAttachmentUrl } from '@/lib/chat/attachment-url'
import { isVideoAttachment } from '@/lib/chat/document'

/**
 * 消息附件（B1）：图片缩略图 + 点击看大图；视频附件（生视频产物）缩略图与
 * 图片同款交互——整格一个按钮、居中播放标识，点击复用同一弹层看大画面
 * （96px 的格子里放原生播放条没法点）。缩略图不放控件、不自动播放。
 * 地址用预签名临时链接，临期由 getAttachmentUrl 自动换新；签名失败或
 * 地址未就绪（生成中的视频）时格子显示「视频处理中」占位。
 *
 * 有效期（对话里的图片 / 视频只保留 7 天）：已过期的附件显示占位，不再
 * 请求地址也不提供查看与下载——96px 的格子里放不下完整说明，只留「已过期」
 * 一行可见，完整说明退到 title（悬停）与 sr-only（读屏）；距过期不足
 * 48 小时在缩略图顶边居中显示小徽标，不换行也不限宽（窄格里截断成
 * 「24 小时内…」就必须悬停才能看全，违背提醒的本意），悬停（读屏经打开
 * 按钮的 aria-label）给出完整过期时间；缩略图与弹层都有下载入口——预签名
 * 地址跨源，<a download> 会被浏览器忽略，下载统一经鉴权接口取 Blob 再
 * 保存（在途记账在 lib/media-download，全局单份）。
 */
const props = defineProps<{ attachments: Attachment[] }>()

const { t } = useI18n()

const urls = ref<Record<string, string>>({})
/** 卸载守卫：组件卸载后在途的签名结果不得再写入状态 */
let disposed = false
/** 弹层当前展示的附件 ID；null 为关闭（存 ID 而非地址，便于区分图片/视频） */
const lightboxFileId = ref<string | null>(null)

const lightboxUrl = computed(() =>
  lightboxFileId.value ? (urls.value[lightboxFileId.value] ?? null) : null,
)
const lightboxAttachment = computed(() =>
  lightboxFileId.value
    ? (props.attachments.find((item) => item.fileId === lightboxFileId.value) ?? null)
    : null,
)
const lightboxIsVideo = computed(
  () => lightboxAttachment.value !== null && isVideoAttachment(lightboxAttachment.value),
)

/**
 * 低频心跳：Date.now() 不是响应式依赖，页面开着跨过到期时刻或 48 小时
 * 提醒窗口时，徽标与过期占位要随时间自己翻转（每分钟重算一次足够）。
 */
const now = ref(Date.now())
let expiryTimer: ReturnType<typeof setInterval> | undefined

/**
 * 服务端确认已过期的附件（预签名 / 内容接口返回 410/11309）：快照里
 * expired 还没翻过来（上线前的旧附件、客户端时钟偏慢、页面停留跨过到期
 * 时刻）时以服务端为准本地翻转状态，此后不再发必然失败的签名请求。
 */
const confirmedExpiredIds = ref(new Set<string>())

/** 翻转为过期态：记入集合并清掉预签名地址（页面不刷新时格子即时变化） */
function confirmExpired(fileId: string) {
  const next = new Set(confirmedExpiredIds.value)
  next.add(fileId)
  confirmedExpiredIds.value = next
  if (urls.value[fileId]) {
    const rest = { ...urls.value }
    delete rest[fileId]
    urls.value = rest
  }
  // 该文件正开着预览弹层时一并关掉：内容已不可访问
  if (lightboxFileId.value === fileId) lightboxFileId.value = null
}

/** 错误是否「服务端确认已过期」（410 或业务码 11309） */
function isGoneError(error: unknown): boolean {
  return error instanceof ApiError && (error.code === '11309' || error.status === 410)
}

/** 是否按过期占位渲染：服务端确认（410）优先，快照标记与过期时刻兜底 */
function expiredOf(attachment: Attachment): boolean {
  return confirmedExpiredIds.value.has(attachment.fileId) || isMediaExpired(attachment, now.value)
}

/** 距过期不足 48 小时且未过期的附件 ID 集合：角落显示「N 天后过期」徽标 */
const expiringIds = computed(() => {
  const ids = new Set<string>()
  for (const attachment of props.attachments) {
    if (isMediaExpiringSoon(attachment, now.value)) ids.add(attachment.fileId)
  }
  return ids
})

/** 徽标文案：不足 1 天（不区分日历上的「明天」）为「24 小时内过期」 */
function expiryBadgeText(attachment: Attachment): string {
  const days = daysUntilMediaExpiry(attachment, now.value)
  if (days === null) return ''
  return days >= 1 ? t('chat.media.expiringDays', days) : t('chat.media.expiringWithin24h')
}

/** 徽标悬停提示：完整过期时间 + 一句「请及时下载保存」 */
function expiryTooltip(attachment: Attachment): string {
  return parseExpiryAt(attachment.expiresAt) === null
    ? ''
    : t('chat.media.expiringTooltip', { time: formatDateTime(attachment.expiresAt) })
}

/** 打开弹层按钮的读屏描述：文件名 + 临近过期的完整过期时间（平时只有悬停能看） */
function openLabel(attachment: Attachment): string {
  const base = isVideoAttachment(attachment) ? t('chat.viewVideo') : t('chat.viewImage')
  const tooltip = expiringIds.value.has(attachment.fileId) ? expiryTooltip(attachment) : ''
  return tooltip ? `${base}${attachment.fileName} ${tooltip}` : `${base}${attachment.fileName}`
}

const { downloadingId, run } = useMediaDownload()

/** 下载按钮的读屏名称：带文件名（同屏多个下载入口可区分）；下载中报进行中 */
function downloadLabel(attachment: Attachment): string {
  return downloadingId.value === attachment.fileId
    ? t('chat.media.downloading')
    : `${t('chat.media.download')} ${attachment.fileName}`
}

async function resolveUrls() {
  for (const attachment of props.attachments) {
    // 已过期（快照标记 / 此前已确认 410 / 时刻已过）：不发必然失败的签名请求
    if (expiredOf(attachment)) continue
    if (urls.value[attachment.fileId]) continue
    try {
      const url = await getAttachmentUrl(attachment.fileId)
      // 卸载后到达的签名结果直接丢弃，不往已卸载组件的状态里写值
      if (disposed) return
      urls.value = { ...urls.value, [attachment.fileId]: url }
    } catch (error) {
      // 预签名 410/11309：服务端已清理，翻转为过期占位；其它失败维持
      // 既有占位（图片图标 / 视频「处理中」），可重试语义不变
      if (isGoneError(error)) confirmExpired(attachment.fileId)
    }
  }
}

/**
 * 经鉴权接口取 Blob 并触发保存（预签名地址指向对象存储主机，跨源的
 * <a download> 会被浏览器忽略）。文件名用附件自带的文件名；极端情况下
 * 没有文件名时退回「图片/视频-日期」。失败（含 410 已过期）弹中文提示；
 * 服务端确认过期时同时把格子翻转为过期占位。
 */
async function downloadAttachment(attachment: Attachment) {
  await run(attachment.fileId, async () => {
    try {
      const fallback =
        attachment.fileName ||
        datedFallbackFilename(
          isVideoAttachment(attachment)
            ? t('chat.media.videoFallbackName')
            : t('chat.media.imageFallbackName'),
        )
      const { blob, filename } = await apiDownloadFileContent(attachment.fileId, fallback)
      downloadBlob(blob, filename)
    } catch (error) {
      if (isGoneError(error)) confirmExpired(attachment.fileId)
      toast.error(apiErrorMessage(error, t('chat.media.downloadFailed')))
    }
  })
}

function onKeydown(event: KeyboardEvent) {
  // 仅在预览打开时消费 Esc（与抽屉的处理同款）：拦截事件再关闭。否则回调返回后
  // Vue 先把对话框节点移掉，事件冒泡到 window 时「有无弹层」的检查已是假，
  // 生成中的回答会被全局快捷键顺手停掉
  if (event.key === 'Escape' && lightboxFileId.value) {
    event.preventDefault()
    event.stopPropagation()
    lightboxFileId.value = null
  }
}

onMounted(() => {
  void resolveUrls()
  expiryTimer = setInterval(() => {
    now.value = Date.now()
  }, 60_000)
  document.addEventListener('keydown', onKeydown)
})

// message.updated 会整条替换消息：页面不刷新时追加的附件（如生成完的视频）
// 引用数组是新的，这里补跑一轮签名；resolveUrls 跳过已有 fileId，不会重复请求
watch(
  () => props.attachments,
  () => {
    if (disposed) return
    void resolveUrls()
  },
  { deep: true },
)

onBeforeUnmount(() => {
  disposed = true
  if (expiryTimer !== undefined) clearInterval(expiryTimer)
  document.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <div v-if="attachments.length > 0" class="flex flex-wrap gap-2">
    <template v-for="attachment in attachments" :key="attachment.fileId">
      <!-- 已过期：占位（不再请求地址、不渲染 img/video、不提供查看与下载）。
           保留期说明在 96px 里会折成三四行，格子内只留「已过期」一行，
           完整说明经 title（悬停）与 sr-only（读屏）可达 -->
      <div
        v-if="expiredOf(attachment)"
        class="flex size-24 flex-col items-center justify-center gap-1 overflow-hidden rounded-card border border-line bg-panel-secondary px-2 text-center"
        data-testid="media-expired"
        :title="t('chat.media.expiredNote')"
      >
        <Icon
          :name="isVideoAttachment(attachment) ? 'video' : 'image'"
          :size="18"
          class="shrink-0 text-fg-placeholder"
        />
        <span class="break-words text-xs leading-4 text-fg-secondary">
          {{
            isVideoAttachment(attachment)
              ? t('chat.media.expiredVideo')
              : t('chat.media.expiredImage')
          }}
        </span>
        <span class="sr-only">{{ t('chat.media.expiredNote') }}</span>
      </div>

      <!-- 图片 / 视频共用一格：外层 wrapper 供到期徽标与下载按钮定位于角落 -->
      <div v-else class="group relative size-24">
        <button
          type="button"
          class="size-full overflow-hidden rounded-card border border-line bg-panel-secondary outline-none transition-opacity duration-150 hover:opacity-90 focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="openLabel(attachment)"
          @click="lightboxFileId = attachment.fileId"
        >
          <template v-if="isVideoAttachment(attachment)">
            <video
              v-if="urls[attachment.fileId]"
              :src="urls[attachment.fileId]"
              :title="attachment.fileName"
              preload="metadata"
              class="pointer-events-none size-full object-cover"
            ></video>
            <span
              v-else
              class="flex size-full flex-col items-center justify-center gap-1 text-fg-placeholder"
            >
              <Icon name="video" :size="20" />
              <span class="text-xs">{{ t('chat.videoProcessing') }}</span>
            </span>
            <!-- 播放标识只在地址就绪时出现：「处理中」占位本身已表达不可播放 -->
            <span
              v-if="urls[attachment.fileId]"
              class="absolute inset-0 flex items-center justify-center"
            >
              <span
                class="flex size-8 items-center justify-center rounded-full bg-black/50 text-white"
              >
                <svg
                  viewBox="0 0 24 24"
                  width="16"
                  height="16"
                  fill="currentColor"
                  aria-hidden="true"
                >
                  <path d="M8 5v14l11-7z" />
                </svg>
              </span>
            </span>
          </template>
          <template v-else>
            <img
              v-if="urls[attachment.fileId]"
              :src="urls[attachment.fileId]"
              :alt="attachment.fileName"
              class="size-full object-cover"
              loading="lazy"
            />
            <span v-else class="flex size-full items-center justify-center text-fg-placeholder">
              <Icon name="image" :size="20" />
            </span>
          </template>
        </button>
        <!-- 到期提醒徽标（距过期不足 48 小时）：实底令牌底色，深浅主题都可读。
             不限宽、不换行、顶边居中：「24 小时内过期」按最小字号档 text-12
             也要占到格子九成宽，之前的限宽截断让它必须悬停才能读全；越出
             格子的部分左右对称（英文文案更长时同理），不会被任何祖先裁剪 -->
        <span
          v-if="expiringIds.has(attachment.fileId)"
          class="absolute left-1/2 top-1 z-10 -translate-x-1/2 whitespace-nowrap rounded-full border border-line bg-panel px-1.5 text-12 text-fg-secondary shadow-e1"
          data-testid="media-expiry-badge"
          :title="expiryTooltip(attachment)"
        >
          {{ expiryBadgeText(attachment) }}
        </span>
        <!-- 下载：地址就绪才提供；悬停 / 聚焦显形，下载中转圈，有在途下载时置灰 -->
        <button
          v-if="urls[attachment.fileId]"
          type="button"
          class="absolute bottom-1 right-1 z-10 inline-flex size-6 items-center justify-center rounded-full bg-black/50 text-white opacity-0 outline-none transition-opacity duration-150 hover:bg-black/70 focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-white/60 group-hover:opacity-100 group-focus-within:opacity-100 disabled:pointer-events-none disabled:opacity-40"
          :disabled="downloadingId !== null && downloadingId !== attachment.fileId"
          :aria-label="downloadLabel(attachment)"
          :title="downloadLabel(attachment)"
          data-testid="media-download"
          :aria-busy="downloadingId === attachment.fileId"
          @click="downloadAttachment(attachment)"
        >
          <Icon
            v-if="downloadingId === attachment.fileId"
            name="refresh"
            :size="12"
            class="animate-spin"
          />
          <Icon v-else name="download" :size="12" />
        </button>
      </div>
    </template>

    <!-- 大图 / 视频查看 -->
    <Teleport to="body">
      <div
        v-if="lightboxUrl"
        class="fixed inset-0 z-[70] flex items-center justify-center bg-black/70 p-8"
        role="dialog"
        aria-modal="true"
        @click="lightboxFileId = null"
      >
        <video
          v-if="lightboxIsVideo"
          :src="lightboxUrl"
          :aria-label="t('chat.viewVideo')"
          controls
          preload="metadata"
          class="max-h-full max-w-full rounded-card object-contain shadow-e3"
          @click.stop
        ></video>
        <img
          v-else
          :src="lightboxUrl"
          :alt="t('chat.viewImage')"
          class="max-h-full max-w-full rounded-card object-contain shadow-e3"
          @click.stop
        />
        <!-- 弹层里的下载入口：与缩略图同一个下载动作（鉴权接口取 Blob） -->
        <button
          v-if="lightboxAttachment"
          type="button"
          class="absolute right-16 top-4 inline-flex size-10 items-center justify-center rounded-control bg-black/50 text-white outline-none transition-colors duration-150 hover:bg-black/70 focus-visible:ring-2 focus-visible:ring-white/60 disabled:pointer-events-none disabled:opacity-40"
          :disabled="downloadingId !== null && downloadingId !== lightboxAttachment.fileId"
          :aria-label="downloadLabel(lightboxAttachment)"
          :title="downloadLabel(lightboxAttachment)"
          data-testid="lightbox-download"
          :aria-busy="downloadingId === lightboxAttachment.fileId"
          @click.stop="downloadAttachment(lightboxAttachment)"
        >
          <Icon
            v-if="downloadingId === lightboxAttachment.fileId"
            name="refresh"
            :size="18"
            class="animate-spin"
          />
          <Icon v-else name="download" :size="18" />
        </button>
        <button
          type="button"
          class="absolute right-4 top-4 inline-flex size-10 items-center justify-center rounded-control bg-black/50 text-white outline-none transition-colors duration-150 hover:bg-black/70 focus-visible:ring-2 focus-visible:ring-white/60"
          :aria-label="t('common.cancel')"
          @click="lightboxFileId = null"
        >
          <Icon name="x" :size="20" />
        </button>
      </div>
    </Teleport>
  </div>
</template>
