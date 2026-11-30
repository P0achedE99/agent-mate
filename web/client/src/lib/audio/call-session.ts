/**
 * 语音通话状态机（G5 / W7 通话部分）：轮替式「聆听 → 思考 → 播报」。
 *
 * 断句在客户端做：用录音器的逐帧电平按固定阈值分类（电平 ≥ 阈值记为说话
 * 帧；连续约 0.8 秒低于阈值视为说完；单句最长 20 秒自动截断；说话不足 4 帧
 * 的段静默丢弃），说完即停止录音、上传识别，识别文字作为一条普通消息经注入
 * 的 sendMessage（对话页现有的发送函数）发出；回答增量由对话视图经
 * notifyFirstDelta / notifyAssistantDelta / notifyStreamDone 桥接进来，朗读
 * 交给全局单份的朗读会话（startStreamFollow 等同一接线点）。通话期间以通话
 * 为准：进入通话强制开启朗读跟随，结束时还原用户偏好——不修改
 * speech-playback 本体。
 *
 * 阈值不自适应（历来自适应方案在相邻噪声条件下反复引入回归）：阈值只由用户
 * 可选的「麦克风灵敏度」档位决定，通话中可切换、偏好存 localStorage。静音窗
 * 与 20 秒上限两处都按帧电平的变异系数区分稳定环境声与说话——稳定环境声丢
 * 弃不送识别（计费红线），长句送出前 20 秒；静音窗路径另要求达标帧占比高
 * （没有句内低谷），并对 8–39 帧的短段补「严格平坦」判定截住恒定的提示音 /
 * 蜂鸣。到上限送出的段连续识别为空两次后熔断，之后到上限的段一律按稳定噪声
 * 处理，直到识别成功或切换灵敏度。轻提示按条限频（同一条 30 秒内不重复弹），
 * 「环境声较大」与「上限截断送出」整通电话合计一次。
 *
 * 失败口径：识别 / 发送 / 朗读失败回到聆听，保留现场可重试上一句；连续失败
 * 三次自动结束通话。点击打断 = 停止朗读 + 停止生成 + 回到聆听（外放时的
 * 声音可能被麦克风当成发言，界面提示戴耳机）。朗读失败先停掉失败会话再回
 * 聆听（外放残声不进麦），重试时以通话自己的播报态整段重新朗读。
 *
 * 纯逻辑为主：设备、识别、发送、播放控制全部注入，测试用假设备与假播放器，
 * 不真实调用按量计费的识别 / 合成接口。
 */
import { LEVEL_FRAME_MS } from './segmenter'
import { VoiceRecorder } from './recorder'
import type { AudioDevice, RecordedSegment, RecorderClock } from './recorder'
import { configureSpeechPlayback, useSpeechPlaybackState } from './speech-playback'
import { isAutoReadEnabled } from './speech-prefs'
import { getMicSensitivity, type MicSensitivity } from './call-prefs'

/** 静音判定：连续低于阈值约 0.8 秒视为说完 */
export const CALL_SILENCE_MS = 800
/** 单句时长上限：超时自动截断并送识别（服务端识别接口单段上限 120 秒，留足余量） */
export const CALL_MAX_TURN_MS = 20_000
/** 有效说话时长下限：说话帧少于此值的段按误触 / 噪声静默丢弃 */
export const CALL_MIN_TURN_MS = 200
/** 各灵敏度档位的静音阈值（帧 RMS）：档位越高阈值越低，越容易把小声当说话 */
export const MIC_SENSITIVITY_THRESHOLDS: Record<MicSensitivity, number> = {
  high: 0.012,
  medium: 0.03,
  low: 0.08,
}
/** 每次（重）开麦后不参与分类的起始帧数：开麦瞬间的爆点帧只放电平不计分类，音频照常录进缓冲 */
export const CALL_LEAD_IN_FRAMES = 2
/** 稳定环境声判定：一段 20 秒无停顿的帧电平变异系数（标准差 / 均值）低于它视为环境声 */
export const CALL_STABLE_NOISE_CV = 0.25
/** 变异系数判定只对达标帧样本足够的段生效：默认帧距 50ms 时 2 秒 = 40 帧
 * 达标帧（重开后前 2 帧是开麦保护，实际到第 42 帧才累计满）。样本太少时系数
 * 不可靠，还会误伤起伏天然偏低的真实短句——样本不足的段保持「送识别」口径 */
export const CALL_STABLE_NOISE_MIN_MS = 2_000
/** 变异系数是截尾统计：以降序 5% 分位的帧为参照（不按段长比例去截），比参照
 * 高的帧才算孤立的瞬态（爆点、碰撞声），最多去掉 5 帧。只按比例截尾会把 20 秒
 * 段里 1–3 秒短句的持续电平整句吞掉；帧数封顶保证说话的持续平台（高于参照的
 * 帧远超 5 帧）不被截，稳定噪声里的短句才送得出去 */
const CALL_STABLE_NOISE_TRIM_RATIO = 0.05
const CALL_STABLE_NOISE_TRIM_MAX_FRAMES = 5
/** 恒定噪声短段判定：达标帧 8 帧起、截尾后变异系数低于它视为恒定噪声（提示音、
 * 蜂鸣、设备告警——每次 0.2–2 秒、间隔超过静音窗，会整通电话循环送识别）。
 * 语音形态的达标帧起伏远大于此。8 帧以下样本太少，维持最小段规则的口径 */
