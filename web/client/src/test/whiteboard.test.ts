import { describe, expect, it } from 'vitest'
import {
  canRedo,
  canUndo,
  clampWidth,
  clearWhiteboard,
  createWhiteboardDoc,
  exportPixelSize,
  normalizePoint,
  pushStroke,
  redoStroke,
  undoStroke,
  whiteboardFileName,
  whiteboardIsEmpty,
  whiteboardPalette,
  WHITEBOARD_DEFAULT_WIDTH,
  WHITEBOARD_EXPORT_MAX_EDGE,
  WHITEBOARD_MAX_WIDTH,
  WHITEBOARD_MIN_WIDTH,
  type WhiteboardStroke,
} from '@/lib/chat/whiteboard'

/**
 * 手绘白板（S20）纯逻辑：色板、粗细收口、归一化坐标、撤销 / 重做栈、
 * 空白判定、导出尺寸（dpr + 长边 1568 约束）与导出文件名。
 * 渲染 / 导出的 canvas 部分依赖真实 2D 上下文，jsdom 没有，不在覆盖范围。
 */

function stroke(over: Partial<WhiteboardStroke> = {}): WhiteboardStroke {
  return {
    color: '#111111',
    width: 4,
    eraser: false,
    points: [{ x: 0.1, y: 0.2, pressure: 1 }],
    ...over,
  }
}

describe('色板与粗细', () => {
  it('色板以前景色开头，共 6–8 种且互不相同', () => {
    const palette = whiteboardPalette('#1a1d23')
    expect(palette[0]).toBe('#1a1d23')
    expect(palette.length).toBeGreaterThanOrEqual(6)
    expect(palette.length).toBeLessThanOrEqual(8)
    expect(new Set(palette).size).toBe(palette.length)
  })

  it('粗细收口：越界截断、小数取整、非法值回落默认', () => {
    expect(clampWidth(-5)).toBe(WHITEBOARD_MIN_WIDTH)
    expect(clampWidth(0)).toBe(WHITEBOARD_MIN_WIDTH)
    expect(clampWidth(1)).toBe(1)
    expect(clampWidth(4.6)).toBe(5)
    expect(clampWidth(24)).toBe(WHITEBOARD_MAX_WIDTH)
    expect(clampWidth(999)).toBe(WHITEBOARD_MAX_WIDTH)
    expect(clampWidth(Number.NaN)).toBe(WHITEBOARD_DEFAULT_WIDTH)
  })
})

describe('归一化坐标', () => {
  it('事件坐标按画布尺寸归一化，越界截到 0..1', () => {
    expect(normalizePoint(50, 25, 200, 100)).toEqual({ x: 0.25, y: 0.25, pressure: 1 })
    expect(normalizePoint(-30, 130, 200, 100)).toEqual({ x: 0, y: 1, pressure: 1 })
    expect(normalizePoint(260, -10, 200, 100)).toEqual({ x: 1, y: 0, pressure: 1 })
  })

  it('压感取 0..1，无效压感（鼠标 / 悬停 0）按满压处理', () => {
    expect(normalizePoint(0, 0, 100, 100, 0.5).pressure).toBe(0.5)
    expect(normalizePoint(0, 0, 100, 100, 2).pressure).toBe(1)
    expect(normalizePoint(0, 0, 100, 100, 0).pressure).toBe(1)
    expect(normalizePoint(0, 0, 100, 100, Number.NaN).pressure).toBe(1)
  })

  it('画布尺寸还没量出来（0）时落到原点，不产生 NaN', () => {
    expect(normalizePoint(30, 40, 0, 0)).toEqual({ x: 0, y: 0, pressure: 1 })
    expect(normalizePoint(30, 40, Number.NaN, 100)).toEqual({ x: 0, y: 0, pressure: 1 })
  })
})

