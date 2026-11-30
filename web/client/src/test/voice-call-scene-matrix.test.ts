import { describe, expect, it, vi } from 'vitest'
import { CallSession, type CallHint } from '@/lib/audio/call-session'
import type { MicSensitivity } from '@/lib/audio/call-prefs'
import type { AudioChunk, AudioDevice } from '@/lib/audio'

/**
 * 语音通话「固定阈值 + 灵敏度档位」场景矩阵（表驱动）。
 *
 * 断句行为由「环境噪声电平 × 开麦爆点 × 说话起止 × 说话电平 × 灵敏度档位」
 * 组合出不同表现，单点用例盖不住。矩阵把每个格子跑满 60 秒（1212 帧 = 开麦
 * 保护 2 帧 + 1200 帧），每帧排干微任务（封段 / 丢弃 / 重开麦克风是异步链条，
 * 不排干的话 20 秒上限之后的帧会落在已停的录音机上被丢掉，只跑出第一个
 * 周期），按格子类型断言：
 * - none               不识别、无任何提示（含爆点格与电平不到阈值的轻声格——
 *                      「声音偏小」提示只在送出过识别之后才会出现，见
 *                      call-session.test.ts）；
 * - noiseHint          不识别（计费红线），恰好一次「环境声音较大」提示，
 *                      不允许出现「没听清」；三个上限周期都跑满（麦克风
 *                      重开 ≥ 3 次），全程保持聆听；
 * - transcribe         有说话且噪声低于阈值：恰好识别 1 次，最后一段说话
 *                      结束到封段 ≤ 36 帧（静音窗 16 帧 + 异步余量），无提示；
 *                      说话电平必须带起伏——恒定电平的达标帧会被「严格平坦」
 *                      判定当成恒定噪声丢弃；
 * - transcribeCap      说话与不低于阈值的噪声连续不断：20 秒上限按长句截断
 *                      送出，恰好识别 1 次，封段帧 ≈ 401，整通一次「建议调低
 *                      灵敏度」提示；
 * - twoTranscribes     句中 16 帧停顿即封段成两句 / 连续两句各识别 1 次；
 * - speechThenNoiseHint 先说完一句（识别 1 次），随后噪声抬升且不说话：
 *                      不再循环送识别（噪声段识别 0 次），恰好一次环境声提示。
 */

const h = vi.hoisted(() => ({
  configure: vi.fn(),
  playback: {
    messageId: null as string | null,
    kind: null as 'message' | 'stream' | null,
    status: 'idle' as 'idle' | 'speaking' | 'paused' | 'error',
    segmentIndex: 0,
    error: null as unknown,
    retryable: false,
  },
}))

vi.mock('@/lib/audio/speech-playback', () => ({
  configureSpeechPlayback: h.configure,
  useSpeechPlaybackState: () => h.playback,
}))

const QUIET = 0.0005
const TOTAL = 1212 // 开麦保护 2 帧 + 60 秒

type Expectation =
  | 'none'
  | 'noiseHint'
  | 'transcribe'
  | 'transcribeCap'
  | 'twoTranscribes'
  | 'speechThenNoiseHint'

/** 环境电平：恒定（0 = 极安静）/ 循环起伏 / 中途抬升（level）或转为起伏（cycle） */
type EnvSpec =
  number | { cycle: number[] } | { base?: number; jumpAt: number; level?: number; cycle?: number[] }

interface SpeechSpec {
  from: number
  frames: number
  level: number | number[]
}

interface MatrixCase {
  name: string
  sensitivity: MicSensitivity
  env: EnvSpec
  /** 开麦爆点：从 from 起连续的电平帧 */
  pop?: { from: number; levels: number[] }
  /** 说话段（一段或句中带停顿的多段） */
  speech?: SpeechSpec | SpeechSpec[]
  /** 静音区间 [from, to)：静音期间推的帧不进麦克风（麦克风已暂停） */
  mute?: { from: number; to: number }
  expect: Expectation
}

function speechSegments(c: MatrixCase): SpeechSpec[] {
  if (!c.speech) return []
  return Array.isArray(c.speech) ? c.speech : [c.speech]
}