export const CALL_FLAT_NOISE_CV = 0.08
export const CALL_FLAT_NOISE_MIN_FRAMES = 8
/** 变异系数比较的相对余量：恰好压在判定值上的长句不因浮点累加误差被误丢 */
const CALL_STABLE_NOISE_CV_MARGIN = 1e-6
/** 静音窗路径判稳定噪声的附加门槛：达标帧占「达标帧 + 句内低谷帧」的比例要
 * 达到它（没有明显的低谷）。谷值跌破阈值又被抬回是说话的顿挫 / 呼吸形态——
 * 这样的段不参与稳定噪声判定，照常送识别 */
const CALL_STABLE_NOISE_QUALIFIED_RATIO = 0.8
/** 轻提示限频：同一条提示 30 秒内不重复弹 */
export const CALL_HINT_REPEAT_MS = 30_000
/** 「声音偏小」提示：开口（送出过识别）之后，电平不到阈值但过半累计 1 秒提示一次 */
export const CALL_QUIET_LEVEL_HINT_MS = 1_000
/** 「声音偏小」电平带的下限（相对阈值） */
const CALL_QUIET_LEVEL_RATIO = 0.5
/** 熔断阈值：到上限送出的段连续识别为空这么多次后，之后到上限的段按稳定噪声处理 */
export const CALL_CAP_EMPTY_FUSE = 2
/** 纯静音长上限：静音持续这么久就丢弃缓冲重开麦克风（低于识别契约 120s 减一句余量） */
export const CALL_MAX_SILENT_HOLD_MS = 90_000
/** 连续失败多少次自动结束通话 */
export const MAX_CONSECUTIVE_FAILURES = 3

/** 轮替状态：idle → requesting → listening ⇄ (transcribing → thinking → speaking) → ended */
export type CallState =
  'idle' | 'requesting' | 'listening' | 'transcribing' | 'thinking' | 'speaking' | 'ended'

/**
 * 轻提示类别：识别为空 / 环境声持续较大 / 连续没听清 / 上限截断送出 / 声音偏小。
 * 同一条提示 30 秒内不重复弹（emitHint 限频）；「环境声较大」与「上限截断送出」
 * 共用一个整通一次的限额。
 */
export type CallHint =
  | 'emptyTranscript'
  | 'noisyEnvironment'
  | 'consecutiveEmpty'
  | 'capSubmitted'
  | 'quietVoice'

/** 失败类别：识别 / 发送 / 朗读（麦克风打不开直接结束通话，不算这一类） */
export type CallFailureKind = 'transcribe' | 'send' | 'speak'

/** 结束原因：主动结束 / 连续失败自动结束 / 麦克风不可用 */
export type CallEndReason = 'user' | 'failures' | 'mic'

/** 界面可读的快照；onChange 每次状态或电平变化都会推一份 */
export interface CallSnapshot {
  state: CallState
  /** 静音（麦克风暂停）中 */
  muted: boolean
  /** 最近一帧电平（RMS），波形与音量展示用 */
  level: number
  /** 当前句已录到的有效说话时长（毫秒） */
  speechMs: number
  /** 本轮识别出的用户句（字幕） */
  userText: string
  /** 本轮助手回答（字幕，累积正文） */
  assistantText: string
  /** 最近一次失败（回到聆听后界面给出提示与重试入口）；无失败为 null */
  failure: { kind: CallFailureKind; error: unknown } | null
  /** 结束原因；仅在 state = ended 时有值 */
  endReason: CallEndReason | null
  /** 结束原因为 mic 时的原始设备错误（界面据此区分权限被拒 / 无设备等） */
  micError: unknown
}

/** 对话视图桥接进来的流式事件（与「边生成边朗读」同一批接线点） */
export interface CallSessionDeps {
  /** 底层麦克风设备：真实环境 createMicrophoneDevice()，测试注入假设备 */
  device: AudioDevice
  /** 计时注入点；缺省 Date.now */
  clock?: RecorderClock
  /**
   * 语音识别：上传 WAV 返回文字；失败抛错（错误原样进 failure.error）。
   * signal 由会话提供：结束通话 / 卸载时中止在途识别，不留后台请求。
   */
  transcribe: (blob: Blob, signal: AbortSignal) => Promise<string>
  /**
   * 发送用户消息：走对话页现有发送函数。返回 false 表示此刻不能发送
   * （如上一条仍在生成），会话按「发送失败」回到聆听。
   */
  sendMessage: (text: string) => boolean
  /** 停止生成：对话页现有的停止（含停止朗读与通知服务端收尾） */
  stopGeneration: () => void
  /** 停止全局朗读会话（speech-playback 的 stopAll） */
  stopPlayback: () => void
  /**
   * 朗读失败重试：失败会话已被通话停掉，注入方按传入的已读正文整段重新朗读
   * （从失败句续播或重读均可），以通话的播报态继续
   */
  retryPlayback: (text: string) => void
  /** 会话实例创建后回交：对话视图据此把流式事件桥接进来 */
  onSession?: (session: CallSession) => void
  /** 初始灵敏度档位；缺省读 localStorage 偏好 */
  sensitivity?: MicSensitivity
  /** 以下为可覆盖参数（测试用小步长） */
  frameMs?: number
  silenceMs?: number
  maxTurnMs?: number
  minTurnMs?: number
  /** 纯静音长上限覆盖（测试用小值触发缓冲重开） */
  maxHoldMs?: number
}

