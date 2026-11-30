/**
 * 朗读会话管理（全局单例）：整个应用同一时刻只有一条朗读在播。
 *
 * 两条入口都汇到这里：
 * - speakMessage：消息上的「朗读」按钮（整篇）；
 * - startStreamFollow / feedStream / endStreamFollow：跟随生成（边生成边朗读）。
 *
 * 每次会话新建一个 SpeechPlayer（底层 AudioContext 惰性创建），旧会话先停：
 * 点另一条消息的朗读、停止生成、切换会话、消息被删除都会自然走到 stopAll。
 * 状态是模块级 reactive：MessageItem 直接读，不需要经 store 目录。
 *
 * 自动播放策略：AudioContext 必须在用户手势里创建并 resume。没有手势痕迹
 * 就开始合成会全额花掉额度、之后用户一点页面整段开播且没有控制条。所以
 * 手动朗读入口（点击处）同步解锁；边生成边朗读没有手势，等页面上第一次
 * 点击/触摸/按键（document 捕获阶段兜底监听）再解锁，此前只记账不合成。
 * 兜底监听要等引擎确认上下文真正 running 才摘：resume 被自动播放策略拒绝
 * 时，后续手势还要能继续重试解锁。
 *
 * 测试注入：configureSpeechPlayback 可替换引擎工厂与合成函数（不碰真实
 * AudioContext 与按量计费的合成接口），resetSpeechPlaybackForTest 还原
 * （含手势痕迹）。
 */
import { reactive } from 'vue'
import { SpeechPlayer, createWebAudioEngine, type SpeechAudioEngine } from './speech'
import { getSpeechVoice, isAutoReadEnabled } from './speech-prefs'
import { apiSynthesizeSpeech } from '@/api/voice'

export interface SpeechPlaybackState {
  /** 正在朗读的消息 ID；null = 空闲 */
  messageId: string | null
  /** 'message' = 手动朗读；'stream' = 边生成边朗读 */
  kind: 'message' | 'stream' | null
  status: 'idle' | 'speaking' | 'paused' | 'error'
  /** 正在朗读第几句（1 起） */
  segmentIndex: number
  /** 失败原因（原始错误；界面上再翻译成文案，可重试） */
  error: unknown
  /** 失败可重试（失败即停后手动与流式都从失败句续播） */
  retryable: boolean
}

const state = reactive<SpeechPlaybackState>({
  messageId: null,
  kind: null,
  status: 'idle',
  segmentIndex: 0,
  error: null,
  retryable: false,
})

let player: SpeechPlayer | null = null
/** 当前会话的引擎：兜底监听要等它确认上下文 running 后才摘 */
let activeEngine: SpeechAudioEngine | null = null

/** 用户手势解锁痕迹：整个页面只要点过一次就不再门控 */
let gestureUnlocked = false
let gestureListenerInstalled = false
/** 等引擎确认 running 的轮询句柄；null = 没有在等 */
let runningPoll: ReturnType<typeof setTimeout> | null = null
/** 当前这轮手势后已经轮询过的次数（新手势重新计数） */
let runningPollAttempts = 0

/** 轮询间隔：resume 是异步的，确认成功那一刻摘监听即可，别太密 */
const RUNNING_POLL_MS = 100
/** 轮询次数上限：引擎已无上下文时 isRunning 恒为 false，无上限会一直轮询
 * 到下一次手势或会话切换；超限后停轮询但保留监听，下次手势重新给一轮机会 */
const RUNNING_POLL_MAX_ATTEMPTS = 100

function installGestureUnlockListener() {
  if (gestureListenerInstalled || typeof document === 'undefined') return
  gestureListenerInstalled = true
  runningPollAttempts = 0
  // 捕获阶段兜底：朗读开始后页面上任意一次点击/按键都算手势，等第一次点击再出声。
  // pointerup 也要听：按 HTML 规范触摸的激活触发事件是 pointerup（pointerdown
  // 只对鼠标算激活事件），触屏上首次触摸必须能解锁
  document.addEventListener('pointerdown', unlockSpeechAudio, true)
  document.addEventListener('pointerup', unlockSpeechAudio, true)
  document.addEventListener('keydown', unlockSpeechAudio, true)
}