function buildLevels(c: MatrixCase): number[] {
  const levels = new Array<number>(TOTAL).fill(
    typeof c.env === 'number' ? (c.env === 0 ? QUIET : c.env) : QUIET,
  )
  const env = c.env
  if (typeof env === 'object' && 'cycle' in env && !('jumpAt' in env)) {
    for (let i = 0; i < TOTAL; i += 1) levels[i] = env.cycle[i % env.cycle.length]!
  } else if (typeof env === 'object' && 'jumpAt' in env) {
    if (env.base !== undefined) {
      for (let i = 0; i < env.jumpAt; i += 1) levels[i] = env.base
    }
    if (env.cycle) {
      for (let i = env.jumpAt; i < TOTAL; i += 1) {
        levels[i] = env.cycle[(i - env.jumpAt) % env.cycle.length]!
      }
    } else if (env.level !== undefined) {
      for (let i = env.jumpAt; i < TOTAL; i += 1) levels[i] = env.level
    }
  }
  if (c.pop) {
    c.pop.levels.forEach((level, index) => {
      levels[c.pop!.from + index] = level
    })
  }
  for (const s of speechSegments(c)) {
    const arr = Array.isArray(s.level) ? s.level : [s.level]
    for (let i = 0; i < s.frames; i += 1) {
      // 数组按帧循环：说话电平形态（起伏）铺满整段，而不是停在最后一个元素
      levels[s.from + i] = arr[i % arr.length]!
    }
  }
  return levels
}

class MatrixMic implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  started = 0
  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
    this.onChunk = onChunk
    this.started += 1
  }
  async stop(): Promise<void> {
    this.onChunk = null
  }
  emit(level: number): void {
    const samples = new Float32Array(800) // 16 kHz × 50 ms
    if (level > 0) samples.fill(level)
    this.onChunk?.({ samples, sampleRate: 16000 })
  }
}

/** 每帧排干的微任务次数：足够丢弃 / 重开链条在本帧内落地，后续帧才有意义 */
const MICRO_DRAINS = 8

async function drainMicro(): Promise<void> {
  for (let i = 0; i < MICRO_DRAINS; i += 1) await Promise.resolve()
}