export interface CallSessionCallbacks {
  /** 状态或电平变化时推快照 */
  onChange?: (snapshot: CallSnapshot) => void
  /** 通话结束时（含连续失败自动结束） */
  onEnded?: (reason: CallEndReason) => void
  /** 轻提示（识别为空 / 环境声较大 / 连续没听清 / 上限截断送出 / 声音偏小）：
   * 界面 toast，状态机不为此改状态 */
  onHint?: (hint: CallHint) => void
}

export class CallSession {
  private recorder: VoiceRecorder | null = null
  private stateValue: CallState = 'idle'
  private mutedValue = false
  private levelValue = 0
  private sensitivityValue: MicSensitivity

  /** 当前句的帧计数：句长自首个说话帧起算（含句内停顿）；speechFrames 只数高于阈值的帧 */
  private turnFrames = 0
  private speechFrames = 0
  /** 连续低于阈值的帧数（静音判定窗口） */
  private silenceFrames = 0
  /** 本次聆听段的总帧数：纯静音长上限（缓冲重开）用，与句长上限分开 */
  private stretchFrames = 0
  /** 本句已分类（达到阈值）帧的电平样本：变异系数（稳定环境声 / 长句）判定用 */
  private readonly turnLevels: number[] = []
  /** 句内低谷帧数：两次达标帧之间跌破阈值的帧（静音窗路径判稳定噪声用） */
  private turnValleyFrames = 0
  /** 尚未被后续达标帧确认的低谷帧：段尾的静音窗不算句内低谷 */
  private pendingValleyFrames = 0
  /** 最小段判定用帧数：开麦保护窗里已达标的帧也按 1 帧计入 */
  private speechCreditFrames = 0
  /** 每次（重）开麦后剩余的不分类帧数（开麦爆点保护） */
  private leadInRemaining = 0
  /** 本通电话是否送出过识别（用户开口的证据）：爆点与纯噪声段不算——
   * 「声音偏小」提示只在之前真的送出过识别、之后又整段听不见时才有意义 */
  private hasSpeechSeen = false
  /** 过半但不及阈值的电平累计帧数：「声音偏小」提示的累计窗 */
  private quietLevelFrames = 0
  /** 封段已触发守卫：onLevel 同步连发时只封一次 */
  private finalized = false

  /** 连续识别为空的段数：成功识别即清零；连续两段触发一次调灵敏度提示 */
  private emptyTranscriptStreak = 0
  /** 到上限送出的段连续识别为空的次数：达到熔断阈值后到上限的段不再送识别 */
  private capEmptyStreak = 0
  /** 「环境声较大」「连续没听清」提示各只发一次的痕迹（每通电话一次） */
  private noisyHintEmitted = false
  private consecutiveEmptyHintEmitted = false
  /** 「声音偏小」提示整通只发一次的痕迹 */
  private quietHintEmitted = false
  /** 各提示上一次弹出的时刻：同一条提示 30 秒内不重复 */
  private hintLastAt: Partial<Record<CallHint, number>> = {}

  private userTextValue = ''
  private assistantTextValue = ''
  private failureValue: { kind: CallFailureKind; error: unknown } | null = null
  private endReasonValue: CallEndReason | null = null
  private micErrorValue: unknown = null
  private failureStreak = 0
  /** 识别失败留下的录音：重试时复用，不重新录音 */
  private pendingBlob: Blob | null = null
  /** 发送失败留下的文字：重试时原样重发 */
  private lastSentText = ''

  /** 本轮回答的消息 ID（首个正文增量时记下，流收尾事件按它对账） */
  private activeMessageId: string | null = null
  /** 被打断的旧流集合：各自的收尾事件到达后逐个丢弃，不污染新一轮 */
  private readonly ignoredMessageIds = new Set<string>()
  /** 本轮生成是否已收尾（正常 / 取消 / 失败都算） */
  private streamDone = false
  /** 在途识别的中断源：end() 时中止，识别请求不留后台 */
  private transcribeController: AbortController | null = null

  private readonly frameMs: number
  private readonly silenceFrameTarget: number
  private readonly maxTurnFrames: number
  private readonly minSpeechFrames: number
  private readonly maxStretchFrames: number
  /** 变异系数判定所需的最小达标帧样本数（默认帧距下 2 秒 = 40 帧） */
  private readonly stableNoiseMinFrames: number

  constructor(
    private readonly deps: CallSessionDeps,
    private readonly callbacks: CallSessionCallbacks = {},
  ) {
    this.frameMs = deps.frameMs ?? LEVEL_FRAME_MS
    this.silenceFrameTarget = Math.max(
      1,
      Math.ceil((deps.silenceMs ?? CALL_SILENCE_MS) / this.frameMs),
    )
    this.maxTurnFrames = Math.max(1, Math.ceil((deps.maxTurnMs ?? CALL_MAX_TURN_MS) / this.frameMs))
    this.minSpeechFrames = Math.max(
      1,
      Math.ceil((deps.minTurnMs ?? CALL_MIN_TURN_MS) / this.frameMs),
    )
    this.maxStretchFrames = Math.max(
      1,
      Math.ceil((deps.maxHoldMs ?? CALL_MAX_SILENT_HOLD_MS) / this.frameMs),
    )
    this.stableNoiseMinFrames = Math.max(1, Math.ceil(CALL_STABLE_NOISE_MIN_MS / this.frameMs))
    this.sensitivityValue = deps.sensitivity ?? getMicSensitivity()
    deps.onSession?.(this)
  }

  get state(): CallState {
    return this.stateValue
  }

