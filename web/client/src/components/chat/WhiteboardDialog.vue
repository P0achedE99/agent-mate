<script setup lang="ts">
/**
 * 手绘白板弹层（S20）：画草图 → 导出 PNG → 走图片附件路径进入待发送列表。
 *
 * - 画布是透明的「笔画层」（橡皮用 destination-out 打洞透出底色），底色取
 *   当前主题的面板色（弹层打开时读设计令牌），深浅主题都可用；
 * - 笔画按归一化坐标保存（lib/chat/whiteboard），撤销 / 重做 / 清空都是数据
 *   操作；窗口尺寸变化时重算画布分辨率并按比例重绘；
 * - 鼠标与触屏统一走 Pointer Events（压感笔的 pressure 映射到段宽）；
 * - Ctrl/Cmd+Z 撤销、Ctrl/Cmd+Shift+Z 重做只挂在弹层内容根上——焦点不在
 *   弹层内事件就不会冒到这里，不影响全局 Esc 停止生成的口径（弹层打开时
 *   全局快捷键本就让位，见 lib/shortcuts 的 hasOpenOverlay）；
 * - Esc / 点遮罩 / 取消在有笔迹时先弹确认弹层（仓库统一的 Dialog 写法，不用
 *   浏览器原生 confirm——它会卡住整页且不跟随主题），确认后才关 / 才清空；
 * - 「加入对话」导出 PNG（按 dpr、长边 ≤1568、不透明底色），随后由父组件
 *   调 addImageFile（数量上限、压缩、上传与 ChatInput 的选图同一条路径）。
 */
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  DialogContent,
  DialogDescription,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'
import { Button, Dialog, Slider } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import {
  canRedo,
  canUndo,
  clampWidth,
  clearWhiteboard,
  createWhiteboardDoc,
  drawStrokes,
  exportWhiteboardFile,
  normalizePoint,
  pushStroke,
  redoStroke,
  undoStroke,
  whiteboardIsEmpty,
  whiteboardPalette,
  WHITEBOARD_DEFAULT_WIDTH,
  WHITEBOARD_MAX_WIDTH,
  WHITEBOARD_MIN_WIDTH,
  type WhiteboardPoint,
  type WhiteboardStroke,
} from '@/lib/chat/whiteboard'

const props = defineProps<{
  /** 弹层开关（v-model:open） */
  open: boolean
}>()

const emit = defineEmits<{
  'update:open': [open: boolean]
  /** 「加入对话」：导出的 PNG File；上传与待发送列表由父组件处理 */
  submit: [file: File]
}>()

const { t } = useI18n()

const doc = ref(createWhiteboardDoc())
const color = ref('#1a1d23')
/** 主题前景色（默认笔色与色板首位，弹层打开时按当前主题刷新） */
const foreground = ref('#1a1d23')
/** 画布底色（主题面板色），导出时作不透明背景 */
const background = ref('#ffffff')
const strokeWidth = ref(WHITEBOARD_DEFAULT_WIDTH)
const eraser = ref(false)
const exporting = ref(false)
/** 待确认的动作（仓库统一确认弹层，替代原生 confirm）：discard 丢弃并关 / clear 清空 */
const pendingAction = ref<'discard' | 'clear' | null>(null)

const canvas = ref<HTMLCanvasElement | null>(null)
/** 画布 CSS 尺寸：笔画粗细与导出分辨率的缩放基准 */
const boardWidth = ref(0)
const boardHeight = ref(0)

const palette = computed(() => whiteboardPalette(foreground.value))
const hasStrokes = computed(() => !whiteboardIsEmpty(doc.value.strokes))
const undoable = computed(() => canUndo(doc.value))
const redoable = computed(() => canRedo(doc.value))

// 绘制中的指针状态：immediate 的 open watch 会触到，声明必须在前
let drawingId: number | null | undefined = null
let currentStroke: WhiteboardStroke | null = null

// ---- 生命周期：打开时适配主题与画布尺寸，关闭时清空画布 ----

watch(
  () => props.open,
  (open) => {
    if (!open) {
      // 取消或加入对话后都清空：下次打开是干净画布
      doc.value = createWhiteboardDoc()
      drawingId = null
      currentStroke = null
      pendingAction.value = null
      window.removeEventListener('resize', resizeCanvas)
      return
    }
    const style = getComputedStyle(document.body)
    // jsdom / 读不到令牌时保留当前值（亮色默认）
    foreground.value = style.getPropertyValue('--am-text').trim() || foreground.value
    background.value = style.getPropertyValue('--am-panel').trim() || background.value
    color.value = foreground.value
    eraser.value = false
    // 画布要等弹层渲染完才有尺寸
    void nextTick(resizeCanvas)
    window.addEventListener('resize', resizeCanvas)
  },
  { immediate: true },
)

