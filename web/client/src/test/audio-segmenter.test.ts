import { describe, expect, it } from 'vitest'
import {
  computeCutPoints,
  DEFAULT_SEGMENTER_OPTIONS,
  LEVEL_FRAME_MS,
  SegmentPlanner,
} from '@/lib/audio/segmenter'

/** 静音切段（V1/V2）：给定振幅序列 → 分段点（每段的结束帧，0 起） */

const OPTS = {
  ...DEFAULT_SEGMENTER_OPTIONS,
  threshold: 0.1,
  silenceMs: 300, // 6 帧 @50ms
  maxSegmentMs: 1000, // 20 帧 @50ms
}
const LOUD = 0.5
const QUIET = 0.01

/** 生成 n 个响/静帧的序列 */
const loud = (n: number) => Array<number>(n).fill(LOUD)
const quiet = (n: number) => Array<number>(n).fill(QUIET)

describe('computeCutPoints：静音切段', () => {
  it('不满上限时不切段，即使段内有长时间静音', () => {
    // 用真实默认上限（120 秒）：总时长 210 帧 = 10.5 秒，远不到上限
    const levels = [...loud(100), ...quiet(10), ...loud(100)]
    expect(computeCutPoints(levels, DEFAULT_SEGMENTER_OPTIONS, LEVEL_FRAME_MS)).toEqual([])
  })

  it('满上限时优先回切到段内最近一次静音结束处，尾部滚入下一段', () => {
    // 6 帧响 + 10 帧静 + 30 帧响：静音一直延续到第 16 帧（0 起 15），
    // 第 20 帧到上限 → 第一段封在第 16 帧；其后满上限再硬切一次
    const levels = [...loud(6), ...quiet(10), ...loud(30)]
    expect(computeCutPoints(levels, OPTS, LEVEL_FRAME_MS)).toEqual([15, 35])
  })

  it('没有静音点：硬切在满上限处，之后每满上限切一次', () => {
    const levels = loud(40)
    expect(computeCutPoints(levels, OPTS, LEVEL_FRAME_MS)).toEqual([19, 39])
  })

  it('上限早已过去的静音也会被选中：回切点可以离上限很远', () => {
    // 4 帧响 + 6 帧静（第 10 帧静音结束）+ 40 帧响
    const levels = [...loud(4), ...quiet(6), ...loud(40)]
    expect(computeCutPoints(levels, OPTS, LEVEL_FRAME_MS)).toEqual([9, 29, 49])
  })

  it('任何切段点都保证每段不超过上限帧数', () => {
    const levels = [...loud(3), ...quiet(8), ...loud(50)]
    const cuts = computeCutPoints(levels, OPTS, LEVEL_FRAME_MS)
    // 已封口段：相邻切段点（含起点 -1）的差即段帧数；最后一段未封口单独算
    const boundaries = [-1, ...cuts]
    for (let i = 1; i < boundaries.length; i += 1) {
      expect(boundaries[i] - boundaries[i - 1]).toBeLessThanOrEqual(20)
    }
    expect(levels.length - 1 - cuts[cuts.length - 1]).toBeLessThanOrEqual(20)
  })

  it('静音点超出回看窗口时不回切：硬切在上限处，避免封出纯静音段', () => {
    // 窗口 10 帧：静音在第 6 帧结束，上限在第 20 帧，距离 14 帧 > 窗口 → 硬切
    const opts = { ...OPTS, silenceLookbackMs: 500 }
    const levels = [...quiet(6), ...loud(34)]
    expect(computeCutPoints(levels, opts, LEVEL_FRAME_MS)).toEqual([19, 39])
  })

  it('回看窗口内的静音点仍被选中', () => {
    // 静音在第 10 帧结束，上限在第 20 帧，距离 10 帧 = 窗口边界 → 回切
    const opts = { ...OPTS, silenceLookbackMs: 500 }
    const planner = new SegmentPlanner(LEVEL_FRAME_MS, opts)
    for (let i = 0; i < 4; i += 1) planner.push(LOUD)
    for (let i = 0; i < 6; i += 1) planner.push(QUIET)
    for (let i = 0; i < 9; i += 1) planner.push(LOUD)
    const result = planner.push(LOUD) // 第 20 帧：到上限
    expect(result.cut).toBe(true)
    expect(result.framesInCutSegment).toBe(10)
  })
})

describe('SegmentPlanner：流式推帧与状态', () => {
  it('满上限触发切段并归零；无静音时整段封口', () => {
    const planner = new SegmentPlanner(LEVEL_FRAME_MS, OPTS)
    for (let i = 0; i < 19; i += 1) {
      expect(planner.push(LOUD).cut).toBe(false)
    }
    expect(planner.currentSegmentMs).toBe(950)
    const result = planner.push(LOUD)
    expect(result.cut).toBe(true)
    expect(result.framesInCutSegment).toBe(20) // 硬切在上限处
    expect(planner.currentSegmentMs).toBe(0)
  })

  it('段内静音点回切：封口帧数小于上限，尾部自动计入下一段', () => {
    const planner = new SegmentPlanner(LEVEL_FRAME_MS, OPTS)
    for (let i = 0; i < 6; i += 1) planner.push(LOUD)
    for (let i = 0; i < 6; i += 1) planner.push(QUIET) // 静音在第 12 帧结束
    for (let i = 0; i < 7; i += 1) planner.push(LOUD)
    const result = planner.push(LOUD) // 第 20 帧：到上限
    expect(result.cut).toBe(true)
    expect(result.framesInCutSegment).toBe(12) // 回切到静音结束处
    // 尾部 8 帧自动计入下一段上限
    expect(planner.currentSegmentMs).toBe(400)
    for (let i = 0; i < 11; i += 1) expect(planner.push(LOUD).cut).toBe(false) // 8+11=19 帧
    const next = planner.push(LOUD) // 下一段第 20 帧
    expect(next.cut).toBe(true)
    expect(next.framesInCutSegment).toBe(20)
  })

  it('reset 清空切段状态', () => {
    const planner = new SegmentPlanner(LEVEL_FRAME_MS, OPTS)
    for (let i = 0; i < 19; i += 1) planner.push(LOUD)
    planner.reset()
    expect(planner.currentSegmentMs).toBe(0)
    expect(planner.push(LOUD).cut).toBe(false)
  })
})
