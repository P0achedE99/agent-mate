import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  CallSession,
  type CallEndReason,
  type CallHint,
  type CallSessionDeps,
  type CallSnapshot,
} from '@/lib/audio/call-session'
import type { AudioChunk, AudioDevice } from '@/lib/audio'
import { MicDeviceError } from '@/lib/audio'

/**
 * 语音通话状态机（G5）：断句（静音窗 / 太短 / 截断 / 稳定环境声上限）、轮替
 * 状态循环、打断、失败与重试、连续失败自动结束、结束释放，以及一批时序
 * 用例（申请期间结束、识别在途结束、思考早期打断、静音切换、朗读失败续播、
 * 旧流收尾晚到、句长从首帧起算）。设备 / 识别 / 发送 / 播放控制全部注入
 * 假实现，不真实调用按量计费的接口。灵敏度档位与提示口径的专门用例见
 * call-sensitivity.test.ts 与 voice-call-scene-matrix.test.ts。
 */

const h = vi.hoisted(() => ({
  configure: vi.fn(),
  /** 全局朗读状态的替身：会话在流收尾时会对账它的空闲与否 */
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
const LOUD = 0.5
/** 静音用非零极小值：全零电平会让「变异系数按稳定计」等分支失去区分度 */
const QUIET = 0.0005

/** 假麦克风设备：测试直接推帧（每帧恰好一块）；startGate 可挂住申请过程 */
class FakeMic implements AudioDevice {
  onChunk: ((chunk: AudioChunk) => void) | null = null
  started = 0
  stopped = 0
  startError: Error | null = null
  startGate: Promise<void> | null = null

  async start(onChunk: (chunk: AudioChunk) => void): Promise<void> {
    if (this.startGate) await this.startGate
    if (this.startError) {
      const error = this.startError
      this.startError = null
      throw error
    }
    this.onChunk = onChunk
    this.started += 1
  }

  async stop(): Promise<void> {
    this.onChunk = null
    this.stopped += 1
  }

  emitFrames(level: number, count: number): void {
    for (let i = 0; i < count; i += 1) {
      const samples = new Float32Array(FRAME_SAMPLES)
      if (level > 0) samples.fill(level)
      this.onChunk?.({ samples, sampleRate: 16000 })
    }
  }

  /** 交替推两种电平：模拟说话的起伏（恒定电平会被判成稳定环境声） */
  emitAlternating(high: number, low: number, pairs: number): void {
    for (let i = 0; i < pairs; i += 1) {
      this.emitFrames(high, 1)
      this.emitFrames(low, 1)
    }
  }
}

interface Harness {
  session: CallSession
  device: FakeMic
  snapshots: CallSnapshot[]
  transcribe: ReturnType<typeof vi.fn>
  sendMessage: ReturnType<typeof vi.fn>
  stopGeneration: ReturnType<typeof vi.fn>
  stopPlayback: ReturnType<typeof vi.fn>
  retryPlayback: ReturnType<typeof vi.fn>
  ended: CallEndReason[]
  hints: CallHint[]
}

function makeSession(
  overrides: Partial<CallSessionDeps> = {},
  callbacks: { onHint?: (hint: CallHint) => void } = {},
): Harness {
  const device = new FakeMic()
  const snapshots: CallSnapshot[] = []
  const transcribe = vi.fn(async () => '帮我看天气')
  const sendMessage = vi.fn(() => true)
  const stopGeneration = vi.fn()
  const stopPlayback = vi.fn()
  const retryPlayback = vi.fn()
  const ended: CallEndReason[] = []
  const hints: CallHint[] = []
  const session = new CallSession(
    {
      device,
      transcribe,
      sendMessage,
      stopGeneration,
      stopPlayback,
      retryPlayback,
      ...overrides,
    },
    {
      onChange: (snapshot) => snapshots.push(snapshot),
      onEnded: (reason) => ended.push(reason),
      onHint: (hint) => hints.push(hint),
      ...callbacks,
    },
  )
  return {
    session,
    device,
    snapshots,
    transcribe,
    sendMessage,
    stopGeneration,
    stopPlayback,
    retryPlayback,
    ended,
    hints,
  }
}

/** 等一拍：finalize / 重试链条全是微任务，一个宏任务足够排干 */
async function settle(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0))
}

/**
 * 逐帧推并排干微任务：封段 / 丢弃 / 重开麦克风是异步链条，同步连推会让
 * 20 秒上限之后的帧落在已停的录音机上被丢掉——长场景（多周期）必须逐帧
 * 排干，重开的录音机才接得住后续帧。
 */
const MICRO_DRAINS = 8

async function drainMicro(): Promise<void> {
  for (let i = 0; i < MICRO_DRAINS; i += 1) await Promise.resolve()
}

async function drainedEmit(device: FakeMic, level: number, count: number): Promise<void> {
  for (let i = 0; i < count; i += 1) {
    device.emitFrames(level, 1)
    await drainMicro()
  }
}

/** 逐帧交替推两种电平（说话 / 方波噪声的起伏形态），每帧排干微任务 */
async function drainedAlternating(
  device: FakeMic,
  high: number,
  low: number,
  count: number,
): Promise<void> {
  for (let i = 0; i < count; i += 1) {
    device.emitFrames(i % 2 === 0 ? high : low, 1)
    await drainMicro()
  }
}

/**
 * 一句有效说话（约 500ms）+ 静音窗（0.8s）：触发说完。电平交替——恒定电平的
 * 达标帧会被「严格平坦」判定当成恒定噪声丢弃（真实说话的达标帧天然有起伏）
 */
function speakTurn(device: FakeMic, loudFrames = 10): void {
  device.emitAlternating(LOUD, 0.25, Math.ceil(loudFrames / 2))
  device.emitFrames(QUIET, 16)
}

beforeEach(() => {
  // 灵敏度偏好跨用例隔离：默认档（中）的用例不得读到别的用例写下的档位
  localStorage.clear()
  h.configure.mockClear()
  h.playback.messageId = null
  h.playback.kind = null
  h.playback.status = 'idle'
})

describe('CallSession：轮替循环', () => {
  it('完整循环：聆听 → 说完 → 识别 → 发送 → 思考 → 播报 → 播完 → 聆听', async () => {
    const hp = makeSession()
    await hp.session.start()
    expect(hp.session.snapshot().state).toBe('listening')
    // 进通话先停掉在播朗读，并强制开启跟随
    expect(hp.stopPlayback).toHaveBeenCalledTimes(1)
    expect(h.configure).toHaveBeenCalled()

    speakTurn(hp.device)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
    expect(hp.session.snapshot().state).toBe('thinking')
    expect(hp.session.snapshot().userText).toBe('帮我看天气')

    hp.session.notifyFirstDelta('a-1')
    expect(hp.session.snapshot().state).toBe('speaking')
    hp.session.notifyAssistantDelta('a-1', '今天晴。')
    expect(hp.session.snapshot().assistantText).toBe('今天晴。')

    // 生成收尾但朗读还在播：保持播报态
    h.playback.messageId = 'a-new'
    h.playback.kind = 'stream'
    h.playback.status = 'speaking'
    hp.session.notifyStreamDone('a-1', 'stop')
    expect(hp.session.snapshot().state).toBe('speaking')
    // 朗读队列播完（全局会话回到空闲）：回到聆听并重新开始录音
    h.playback.status = 'idle'
    h.playback.messageId = null
    h.playback.kind = null
    hp.session.notifyPlaybackFinished()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(2)
  })

  it('收尾时朗读已空闲：不等「播完」通知立即回聆听', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-1')
    expect(hp.session.snapshot().state).toBe('speaking')
    hp.session.notifyStreamDone('a-1', 'stop')
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(2)
  })

  it('静音判定按时间窗：15 帧静音不封段，第 16 帧触发', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 电平交替：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃
    hp.device.emitAlternating(LOUD, 0.2, 5)
    // 开麦保护吃掉开头的 2 帧说话帧（不分类），静音窗从说完开始照常计
    hp.device.emitFrames(QUIET, 15)
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.transcribe).not.toHaveBeenCalled()
    hp.device.emitFrames(QUIET, 1)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('说话帧太少（< 200ms）静默丢弃：不识别不发送、无提示，回到聆听', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 先推几帧静音：说话帧脱离开麦保护窗的保护计帧；开麦保护吃掉 2 帧后
    // 这 3 帧说话 < 4 帧（200ms）下限
    hp.device.emitFrames(QUIET, 10)
    hp.device.emitFrames(LOUD, 3)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure).toBeNull()
    expect(hp.device.started).toBe(2)
  })

  it('说话帧恰好达到下限（200ms）：正常送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 开麦保护吃掉 2 帧：剩 4 帧说话 = 200ms，恰好达到下限
    hp.device.emitFrames(LOUD, 6)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('整段静音忽略：到单句上限也不会送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(QUIET, 400) // 20 秒静音
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('最长一句 20 秒自动截断送识别（电平有起伏，达到长句口径）', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 恒定电平的 20 秒会被判成稳定环境声丢弃：说话的电平天然起伏，
    // 变异系数达到长句口径才按截断送出前 20 秒（开麦保护吃掉前 2 帧，
    // 所以要多推 2 帧才凑得满 20 秒的句长上限）
    hp.device.emitAlternating(0.5, 0.1, 201)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('识别为空按没说话处理：回到聆听，不留失败痕迹', async () => {
    const hp = makeSession({ transcribe: async () => '   ' })
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure).toBeNull()
  })
})

