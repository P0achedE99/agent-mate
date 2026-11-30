import { beforeEach, describe, expect, it, vi } from 'vitest'
import { CallSession, type CallHint } from '@/lib/audio/call-session'
import { getMicSensitivity, setMicSensitivity } from '@/lib/audio/call-prefs'
import type { AudioChunk, AudioDevice } from '@/lib/audio'

/**
 * 麦克风灵敏度（固定阈值方案的档位）与轻提示口径：
 * - 档位决定断句阈值：通话中切档立即生效（不重开麦克风）；
 * - 偏好写入 localStorage，下一次通话（不显式传档位）自动沿用；
 * - 「环境声音较大」「连续没听清」提示各整通电话只发一次；成功识别清零
 *   连续空识别的计数。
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

const FRAME_SAMPLES = 800 // 16 kHz × 50 ms
const QUIET = 0.0005

class FakeMic implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  started = 0
  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
    this.onChunk = onChunk
    this.started += 1
  }
  async stop(): Promise<void> {
    this.onChunk = null
  }
  emitFrames(level: number, count: number): void {
    for (let i = 0; i < count; i += 1) {
      const samples = new Float32Array(FRAME_SAMPLES)
      if (level > 0) samples.fill(level)
      this.onChunk?.({ samples, sampleRate: 16000 })
    }
  }
}

async function settle(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0))
}

/**
 * 逐帧推并排干微任务：丢弃 / 重开麦克风是异步链条，同步连推会让后续帧落在
 * 已停的录音机上被丢掉（与 call-session.test.ts 的 helper 同口径）。
 */
async function drainedEmit(device: FakeMic, level: number, count: number): Promise<void> {
  for (let i = 0; i < count; i += 1) {
    device.emitFrames(level, 1)
    for (let k = 0; k < 8; k += 1) await Promise.resolve()
  }
}

function makeSession(
  overrides: Partial<ConstructorParameters<typeof CallSession>[0]> = {},
  onHint?: (hint: CallHint) => void,
) {
  const device = new FakeMic()
  const transcribe = vi.fn(async () => '帮我看天气')
  const sendMessage = vi.fn(() => true)
  const hints: CallHint[] = []
  const session = new CallSession(
    {
      device,
      transcribe,
      sendMessage,
      stopGeneration: () => {},
      stopPlayback: () => {},
      retryPlayback: () => {},
      ...overrides,
    },
    onHint
      ? { onHint }
      : {
          onHint: (hint) => {
            hints.push(hint)
          },
        },
  )
  return { session, device, transcribe, sendMessage, hints }
}

/** 一句有效说话 + 静音窗。电平交替：恒定电平的达标帧会被「严格平坦」判定
 * 当成恒定噪声丢弃（真实说话的达标帧天然有起伏） */
function speakTurn(device: FakeMic, level = 0.2): void {
  for (let i = 0; i < 10; i += 1) {
    device.emitFrames(i % 2 === 0 ? level : level * 0.6, 1)
  }
  device.emitFrames(QUIET, 16)
}

beforeEach(() => {
  localStorage.clear()
  h.configure.mockClear()
})