function removeGestureUnlockListener() {
  if (!gestureListenerInstalled || typeof document === 'undefined') return
  gestureListenerInstalled = false
  if (runningPoll !== null) {
    clearTimeout(runningPoll)
    runningPoll = null
  }
  document.removeEventListener('pointerdown', unlockSpeechAudio, true)
  document.removeEventListener('pointerup', unlockSpeechAudio, true)
  document.removeEventListener('keydown', unlockSpeechAudio, true)
}

/**
 * 引擎确认上下文 running（或引擎不报告状态）后才摘兜底监听：摘早了，
 * 首次 resume 被自动播放策略拒绝时后续手势就再也触发不了解锁。每个手势
 * 都会立即复查一次，确认前的手势继续透传给引擎重试 resume。
 * 轮询有次数上限、会话结束即停：引擎已无上下文时 isRunning 恒为 false，
 * 无上限的轮询会空转到下一次手势或会话切换。
 */
function scheduleRunningCheck() {
  if (!gestureListenerInstalled || typeof document === 'undefined') return
  if (runningPoll !== null) clearTimeout(runningPoll)
  runningPoll = null
  // 引擎没实现 isRunning（含测试假引擎）：无从确认，按旧口径首次手势即摘
  const running = !activeEngine?.isRunning || activeEngine.isRunning()
  if (running) {
    // 兜底监听只为第一次手势服务：确认解锁成功后摘掉，别让页面后续每次
    // 点击都空跑一遍解锁逻辑
    removeGestureUnlockListener()
    return
  }
  if (state.messageId === null || runningPollAttempts >= RUNNING_POLL_MAX_ATTEMPTS) return
  runningPollAttempts += 1
  runningPoll = setTimeout(scheduleRunningCheck, RUNNING_POLL_MS)
}

/**
 * 在用户手势回调里同步调用：解锁朗读音频（幂等）。解锁前边生成边朗读只
 * 记账不合成；解锁后当前会话立即放行。
 */
export function unlockSpeechAudio(): void {
  gestureUnlocked = true
  player?.unlock()
  if (gestureListenerInstalled) {
    // 每次手势都给轮询重新一轮机会（上限按手势窗口计，不是终身计）
    runningPollAttempts = 0
    scheduleRunningCheck()
  }
}

interface PlaybackOverrides {
  engineFactory?: () => SpeechAudioEngine
  synthesize?: (text: string, signal: AbortSignal) => Promise<Response>
  autoReadEnabled?: () => boolean
}

let overrides: PlaybackOverrides = {}

/** 测试注入点：替换引擎工厂 / 合成函数 / 开关读取 */
export function configureSpeechPlayback(test: PlaybackOverrides) {
  overrides = { ...overrides, ...test }
}

/** 测试还原（含手势痕迹与兜底监听：门控相关用例需要从未解锁的初始态开始） */
export function resetSpeechPlaybackForTest() {
  overrides = {}
  gestureUnlocked = false
  removeGestureUnlockListener()
  stopAll()
}

function makeEngine(): SpeechAudioEngine {
  return overrides.engineFactory ? overrides.engineFactory() : createWebAudioEngine()
}

async function defaultSynthesize(text: string, signal: AbortSignal): Promise<Response> {
  // 音色在每次请求时现读：设置里换音色下一句就生效。未设置（跟随渠道）不下发
  // voice，由服务端用渠道配置的默认音色（渠道也没配时内置 stella）
  const voice = getSpeechVoice()
  return apiSynthesizeSpeech({ text, ...(voice ? { voice } : {}), format: 'pcm' }, signal)
}