onBeforeUnmount(() => window.removeEventListener('resize', resizeCanvas))

/** 窗口尺寸变化：重设画布分辨率并按归一化坐标全量重绘 */
function resizeCanvas() {
  const el = canvas.value
  if (!el) return
  const width = Math.max(1, Math.round(el.clientWidth || 0))
  const height = Math.max(1, Math.round(el.clientHeight || 0))
  const dpr = window.devicePixelRatio || 1
  const pixelWidth = Math.max(1, Math.round(width * dpr))
  const pixelHeight = Math.max(1, Math.round(height * dpr))
  if (el.width !== pixelWidth || el.height !== pixelHeight) {
    el.width = pixelWidth
    el.height = pixelHeight
  }
  boardWidth.value = width
  boardHeight.value = height
  redraw()
}

function redraw() {
  const el = canvas.value
  const ctx = el?.getContext('2d')
  if (!el || !ctx) return
  ctx.clearRect(0, 0, el.width, el.height)
  drawStrokes(ctx, doc.value.strokes, el.width, el.height, boardWidth.value)
}

// 笔画数量（含重做栈）变化即全量重绘：绘制中的增量段落另行实时画
watch(
  () => [doc.value.strokes.length, doc.value.redoStack.length],
  () => redraw(),
)

// ---- 绘制：Pointer Events 统一鼠标 / 触屏 / 压感笔 ----

function pointerPoint(event: PointerEvent): WhiteboardPoint {
  const el = canvas.value
  if (!el) return { x: 0, y: 0, pressure: 1 }
  const rect = el.getBoundingClientRect()
  return normalizePoint(
    event.clientX - rect.left,
    event.clientY - rect.top,
    rect.width,
    rect.height,
    event.pressure,
  )
}

function activeStroke(): WhiteboardStroke {
  return {
    // 橡皮只看 eraser 标记，颜色不参与（destination-out）
    color: color.value,
    width: strokeWidth.value,
    eraser: eraser.value,
    points: [],
  }
}

/** 实时画最新一段（绘制中不做全量重绘，落笔完成才进数据层） */
function drawIncremental(stroke: WhiteboardStroke, from: WhiteboardPoint | null) {
  const el = canvas.value
  const ctx = el?.getContext('2d')
  if (!el || !ctx || boardWidth.value <= 0) return
  const points = from ? [from, stroke.points[stroke.points.length - 1]!] : [stroke.points[0]!]
  drawStrokes(ctx, [{ ...stroke, points }], el.width, el.height, boardWidth.value)
}

function onPointerDown(event: PointerEvent) {
  // 只响应主键（右键 / 中键不画）；合成事件缺 button 按主键处理
  if (event.button !== 0 && event.button !== undefined) return
  const el = canvas.value
  if (!el || drawingId !== null) return
  event.preventDefault()
  // 触屏拖动时把后续指针事件锁到画布上（手指划出画布不断线）
  try {
    el.setPointerCapture?.(event.pointerId)
  } catch {
    // 捕获失败不影响绘制
  }
  // 焦点落进画布：Ctrl/Cmd+Z 的 keydown 才会从弹层内冒泡（只在弹层内生效）
  el.focus()
  drawingId = event.pointerId
  currentStroke = activeStroke()
  currentStroke.points.push(pointerPoint(event))
  // 单击也要留下一个点
  drawIncremental(currentStroke, null)
}

function onPointerMove(event: PointerEvent) {
  if (drawingId !== event.pointerId || !currentStroke) return
  const last = currentStroke.points[currentStroke.points.length - 1]!
  const point = pointerPoint(event)
  // 触屏按下后的微颤会刷出一堆重复点，坐标没动就不追加
  if (point.x === last.x && point.y === last.y) return
  currentStroke.points.push(point)
  drawIncremental(currentStroke, last)
}

function finishStroke() {
  if (currentStroke && currentStroke.points.length > 0) {
    doc.value = pushStroke(doc.value, currentStroke)
  }
  currentStroke = null
  drawingId = null
}

function onPointerUp(event: PointerEvent) {
  if (drawingId !== event.pointerId) return
  try {
    canvas.value?.releasePointerCapture?.(event.pointerId)
  } catch {
    // 没捕获成功时忽略
  }
  finishStroke()
}

