/**
 * 手绘白板（S20）的纯逻辑：笔画数据模型、撤销 / 重做栈、导出规格。
 *
 * 笔迹按「笔画」保存（归一化点序列 + 颜色 + 粗细 + 是否橡皮），撤销 / 重做
 * 是数据层面的（挪数组），窗口尺寸变化或导出放大缩小时按归一化坐标重绘即可，
 * 不依赖像素快照。画布本体是透明的笔画层（橡皮用 destination-out 打洞，
 * 底色由组件的 CSS / 导出时的填充提供），渲染与导出共用 drawStrokes。
 */

export interface WhiteboardPoint {
  /** 归一化坐标（0..1，相对画布宽 / 高），尺寸变化时按比例重绘 */
  x: number
  y: number
  /** 压感 0..1；鼠标恒为 1，压感笔按事件给出的 pressure */
  pressure: number
}

export interface WhiteboardStroke {
  color: string
  /** 基准粗细（CSS 像素）；绘制 / 导出时再按目标分辨率缩放 */
  width: number
  /** 橡皮擦笔画：destination-out，擦除下层已画内容 */
  eraser: boolean
  points: WhiteboardPoint[]
}

/** 撤销 / 重做文档：strokes 是画布内容，redoStack 是被撤销的笔画（后进先出） */
export interface WhiteboardDoc {
  strokes: WhiteboardStroke[]
  redoStack: WhiteboardStroke[]
}

export const WHITEBOARD_MIN_WIDTH = 1
export const WHITEBOARD_MAX_WIDTH = 24
export const WHITEBOARD_DEFAULT_WIDTH = 4

/** 导出长边上限：与视觉输入契约一致（长边 1568px） */
export const WHITEBOARD_EXPORT_MAX_EDGE = 1568

/** 画笔预设色板：前景色 + 红 / 蓝 / 绿 / 黄 / 紫 / 白（深色主题下白色可用） */
export function whiteboardPalette(foreground: string): string[] {
  return [foreground, '#e5484d', '#3b82f6', '#22c55e', '#eab308', '#a855f7', '#ffffff']
}

function clamp01(value: number): number {
  if (!Number.isFinite(value)) return 0
  return Math.min(1, Math.max(0, value))
}

/** 事件坐标 → 归一化画布点；画布还没有量出尺寸（如测试环境）时落到原点 */
export function normalizePoint(
  offsetX: number,
  offsetY: number,
  width: number,
  height: number,
  pressure?: number,
): WhiteboardPoint {
  // 压感笔的抬笔 / 悬停可能给出 0：没有有效压感就按满压处理
  const p =
    typeof pressure === 'number' && Number.isFinite(pressure) && pressure > 0
      ? Math.min(1, pressure)
      : 1
  if (!(width > 0) || !(height > 0)) return { x: 0, y: 0, pressure: p }
  return { x: clamp01(offsetX / width), y: clamp01(offsetY / height), pressure: p }
}

/** 粗细收口：非法值回落默认，越界截到上下限 */
export function clampWidth(value: number): number {
  if (!Number.isFinite(value)) return WHITEBOARD_DEFAULT_WIDTH
  return Math.min(WHITEBOARD_MAX_WIDTH, Math.max(WHITEBOARD_MIN_WIDTH, Math.round(value)))
}

export function createWhiteboardDoc(): WhiteboardDoc {
  return { strokes: [], redoStack: [] }
}

/** 画布是否空白（决定「加入对话」是否可点）；新笔画必然带至少一个点 */
export function whiteboardIsEmpty(strokes: WhiteboardStroke[]): boolean {
  return strokes.length === 0
}

export function canUndo(doc: WhiteboardDoc): boolean {
  return doc.strokes.length > 0
}

export function canRedo(doc: WhiteboardDoc): boolean {
  return doc.redoStack.length > 0
}

/** 新笔画入栈并作废整条重做栈（新动作分支后，旧分支不可再重做） */
export function pushStroke(doc: WhiteboardDoc, stroke: WhiteboardStroke): WhiteboardDoc {
  return { strokes: [...doc.strokes, stroke], redoStack: [] }
}

export function undoStroke(doc: WhiteboardDoc): WhiteboardDoc {
  if (doc.strokes.length === 0) return doc
  const last = doc.strokes[doc.strokes.length - 1]!
  return { strokes: doc.strokes.slice(0, -1), redoStack: [...doc.redoStack, last] }
}

export function redoStroke(doc: WhiteboardDoc): WhiteboardDoc {
  if (doc.redoStack.length === 0) return doc
  const last = doc.redoStack[doc.redoStack.length - 1]!
  return { strokes: [...doc.strokes, last], redoStack: doc.redoStack.slice(0, -1) }
}

/** 清空（组件侧有确认兜底）：历史一并作废，避免「清空后撤销」出现半途状态 */
export function clearWhiteboard(): WhiteboardDoc {
  return createWhiteboardDoc()
}

// ---- 渲染（组件画布与导出共用） ----

/**
 * 把笔画序列画到画布上下文。width / height 是目标画布的像素尺寸，cssWidth
 * 是画布的 CSS 宽度——笔画粗细以 CSS 像素为基准，按 pixelWidth / cssWidth
 * 缩放到目标分辨率（导出按 dpr 放大、超长边缩小都靠它归一）。
 */