function beginSession(messageId: string, kind: 'message' | 'stream'): SpeechPlayer {
  stopAll()
  const engine = makeEngine()
  activeEngine = engine
  // 用局部变量比对「回调属于哪个会话」：会话自然收尾时只清自己的引用，
  // 不会误清已接管的下一个会话（回调都在构造完成后才会触发，闭包里引用
  // 当前正在初始化的 const 是安全的）
  const current = new SpeechPlayer({
    synthesize: overrides.synthesize ?? defaultSynthesize,
    engine,
    callbacks: {
      onStatus: (status) => {
        state.status = status
        // 自然播完：清空会话；失败：保留会话供重试
        if (status === 'idle') {
          // 播放器与引擎引用一并清掉：引擎已 dispose（上下文已置空），留着
          // 引用的话，之后的 unlockSpeechAudio()（自动朗读开关、通话入口、
          // 页面兜底手势都会走）会经 player.unlock() 透传给已释放的引擎，
          // 新建一个没人关闭的 AudioContext 一直挂着
          if (player === current) {
            player = null
            activeEngine = null
          }
          state.messageId = null
          state.kind = null
          state.error = null
          state.retryable = false
        }
      },
      onSegmentStart: (info) => {
        state.segmentIndex = info.index
      },
      onError: (error) => {
        state.error = error
        // 失败即停：手动朗读与流式跟随都可从失败句重试（生成仍在推进时 feed
        // 继续记账，endStream 收尾或用户点重试都会从失败处续播）
        state.retryable = true
      },
    },
  })
  player = current
  state.messageId = messageId
  state.kind = kind
  state.segmentIndex = 0
  state.error = null
  state.retryable = false
  // 已有手势痕迹直接解锁；否则装兜底监听等第一次点击
  if (gestureUnlocked) current.unlock()
  else installGestureUnlockListener()
  return current
}

/** 朗读整条消息（手动朗读按钮；调用点在点击回调里，本身就是手势） */
export function speakMessage(messageId: string, text: string): void {
  if (!text.trim()) return
  unlockSpeechAudio()
  const next = beginSession(messageId, 'message')
  next.speak(text)
}

/**
 * 开始跟随生成（边生成边朗读）。只在开关打开且当前没有朗读在播时启动：
 * 用户正在手动听别的消息时不劫持播放（视图层在重新生成前会先停旧朗读）。
 */
export function startStreamFollow(messageId: string): void {
  const autoRead = overrides.autoReadEnabled ?? isAutoReadEnabled
  if (!autoRead()) return
  if (state.messageId !== null) return
  const next = beginSession(messageId, 'stream')
  next.beginStream()
}

/** 跟随生成喂入：fullText 是该消息到目前为止的完整正文 */
export function feedStream(messageId: string, fullText: string): void {
  if (state.messageId !== messageId || state.kind !== 'stream') return
  player?.feed(fullText)
}

/** 生成本轮结束：把残句读完 */
export function endStreamFollow(messageId: string, fullText: string): void {
  if (state.messageId !== messageId || state.kind !== 'stream') return
  player?.endStream(fullText)
}

/** 暂停 / 继续当前朗读（播放条按钮，调用点在点击回调里） */
export async function pauseSpeech(): Promise<void> {
  await player?.pause()
}

export async function resumeSpeech(): Promise<void> {
  unlockSpeechAudio()
  await player?.resume()
}

/** 失败重试：从失败句继续（播放条按钮，调用点在点击回调里） */
export function retrySpeech(): void {
  unlockSpeechAudio()
  player?.retry()
}

/** 彻底停止（切换会话 / 停止生成 / 卸载 / 消息删除时调用） */
export function stopAll(): void {
  const current = player
  player = null
  activeEngine = null
  current?.dispose()
  state.messageId = null
  state.kind = null
  state.status = 'idle'
  state.segmentIndex = 0
  state.error = null
  state.retryable = false
}

/** 只读状态快照（组件用） */
export function useSpeechPlaybackState(): SpeechPlaybackState {
  return state
}