describe('撤销 / 重做栈', () => {
  it('新笔画入栈并作废重做栈（分支后旧分支不可重做）', () => {
    const first = pushStroke(
      createWhiteboardDoc(),
      stroke({ points: [{ x: 0, y: 0, pressure: 1 }] }),
    )
    const undone = undoStroke(first)
    expect(undone.strokes).toHaveLength(0)
    expect(undone.redoStack).toHaveLength(1)
    const branched = pushStroke(undone, stroke({ color: '#ff0000' }))
    expect(canRedo(branched)).toBe(false)
    expect(branched.redoStack).toHaveLength(0)
  })

  it('undo / redo 在栈间搬运，边界（空栈）为原样返回', () => {
    let doc = createWhiteboardDoc()
    expect(canUndo(doc)).toBe(false)
    expect(canRedo(doc)).toBe(false)
    expect(undoStroke(doc)).toBe(doc)
    expect(redoStroke(doc)).toBe(doc)

    doc = pushStroke(doc, stroke({ color: '#111111' }))
    doc = pushStroke(doc, stroke({ color: '#222222' }))
    expect(doc.strokes.map((s) => s.color)).toEqual(['#111111', '#222222'])

    doc = undoStroke(doc)
    expect(doc.strokes.map((s) => s.color)).toEqual(['#111111'])
    expect(doc.redoStack.map((s) => s.color)).toEqual(['#222222'])

    doc = undoStroke(doc)
    expect(doc.strokes).toHaveLength(0)
    expect(doc.redoStack.map((s) => s.color)).toEqual(['#222222', '#111111'])
    expect(canUndo(doc)).toBe(false)

    doc = redoStroke(doc)
    expect(doc.strokes.map((s) => s.color)).toEqual(['#111111'])
    doc = redoStroke(doc)
    expect(doc.strokes.map((s) => s.color)).toEqual(['#111111', '#222222'])
    expect(canRedo(doc)).toBe(false)
    expect(redoStroke(doc)).toBe(doc)
  })

  it('清空：笔画与重做栈一起清（清空有确认兜底）', () => {
    let doc = pushStroke(createWhiteboardDoc(), stroke())
    doc = undoStroke(doc)
    doc = clearWhiteboard()
    expect(whiteboardIsEmpty(doc.strokes)).toBe(true)
    expect(canRedo(doc)).toBe(false)
  })
})

describe('空白判定', () => {
  it('无笔画为空，任意笔画（含单击点、橡皮笔画）都非空', () => {
    expect(whiteboardIsEmpty([])).toBe(true)
    expect(whiteboardIsEmpty([stroke()])).toBe(false)
    expect(whiteboardIsEmpty([stroke({ eraser: true })])).toBe(false)
    expect(whiteboardIsEmpty([stroke({ points: [] })])).toBe(false)
  })
})

describe('导出尺寸（dpr + 长边约束）', () => {
  it('按 dpr 放大，不超长边时原样返回', () => {
    expect(exportPixelSize(300, 200, 1)).toEqual({ width: 300, height: 200 })
    expect(exportPixelSize(300, 200, 2)).toEqual({ width: 600, height: 400 })
    expect(exportPixelSize(784, 784, 2)).toEqual({ width: 1568, height: 1568 })
  })

  it('长边超过 1568 等比缩小到上限（横竖两个方向）', () => {
    expect(exportPixelSize(1600, 800, 1)).toEqual({ width: 1568, height: 784 })
    expect(exportPixelSize(800, 1600, 1)).toEqual({ width: 784, height: 1568 })
    // dpr 放大后超限同样收缩：400×300 @4x = 1600×1200 → 长边压到 1568
    expect(exportPixelSize(400, 300, 4)).toEqual({ width: 1568, height: 1176 })
  })

  it('上限本身（1568）不缩放；四舍五入到整数且至少 1px', () => {
    expect(exportPixelSize(1568, 100, 1)).toEqual({ width: 1568, height: 100 })
    expect(exportPixelSize(10.4, 3.6, 1)).toEqual({ width: 10, height: 4 })
    expect(exportPixelSize(0, 0, 1)).toEqual({ width: 1, height: 1 })
    expect(exportPixelSize(Number.NaN, Number.NaN, Number.NaN)).toEqual({
      width: 1,
      height: 1,
    })
    expect(WHITEBOARD_EXPORT_MAX_EDGE).toBe(1568)
  })
})

describe('导出文件名', () => {
  it('前缀-YYYYMMDD-HHmm.png（本机时区，两位补零）', () => {
    expect(whiteboardFileName(new Date(2026, 0, 2, 3, 4))).toBe('手绘-20260102-0304.png')
    expect(whiteboardFileName(new Date(2026, 10, 20, 12, 34), 'Sketch')).toBe(
      'Sketch-20261120-1234.png',
    )
  })
})