describe('灵敏度档位', () => {
  it('默认档位是「中」，未设置时会话按中档阈值分类', async () => {
    expect(getMicSensitivity()).toBe('medium')
    const hp = makeSession()
    await hp.session.start()
    // 0.025 低于中档阈值 0.03、高于高档阈值 0.012：中档下不算说话
    hp.device.emitFrames(0.025, 20)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('通话中从低切到高：阈值立即生效，同一电平的帧改判为说话', async () => {
    const hp = makeSession({ sensitivity: 'low' })
    await hp.session.start()
    // 0.02 低于低档阈值 0.08：静音帧
    hp.device.emitFrames(0.02, 30)
    expect(hp.transcribe).not.toHaveBeenCalled()

    // 切到高档（阈值 0.012）：同样的 0.02 从此帧起改判为说话；不重开麦克风。
    // 电平交替：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃
    const startedBefore = hp.device.started
    hp.session.setSensitivity('high')
    for (let i = 0; i < 10; i += 1) {
      hp.device.emitFrames(i % 2 === 0 ? 0.02 : 0.03, 1)
    }
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
    expect(hp.session.snapshot().state).toBe('thinking')
    expect(hp.device.started).toBe(startedBefore)
  })

  it('通话中从切到低档起，中档原本算说话的电平不再送识别', async () => {
    const hp = makeSession({ sensitivity: 'medium' })
    await hp.session.start()
    // 开麦后立刻切到低档（阈值 0.08）：0.05 在中档是说话帧，低档全是静音帧
    hp.session.setSensitivity('low')
    hp.device.emitFrames(0.05, 20)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })
})

describe('灵敏度偏好持久化', () => {
  it('写入 localStorage 并在读取时还原；非法值回退到中档', () => {
    setMicSensitivity('low')
    expect(localStorage.getItem('am.call.mic-sensitivity')).toBe('low')
    expect(getMicSensitivity()).toBe('low')

    localStorage.setItem('am.call.mic-sensitivity', 'bogus')
    expect(getMicSensitivity()).toBe('medium')
    localStorage.removeItem('am.call.mic-sensitivity')
    expect(getMicSensitivity()).toBe('medium')
  })

  it('下一次通话不显式传档位时沿用已保存的偏好', async () => {
    setMicSensitivity('low')
    // 0.05 在中档是说话帧、在低档（0.08）是静音帧：识别 0 次证明低档生效
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.05, 20)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })
})

describe('轻提示口径', () => {
  it('连续两段识别为空：额外提示一次调灵敏度；同条提示 30 秒内不重复弹', async () => {
    const hp = makeSession()
    hp.transcribe.mockImplementation(async () => '  ')
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.interrupt() // 回到聆听再说下一句
    await settle()
    speakTurn(hp.device)
    await settle()
    hp.session.interrupt()
    await settle()
    speakTurn(hp.device)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(3)
    // 三段都在 30 秒内发生：「没有听清」限频只弹第一次；「连续没听清」整通一次
    expect(hp.hints.filter((hint) => hint === 'emptyTranscript').length).toBe(1)
    expect(hp.hints.filter((hint) => hint === 'consecutiveEmpty').length).toBe(1)
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('成功识别会清零连续空识别的计数：不成对的空段不触发额外提示', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.transcribe.mockImplementationOnce(async () => '  ')
    speakTurn(hp.device) // 空 → emptyTranscript
    await settle()
    hp.session.interrupt() // 回到聆听再说下一句
    await settle()
    speakTurn(hp.device) // 成功 → 计数清零
    await settle()
    expect(hp.sendMessage).toHaveBeenCalledTimes(1)
    hp.session.interrupt()
    await settle()
    hp.transcribe.mockImplementationOnce(async () => '  ')
    speakTurn(hp.device) // 再空 → 计数 1，不到连续两段
    await settle()
    // 第二次为空距第一次不足 30 秒：限频不重复弹「没有听清」
    expect(hp.hints).toEqual(['emptyTranscript'])
    expect(hp.hints.filter((hint) => hint === 'consecutiveEmpty').length).toBe(0)
  })

  it('C5 稳定噪声在通话中切到更低档后：静音窗封段的纯噪声按稳定噪声丢弃', async () => {
    const hp = makeSession({ sensitivity: 'medium' })
    await hp.session.start()
    // 0.05 在中档是说话帧，第 302 帧切到低档（0.08）后改判为静音帧：静音窗
    // 封段。修复前封段直接送识别，15.9 秒纯噪声被整段送去识别
    await drainedEmit(hp.device, 0.05, 302)
    hp.session.setSensitivity('low')
    await drainedEmit(hp.device, 0.05, 20)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('C5c 按提示在噪声中途调低档位：已累积的纯噪声段同样被丢弃', async () => {
    const hp = makeSession({ sensitivity: 'medium' })
    await hp.session.start()
    // 修复前第 900 帧才调低时，已累积的 5.6 秒纯噪声被送去识别
    await drainedEmit(hp.device, 0.05, 902)
    hp.session.setSensitivity('low')
    await drainedEmit(hp.device, 0.05, 20)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('P3 谷值跌破阈值的轻声长句（静音窗路径）送识别、不提示', async () => {
    const hp = makeSession({ sensitivity: 'medium' })
    await hp.session.start()
    // 4 秒轻声长句，包络 0.02/0.05/0.07/0.075/0.07/0.05/0.035/0.02 循环：
    // 达标帧变异系数约 0.247（低于判定值），但达标帧只占这段的 75%——
    // 句内低谷（谷值跌破阈值又抬回）是说话的顿挫形态，不参与稳定噪声判定，
    // 照常送识别；修复前按变异系数整段丢弃，还反向提示「调低灵敏度」
    const envelope = [0.02, 0.05, 0.07, 0.075, 0.07, 0.05, 0.035, 0.02]
    for (let i = 0; i < 80; i += 1) {
      hp.device.emitFrames(envelope[i % envelope.length]!, 1)
    }
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('P3 同一段轻声长句换高档（阈值更低）照常送识别', async () => {
    const hp = makeSession({ sensitivity: 'high' })
    await hp.session.start()
    // 高档阈值 0.012：整段都是达标帧，变异系数约 0.43（含谷值帧）远超判定值，
    // 直接按长句送出——与中档下的修复互为对照
    const envelope = [0.02, 0.05, 0.07, 0.075, 0.07, 0.05, 0.035, 0.02]
    for (let i = 0; i < 80; i += 1) {
      hp.device.emitFrames(envelope[i % envelope.length]!, 1)
    }
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual([])
  })
})