describe('CallSession：打断', () => {
  it('播报中打断：停止生成与朗读 → 回到聆听；旧流收尾被丢弃', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-1')
    expect(hp.session.snapshot().state).toBe('speaking')

    hp.session.interrupt()
    expect(hp.stopPlayback).toHaveBeenCalledTimes(2) // 进通话一次 + 打断一次
    expect(hp.stopGeneration).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('listening')
    const startedAfterInterrupt = hp.device.started
    expect(startedAfterInterrupt).toBe(2)

    // 被打断那轮的收尾事件随后到达：只吞掉，不再触发新一轮聆听
    hp.session.notifyStreamDone('a-1', 'cancelled')
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(startedAfterInterrupt)
  })

  it('字幕只跟活跃流：旧消息 ID 的增量被忽略', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-1')
    hp.session.notifyAssistantDelta('a-old', '旧流内容')
    expect(hp.session.snapshot().assistantText).toBe('')
    hp.session.notifyAssistantDelta('a-1', '新内容')
    expect(hp.session.snapshot().assistantText).toBe('新内容')
  })

  it('聆听 / 思考外的状态打断是空操作', () => {
    const hp = makeSession()
    hp.session.interrupt()
    expect(hp.stopGeneration).not.toHaveBeenCalled()
    expect(hp.stopPlayback).not.toHaveBeenCalled()
  })
})