/** 系统接管手势（滚动等）：半截笔画也入库，可撤销，不静默丢弃 */
function onPointerCancel() {
  if (drawingId === null) return
  finishStroke()
}

// ---- 工具栏动作 ----

function pickColor(value: string) {
  color.value = value
  eraser.value = false
}

function toggleEraser() {
  eraser.value = !eraser.value
}

function onWidthChange(value: number) {
  strokeWidth.value = clampWidth(value)
}

function doUndo() {
  if (undoable.value) doc.value = undoStroke(doc.value)
}

function doRedo() {
  if (redoable.value) doc.value = redoStroke(doc.value)
}

function onClear() {
  if (!hasStrokes.value) return
  pendingAction.value = 'clear'
}

// ---- 关闭与提交 ----

/** Esc / 点遮罩 / 取消：有未加入的笔迹时先确认丢弃 */
function requestClose() {
  if (hasStrokes.value) {
    pendingAction.value = 'discard'
    return
  }
  emit('update:open', false)
}

/** 确认弹层的「丢弃 / 清空」：执行对应动作后收起确认层 */
function confirmPending() {
  const action = pendingAction.value
  pendingAction.value = null
  if (action === 'discard') emit('update:open', false)
  else if (action === 'clear') doc.value = clearWhiteboard()
}

function onDismissAttempt(event: Event) {
  // 拦下 reka-ui 的自动关闭，改走带确认的 requestClose
  event.preventDefault()
  requestClose()
}

async function onSubmit() {
  if (!hasStrokes.value || exporting.value) return
  exporting.value = true
  try {
    const file = await exportWhiteboardFile({
      strokes: doc.value.strokes,
      cssWidth: boardWidth.value,
      cssHeight: boardHeight.value,
      background: background.value,
      now: new Date(),
      fileNamePrefix: t('chat.whiteboard.filePrefix'),
    })
    emit('submit', file)
    emit('update:open', false)
  } catch {
    toast.error(t('chat.whiteboard.exportFailed'))
  } finally {
    exporting.value = false
  }
}

/** 撤销 / 重做快捷键：监听挂在弹层内容根上，焦点在弹层内才会收到 */
function onKeydown(event: KeyboardEvent) {
  if (!(event.ctrlKey || event.metaKey)) return
  if (event.key.toLowerCase() !== 'z') return
  event.preventDefault()
  if (event.shiftKey) doRedo()
  else doUndo()
}
</script>