async function runCase(c: MatrixCase): Promise<void> {
  const device = new MatrixMic()
  const hints: CallHint[] = []
  const transcribe = vi.fn(async () => '帮你看天气')
  const session = new CallSession(
    {
      device,
      sensitivity: c.sensitivity,
      transcribe,
      sendMessage: () => true,
      stopGeneration: () => {},
      stopPlayback: () => {},
      retryPlayback: () => {},
    },
    { onHint: (hint) => hints.push(hint) },
  )
  await session.start()
  let finalizeFrame = -1
  let completedTurns = 0
  let replied = false
  let leftListening = false
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0))
  /** 模拟「回答已收尾、没有后续播报」：会话回到聆听，让后续场景继续被分类 */
  const finishReply = async () => {
    session.notifyStreamDone(null, 'stop')
    // 重开麦克风是异步的：排干微任务，之后推的帧才会真正进录音
    await settle()
  }
  const levels = buildLevels(c)
  for (let i = 0; i < levels.length; i += 1) {
    if (c.mute && i === c.mute.from) await session.setMuted(true)
    if (c.mute && i === c.mute.to) await session.setMuted(false)
    device.emit(levels[i]!)
    if (finalizeFrame < 0 && session.state === 'transcribing') {
      finalizeFrame = i
      // 封段链条（停录 → 识别 → 思考）是异步的：排干微任务，后续帧才有意义
      await settle()
      // 经 snapshot 读状态：直接比 session.state 会被 TS 按 await 前的类型收窄掉
      if (session.snapshot().state === 'thinking') {
        completedTurns += 1
        if (c.expect === 'speechThenNoiseHint' && !replied) {
          replied = true
          await finishReply()
        } else if (c.expect === 'twoTranscribes' && completedTurns < 2) {
          await finishReply()
        }
      }
    }
    // 纯噪声的整通电话不该离开聆听态
    if (c.expect === 'noiseHint' && session.state !== 'listening') {
      leftListening = true
    }
    await drainMicro()
  }
  // 封段 / 重听链条都是微任务：排干再结算
  await new Promise((resolve) => setTimeout(resolve, 0))
  // 从第 0 帧就是高于阈值的噪声（恒定 / 循环起伏）：60 秒能跑满 3 个上限
  // 周期；中途才抬升的格子只有约 2 个周期可跑
  const noiseFromStart =
    typeof c.env === 'number' ? c.env > 0 : !('jumpAt' in c.env)

  const segments = speechSegments(c)
  const lastSpeech = segments[segments.length - 1]
  switch (c.expect) {
    case 'none':
      expect(transcribe).toHaveBeenCalledTimes(0)
      expect(hints).toEqual([])
      expect(session.state).toBe('listening')
      break
    case 'noiseHint':
      // 计费红线：纯噪声不送识别；高于阈值的稳定噪声恰好提示一次。
      // 逐帧排干让上限周期真正跑满（第 0 帧起 3 个周期 / 中途抬升 2 个），
      // 麦克风按周期重开，全程聆听
      expect(transcribe).toHaveBeenCalledTimes(0)
      expect(hints).toEqual(['noisyEnvironment'])
      expect(device.started).toBeGreaterThanOrEqual(noiseFromStart ? 4 : 3)
      expect(leftListening).toBe(false)
      expect(session.state).toBe('listening')
      break
    case 'transcribe':
      expect(transcribe).toHaveBeenCalledTimes(1)
      expect(hints).toEqual([])
      expect(lastSpeech).toBeDefined()
      // 从最后一段说话结束到封段不超过 36 帧（1.8 秒）
      expect(finalizeFrame - (lastSpeech!.from + lastSpeech!.frames - 1)).toBeLessThanOrEqual(36)
      expect(session.state).toBe('thinking')
      break
    case 'transcribeCap':
      expect(transcribe).toHaveBeenCalledTimes(1)
      // 走到上限才送出的段整通提示一次「建议调低灵敏度」
      expect(hints).toEqual(['capSubmitted'])
      // 20 秒上限在开麦保护 2 帧 + 400 帧句长处截断
      expect(finalizeFrame).toBe(401)
      expect(session.state).toBe('thinking')
      break
    case 'twoTranscribes':
      expect(transcribe).toHaveBeenCalledTimes(2)
      expect(hints).toEqual([])
      expect(session.state).toBe('thinking')
      // 连续两句格子：第二句一开麦就说，除开麦保护 2 帧外全部计为说话
      if (c.name.includes('第二句完整')) expect(session.snapshot().speechMs).toBe(900)
      break
    case 'speechThenNoiseHint':
      // 真实的那句识别 1 次；随后的噪声阶段不再送识别、恰好一次环境声提示
      expect(transcribe).toHaveBeenCalledTimes(1)
      expect(hints).toEqual(['noisyEnvironment'])
      expect(session.state).toBe('listening')
      break
  }
}

/** 起伏噪声的慢漂移形态：0.032–0.056 间来回游走（相邻帧只差一小步）。
 * 下限取 0.032：帧电平是 float32 采样的 RMS，恰好 0.03 会被舍入到阈值之下 */
const WANDER: number[] = [
  0.032, 0.036, 0.04, 0.044, 0.048, 0.052, 0.056, 0.052, 0.048, 0.044, 0.04, 0.036,
]