describe('CallSession：失败与重试', () => {
  it('识别失败：提示并回到聆听，重试复用原录音', async () => {
    const hp = makeSession()
    hp.transcribe.mockRejectedValueOnce(new Error('boom'))
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure?.kind).toBe('transcribe')
    expect(hp.transcribe).toHaveBeenCalledTimes(1)

    await hp.session.retryLastFailure()
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(2)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
    expect(hp.session.snapshot().state).toBe('thinking')
    expect(hp.session.snapshot().failure).toBeNull()
  })

  it('发送失败：回到聆听可重发；重发成功回到思考', async () => {
    const hp = makeSession()
    hp.sendMessage.mockReturnValueOnce(false)
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure?.kind).toBe('send')

    await hp.session.retryLastFailure()
    await settle()
    expect(hp.sendMessage).toHaveBeenCalledTimes(2)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('朗读失败：先停掉失败会话再回聆听；重试以播报态整段重读', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    h.playback.messageId = 'a-1'
    h.playback.kind = 'stream'
    h.playback.status = 'speaking'
    hp.session.notifyFirstDelta('a-1')
    hp.session.notifyAssistantDelta('a-1', '今天晴。')
    hp.session.notifyStreamDone('a-1', 'stop')
    // 收尾但朗读仍在播：保持播报态
    expect(hp.session.snapshot().state).toBe('speaking')

    hp.session.notifyPlaybackError(new Error('429'))
    // 失败会话先被停掉（进通话一次 + 失败一次），外放残声不进麦克风
    expect(hp.stopPlayback).toHaveBeenCalledTimes(2)
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure?.kind).toBe('speak')

    await hp.session.retryLastFailure()
    // 重试是通话自己的播报态整段重读：关麦 → 播报态 → 交注入方重新朗读
    expect(hp.session.snapshot().state).toBe('speaking')
    expect(hp.retryPlayback).toHaveBeenCalledWith('今天晴。')

    // 重新朗读播完：回聆听并重开麦克风
    const started = hp.device.started
    hp.session.notifyPlaybackFinished()
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(started + 1)
  })

  it('朗读失败先于生成收尾：收尾仍记账、增量继续累积，重试播完后回聆听', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    h.playback.messageId = 'a-1'
    h.playback.kind = 'stream'
    h.playback.status = 'speaking'
    hp.session.notifyFirstDelta('a-1')
    hp.session.notifyAssistantDelta('a-1', '今天')
    // 合成接口在回答生成中途失败（429 / 断网）：回到聆听，失败可重试
    hp.session.notifyPlaybackError(new Error('429'))
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().failure?.kind).toBe('speak')

    // 此后的增量照常累积：字幕跟到完整正文（修复前冻结在失败那一刻）
    hp.session.notifyAssistantDelta('a-1', '今天晴。')
    expect(hp.session.snapshot().assistantText).toBe('今天晴。')

    // 生成收尾在聆听态到达：只记账不改状态、不重复重启麦克风
    const started = hp.device.started
    hp.session.notifyStreamDone('a-1', 'stop')
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(started)

    // 重试上一句：以通话自己的播报态整段重读
    await hp.session.retryLastFailure()
    expect(hp.session.snapshot().state).toBe('speaking')
    expect(hp.retryPlayback).toHaveBeenCalledWith('今天晴。')

    // 音频播完：回聆听并重开麦克风（修复前 streamDone 为假，卡在播报态）
    hp.session.notifyPlaybackFinished()
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(started + 1)
  })

  it('连续失败三次自动结束通话', async () => {
    const hp = makeSession({ transcribe: async () => Promise.reject(new Error('boom')) })
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().failure?.kind).toBe('transcribe')
    await hp.session.retryLastFailure()
    await settle()
    await hp.session.retryLastFailure()
    await settle()
    expect(hp.session.snapshot().state).toBe('ended')
    expect(hp.session.snapshot().endReason).toBe('failures')
    expect(hp.ended).toEqual(['failures'])
  })

  it('失败后新一轮成功会清零失败计数', async () => {
    const hp = makeSession()
    hp.transcribe.mockRejectedValueOnce(new Error('boom'))
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().failure?.kind).toBe('transcribe')
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('thinking')
    expect(hp.session.snapshot().failure).toBeNull()

    // 计数清零断言（行为面）：重置后再失败两次也只按 2 次计，不触发自动结束
    hp.transcribe.mockRejectedValue(new Error('boom'))
    hp.session.interrupt()
    expect(hp.session.snapshot().state).toBe('listening')
    speakTurn(hp.device)
    await settle()
    await hp.session.retryLastFailure()
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().endReason).toBeNull()
    expect(hp.ended).toEqual([])
  })
})