<template>
  <DialogRoot :open="open">
    <DialogPortal>
      <DialogOverlay class="fixed inset-0 z-50 bg-black/40" />
      <DialogContent
        class="fixed left-1/2 top-1/2 z-50 flex w-[calc(100vw-32px)] max-w-2xl -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-card border border-line bg-panel shadow-e3 focus:outline-none"
        data-testid="whiteboard-dialog"
        @escape-key-down="onDismissAttempt"
        @interact-outside="onDismissAttempt"
        @keydown="onKeydown"
      >
        <div class="flex items-start justify-between gap-3 px-5 pt-5">
          <div class="min-w-0">
            <DialogTitle class="text-17 font-semibold text-fg">
              {{ t('chat.whiteboard.title') }}
            </DialogTitle>
            <DialogDescription class="mt-1 text-13 text-fg-secondary">
              {{ t('chat.whiteboard.emptyHint') }}
            </DialogDescription>
          </div>
        </div>

        <!-- 工具栏：色板 / 橡皮 / 粗细 / 撤销重做清空 -->
        <div
          class="flex flex-wrap items-center gap-x-1.5 gap-y-2 px-5 pt-4"
          data-testid="whiteboard-toolbar"
        >
          <button
            v-for="(value, index) in palette"
            :key="value"
            type="button"
            class="size-6 rounded-full border border-line outline-none transition-transform duration-150 hover:scale-110 focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              !eraser && color === value
                ? 'ring-2 ring-primary ring-offset-2 ring-offset-panel'
                : ''
            "
            :style="{ backgroundColor: value }"
            :aria-label="`${t('chat.whiteboard.colorLabel')} ${index + 1}`"
            :aria-pressed="!eraser && color === value"
            :data-testid="`whiteboard-color-${index}`"
            @click="pickColor(value)"
          />
          <div class="mx-1 h-6 w-px bg-line" />
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="eraser ? 'bg-primary-soft text-primary' : ''"
            :aria-label="t('chat.whiteboard.eraser')"
            :aria-pressed="eraser"
            :title="t('chat.whiteboard.eraser')"
            data-testid="whiteboard-eraser"
            @click="toggleEraser"
          >
            <Icon name="eraser" :size="16" />
          </button>
          <div class="mx-1 h-6 w-px bg-line" />
          <div class="flex items-center gap-2" data-testid="whiteboard-width">
            <Icon name="brush" :size="15" class="shrink-0 text-fg-placeholder" />
            <Slider
              :model-value="strokeWidth"
              :min="WHITEBOARD_MIN_WIDTH"
              :max="WHITEBOARD_MAX_WIDTH"
              :step="1"
              class="w-24"
              :aria-label="t('chat.whiteboard.widthLabel')"
              @update:model-value="onWidthChange"
            />
            <span class="w-10 shrink-0 text-12 tabular-nums text-fg-secondary">
              {{ strokeWidth }}px
            </span>
          </div>
          <div class="mx-1 h-6 w-px bg-line" />
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-45"
            :aria-label="t('chat.whiteboard.undo')"
            :title="`${t('chat.whiteboard.undo')} (Ctrl/Cmd+Z)`"
            :disabled="!undoable"
            data-testid="whiteboard-undo"
            @click="doUndo"
          >
            <Icon name="undo" :size="16" />
          </button>
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-fg focus-visible:ring-2 focus-visible:ring-primary/40 disabled:pointer-events-none disabled:opacity-45"
            :aria-label="t('chat.whiteboard.redo')"
            :title="`${t('chat.whiteboard.redo')} (Ctrl/Cmd+Shift+Z)`"
            :disabled="!redoable"
            data-testid="whiteboard-redo"
            @click="doRedo"
          >
            <Icon name="redo" :size="16" />
          </button>
          <button
            type="button"
            class="inline-flex size-8 items-center justify-center rounded-control text-fg-secondary outline-none transition-colors duration-150 hover:bg-panel-secondary hover:text-danger focus-visible:ring-2 focus-visible:ring-primary/40"
            :aria-label="t('chat.whiteboard.clear')"
            :title="t('chat.whiteboard.clear')"
            data-testid="whiteboard-clear"
            @click="onClear"
          >
            <Icon name="trash" :size="16" />
          </button>
        </div>

        <!-- 画布：透明的笔画层叠在面板色底上（CSS 底色，橡皮透出的就是它） -->
        <div class="px-5 pt-3">
          <canvas
            ref="canvas"
            tabindex="-1"
            class="block h-64 w-full touch-none rounded-card border border-line bg-panel sm:h-80"
            data-testid="whiteboard-canvas"
            @pointerdown="onPointerDown"
            @pointermove="onPointerMove"
            @pointerup="onPointerUp"
            @pointercancel="onPointerCancel"
          />
        </div>

        <div class="mt-4 flex justify-end gap-2 border-t border-line p-4">
          <Button variant="secondary" data-testid="whiteboard-cancel" @click="requestClose">
            {{ t('common.cancel') }}
          </Button>
          <Button
            :disabled="!hasStrokes"
            :loading="exporting"
            data-testid="whiteboard-submit"
            @click="onSubmit"
          >
            {{ t('chat.whiteboard.submit') }}
          </Button>
        </div>

        <!-- 丢弃 / 清空共用的确认弹层（仓库统一的 Dialog 写法，替代原生 confirm） -->
        <Dialog
          :open="pendingAction !== null"
          :title="
            pendingAction === 'clear'
              ? t('chat.whiteboard.confirmClearTitle')
              : t('chat.whiteboard.confirmDiscardTitle')
          "
          :description="
            pendingAction === 'clear'
              ? t('chat.whiteboard.clearConfirm')
              : t('chat.whiteboard.discardConfirm')
          "
          @update:open="
            (v) => {
              if (!v) pendingAction = null
            }
          "
        >
          <template #footer>
            <Button
              variant="secondary"
              data-testid="whiteboard-confirm-cancel"
              @click="pendingAction = null"
            >
              {{ t('chat.whiteboard.keepAction') }}
            </Button>
            <Button
              variant="danger"
              data-testid="whiteboard-confirm-accept"
              @click="confirmPending"
            >
              {{
                pendingAction === 'clear'
                  ? t('chat.whiteboard.clearAction')
                  : t('chat.whiteboard.discardAction')
              }}
            </Button>
          </template>
        </Dialog>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>