export function drawStrokes(
  ctx: CanvasRenderingContext2D,
  strokes: WhiteboardStroke[],
  width: number,
  height: number,
  cssWidth: number,
): void {
  const scale = cssWidth > 0 ? width / cssWidth : 1
  ctx.lineCap = 'round'
  ctx.lineJoin = 'round'
  for (const stroke of strokes) drawStroke(ctx, stroke, width, height, scale)
}

function drawStroke(
  ctx: CanvasRenderingContext2D,
  stroke: WhiteboardStroke,
  width: number,
  height: number,
  scale: number,
): void {
  const points = stroke.points
  if (points.length === 0) return
  ctx.save()
  // 橡皮在透明的笔画层上打洞：透出画布 CSS 底色 / 导出时的背景填充
  ctx.globalCompositeOperation = stroke.eraser ? 'destination-out' : 'source-over'
  ctx.strokeStyle = stroke.color
  ctx.fillStyle = stroke.color
  if (points.length === 1) {
    // 单点（点击）画圆点：零长度线段在各浏览器行为不一，直接走 arc
    const point = points[0]!
    const radius = Math.max((stroke.width * scale * point.pressure) / 2, 0.5)
    ctx.beginPath()
    ctx.arc(point.x * width, point.y * height, radius, 0, Math.PI * 2)
    ctx.fill()
    ctx.restore()
    return
  }
  for (let i = 1; i < points.length; i++) {
    const from = points[i - 1]!
    const to = points[i]!
    // 压感映射到段宽：取两端均值，避免单点宽度跳变
    ctx.lineWidth = Math.max(stroke.width * scale * ((from.pressure + to.pressure) / 2), 0.5)
    ctx.beginPath()
    ctx.moveTo(from.x * width, from.y * height)
    ctx.lineTo(to.x * width, to.y * height)
    ctx.stroke()
  }
  ctx.restore()
}

// ---- 导出 ----

export interface ExportSize {
  width: number
  height: number
}

/**
 * 导出像素尺寸：按设备像素比放大；长边超过上限（1568）时等比缩小到上限。
 * 尺寸异常（0 / NaN）按 1 兜底，保证结果至少是 1×1 的合法画布。
 */
export function exportPixelSize(
  cssWidth: number,
  cssHeight: number,
  dpr: number,
  maxEdge: number = WHITEBOARD_EXPORT_MAX_EDGE,
): ExportSize {
  const safe = (value: number) => (Number.isFinite(value) && value > 0 ? value : 1)
  let width = Math.max(1, Math.round(safe(cssWidth) * safe(dpr)))
  let height = Math.max(1, Math.round(safe(cssHeight) * safe(dpr)))
  const longEdge = Math.max(width, height)
  if (longEdge > maxEdge) {
    const k = maxEdge / longEdge
    width = Math.max(1, Math.round(width * k))
    height = Math.max(1, Math.round(height * k))
  }
  return { width, height }
}

/** 导出文件名：{前缀}-YYYYMMDD-HHmm.png（本机时区） */
export function whiteboardFileName(now: Date, prefix = '手绘'): string {
  const pad = (value: number) => String(value).padStart(2, '0')
  const stamp =
    `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}` +
    `-${pad(now.getHours())}${pad(now.getMinutes())}`
  return `${prefix}-${stamp}.png`
}

export interface ExportWhiteboardOptions {
  strokes: WhiteboardStroke[]
  /** 画布 CSS 尺寸（归一化坐标 / 粗细缩放的基准） */
  cssWidth: number
  cssHeight: number
  /** 不透明底色（画布面板色），避免透明 PNG 在深浅主题下观感不一致 */
  background: string
  dpr?: number
  now?: Date
  fileNamePrefix?: string
}

/** 把画布导出成 PNG File（组件在「加入对话」时调用，之后走图片附件路径） */
export async function exportWhiteboardFile(options: ExportWhiteboardOptions): Promise<File> {
  const dpr = options.dpr ?? (typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1)
  const { width, height } = exportPixelSize(options.cssWidth, options.cssHeight, dpr)

  // 先把笔画画在透明层（橡皮的 destination-out 只作用在笔画上），
  // 再叠到填充了底色的画布上——直接在底色画布上画会把底色也擦穿
  const layer = document.createElement('canvas')
  layer.width = width
  layer.height = height
  const layerCtx = layer.getContext('2d')
  if (!layerCtx) throw new Error('白板导出失败：canvas 不可用')
  drawStrokes(layerCtx, options.strokes, width, height, options.cssWidth)

  const out = document.createElement('canvas')
  out.width = width
  out.height = height
  const outCtx = out.getContext('2d')
  if (!outCtx) throw new Error('白板导出失败：canvas 不可用')
  outCtx.fillStyle = options.background
  outCtx.fillRect(0, 0, width, height)
  outCtx.drawImage(layer, 0, 0)

  const blob = await new Promise<Blob | null>((resolve) => {
    if (typeof out.toBlob !== 'function') {
      resolve(null)
      return
    }
    out.toBlob((b) => resolve(b), 'image/png')
  })
  if (!blob) throw new Error('白板导出失败：无法生成 PNG')
  return new File([blob], whiteboardFileName(options.now ?? new Date(), options.fileNamePrefix), {
    type: 'image/png',
  })
}