  /** 本轮回答的消息 ID：朗读失败重试时，视图用它从消息列表取完整正文重新朗读 */
  get assistantMessageId(): string | null {
    return this.activeMessageId
  }

  snapshot(): CallSnapshot {
    return {
      state: this.stateValue,
      muted: this.mutedValue,
      level: this.levelValue,
      speechMs: this.speechFrames * this.frameMs,
      userText: this.userTextValue,
      assistantText: this.assistantTextValue,
      failure: this.failureValue ? { ...this.failureValue } : null,
      endReason: this.endReasonValue,
      micError: this.micErrorValue,
    }
  }

  // ---- 生命周期 ----

  /** 进入通话：强制开启朗读跟随 → 停掉在播的朗读 → 申请麦克风 → 聆听态 */
  async start(): Promise<void> {
    if (this.stateValue !== 'idle') return
    // 通话以朗读为准：通话期间无条件跟随朗读回答，结束时还原用户偏好
    configureSpeechPlayback({ autoReadEnabled: () => true })
    // 进通话先停掉可能在播的朗读：外放声音会被麦克风收进去
    this.deps.stopPlayback()
    this.stateValue = 'requesting'
    this.emit()
    const recorder = new VoiceRecorder({
      device: this.deps.device,
      ...(this.deps.clock ? { clock: this.deps.clock } : {}),
      frameMs: this.frameMs,
      onLevel: (level) => this.handleLevel(level),
    })
    this.recorder = recorder
    try {
      await recorder.start()
    } catch (error) {
      this.recorder = null
      this.end('mic', error)
      return
    }
    // 申请期间被 end()：取消路径的设备关闭由录音机自己完成
    if (this.stateValue !== 'requesting') return
    // 开麦保护先于聆听态建立：进入聆听后的第一帧必定落在保护窗口里，
    // 不依赖「置态与开保护之间没有帧到达」的时序
    this.beginLeadIn()
    this.stateValue = 'listening'
    this.emit()
  }

  /** 结束通话：释放麦克风、中止在途识别、停止朗读、还原朗读偏好 */
  async end(reason: CallEndReason = 'user', micError?: unknown): Promise<void> {
    if (this.stateValue === 'ended') return
    this.stateValue = 'ended'
    this.endReasonValue = reason
    if (reason === 'mic') this.micErrorValue = micError ?? null
    this.failureValue = null
    // 中止在途识别：识别结果回来也不再进入发送（收尾处按 ended 状态丢弃）
    this.transcribeController?.abort()
    this.transcribeController = null
    this.deps.stopPlayback()
    // 还原「通话以朗读为准」的强制开关，恢复用户自己的偏好
    configureSpeechPlayback({ autoReadEnabled: isAutoReadEnabled })
    const recorder = this.recorder
    this.recorder = null
    if (recorder) {
      // requesting 阶段的 stop 是取消（落地的 start 自己关设备）；录音中的 stop 释放设备
      await recorder.stop().catch(() => undefined)
    }
    this.emit()
    this.callbacks.onEnded?.(reason)
  }

  /** 静音 / 取消静音（麦克风暂停与继续）：只在聆听态有意义 */
  async setMuted(muted: boolean): Promise<void> {
    if (this.mutedValue === muted || this.stateValue !== 'listening') return
    this.mutedValue = muted
    this.emit()
    const recorder = this.recorder
    if (!recorder) return
    if (muted) {
      // 暂停即丢掉已录的半句：静音期间说出的内容不送识别。
      // 帧计数一并清零：带着旧说话帧计数回到聆听，取消静音后的纯静音
      // 会因「有说话帧 + 静音窗满足」被整段送去识别
      this.clearTurnCounters()
      await recorder.stop().catch(() => undefined)
      return
    }
    try {
      // 先确认录音机空闲再启动：静音路径之外的异常残留录音态时，
      // 直接 start 会在「录音已在进行中」上抛错把整通电话打挂
      if (recorder.status === 'recording') {
        // 停录前先封住封段守卫：stop 冲刷的半帧不得重入 finalizeTurn
        this.finalized = true
        await recorder.stop().catch(() => undefined)
      }
      // 开麦保护在开录前建立：取消静音后的第一帧必定落在保护窗口里
      this.beginLeadIn()
      this.finalized = false
      await recorder.start()
    } catch (error) {
      this.end('mic', error)
    }
  }

  /** 通话中切换灵敏度：只改判定参数，不重开麦克风，对后续帧立即生效 */
  setSensitivity(sensitivity: MicSensitivity): void {
    if (this.sensitivityValue === sensitivity) return
    this.sensitivityValue = sensitivity
    // 档位变了，「连续识别为空」的熔断结论不再成立：重新给上限路径送识别的机会
    this.capEmptyStreak = 0
    this.emit()
  }

  /** 清掉当前句的全部帧计数：静音 / 重回聆听时使用 */
  private clearTurnCounters(): void {
    this.turnFrames = 0
    this.speechFrames = 0
    this.speechCreditFrames = 0
    this.silenceFrames = 0
    this.stretchFrames = 0
    this.turnLevels.length = 0
    this.turnValleyFrames = 0
    this.pendingValleyFrames = 0
    this.levelValue = 0
    this.finalized = false
  }

  /** 每次（重）开麦后调用：开头几帧只放电平不分类（开麦爆点保护） */
  private beginLeadIn(): void {
    this.leadInRemaining = CALL_LEAD_IN_FRAMES
  }