describe('CallSession：静音 / 结束 / 麦克风', () => {
  it('静音暂停麦克风、取消静音恢复聆听', async () => {
    const hp = makeSession()
    await hp.session.start()
    await hp.session.setMuted(true)
    expect(hp.session.snapshot().muted).toBe(true)
    expect(hp.device.stopped).toBe(1)
    const startedBefore = hp.device.started
    hp.device.emitFrames(LOUD, 10) // 静音期间推帧也不产生封段
    await hp.session.setMuted(false)
    expect(hp.device.started).toBe(startedBefore + 1)
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('结束通话：释放麦克风、停止朗读、还原朗读偏好', async () => {
    const hp = makeSession()
    await hp.session.start()
    await hp.session.end('user')
    expect(hp.session.snapshot().state).toBe('ended')
    expect(hp.session.snapshot().endReason).toBe('user')
    expect(hp.device.stopped).toBe(1)
    expect(hp.stopPlayback).toHaveBeenCalledTimes(2) // 进通话一次 + 结束一次
    expect(h.configure).toHaveBeenCalledTimes(2) // 强制开启 + 还原
    expect(hp.ended).toEqual(['user'])
  })

  it('重复结束是空操作', async () => {
    const hp = makeSession()
    await hp.session.start()
    await hp.session.end('user')
    const stopped = hp.device.stopped
    await hp.session.end('user')
    expect(hp.device.stopped).toBe(stopped)
    expect(hp.ended).toEqual(['user'])
  })

  it('麦克风打开失败：立即结束通话并带上原因', async () => {
    const hp = makeSession()
    hp.device.startError = new MicDeviceError('denied')
    await hp.session.start()
    expect(hp.session.snapshot().state).toBe('ended')
    expect(hp.session.snapshot().endReason).toBe('mic')
    expect(hp.session.snapshot().micError).toBeInstanceOf(MicDeviceError)
    expect(hp.ended).toEqual(['mic'])
  })

  it('中途重启麦克风失败：结束通话', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-1')
    // 收尾时朗读已空闲（替身默认 idle）：回聆听重启麦克风即失败
    hp.device.startError = new MicDeviceError('busy')
    hp.session.notifyStreamDone('a-1', 'stop')
    await settle()
    expect(hp.session.snapshot().state).toBe('ended')
    expect(hp.session.snapshot().endReason).toBe('mic')
  })

  it('申请麦克风期间结束：落地的 start 走取消路径，设备立即释放', async () => {
    const hp = makeSession()
    let release!: () => void
    hp.device.startGate = new Promise<void>((resolve) => (release = resolve))
    const starting = hp.session.start()
    await settle()
    expect(hp.session.snapshot().state).toBe('requesting')

    const ending = hp.session.end('user')
    release()
    await Promise.all([starting, ending])
    await settle()
    expect(hp.session.snapshot().state).toBe('ended')
    // 落地的 start 发现代数已变：自己关掉刚打开的设备，不进入录音态
    expect(hp.device.started).toBe(1)
    expect(hp.device.onChunk).toBeNull()
    expect(hp.device.stopped).toBeGreaterThan(0)
    expect(hp.ended).toEqual(['user'])
  })
})

describe('CallSession：断句阈值与上限', () => {
  it('起音前的静音帧不计入本句：句长自首个说话帧起算', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(QUIET, 4)
    // 电平交替：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃
    hp.device.emitAlternating(0.16, 0.08, 5)
    hp.device.emitFrames(QUIET, 15)
    expect(hp.transcribe).not.toHaveBeenCalled()
    hp.device.emitFrames(QUIET, 1)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().speechMs).toBe(500) // 10 帧说话；起音前静音不计入
  })

  it('开麦首帧爆点不计成说话：纯静音不提示不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.3, 1)
    hp.device.emitFrames(QUIET, 40)
    await settle()
    expect(hp.hints).toEqual([])
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('开麦保护后的单帧 / 两帧爆点按「说话帧太少」静默丢弃：不提示不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(QUIET, 3)
    hp.device.emitFrames(0.3, 1) // 第 4 帧单帧爆点
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.hints).toEqual([])
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('低于阈值的持续噪声 60 秒不送识别：说话脉冲正常封段', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 60 秒持续噪声（RMS 0.02，低于中档阈值 0.03、远低于说话电平 0.05–0.3）
    hp.device.emitFrames(0.02, 1200)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')

    // 说话脉冲（0.2/0.12 高于阈值、带起伏）：正常封段送识别
    hp.device.emitAlternating(0.2, 0.12, 5)
    hp.device.emitFrames(0.02, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('恒定噪声高于阈值：多个 20 秒周期都跑满，按稳定环境声丢弃且整通只提示一次', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 中档阈值 0.03：0.05 的持续噪声全程被当成「说话」，20 秒上限处按变异
    // 系数判成稳定环境声丢弃（修复前这类噪声会被循环送识别）。逐帧排干
    // 微任务：60 秒 = 3 个上限周期，每个周期都重开一次麦克风
    await drainedEmit(hp.device, 0.05, 1212)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
    // 初始开麦 + 3 次周期丢弃后的重开：后两个周期不是空转
    expect(hp.device.started).toBeGreaterThanOrEqual(4)
  })

  it('说完后的低电平环境声立即计入静音窗封段：不等 20 秒上限', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 说话 1 秒，电平交替：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃
    hp.device.emitAlternating(0.2, 0.1, 10)
    hp.device.emitFrames(0.02, 15)
    expect(hp.transcribe).not.toHaveBeenCalled()
    hp.device.emitFrames(0.02, 1)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('起音回落（前几帧忽高忽低）不吞话头：整句照常识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.04, 1)
    hp.device.emitFrames(0.07, 1)
    hp.device.emitFrames(0.045, 1)
    hp.device.emitFrames(0.12, 1)
    hp.device.emitFrames(0.1, 1)
    hp.device.emitFrames(0.14, 1)
    hp.device.emitFrames(0.1, 20)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual([])
  })

  it('没开口之前整段低于阈值但过半：不提示「声音偏小」（修复前 1 秒就误报）', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 0.02 低于中档阈值 0.03、高于一半（0.015）：但本通电话从未送出过识别，
    // 分不清「没说话」和「说话听不见」，不提示（修复前按帧置位开口证据，
    // 通话开始 1 秒就弹「声音偏小」）
    hp.device.emitFrames(0.02, 40)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.hints).toEqual([])
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('开口之后再整段听不见：累计 1 秒提示一次「声音偏小」', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 先正常说一句（送出识别）：之后电平整段落到阈值下方但过半，
    // 才是「之前能听见、现在听不见」
    speakTurn(hp.device)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    hp.session.interrupt()
    await settle()
    hp.device.emitFrames(0.02, 40)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.hints).toEqual(['quietVoice'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('远低于阈值（不足一半）的微弱电平不提示：不算「声音偏小」的说话', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.01, 40) // 0.01 < 0.03 的一半
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.hints).toEqual([])
    expect(hp.transcribe).not.toHaveBeenCalled()
  })

  it('低灵敏度档位：低于阈值的可闻声不算说话，高于阈值的正常封段', async () => {
    const hp = makeSession({ sensitivity: 'low' })
    await hp.session.start()
    hp.device.emitFrames(0.05, 20) // 低于低档阈值 0.08：不算说话
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')

    // 电平交替：恒定电平的达标帧会被「严格平坦」判定当成恒定噪声丢弃
    hp.device.emitAlternating(0.2, 0.12, 5) // 高于阈值：正常说话
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('识别为空给出一次轻提示；说话帧太少不再有「太短」提示', async () => {
    const empty = makeSession({ transcribe: async () => '   ' })
    await empty.session.start()
    speakTurn(empty.device)
    await settle()
    expect(empty.hints).toEqual(['emptyTranscript'])
    expect(empty.sendMessage).not.toHaveBeenCalled()

    const short = makeSession()
    await short.session.start()
    // 先推静音让说话帧脱离开麦保护窗的保护计帧：开麦保护吃 2 帧，剩 3 帧 < 下限
    short.device.emitFrames(QUIET, 10)
    short.device.emitFrames(LOUD, 3)
    short.device.emitFrames(QUIET, 16)
    await settle()
    expect(short.hints).toEqual([])
    expect(short.transcribe).not.toHaveBeenCalled()
  })
})

describe('CallSession：时序用例', () => {
  it('识别在途时结束：不发送识别文字，识别请求被中止', async () => {
    const seen: AbortSignal[] = []
    let release!: () => void
    const gate = new Promise<void>((resolve) => (release = resolve))
    const hp = makeSession({
      transcribe: (_blob, signal) => {
        seen.push(signal)
        return gate.then(() => '帮我看天气')
      },
    })
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('transcribing')

    void hp.session.end('user')
    release()
    await settle()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('ended')
    // 会话在结束时中止在途识别（signal 透传）
    expect(seen[0]?.aborted).toBe(true)
  })

  it('思考早期打断（message.start 未到）：回聆听，随后到达的首个增量被忽略', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('thinking')
    expect(hp.stopGeneration).not.toHaveBeenCalled()

    hp.session.interrupt()
    expect(hp.stopGeneration).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('listening')
    const started = hp.device.started

    // 晚到的首个正文增量不再把会话拉回播报态（视图侧负责不启动跟随）
    hp.session.notifyFirstDelta('a-1')
    hp.session.notifyAssistantDelta('a-1', '迟到的回答')
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().assistantText).toBe('')
    expect(hp.device.started).toBe(started)
  })

  it('静音再取消静音：清掉静音前的半句计数，取消静音后的纯静音不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(LOUD, 10)
    await hp.session.setMuted(true)
    await hp.session.setMuted(false)
    // ≥18 帧：开麦保护 2 帧不参与分类，静音窗要 16 帧——帧数不够时回退
    // clearTurnCounters 也照样过不了静音窗，用例就被架空了
    hp.device.emitFrames(QUIET, 30)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('静音期间重试上一句是空操作', async () => {
    const hp = makeSession()
    hp.transcribe.mockRejectedValueOnce(new Error('boom'))
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().failure?.kind).toBe('transcribe')
    await hp.session.setMuted(true)
    const started = hp.device.started
    await hp.session.retryLastFailure()
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.device.started).toBe(started)
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('两次打断后旧流收尾在新一轮进行中到达：按集合对账互不污染', async () => {
    const hp = makeSession()
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-1')
    expect(hp.session.snapshot().state).toBe('speaking')
    hp.session.interrupt() // ignored = {a-1}
    await settle()

    speakTurn(hp.device)
    await settle()
    hp.session.notifyFirstDelta('a-2')
    expect(hp.session.snapshot().state).toBe('speaking')
    hp.session.interrupt() // ignored = {a-1, a-2}
    await settle()

    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('thinking')
    // 旧流 a-1 的收尾在第三轮思考中到达：吞掉，不打断新一轮
    hp.session.notifyStreamDone('a-1', 'cancelled')
    expect(hp.session.snapshot().state).toBe('thinking')

    hp.session.notifyFirstDelta('a-3')
    hp.session.notifyAssistantDelta('a-3', '第三轮回答')
    expect(hp.session.snapshot().assistantText).toBe('第三轮回答')
    // a-2 的旧收尾在 a-3 播报中到达：同样吞掉
    hp.session.notifyStreamDone('a-2', 'cancelled')
    expect(hp.session.snapshot().state).toBe('speaking')
    expect(hp.session.snapshot().assistantText).toBe('第三轮回答')
  })

  it('单句上限自首个说话帧起算：先静音后说话不在 20 秒总时长处截断', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(QUIET, 600) // 先 30 秒纯静音
    expect(hp.transcribe).not.toHaveBeenCalled()
    // 纯静音不按 20 秒句长上限重开麦克风（重启空窗会吞掉话头）
    expect(hp.device.started).toBe(1)
    // 10 秒有起伏的说话（恒定电平的整句会被稳定噪声判定丢弃）
    hp.device.emitAlternating(0.25, 0.1, 100)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('长时间纯静音到达长上限：丢弃缓冲重开麦克风，重开后照常识别', async () => {
    const hp = makeSession({ maxHoldMs: 2000 })
    await hp.session.start()
    hp.device.emitFrames(QUIET, 52) // 开麦保护 2 帧 + 2 秒纯静音（保护帧不参与分类）
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.device.started).toBe(2)
    speakTurn(hp.device)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('开麦即说（2 秒连续）不被开麦保护吞掉：整句送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 开麦保护只丢分类不丢录音：被保护的 2 帧仍录进缓冲。电平要有起伏——
    // 恒定电平的 2 秒整句会被静音窗路径的稳定噪声判定丢弃
    hp.device.emitAlternating(0.2, 0.1, 21)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('取消静音后立刻开口，不丢话头', async () => {
    const hp = makeSession()
    await hp.session.start()
    await hp.session.setMuted(true)
    await hp.session.setMuted(false)
    // 取消静音重新开麦：立刻开口的起音帧被保护帧吃掉的只有分类，录音完整
    hp.device.emitAlternating(0.2, 0.1, 21)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledTimes(1)
  })

  it('软起音的短句开麦即说，说话帧达到下限即送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 开麦保护吃掉起音 2 帧后剩 7 帧说话 ≥ 4 帧（200ms）下限
    hp.device.emitFrames(0.06, 1)
    hp.device.emitFrames(0.1, 1)
    hp.device.emitFrames(0.15, 7)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.hints).toEqual([])
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
  })
})

describe('CallSession：失败计数口径', () => {
  it('朗读失败后生成期间继续说话：busy 拒绝不计入连续失败，通话不被提前自动结束', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 第一轮：发送成功、朗读失败（连续失败 1）
    speakTurn(hp.device)
    await settle()
    h.playback.messageId = 'a-1'
    h.playback.kind = 'stream'
    h.playback.status = 'speaking'
    hp.session.notifyFirstDelta('a-1')
    hp.session.notifyPlaybackError(new Error('429'))
    expect(hp.session.snapshot().failure?.kind).toBe('speak')
    // 等麦克风重启落地再说下一句（真实场景的时序）
    await settle()

    // 生成还在跑时又说一句：sendMessage 因生成中拒绝
    hp.sendMessage.mockReturnValue(false)
    speakTurn(hp.device)
    await settle()
    // 失败类别换成 send、回到聆听可重试，但计数仍是 1
    expect(hp.session.snapshot().failure?.kind).toBe('send')
    expect(hp.session.snapshot().state).toBe('listening')
    await settle()

    // 再遇一次真实失败：计数到 2（修复前 busy 拒绝已推到 2，这里直接到 3 自动结束）
    hp.transcribe.mockRejectedValue(new Error('boom'))
    speakTurn(hp.device)
    await settle()
    expect(hp.session.snapshot().state).toBe('listening')
    expect(hp.session.snapshot().endReason).toBeNull()
    expect(hp.ended).toEqual([])
  })
})

describe('复审修复回归：稳定噪声判定与提示口径', () => {
  it('C6 静音窗封段的稳定环境声：10 秒噪声 + 1 秒安静循环 12 次不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 修复前只有 20 秒上限路径做变异系数判定：每段 11 秒在静音窗封段后
    // 直接送识别，150 秒能送出 12 次稳定噪声
    for (let cycle = 0; cycle < 12; cycle += 1) {
      await drainedEmit(hp.device, 0.1, 200) // 10 秒稳定噪声（每帧都算说话）
      await drainedEmit(hp.device, QUIET, 20) // 1 秒安静：静音窗封段
    }
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('C1 噪声不低于阈值且说话电平不足（低档 0.1 / 0.15）：按稳定噪声丢弃并提示', async () => {
    const hp = makeSession({ sensitivity: 'low' })
    await hp.session.start()
    // 说话 0.15 不到噪声 0.1 的 1.7 倍，整段变异系数低于判定值：不送识别。
    // 修复前在低档反复丢弃还提示「调低灵敏度」——档位已是最低
    await drainedAlternating(hp.device, 0.15, 0.1, 420)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('C4a 中档下噪声 0.05 与说话 0.07 交替：起伏不足按稳定噪声丢弃并提示', async () => {
    const hp = makeSession()
    await hp.session.start()
    await drainedAlternating(hp.device, 0.07, 0.05, 420)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
  })

  it('C3 上限送出的长句提示一次「建议调低灵敏度」', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 0.2 的说话与 0.06 的噪声交替：起伏足够（变异系数约 0.54），按长句截断
    // 送出。修复前走到上限才送出的段没有任何提示，用户不知道该调档位
    await drainedAlternating(hp.device, 0.2, 0.06, 410)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual(['capSubmitted'])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('D1 安静环境误选低档：开口之后声音落到过半不及阈值的电平带，提示一次「声音偏小」', async () => {
    const hp = makeSession({ sensitivity: 'low' })
    await hp.session.start()
    // 先正常说一句（0.5 高于低档阈值 0.08，送出识别），随后声音变小：
    // 0.05 低于低档阈值 0.08、高于一半（0.04），累计 1 秒提示调高灵敏度
    speakTurn(hp.device)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    hp.session.interrupt()
    await settle()
    hp.device.emitFrames(0.05, 40)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual(['quietVoice'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('F4 稳定噪声里的瞬态不击穿判定：截尾按帧数封顶去掉瞬态帧后照常丢弃', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 0.1 的平稳噪声 20 秒里插 2 帧 0.5：修复前整段变异系数被瞬态抬过判定值，
    // 20.1 秒整段送识别；截尾只去掉比第 6 高帧更高的瞬态帧，瞬态不在统计里
    for (let i = 0; i < 402; i += 1) {
      hp.device.emitFrames(i === 100 || i === 300 ? 0.5 : 0.1, 1)
      await drainMicro()
    }
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
  })

  it('F5 单帧瞬态同样不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.1, 401)
    hp.device.emitFrames(0.5, 1)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
  })

  it('P2 稳定噪声里的 1 秒短句（上限路径）送识别（修复前被比例截尾整句吞掉）', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 0.1 的平稳噪声里 1 秒 0.3 的说话：修复前按段长比例截尾（20 秒段去掉最高
    // 的 5% = 20 帧）把 20 帧短句全部截进统计外，整段变异系数为 0 被当稳定噪声
    // 丢弃；改为按帧数封顶且只截孤立瞬态后，短句的持续电平平台参与统计，
    // 变异系数远超判定值，照常送识别
    hp.device.emitFrames(0.1, 382)
    hp.device.emitFrames(0.3, 20)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual(['capSubmitted'])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('P2 稳定噪声里的 0.3 秒短句（静音窗路径）送识别（修复前被截尾吞掉）', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 5 秒 0.1 平稳噪声 + 0.3 秒 0.3 说话 + 安静：106 个达标帧按旧比例截尾
    // 恰好截掉 5 帧短句里的 5 帧，变异系数跌回判定值之下被丢弃；瞬态式截尾
    // 不再截持续平台，短句送识别
    hp.device.emitFrames(0.1, 102)
    hp.device.emitFrames(0.3, 6)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('P2 恒定噪声 1.5 秒 + 安静的循环：短段严格平坦判定丢弃，0 次识别不提示', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 每段 30 个恒定达标帧（低于变异系数判定的 40 帧门槛，修复前直接送识别，
    // 周期性的提示音 / 蜂鸣会整通电话循环计费）；严格平坦判定后按恒定噪声
    // 静默丢弃——短段很常见，不提示
    for (let cycle = 0; cycle < 10; cycle += 1) {
      await drainedEmit(hp.device, 0.1, 30)
      await drainedEmit(hp.device, QUIET, 16)
    }
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('P2 同样时长的真实短句（达标帧有起伏）照常送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 与上一条同长（1.5 秒）但电平形态是说话（0.08/0.12/0.2/0.15 交替）：
    // 变异系数远高于严格平坦判定值，不被误丢（计费红线的对照面）
    const levels = [0.08, 0.12, 0.2, 0.15]
    for (let i = 0; i < 30; i += 1) {
      hp.device.emitFrames(levels[i % levels.length]!, 1)
    }
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('P2 0.25 秒恒定爆点循环（间隔不足静音窗）：并成一段按稳定噪声丢弃', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 每 0.5 秒一次 5 帧恒定爆点、间隔 10 帧安静：静音窗永不满足，整通并成
    // 20 秒段到上限按变异系数（恒定为 0）丢弃，不循环送识别
    for (let i = 0; i < 80; i += 1) {
      await drainedEmit(hp.device, 0.3, 5)
      await drainedEmit(hp.device, QUIET, 10)
    }
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('F7 跨阈值交替的噪声只统计达标帧：变异系数为 0，150 秒不送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 0.02↔0.04 交替（中档阈值 0.03）：达标帧全是 0.04，变异系数为 0。
    // 修复前统计句内全部帧、注释却写「只统计说话中的帧」，口径不一致
    await drainedAlternating(hp.device, 0.04, 0.02, 3020)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
    expect(hp.session.snapshot().state).toBe('listening')
    // 150 秒 = 7 个上限周期：每个周期都在丢弃路径上重开麦克风
    expect(hp.device.started).toBeGreaterThanOrEqual(8)
  })

  it('E4 变异系数恰好压线的长句（0.15/0.25）不被浮点误差丢弃', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 25 秒长句电平 0.15/0.25 交替：变异系数恰好压在判定值上，比较时留了
    // 相对余量，浮点累加的误差不再决定一句话的去留
    await drainedAlternating(hp.device, 0.25, 0.15, 500)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.hints).toEqual(['capSubmitted'])
    expect(hp.session.snapshot().state).toBe('thinking')
  })

  it('E4e 低起伏长音（0.18/0.22）按稳定噪声丢弃并提示环境声', async () => {
    const hp = makeSession()
    await hp.session.start()
    await drainedAlternating(hp.device, 0.22, 0.18, 500)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual(['noisyEnvironment'])
  })

  it('A1 「没有听清」提示限频：连续 7 段为空只弹一次', async () => {
    const hints: CallHint[] = []
    const hp = makeSession({}, { onHint: (hint) => hints.push(hint) })
    hp.transcribe.mockImplementation(async () => '  ')
    await hp.session.start()
    for (let i = 0; i < 7; i += 1) {
      speakTurn(hp.device)
      await settle()
    }
    expect(hp.transcribe).toHaveBeenCalledTimes(7)
    // 修复前不限频，150 秒能弹 7 次；同一条提示 30 秒内不重复
    expect(hints.filter((hint) => hint === 'emptyTranscript').length).toBe(1)
    expect(hints.filter((hint) => hint === 'consecutiveEmpty').length).toBe(1)
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('「没有听清」提示超过 30 秒后可再次弹出（注入时钟）', async () => {
    let now = 0
    const hints: CallHint[] = []
    const hp = makeSession({ clock: { now: () => now } }, { onHint: (hint) => hints.push(hint) })
    hp.transcribe.mockImplementation(async () => '  ')
    await hp.session.start()
    speakTurn(hp.device)
    await settle()
    now = 10_000 // 30 秒窗口内：不重复
    speakTurn(hp.device)
    await settle()
    now = 31_000 // 窗口已过：允许再弹
    speakTurn(hp.device)
    await settle()
    expect(hints.filter((hint) => hint === 'emptyTranscript').length).toBe(2)
    expect(hints.filter((hint) => hint === 'consecutiveEmpty').length).toBe(1)
  })

  it('H1 取消静音后立刻应答 200ms：保护窗里的达标帧按 1 帧计，整段送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    await hp.session.setMuted(true)
    await hp.session.setMuted(false)
    // 前 2 帧落在开麦保护窗里：免于分类但按 1 帧计入最小段判定，
    // 加上后面分类的 2 帧 = 4 帧 ≥ 200ms 下限（录音含全部 4 帧，话头不丢）
    hp.device.emitFrames(0.15, 4)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
    expect(hp.sendMessage).toHaveBeenCalledWith('帮我看天气')
  })

  it('K5 开麦爆点后紧接说话（第 1 帧起 4 帧）：保护窗计帧送识别', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(0.3, 1) // 第 0 帧爆点被开麦保护吃掉
    // 第 1 帧也被保护吃掉：保护窗里 2 帧达标 + 分类 3 帧 = 5 帧 ≥ 下限
    hp.device.emitFrames(0.15, 4)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(1)
  })

  it('中间隔着静音帧的两帧爆点仍静默丢弃', async () => {
    const hp = makeSession()
    await hp.session.start()
    hp.device.emitFrames(QUIET, 6)
    hp.device.emitFrames(0.2, 2) // 两帧爆点：达不到 200ms 最小段下限
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual([])
  })

  it('P3 开麦后第 3–4 帧的两帧爆点不再送识别（修复前按放宽计帧送出）', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 前两帧安静落在开麦保护窗里（不计帧），紧随的两帧 0.3 爆点只按 2 帧计
    // （修复后不再翻倍）：达不到 200ms 下限，静默丢弃
    hp.device.emitFrames(QUIET, 2)
    hp.device.emitFrames(0.3, 2)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.sendMessage).not.toHaveBeenCalled()
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('P3 被丢弃的爆点不算「开口」：爆点之后不触发「声音偏小」提示', async () => {
    const hp = makeSession()
    await hp.session.start()
    // 两帧爆点整段丢弃（不置位开口证据），随后电平落到过半不及阈值的带：
    // 修复前爆点帧就置位「拾到过说话」，这里会误报一次「声音偏小」
    hp.device.emitFrames(QUIET, 6)
    hp.device.emitFrames(0.3, 2)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    hp.device.emitFrames(0.02, 40)
    hp.device.emitFrames(QUIET, 16)
    await settle()
    expect(hp.transcribe).not.toHaveBeenCalled()
    expect(hp.hints).toEqual([])
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('熔断：上限送出的段连续两次识别为空后，之后到上限的段不再送识别', async () => {
    const hp = makeSession()
    hp.transcribe.mockImplementation(async () => '  ')
    await hp.session.start()
    // 方波式起伏噪声 0.035↔0.065（中档，电平离阈值留出余量避免浮点临界）：
    // 变异系数足够大按长句送出，识别为空。前两个周期各送一次；修复后连续
    // 两段为空即熔断，第三个周期起一律丢弃
    await drainedAlternating(hp.device, 0.065, 0.035, 1212)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(2)
    expect(hp.session.snapshot().state).toBe('listening')
  })

  it('熔断在切换灵敏度后解除：下一个上限周期恢复送识别', async () => {
    const hp = makeSession()
    hp.transcribe.mockImplementation(async () => '  ')
    await hp.session.start()
    await drainedAlternating(hp.device, 0.065, 0.035, 810) // 两个周期：熔断达成
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(2)
    // 切换灵敏度解除熔断，识别也翻盘成功：下一个上限周期照常送出
    hp.session.setSensitivity('high')
    hp.transcribe.mockImplementation(async () => '帮你看天气')
    await drainedAlternating(hp.device, 0.065, 0.035, 410)
    await settle()
    expect(hp.transcribe).toHaveBeenCalledTimes(3)
    expect(hp.session.snapshot().state).toBe('thinking')
  })
})