const CASES: MatrixCase[] = [
  // ---- 纯噪声 × 灵敏度：低于阈值一律无声无息（「声音偏小」提示要等送出过
  // 识别之后才可能出现，开口前的格子按不提示断言）；高于阈值恰好一次环境声提示 ----
  { name: '噪声 极安静(0.0005) × 高 × 不说话', sensitivity: 'high', env: 0, expect: 'none' },
  { name: '噪声 极安静(0.0005) × 中 × 不说话', sensitivity: 'medium', env: 0, expect: 'none' },
  {
    name: '噪声 0.02 × 高 × 不说话（噪声高于阈值）',
    sensitivity: 'high',
    env: 0.02,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.02 × 中 × 不说话（过半不及阈值：没开口不提示）',
    sensitivity: 'medium',
    env: 0.02,
    expect: 'none',
  },
  {
    name: '噪声 0.045 × 低 × 不说话（过半不及阈值：没开口不提示）',
    sensitivity: 'low',
    env: 0.045,
    expect: 'none',
  },
  {
    name: '噪声 0.05 × 低 × 不说话（过半不及阈值：没开口不提示）',
    sensitivity: 'low',
    env: 0.05,
    expect: 'none',
  },
  {
    name: '噪声 0.06 × 低 × 不说话（过半不及阈值：没开口不提示）',
    sensitivity: 'low',
    env: 0.06,
    expect: 'none',
  },
  {
    name: '噪声 0.085 × 中 × 不说话（高于阈值）',
    sensitivity: 'medium',
    env: 0.085,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.1 × 中 × 不说话（高于阈值）',
    sensitivity: 'medium',
    env: 0.1,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.1 × 低 × 不说话（高于阈值）',
    sensitivity: 'low',
    env: 0.1,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.12 × 低 × 不说话（高于阈值）',
    sensitivity: 'low',
    env: 0.12,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.14 × 低 × 不说话（高于阈值）',
    sensitivity: 'low',
    env: 0.14,
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.032–0.056 慢漂移 × 中 × 不说话',
    sensitivity: 'medium',
    env: { cycle: WANDER },
    expect: 'noiseHint',
  },
  {
    name: '噪声 0.032–0.056 慢漂移 × 低 × 不说话（过半不及阈值：没开口不提示）',
    sensitivity: 'low',
    env: { cycle: WANDER },
    expect: 'none',
  },
  // ---- 聆听中途变吵且不说话：噪声段不送识别，提示一次 ----
  {
    name: '聆听中途 0.005 → 0.1 × 中 × 不说话',
    sensitivity: 'medium',
    env: { jumpAt: 300, level: 0.1 },
    expect: 'noiseHint',
  },
  {
    name: '聆听中途 0.005 → 0.1 × 中（先前有轻微本底）× 不说话',
    sensitivity: 'medium',
    env: { base: 0.005, jumpAt: 300, level: 0.1 },
    expect: 'noiseHint',
  },
  {
    name: '聆听中途 0.03 → 0.1 × 低 × 不说话（本底低于声音偏小带）',
    sensitivity: 'low',
    env: { base: 0.03, jumpAt: 300, level: 0.1 },
    expect: 'noiseHint',
  },
  // ---- 开麦爆点：不识别、无任何提示 ----
  {
    name: '极安静 × 中 + 单帧 0.3 爆点（第 0 帧）',
    sensitivity: 'medium',
    env: 0,
    pop: { from: 0, levels: [0.3] },
    expect: 'none',
  },
  {
    name: '极安静 × 中 + 两帧 0.2 爆点（第 0–1 帧）',
    sensitivity: 'medium',
    env: 0,
    pop: { from: 0, levels: [0.2, 0.2] },
    expect: 'none',
  },
  {
    name: '极安静 × 中 + 单帧 0.3 爆点（第 5 帧）',
    sensitivity: 'medium',
    env: 0,
    pop: { from: 5, levels: [0.3] },
    expect: 'none',
  },
  {
    name: '极安静 × 中 + 两帧 0.2 爆点（第 5–6 帧，不足一句话）',
    sensitivity: 'medium',
    env: 0,
    pop: { from: 5, levels: [0.2, 0.2] },
    expect: 'none',
  },
  {
    name: '噪声 0.02 × 中 + 单帧 0.3 爆点（第 5 帧）',
    sensitivity: 'medium',
    env: 0.02,
    pop: { from: 5, levels: [0.3] },
    expect: 'none',
  },
  // ---- 安静环境误选低档：说话电平不到阈值但过半。没开口（从未送出识别）
  // 不提示「声音偏小」——开口后的同场景见 call-session.test.ts 的 D1 ----
  {
    name: '安静 × 低 + 0.05 第2帧起说40帧（低于阈值：没开口不提示）',
    sensitivity: 'low',
    env: 0,
    speech: { from: 2, frames: 40, level: 0.05 },
    expect: 'none',
  },
  // ---- 有说话：恰好识别 1 次，封段 ≤ 36 帧（安静环境用高 / 中）。
  // 电平必须带起伏：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃 ----
  {
    name: '极安静 × 高 + 0.1 第0帧起说20帧',
    sensitivity: 'high',
    env: 0,
    speech: { from: 0, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 高 + 0.1 第4帧起说20帧',
    sensitivity: 'high',
    env: 0,
    speech: { from: 4, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 高 + 0.05 第0帧起说20帧',
    sensitivity: 'high',
    env: 0,
    speech: { from: 0, frames: 20, level: [0.05, 0.08, 0.065, 0.09] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 高 + 0.2 第20帧起说20帧',
    sensitivity: 'high',
    env: 0,
    speech: { from: 20, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 中 + 0.05 第0帧起说20帧',
    sensitivity: 'medium',
    env: 0,
    speech: { from: 0, frames: 20, level: [0.05, 0.08, 0.065, 0.09] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 中 + 0.05 第4帧起说20帧',
    sensitivity: 'medium',
    env: 0,
    speech: { from: 4, frames: 20, level: [0.05, 0.08, 0.065, 0.09] },
    expect: 'transcribe',
  },
  {
    name: '极安静 × 中 + 0.035 第0帧起说20帧',
    sensitivity: 'medium',
    env: 0,
    speech: { from: 0, frames: 20, level: [0.035, 0.05, 0.042, 0.058] },
    expect: 'transcribe',
  },
  {
    name: '噪声 0.02 × 中 + 0.1 第0帧起说20帧',
    sensitivity: 'medium',
    env: 0.02,
    speech: { from: 0, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'transcribe',
  },
  {
    name: '噪声 0.02 × 中 + 0.2 第4帧起说20帧',
    sensitivity: 'medium',
    env: 0.02,
    speech: { from: 4, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    expect: 'transcribe',
  },
  {
    name: '起音回落形态（0.04,0.07,0.045,0.12,0.10,0.14… 循环铺满）× 中',
    sensitivity: 'medium',
    env: 0,
    speech: { from: 0, frames: 26, level: [0.04, 0.07, 0.045, 0.12, 0.1, 0.14, 0.1] },
    expect: 'transcribe',
  },
  // ---- 轻声：过半不及阈值、没开口不提示；换高灵敏度即被拾起 ----
  {
    name: '轻声 0.026 × 中 第0帧起说24帧（过半不及阈值：没开口不提示）',
    sensitivity: 'medium',
    env: 0,
    speech: { from: 0, frames: 24, level: 0.026 },
    expect: 'none',
  },
  {
    name: '轻声 0.026 × 高 第0帧起说20帧（高灵敏度拾起）',
    sensitivity: 'high',
    env: 0,
    speech: { from: 0, frames: 20, level: [0.026, 0.036, 0.031, 0.041] },
    expect: 'transcribe',
  },
  // ---- 有说话且噪声不低于阈值（嘈杂环境用低）：20 秒上限按长句截断，整通一次「建议调低灵敏度」 ----
  {
    name: '稳定噪声 0.12 × 低 + 0.3 的话 40 帧',
    sensitivity: 'low',
    env: 0.12,
    speech: { from: 2, frames: 40, level: 0.3 },
    expect: 'transcribeCap',
  },
  {
    name: '噪声 0.1 × 低 + 0.3 第2帧起说40帧',
    sensitivity: 'low',
    env: 0.1,
    speech: { from: 2, frames: 40, level: 0.3 },
    expect: 'transcribeCap',
  },
  {
    name: '噪声 0.06 × 中 + 0.2 第2帧起说40帧（断句失效：上限截断送出）',
    sensitivity: 'medium',
    env: 0.06,
    speech: { from: 2, frames: 40, level: 0.2 },
    expect: 'transcribeCap',
  },
  // ---- 噪声不低于阈值、说话电平不足（不足噪声 1.7 倍）：判稳定噪声丢弃 ----
  {
    name: '噪声 0.1 × 中 + 0.15 第2帧起说40帧（电平不足：稳定噪声丢弃）',
    sensitivity: 'medium',
    env: 0.1,
    speech: { from: 2, frames: 40, level: 0.15 },
    expect: 'noiseHint',
  },
  // ---- 嘈杂环境（噪声低于低档阈值）说话：静音窗照常封段 ----
  {
    name: '通话刚接通 + 噪声 0.05 × 低 + 开麦即说 0.3（第0帧起20帧）',
    sensitivity: 'low',
    env: 0.05,
    speech: { from: 0, frames: 20, level: [0.3, 0.44, 0.37, 0.5] },
    expect: 'transcribe',
  },
  {
    name: '通话刚接通 + 噪声 0.06 × 低 + 第4帧起说 0.2',
    sensitivity: 'low',
    env: 0.06,
    speech: { from: 4, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    expect: 'transcribe',
  },
  {
    name: '噪声 0.045 × 低 + 0.2 第4帧起说20帧',
    sensitivity: 'low',
    env: 0.045,
    speech: { from: 4, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    expect: 'transcribe',
  },
  {
    name: '噪声 0.05 × 低 + 0.1 第2帧起说20帧',
    sensitivity: 'low',
    env: 0.05,
    speech: { from: 2, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'transcribe',
  },
  {
    // 静音期间的本底电平取 0.03：低于「声音偏小」带（低档阈值 0.08 的一半），
    // 不触发调高灵敏度的提示，保持本格子只验证静音 / 说话本身
    name: '静音期间变吵 0.03，取消静音后立刻说话 × 低',
    sensitivity: 'low',
    env: 0.03,
    mute: { from: 100, to: 300 },
    speech: { from: 300, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    expect: 'transcribe',
  },
  // ---- 句中停顿：≤ 15 帧不切开，16 帧按静音窗封段 ----
  // 电平带起伏：两句合成的一段有 40 个达标帧，恒定电平会被静音窗路径的
  // 稳定噪声判定丢弃，盖不住「停顿不切句」的本意
  {
    name: '句中停顿 6 帧 × 中：不被切开',
    sensitivity: 'medium',
    env: 0,
    speech: [
      { from: 2, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
      { from: 28, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
    ],
    expect: 'transcribe',
  },
  {
    name: '句中停顿 15 帧 × 中：不被切开',
    sensitivity: 'medium',
    env: 0,
    speech: [
      { from: 2, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
      { from: 37, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
    ],
    expect: 'transcribe',
  },
  {
    name: '句中停顿 16 帧 × 中：按静音窗封段成两句',
    sensitivity: 'medium',
    env: 0,
    speech: [
      { from: 10, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
      { from: 46, frames: 20, level: [0.2, 0.06, 0.16, 0.07, 0.14, 0.08, 0.18, 0.06] },
    ],
    expect: 'twoTranscribes',
  },
  {
    name: '连续两句、第二句一开麦就说 × 中：第二句完整',
    sensitivity: 'medium',
    env: 0,
    speech: [
      { from: 2, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
      { from: 38, frames: 20, level: [0.2, 0.3, 0.25, 0.35] },
    ],
    expect: 'twoTranscribes',
  },
  // ---- 说完一句后噪声抬升且不再说话：不得循环送识别（实测失败格）----
  {
    name: '安静说完一句 → 噪声变 0.085 不说话 × 中',
    sensitivity: 'medium',
    env: { jumpAt: 80, level: 0.085 },
    speech: { from: 10, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'speechThenNoiseHint',
  },
  {
    name: '安静说完一句 → 噪声变 0.1 不说话 × 中',
    sensitivity: 'medium',
    env: { jumpAt: 80, level: 0.1 },
    speech: { from: 10, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'speechThenNoiseHint',
  },
  {
    name: '安静说完一句 → 噪声变 0.12 不说话 × 中',
    sensitivity: 'medium',
    env: { jumpAt: 80, level: 0.12 },
    speech: { from: 10, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'speechThenNoiseHint',
  },
  {
    name: '安静说完一句 → 噪声变 0.14 不说话 × 中',
    sensitivity: 'medium',
    env: { jumpAt: 80, level: 0.14 },
    speech: { from: 10, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'speechThenNoiseHint',
  },
  {
    name: '安静说完一句 → 噪声 0.032–0.056 慢漂移不说话 × 中',
    sensitivity: 'medium',
    env: { jumpAt: 80, cycle: WANDER },
    speech: { from: 10, frames: 20, level: [0.1, 0.16, 0.13, 0.19] },
    expect: 'speechThenNoiseHint',
  },
]

describe('语音通话固定阈值与灵敏度场景矩阵', () => {
  it.each(CASES)('$name', async (c) => {
    await runCase(c)
  })
})