  // ---- 聆听：静音判定 ----

  private handleLevel(level: number): void {
    if (this.stateValue !== 'listening' || this.mutedValue) return
    this.levelValue = level
    // 开麦爆点保护：头几帧只更新电平不参与分类，音频本身照常录进缓冲
    // （丢的是分类，不是录音——开麦即说的话头不会丢）。保护帧免于分类、
    // 不免于计数：已达标的帧按 1 帧计入最小段判定，取消静音 / 重听后立刻
    // 说的短句（前几帧落在保护窗里）不因保护窗丢帧而被整段丢弃
    if (this.leadInRemaining > 0) {
      this.leadInRemaining -= 1
      if (level >= MIC_SENSITIVITY_THRESHOLDS[this.sensitivityValue]) {
        this.speechCreditFrames += 1
      }
      this.emit()
      return
    }
    this.classifyListeningFrame(level)
  }

  /** 聆听态单帧分类：无状态（只依赖当前灵敏度阈值）+ 静音窗 / 上限判定 */
  private classifyListeningFrame(level: number): void {
    this.stretchFrames += 1
    const threshold = MIC_SENSITIVITY_THRESHOLDS[this.sensitivityValue]
    if (level >= threshold) {
      this.silenceFrames = 0
      this.speechFrames += 1
      // 低谷在此被确认：只有「之后又抬回阈值上方」的谷值才算句内低谷，
      // 段尾的静音窗不算
      if (this.pendingValleyFrames > 0) {
        this.turnValleyFrames += this.pendingValleyFrames
        this.pendingValleyFrames = 0
      }
      this.speechCreditFrames += 1
      // 变异系数只统计达到阈值的帧：低于阈值的帧会稀释差异，把跨阈值起伏的
      // 噪声误判成稳定（口径与注释一致）
      this.turnLevels.push(level)
    } else {
      this.silenceFrames += 1
      if (this.speechFrames > 0) this.pendingValleyFrames += 1
      // 之前送出过识别（用户开口的证据）、之后电平整段落到阈值下方但过半：
      // 多半是说话变小声或环境变了（安静环境误选了低灵敏度档），累计 1 秒
      // 提示一次调高灵敏度。从未开口过不提示——分不清「没说话」和「说话
      // 听不见」，还会把安静环境的正常本底误报成声音偏小
      if (
        this.hasSpeechSeen &&
        !this.quietHintEmitted &&
        level >= threshold * CALL_QUIET_LEVEL_RATIO
      ) {
        this.quietLevelFrames += 1
        if (this.quietLevelFrames * this.frameMs >= CALL_QUIET_LEVEL_HINT_MS) {
          this.quietHintEmitted = true
          this.emitHint('quietVoice')
        }
      }
    }
    // 句长自首个说话帧起算：句内停顿也计入句长，纯静音不推进句长
    if (this.speechFrames > 0) {
      this.turnFrames += 1
    }
    this.emit()
    if (this.finalized) return
    // 说完（有效说话后连续静音满窗口）：封段送识别
    if (this.speechFrames > 0 && this.silenceFrames >= this.silenceFrameTarget) {
      void this.finalizeTurn(false)
    } else if (this.turnFrames >= this.maxTurnFrames) {
      this.settleTurnAtCap()
    } else if (this.speechFrames === 0 && this.stretchFrames >= this.maxStretchFrames) {
      // 长时间纯静音：丢弃缓冲重开麦克风。频率低，录音长度不越过识别契约的
      // 单段 120 秒上限
      void this.resumeListening()
    }
  }

  /**
   * 一段持续 20 秒没有 0.8 秒停顿：按帧电平的变异系数区分。低于判定值的是
   * 稳定环境声（说话的起伏远大于平稳噪声），丢弃不送识别（计费红线）；否则
   * 按长句截断送出前 20 秒。截断送出说明「噪声不低于阈值、断句失效」，整通
   * 电话提示一次建议调低灵敏度（与丢弃提示共用一次的限额），让用户在下一句
   * 说出口之前有机会把档位调对。
   */
  private settleTurnAtCap(): void {
    // 熔断：连续两次到上限送出的段都识别为空，说明阈值之下全是环境声——之后
    // 到上限的段一律按稳定噪声处理，不再送识别（计费红线），直到识别成功或
    // 用户切换灵敏度
    if (this.capEmptyStreak >= CALL_CAP_EMPTY_FUSE) {
      this.discardAsStableNoise()
      return
    }
    if (this.isStableNoiseCv(this.turnLevelCv())) {
      this.discardAsStableNoise()
      return
    }
    if (!this.noisyHintEmitted) {
      this.noisyHintEmitted = true
      this.emitHint('capSubmitted')
    }
    void this.finalizeTurn(true)
  }

  /** 按稳定环境声丢弃当前段：整通电话提示一次（已是最低档时界面换成换环境的文案） */
  private discardAsStableNoise(): void {
    if (!this.noisyHintEmitted) {
      this.noisyHintEmitted = true
      this.emitHint('noisyEnvironment')
    }
    void this.resumeListening()
  }

  /** 稳定噪声判定：变异系数低于「判定值 − 相对余量」才算稳定。余量是给恰好
   * 压线的低起伏长句（如 0.15 / 0.25 交替）留的，浮点累加的误差不该决定一句话的去留 */
  private isStableNoiseCv(cv: number): boolean {
    return cv < CALL_STABLE_NOISE_CV * (1 - CALL_STABLE_NOISE_CV_MARGIN)
  }

  /**
   * 本句达标帧电平的变异系数（标准差 / 均值），截尾统计：以降序 5% 分位的帧
   * 为参照，只截比参照高的帧（最多 5 帧）——夹杂在平稳噪声里的短暂瞬态（爆点、
   * 碰撞声）不该把整段抬高成「有起伏」而送识别；说话的持续电平高于参照的帧
   * 远超 5 帧，被帧数封顶截住，一帧不丢，噪声里的短句才不会整句被吞。没有帧
   * 或全零时按稳定（0）计。
   */
  private turnLevelCv(): number {
    const total = this.turnLevels.length
    if (total === 0) return 0
    const sorted = [...this.turnLevels].sort((a, b) => b - a)
    const reference = sorted[Math.min(Math.floor(total * CALL_STABLE_NOISE_TRIM_RATIO), total - 1)]!
    let trim = 0
    while (
      trim < total &&
      trim < CALL_STABLE_NOISE_TRIM_MAX_FRAMES &&
      sorted[trim]! > reference
    ) {
      trim += 1
    }
    const keep = total - trim
    let sum = 0
    let squareSum = 0
    for (let i = trim; i < total; i += 1) {
      const level = sorted[i]!
      sum += level
      squareSum += level * level
    }
    const mean = sum / keep
    if (mean <= 0) return 0
    const variance = squareSum / keep - mean * mean
    return Math.sqrt(Math.max(0, variance)) / mean
  }

  /** 说完 / 截断：停止录音 → 说话帧太少的段静默忽略 → 稳定噪声判定 → 上传识别 → 发送 */
  private async finalizeTurn(fromCap: boolean): Promise<void> {
    if (this.stateValue !== 'listening' || this.finalized) return
    this.finalized = true
    this.stateValue = 'transcribing'
    this.emit()
    const recorder = this.recorder
    let segments: RecordedSegment[] = []
    if (recorder) {
      try {
        segments = await recorder.stop()
      } catch (error) {
        this.end('mic', error)
        return
      }
    }
    const segment = segments[0] ?? null
    // 等待停止录音期间通话可能已被结束：别再把状态改写回去
    // （经 snapshot 读状态，直接比 this.stateValue 会被 TS 收窄掉）
    if (this.snapshot().state === 'ended') return
    if (!segment) {
      await this.resumeListening()
      return
    }
    if (this.speechCreditFrames < this.minSpeechFrames) {
      // 说话帧太少（爆点、误触）：不算失败也不提示，静默回到聆听。判定把
      // 开麦保护窗里已达标的帧也按 1 帧计入，取消静音后的短应答不被整段丢掉
      await this.resumeListening()
      return
    }
    // 静音窗封段的段同样可能是稳定环境声（说完一句后环境声一直没停、或中途
    // 切到更高阈值档把噪声改判成静音帧）：与上限路径同口径做变异系数判定
    // （计费红线），但多两道门槛——达标帧占比要高（没有句内低谷，谷值跌破
    // 阈值又抬回是说话的顿挫形态，这样的段照常送出）；8–39 帧的短段改用
    // 「严格平坦」判定截住恒定的提示音 / 蜂鸣（这类段太常见，丢弃不提示）
    if (!fromCap && this.turnLevels.length >= CALL_FLAT_NOISE_MIN_FRAMES) {
      const cv = this.turnLevelCv()
      if (this.turnLevels.length < this.stableNoiseMinFrames) {
        if (cv < CALL_FLAT_NOISE_CV * (1 - CALL_STABLE_NOISE_CV_MARGIN)) {
          void this.resumeListening()
          return
        }
      } else if (
        this.isStableNoiseCv(cv) &&
        this.qualifiedLevelRatio() >= CALL_STABLE_NOISE_QUALIFIED_RATIO
      ) {
        this.discardAsStableNoise()
        return
      }
    }
    // 走到送识别才记「用户开口」：爆点与纯噪声段不算
    this.hasSpeechSeen = true
    await this.submitBlob(segment.blob, fromCap)
  }

  /** 静音窗路径稳定噪声判定的低谷门槛：达标帧占「达标帧 + 句内低谷帧」的比例 */
  private qualifiedLevelRatio(): number {
    const classified = this.turnLevels.length + this.turnValleyFrames
    if (classified === 0) return 1
    return this.turnLevels.length / classified
  }

  /** 上传识别 → 显示用户句 → 作为普通消息发送（发送入口由对话页注入） */
  private async submitBlob(blob: Blob, fromCap = false): Promise<void> {
    this.stateValue = 'transcribing'
    this.emit()
    const controller = new AbortController()
    this.transcribeController = controller
    try {
      const text = (await this.deps.transcribe(blob, controller.signal)).trim()
      this.transcribeController = null
      // 经 snapshot 读状态：await 期间 end() 可能已把状态改为 ended
      // （直接比 this.stateValue 会被 TS 按赋值点收窄掉）
      if (this.snapshot().state === 'ended') return
      if (!text) {
        // 识别为空按没说话处理：提示，静默回到聆听。连续两段为空多半是
        // 灵敏度与环境不匹配，整通电话额外提示一次调灵敏度
        this.pendingBlob = null
        this.emptyTranscriptStreak += 1
        // 到上限送出的段识别为空计入熔断计数：连续两段为空后不再送上限段
        if (fromCap) this.capEmptyStreak += 1
        if (this.emptyTranscriptStreak >= 2 && !this.consecutiveEmptyHintEmitted) {
          this.consecutiveEmptyHintEmitted = true
          this.emitHint('consecutiveEmpty')
        }
        this.emitHint('emptyTranscript')
        await this.resumeListening()
        return
      }
      this.pendingBlob = null
      this.emptyTranscriptStreak = 0
      // 识别成功即解除熔断：环境判断已经翻盘，后续上限段恢复送识别
      this.capEmptyStreak = 0
      this.acceptTranscript(text)
    } catch (error) {
      this.transcribeController = null
      this.pendingBlob = blob
      this.fail('transcribe', error)
    }
  }

  private acceptTranscript(text: string): void {
    this.userTextValue = text
    this.lastSentText = text
    this.assistantTextValue = ''
    this.activeMessageId = null
    // ignoredMessageIds 故意不清：被打断的旧流收尾事件可能在新一轮已开跑后才到
    this.streamDone = false
    this.stateValue = 'thinking'
    this.emit()
    const accepted = this.deps.sendMessage(text)
    if (accepted) {
      // 成功受理即认为上一段失败已过去
      this.failureStreak = 0
      this.failureValue = null
      this.emit()
    } else {
      // 生成仍在进行（如上一轮回答还没收尾）导致的拒绝不是一次新失败：
      // 只把可重试的失败类别换成 send，不推进连续失败计数——否则朗读失败
      // 1 次 + 这里 1 次就到 2，用户在生成期间多说一句、再遇一次失败就被
      // 自动结束通话。真正发送出去之后的流失败仍走 notifySendFailed 计数
      this.failureValue = { kind: 'send', error: undefined }
      void this.resumeListening()
    }
  }

  // ---- 对话视图桥接（流式事件） ----

  /** 首个正文增量：思考 → 播报（messageId 用于流收尾对账） */
  notifyFirstDelta(messageId: string): void {
    if (this.stateValue !== 'thinking') return
    this.activeMessageId = messageId
    this.stateValue = 'speaking'
    this.emit()
  }

  /** 回答增量：字幕跟随累积正文（与朗读 feed 同一批事件） */
  notifyAssistantDelta(messageId: string, fullText: string): void {
    if (!this.acceptsStreamEvents()) return
    if (this.activeMessageId && messageId !== this.activeMessageId) return
    this.assistantTextValue = fullText
    this.emit()
  }

  /**
   * 本轮生成收尾。cancelled 表示已被停止（点打断 / 全局停止）：先停朗读再
   * 回到聆听——取消也可能来自通话外的触发（如全局停止），朗读未必已经停干净。
   * 正常收尾后等朗读队列把残句播完（notifyPlaybackFinished）再回到聆听；
   * 没有任何音频时朗读会话立即空闲，也会走到同一条路。
   */
  notifyStreamDone(messageId: string | null, finishReason: string | null): void {
    if (!this.acceptsStreamEvents()) return
    // 被打断那些轮的旧收尾：按集合逐个吞掉，不影响新一轮（旧收尾可能晚于
    // 更晚一轮的打断到达，单槽位会在连续打断时把更早的旧流放进来说明失效）
    if (messageId && this.ignoredMessageIds.delete(messageId)) return
    if (messageId && this.activeMessageId && messageId !== this.activeMessageId) return
    this.streamDone = true
    if (this.stateValue === 'listening') {
      // 朗读失败已先回聆听（合成接口失败早于生成收尾）：收尾只记账不改状态。
      // 不记的话重试上一句重新播报后，播完会因 streamDone 为假卡在播报态
      return
    }
    if (finishReason === 'cancelled') this.deps.stopPlayback()
    if (this.stateValue === 'thinking' || finishReason === 'cancelled') {
      // 空回答（没有任何正文增量）或已被停止：朗读无内容可等，直接回聆听
      void this.resumeListening()
      return
    }
    // 朗读会话已经空闲（音频早已播完或本就没有内容）：立即回聆听。只靠界面
    // 的「播完」通知会漏掉「通知先于收尾到达」的次序，收尾时主动对账一次
    const playback = useSpeechPlaybackState()
    if (playback.messageId === null && playback.kind === null && playback.status === 'idle') {
      void this.resumeListening()
    }
  }

  /**
   * 流式事件是否照常记账：思考 / 播报中照常；朗读失败已回到聆听的也照常——
   * 那时生成往往还在跑，收尾事件与增量继续累积才能让字幕跟到完整正文、
   * 重试重读后靠收尾标记判定「播完」。
   */
  private acceptsStreamEvents(): boolean {
    if (this.stateValue === 'thinking' || this.stateValue === 'speaking') return true
    return this.stateValue === 'listening' && this.failureValue?.kind === 'speak'
  }

  /** 朗读队列播完（全局朗读会话回到空闲）：本轮播报结束 → 回到聆听 */
  notifyPlaybackFinished(): void {
    if (this.stateValue !== 'speaking' || !this.streamDone) return
    void this.resumeListening()
  }

  /** 发送失败（对话视图发送流的失败分支桥接）：与其它失败同口径 */
  notifySendFailed(error: unknown): void {
    if (this.stateValue !== 'thinking') return
    this.fail('send', error)
  }

  /** 朗读失败（429 / 断网等）：先停掉失败会话再回聆听，可重试上一句 */
  notifyPlaybackError(error: unknown): void {
    if (this.stateValue !== 'speaking') return
    // 失败会话可能还挂着已排上时间轴的残声，流收尾的自愈续播也会拿它继续播：
    // 先停掉再回聆听，外放声音不进麦克风
    this.deps.stopPlayback()
    this.fail('speak', error)
  }

  // ---- 打断 ----

  /** 点击屏幕打断（思考 / 播报中有效）：停止生成与朗读，回到聆听 */
  interrupt(): void {
    if (this.stateValue !== 'thinking' && this.stateValue !== 'speaking') return
    if (this.activeMessageId) {
      // 旧流的收尾事件还在路上：记进集合，等它到达时丢弃
      this.ignoredMessageIds.add(this.activeMessageId)
      this.activeMessageId = null
    }
    this.failureValue = null
    this.deps.stopPlayback()
    this.deps.stopGeneration()
    void this.resumeListening()
  }

  // ---- 失败与重试 ----

  /**
   * 重试上一句：按失败类别重发（识别复用原录音，发送原样重发，朗读以通话
   * 自己的播报态整段重读）。识别重试前先停掉可能已在录的新一轮麦克风：
   * 重试语义是重发上一句。
   */
  async retryLastFailure(): Promise<void> {
    const failure = this.failureValue
    if (!failure || this.stateValue !== 'listening' || this.mutedValue) return
    if (failure.kind === 'speak') {
      const text = this.assistantTextValue
      if (!text.trim()) {
        // 没有可重读的正文（理论到不了的兜底）：不留播报空壳，直接回聆听
        this.failureValue = null
        void this.resumeListening()
        return
      }
      // 失败会话已随 notifyPlaybackError 停掉，重试是「整段重新朗读」：
      // 先离开聆听（关麦），再以播报态交视图从失败句续播 / 重读
      this.failureValue = null
      const recorder = this.recorder
      if (recorder && recorder.status === 'recording') {
        // 停录前先封住封段守卫：stop 冲刷的半帧重入 finalizeTurn 会在
        // 「没有进行中的录音」上二次抛错，通话被误判成麦克风故障结束
        this.finalized = true
        await recorder.stop().catch(() => undefined)
      }
      if (this.snapshot().state === 'ended') return
      this.stateValue = 'speaking'
      this.emit()
      this.deps.retryPlayback(text)
      return
    }
    // 先封住聆听态的静音判定：重试期间麦克风里的新声音不参与封段
    this.finalized = true
    const recorder = this.recorder
    if (recorder && recorder.status === 'recording') {
      await recorder.stop().catch(() => undefined)
    }
    // await 期间通话可能已被结束（同 submitBlob，经 snapshot 读状态）
    if (this.snapshot().state === 'ended') return
    if (failure.kind === 'transcribe') {
      const blob = this.pendingBlob
      if (!blob) return
      this.failureValue = null
      await this.submitBlob(blob)
      return
    }
    // send：原样重发
    const text = this.lastSentText
    if (!text) return
    this.failureValue = null
    this.acceptTranscript(text)
  }

  /** 记一次失败：连续三次自动结束；否则回到聆听等待重试或继续说 */
  private fail(kind: CallFailureKind, error: unknown): void {
    if (this.stateValue === 'ended') return
    this.failureStreak += 1
    this.failureValue = { kind, error }
    if (this.failureStreak >= MAX_CONSECUTIVE_FAILURES) {
      void this.end('failures')
      return
    }
    void this.resumeListening()
  }

  /** 回到聆听：清本轮计数并重新开始录音 */
  private async resumeListening(): Promise<void> {
    if (this.stateValue === 'ended') return
    const recorder = this.recorder
    if (recorder && recorder.status === 'recording') {
      // 兜底停录（个别路径离开聆听态时麦克风还开着）：先封住封段守卫再停，
      // stop 冲刷的半帧不得重入 finalizeTurn 造成二次 stop 抛错
      this.finalized = true
      await recorder.stop().catch(() => undefined)
      if (this.snapshot().state === 'ended') return
    }
    this.clearTurnCounters()
    // 开麦保护先于聆听态建立：重回聆听后的第一帧必定落在保护窗口里，
    // 不依赖「置态与开保护之间没有帧到达」的时序
    this.beginLeadIn()
    this.stateValue = 'listening'
    this.emit()
    // 静音中麦克风保持关闭：不启动录音，取消静音时再开
    if (this.mutedValue) return
    if (!recorder) {
      this.end('mic')
      return
    }
    try {
      await recorder.start()
    } catch (error) {
      this.end('mic', error)
      return
    }
    if (this.stateValue !== 'listening') {
      // 重启期间通话被结束：刚打开的麦克风立即关掉
      if (recorder.status === 'recording') await recorder.stop().catch(() => undefined)
    }
  }

  /** 时间源：与录音机共用注入的时钟（测试可推进），缺省墙钟 */
  private now(): number {
    return this.deps.clock ? this.deps.clock.now() : Date.now()
  }

  /**
   * 轻提示出口：同一条提示 30 秒内不重复弹。「环境声较大」等整通一次的提示
   * 另有旗标把守，限频实际约束的是「没有听清」这类每段都可能触发的提示——
   * 150 秒的持续噪声不该把用户刷屏刷到关掉提示。
   */
  private emitHint(hint: CallHint): void {
    const now = this.now()
    const last = this.hintLastAt[hint]
    if (last !== undefined && now - last < CALL_HINT_REPEAT_MS) return
    this.hintLastAt[hint] = now
    this.callbacks.onHint?.(hint)
  }

  private emit(): void {
    this.callbacks.onChange?.(this.snapshot())
  }
}
