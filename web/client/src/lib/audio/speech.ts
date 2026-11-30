/**
 * 朗读播放队列：把句子串行送合成接口、边收 PCM 流边排到 Web Audio 时间轴上。
 *
 * 并发口径（后端约束：单用户同时 3 路合成）：同一时刻只有 1 个合成请求在途，
 * 上一段的响应体读完（音频全部排上时间轴）才发起下一段的请求；此外已排上
 * 时间轴、还没播的音频超过阈值时暂停取下一句——中途停止时未合成的句子不再
 * 花额度。已排队的音频继续无缝播放，听感连续。
 *
 * 播放底层抽象成 SpeechAudioEngine 注入：真实环境是 AudioContext +
 * AudioBufferSourceNode 按时间轴排队；测试用假引擎（schedule 返回可手动
 * resolve 的 Promise），不碰真实音频设备。
 *
 * 自动播放策略：AudioContext 必须在用户手势里创建并 resume（unlock）；
 * 没有手势痕迹前播放队列只记账不合成，等第一次点击再出声。
 *
 * 喂入两条路径：
 * - speakAll：整篇文本一次切句入队（消息朗读按钮）；
 * - beginStream / feed / endStream：跟随生成增量喂入（边生成边朗读），
 *   未成句的残句留在原文游标之后，等出现终止符或流结束时再入队。
 */
import { splitSpeechSegments, DEFAULT_MAX_SEGMENT_LENGTH } from './sentence'

/** 服务端 pcm 格式的采样规格：24 kHz、16 位、单声道、小端 */
export const SPEECH_SAMPLE_RATE = 24000

/** 时间轴积压超过该秒数就暂缓取下一句：播放追上再花下一句的合成额度 */
const QUEUE_HEADROOM_SECONDS = 12
/** 积压检查的轮询间隔：播放推进由时间轴自行发生，只能轮询观察 */
const HEADROOM_CHECK_INTERVAL_MS = 200

export type SpeechPlayerStatus = 'idle' | 'speaking' | 'paused' | 'error'

export interface SpeechSegmentInfo {
  /** 1 起的序号：本次播放会话内第几句（界面显示「正在朗读 第 N 句」） */
  index: number
  text: string
}

export interface SpeechPlayerCallbacks {
  onStatus?: (status: SpeechPlayerStatus) => void
  onSegmentStart?: (info: SpeechSegmentInfo) => void
  onError?: (error: unknown) => void
}

/**
 * 播放底层：schedule 把采样按时间轴排队（立即返回，段与段之间无缝衔接）；
 * whenIdle 等待已排队的音频全部播完（停止时立即返回）。pause/resume
 * 挂起/恢复整条时间轴（AudioContext 挂起即静音）。
 * unlock / queuedSeconds / markTimeline / rollbackTimeline / isRunning 可选：
 * 缺省时不做手势解锁门控、不做合成限流、不做失败撤段、不向手势层报告状态。
 */
export interface SpeechAudioEngine {
  /**
   * 排一段采样上时间轴；播放顺序按调用顺序自动衔接，不等待播放完成。
   * mark 是所属句子从 markTimeline 拿到的令牌（没走标记流程时为
   * undefined）：该句被回滚后，还在排段链条里迟到的块据此整块丢弃。
   */
  schedule(samples: Float32Array, mark?: unknown): Promise<void>
  /** 所有已排上时间轴的音频播完；stop/reset 清空时间轴后立即返回 */
  whenIdle(): Promise<void>
  pause(): Promise<void>
  resume(): Promise<void>
  /** 丢弃未播完的采样：清空时间轴并解除 whenIdle 的等待 */
  reset(): void
  dispose(): void
  /** 在用户手势回调里同步调用：创建 AudioContext 并 resume，解除自动播放限制 */
  unlock?(): void
  /** 时间轴上尚未播放的秒数（估计值）；不实现视为 0（不限流） */
  queuedSeconds?(): number
  /**
   * 标记本句的时间轴归属：返回值本身就是本句的令牌，schedule 原样收下给
   * 块打归属、rollbackTimeline 只掐令牌相同的块（上一句还挂在链条里的块
   * 不能误伤）
   */
  markTimeline?(): unknown
  /** 撤掉本句排上、尚未播放的音频（合成中断后重试不重复半句） */
  rollbackTimeline?(mark: unknown): void
  /** 底部上下文是否已在出声（手势层等它确认后再摘兜底监听）；不实现视为已确认 */
  isRunning?(): boolean
}

export interface SpeechPlayerOptions {
  /** 单句合成：返回流式音频 Response（pcm）。signal 供停止时中断在途请求 */
  synthesize: (text: string, signal: AbortSignal) => Promise<Response>
  engine: SpeechAudioEngine
  callbacks?: SpeechPlayerCallbacks
  /** 单段最大字符数（切句用），缺省 500 */
  maxSegmentLength?: number
  /** 每多少个采样排一段进时间轴；真实引擎 24000×2≈2 秒，测试调小 */
  chunkSamples?: number
}

/** 16 位小端 PCM 字节 → [-1, 1) 的 Float32；奇数字节丢尾字节 */
export function pcmBytesToFloat32(bytes: Uint8Array): Float32Array {
  const sampleCount = Math.floor(bytes.length / 2)
  const out = new Float32Array(sampleCount)
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  for (let i = 0; i < sampleCount; i += 1) out[i] = view.getInt16(i * 2, true) / 32768
  return out
}

interface QueueItem {
  text: string
}

export class SpeechPlayer {
  private statusValue: SpeechPlayerStatus = 'idle'
  private readonly queue: QueueItem[] = []
  private readonly controller = new AbortController()
  /** 排队任务链：串行化 schedule 调用（不等待播放完成，播放由时间轴衔接） */
  private scheduleChain: Promise<void> = Promise.resolve()
  private pumping = false
  private stoppedValue = false
  private pausedValue = false
  private streamOpen = false
  /** 用户手势解锁痕迹：解锁前只入队不合成（浏览器自动播放策略） */
  private unlockedValue = false
  /** 流式喂入：原文中已切句消费掉的下标，feed 只切新增的尾部 */
  private consumedLength = 0
  /** 会话里是否投喂过内容（speak/feed/retry/endStream） */
  private hasContent = false
  /** 会话已声明收尾（endStream 无残句 / speak 无可读内容）：泵据此结束空会话 */
  private sessionDone = false
  /** 会话已自然播完收尾：引擎已 dispose，实例不可复用，unlock 不再透传 */
  private finishedValue = false
  private segmentIndexValue = 0
  /** 失败时未播出的句子（失败句 + 队列剩余），供重试 */
  private retryFromValue: string[] = []
  /** 每段合成响应读到多少采样就排一段（测试可调小） */
  private readonly chunkSamples: number
  private readonly maxSegmentLength: number
  /** 泵在等新句子/解锁/恢复时的唤醒信号 */
  private wake: (() => void) | null = null

  constructor(private readonly options: SpeechPlayerOptions) {
    this.chunkSamples = options.chunkSamples ?? SPEECH_SAMPLE_RATE * 2
    this.maxSegmentLength = options.maxSegmentLength ?? DEFAULT_MAX_SEGMENT_LENGTH
  }

  get status(): SpeechPlayerStatus {
    return this.statusValue
  }

  /** 本次播放会话已开始的句数（含失败句） */
  get segmentIndex(): number {
    return this.segmentIndexValue
  }

  get stopped(): boolean {
    return this.stoppedValue
  }

  /** 失败后可重试的剩余句子（失败句开头） */
  get retryFrom(): string[] {
    return [...this.retryFromValue]
  }

  private setStatus(status: SpeechPlayerStatus) {
    this.statusValue = status
    this.options.callbacks?.onStatus?.(status)
  }

  // ---- 手势解锁 ----

  /**
   * 在用户手势回调里同步调用：解锁音频（引擎建上下文并 resume）并放行泵。
   * 没有手势前合成只会白花额度还播不出来，所以队列宁可先攒着。
   * 已解锁后再次手势也要透传给引擎：首次 resume 被自动播放策略拒绝时
   * （这里感知不到那个异步失败），后续手势是重新 resume 的唯一机会。
   * 会话已停止或已自然播完收尾时不再透传：引擎已 dispose（上下文已置空），
   * 再解锁会新建一个没人关闭的 AudioContext——泵已退出，没人再 dispose 它，
   * 闲置的 running 上下文会一直占到下一次会话切换或页面卸载。
   */
  unlock(): void {
    if (this.stoppedValue || this.finishedValue) return
    this.options.engine.unlock?.()
    if (this.unlockedValue) return
    this.unlockedValue = true
    this.wakePump()
    this.ensurePump()
  }

  // ---- 整篇朗读 ----

  /** 整篇文本一次切句入队并开播（新会话：假设实例是刚创建的） */
  speak(text: string): void {
    const { segments } = splitSpeechSegments(text, {
      maxSegmentLength: this.maxSegmentLength,
      includeRemainder: true,
    })
    if (segments.length === 0) {
      // 没有可读内容：声明收尾，让等首条内容的泵直接结束空会话
      this.sessionDone = true
      this.wakePump()
      return
    }
    this.hasContent = true
    for (const segment of segments) this.queue.push({ text: segment })
    // unlock 可能先于 speak 在同一 tick 里启动了泵（等首条内容）：唤醒它
    this.wakePump()
    this.ensurePump()
  }

  // ---- 边生成边朗读 ----

  /** 开始流式跟随；随后每次 feed 传「到目前为止的完整文本」 */
  beginStream(): void {
    this.streamOpen = true
    this.ensurePump()
  }

  /**
   * 流式喂入：只对上次消费点之后的新增文本切句；已成句的入队，
   * 未终止的原始尾部留在游标之后，等下一次 feed 或 endStream。
   * 游标用切句函数返回的「原文已消费下标」推进——清洗会缩短文本，
   * 拿清洗后的长度推进会漏读。
   */
  feed(fullText: string): void {
    if (this.stoppedValue || !this.streamOpen) return
    const pending = fullText.slice(this.consumedLength)
    if (!pending) return
    const { segments, consumedLength } = splitSpeechSegments(pending, {
      maxSegmentLength: this.maxSegmentLength,
      includeRemainder: false,
    })
    this.consumedLength += consumedLength
    if (segments.length > 0) {
      this.hasContent = true
      for (const segment of segments) this.queue.push({ text: segment })
    }
    this.wakePump()
    this.ensurePump()
  }

  /** 流结束：把残句也收进去，队列排空后自然收尾 */
  endStream(fullText: string): void {
    if (this.stoppedValue || !this.streamOpen) return
    const pending = fullText.slice(this.consumedLength)
    this.streamOpen = false
    // 失败留下的未播句子接回队首（文本顺序在失败期间新喂入的句子之前），
    // 收尾时从失败处继续读完；失败期间已喂入的句子与残句排在后面
    const failed = this.retryFromValue
    this.retryFromValue = []
    if (failed.length > 0) this.queue.unshift(...failed.map((text) => ({ text })))
    if (pending) {
      const { segments } = splitSpeechSegments(pending, {
        maxSegmentLength: this.maxSegmentLength,
        includeRemainder: true,
      })
      // 贴末尾终止符的句子可能全部由 endStream 入队（feed 期间一直没提交），
      // 这里同样要记「投喂过内容」，否则泵在流关后不进入收尾分支
      if (segments.length > 0) this.hasContent = true
      for (const segment of segments) this.queue.push({ text: segment })
    }
    // 流已关：队列里没有要播的内容（也从未投喂过）就是空会话，直接声明收尾
    if (this.queue.length === 0) this.sessionDone = true
    this.wakePump()
    // 失败自愈（endStream 续播）：失败可能发生在暂停期间，恢复前先清掉暂停
    // 标记并唤醒引擎，否则状态回到 speaking 泵却还在等「继续」
    if (this.statusValue === 'error' && this.queue.length > 0) {
      this.clearPauseForRecovery()
      this.setStatus('speaking')
    }
    this.ensurePump()
  }

  // ---- 控制 ----

  async pause(): Promise<void> {
    if (this.stoppedValue || this.pausedValue) return
    // 只在真的在播/在途时才有「暂停」可言：播完（idle）或失败后暂停没有意义
    if (this.statusValue !== 'speaking') return
    this.pausedValue = true
    await this.options.engine.pause()
    if (!this.stoppedValue && this.statusValue === 'speaking') this.setStatus('paused')
  }

  async resume(): Promise<void> {
    if (this.stoppedValue || !this.pausedValue) return
    // 暂停中失败后 resume 不能把状态带成 speaking：泵已在失败处退出，
    // speaking 会永远卡住；失败态只能走 retry() 或 endStream 自愈
    if (this.isFailed()) return
    this.pausedValue = false
    await this.options.engine.resume()
    if (!this.stoppedValue) {
      this.setStatus('speaking')
      this.wakePump()
      this.ensurePump()
    }
  }

  /** 停止：中断在途合成、清空队列、丢弃未播音频；实例不可复用 */
  stop(): void {
    if (this.stoppedValue) return
    this.stoppedValue = true
    this.streamOpen = false
    this.queue.length = 0
    this.retryFromValue = []
    this.controller.abort()
    this.options.engine.reset()
    this.setStatus('idle')
    this.wakePump()
  }

  /** 失败后重试：未播句子接回队首（保持文本顺序），从失败句继续 */
  retry(): void {
    if (this.stoppedValue || this.retryFromValue.length === 0) return
    const failed = this.retryFromValue
    this.retryFromValue = []
    this.queue.unshift(...failed.map((text) => ({ text })))
    // 失败可能发生在暂停期间：先清暂停标记并唤醒引擎，再恢复朗读
    this.clearPauseForRecovery()
    this.setStatus('speaking')
    this.ensurePump()
  }

  /** 释放引擎（页面卸载 / 会话切换时调用）；与 stop 一起用 */
  dispose(): void {
    this.stop()
    this.options.engine.dispose()
  }

  /** 恢复播放前的暂停清理：清标记 + 引擎恢复（fire-and-forget，失败不阻塞） */
  private clearPauseForRecovery() {
    if (!this.pausedValue) return
    this.pausedValue = false
    void this.options.engine.resume().catch(() => undefined)
  }

  private wakePump() {
    this.wake?.()
    this.wake = null
  }

  private waitForFeed(): Promise<void> {
    return new Promise<void>((resolve) => {
      this.wake = resolve
    })
  }

  private ensurePump() {
    if (this.pumping || this.stoppedValue) return
    // 失败后不自启：等 retry() / endStream() 恢复（期间喂入的句子先记账不播）
    if (this.statusValue === 'error') return
    this.pumping = true
    void this.pumpLoop().finally(() => {
      this.pumping = false
    })
  }

  private async pumpLoop(): Promise<void> {
    for (;;) {
      if (this.stoppedValue) return
      // 时间轴任务失败已把句子记入重试账本：本次朗读就地停止，等重试
      if (this.isFailed()) return
      const item = this.queue[0]
      if (item === undefined) {
        // 会话已声明收尾（endStream 无残句 / speak 无可读内容），或投喂过的
        // 内容已读完且流已关：等时间轴播完就收尾。这个判定放在暂停/解锁
        // 门控之前——空内容的流在无手势时也必须立刻收尾，否则会话挂着，
        // 后续的 startStreamFollow 全被吞掉（没有手势就不可能有在播音频，
        // whenIdle 此刻必然立即返回，不会越门控真去「播」）
        if (this.sessionDone || (this.hasContent && !this.streamOpen)) {
          await this.options.engine.whenIdle()
          if (this.stoppedValue) return
          // 时间轴任务失败留下的待重试句子：保留 error 态等重试，不收尾
          if (this.retryFromValue.length > 0) return
          // 自然播完：释放 AudioContext，别让闲置的上下文一直占着音频设备。
          // 先记「已收尾」再 dispose：之后的 unlock 不再把引擎从置空状态
          // 里拉起来新建上下文
          this.finishedValue = true
          this.options.engine.dispose()
          this.setStatus('idle')
          return
        }
        // 还可能有内容进来（unlock 与 speak/feed 在同一 tick，或流式喂入中）：
        // 继续等下一次唤醒，绝不能在这里「收尾」——否则同 tick 里后到的
        // speak/feed 会把句子投进一个已经没人管的队列
        await this.waitForFeed()
        continue
      }
      // 出队前先看暂停/解锁与时间轴积压：暂停或没有用户手势时句子不出队，
      // 恢复/解锁事件会唤醒；积压超阈值时等播放追上再花下一句的额度，
      // 暂停/失败打断等待时回到循环顶部挂起
      if (this.pausedValue || !this.unlockedValue) {
        await this.waitForFeed()
        continue
      }
      await this.waitForPlaybackHeadroom()
      if (this.stoppedValue) return
      if (this.pausedValue || this.isFailed()) continue
      this.queue.shift()
      this.segmentIndexValue += 1
      this.options.callbacks?.onSegmentStart?.({
        index: this.segmentIndexValue,
        text: item.text,
      })
      if (this.statusValue !== 'speaking') this.setStatus('speaking')
      try {
        await this.synthesizeAndSchedule(item.text)
      } catch (error) {
        if (this.stoppedValue) return
        // 在途句的合成自己也失败：failPlayback 刻意不收在途句（它可能正常
        // 完成），这里由失败的本句自己补进账本再退出，保留首次错误
        if (this.isFailed()) {
          if (!this.retryFromValue.includes(item.text)) this.retryFromValue.push(item.text)
          return
        }
        // 失败即停：剩余句子（含失败句）留在 retryFrom 供重试或收尾自愈；
        // 流式跟随的 streamOpen 保持打开，后续增量喂入继续记账
        this.retryFromValue = [item.text, ...this.queue.map((q) => q.text)]
        this.queue.length = 0
        this.setStatus('error')
        this.options.callbacks?.onError?.(error)
        return
      }
      // 时间轴任务失败把朗读停了（失败置位发生在本句合成期间）：本句的
      // 请求与响应都已正常走完、音频全部排上时间轴，会照常播出来，因此
      // 不进重试账本——收进账本重试会对同一句话合成两次（计费红线）。
      // 若失败归属正是本句（failPlayback 已把它记入账本），这里同样直接退出
      if (this.isFailed()) return
    }
  }

  /**
   * 失败态读取走方法而不是直接比字段：statusValue 会被异步回调（排段失败）
   * 置为 error，TS 的属性收窄看不到跨函数赋值，会把比较误判为恒假
   */
  private isFailed(): boolean {
    return this.statusValue === 'error'
  }

  /** 已排上时间轴还没播的音频超过阈值时等待（停止/暂停/失败会打断等待） */
  private async waitForPlaybackHeadroom(): Promise<void> {
    for (;;) {
      if (this.stoppedValue || this.pausedValue || this.isFailed()) return
      const queued = this.options.engine.queuedSeconds?.() ?? 0
      if (queued < QUEUE_HEADROOM_SECONDS) return
      await new Promise((resolve) => setTimeout(resolve, HEADROOM_CHECK_INTERVAL_MS))
    }
  }

  /**
   * 单句合成并把响应流推进时间轴。串行口径的实现点：
   * 本方法返回（响应体读完、音频全部排上时间轴）后泵才发起下一句请求。
   */
  private async synthesizeAndSchedule(text: string): Promise<void> {
    // 标记本句起排前的时间轴位置：响应体中途断开时撤掉标记之后排上、
    // 尚未播放的段，重试才不会重复半句
    const mark = this.options.engine.markTimeline?.()
    const response = await this.options.synthesize(text, this.controller.signal)
    if (this.stoppedValue) return
    const body = response.body
    if (!body) throw new Error('合成响应没有可读的音频流')
    const reader = body.getReader()
    let pending = new Uint8Array(0)
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (this.stoppedValue) {
          void reader.cancel().catch(() => undefined)
          return
        }
        if (done) break
        if (!value || value.length === 0) continue
        pending = concatBytes(pending, value)
        while (pending.length >= this.chunkSamples * 2) {
          this.scheduleChunk(
            pcmBytesToFloat32(pending.subarray(0, this.chunkSamples * 2)),
            text,
            mark,
          )
          pending = pending.slice(this.chunkSamples * 2)
        }
      }
      if (pending.length >= 2) this.scheduleChunk(pcmBytesToFloat32(pending), text, mark)
    } catch (error) {
      this.options.engine.rollbackTimeline?.(mark)
      void reader.cancel().catch(() => undefined)
      throw error
    }
  }

  /** 排一段采样进时间轴：接在排队任务链尾部保证顺序，播放不阻塞排队 */
  private scheduleChunk(samples: Float32Array, sentence: string, mark: unknown): void {
    if (samples.length === 0) return
    const task = this.scheduleChain.then(() => this.options.engine.schedule(samples, mark))
    // 引擎排段失败不再静默吞掉（句子会凭空消失）：记一条并停止本次朗读。
    // 失败归属用它所属的句子（链条回调的触发时机与泵的推进是异步的）
    this.scheduleChain = task.catch((error) => {
      if (this.stoppedValue) return
      console.error('朗读音频排段失败，本次朗读已停止', error)
      this.failPlayback(error, sentence)
    })
  }

  /** 时间轴任务失败：失败句与队列剩余记入重试账本并置 error，等重试。
   * 正在合成的下一句刻意不收：它的请求已发出、音频会照常排上时间轴播出来，
   * 收进账本重试会对同一句话合成两次（计费红线）。它在途合成若自己也失败
   * （响应体断开走泵的失败分支）或它自己的块随后被拒（走下方已失败分支），
   * 都会被补进账本，不会丢句 */
  private failPlayback(error: unknown, failedText: string): void {
    if (this.stoppedValue) return
    if (this.statusValue === 'error') {
      // 已在失败态：这次失败的是别的句子（多为在途句自己的块随后被拒）。
      // 补进账本首项之后——它当时正在首个失败句之后合成，文本顺序位于
      // 首个失败句之后、队列剩余之前
      if (!this.retryFromValue.includes(failedText)) {
        this.retryFromValue.splice(1, 0, failedText)
      }
      return
    }
    this.retryFromValue = [failedText, ...this.queue.map((q) => q.text)]
    this.queue.length = 0
    this.setStatus('error')
    this.options.callbacks?.onError?.(error)
    this.wakePump()
  }
}

function concatBytes(a: Uint8Array, b: Uint8Array): Uint8Array {
  const out = new Uint8Array(a.length + b.length)
  out.set(a, 0)
  out.set(b, a.length)
  return out
}

/** 时间轴上的一条音频源：起播时刻用于「撤掉还没起播的段」，settled 防重复结算 */
interface TimelineEntry {
  source: AudioBufferSourceNode
  startedAt: number
  /** 本条音频时长：回滚时已起播块的结束时刻要用它对齐重试起点 */
  duration: number
  settled: boolean
  /** 所属句子的令牌（markTimeline 发放）：回滚只掐令牌相同的块 */
  token: unknown
}

/**
 * 真实 Web Audio 引擎：AudioContext + AudioBufferSourceNode 按时间轴排队。
 * AudioContext 在用户手势里经 unlock 创建并 resume（自动播放策略）；
 * 采样按 24 kHz 建 buffer，播放时浏览器自动重采样到设备采样率。
 */
export function createWebAudioEngine(
  createContext: () => AudioContext = () => new AudioContext(),
): SpeechAudioEngine {
  let context: AudioContext | null = null
  let nextStartTime = 0
  // 用户暂停的标记：暂停期间在途合成流仍会推进新段落，此时不能把上下文恢复，
  // 否则暂停被新排入的音频「顶开」；首播时的自动恢复只对非用户暂停生效
  let pausedByUser = false
  const entries = new Set<TimelineEntry>()
  /** 已回滚句子的令牌：断流前还挂在排段链条里的块据此整块丢弃，重试不重复半句 */
  const rolledBackTokens = new Set<unknown>()
  /** 已起播但未播完的源数量；归零（且没有在途排段）时唤醒 whenIdle 的等待方 */
  let playingCount = 0
  /** schedule 已受理但还没排上时间轴的任务数：whenIdle 不能只看 playingCount，
   * 否则「合成完先返回 → 泵收尾 → 音频随后才起播」会绕过控制条 */
  let pendingCount = 0
  const idleWaiters: Array<() => void> = []

  function tryResolveIdle() {
    if (playingCount === 0 && pendingCount === 0) {
      for (const resolve of idleWaiters.splice(0)) resolve()
    }
  }

  function markSettled(entry: TimelineEntry) {
    if (entry.settled) return
    entry.settled = true
    entries.delete(entry)
    playingCount = Math.max(0, playingCount - 1)
    tryResolveIdle()
  }

  function clearTimeline() {
    for (const entry of entries) {
      try {
        entry.source.stop()
      } catch {
        /* 尚未 start 或已 stop 时忽略 */
      }
      entry.settled = true
    }
    entries.clear()
    rolledBackTokens.clear()
    playingCount = 0
    pendingCount = 0
    nextStartTime = 0
    for (const resolve of idleWaiters.splice(0)) resolve()
  }

  return {
    unlock() {
      // 手势回调里同步创建并 resume：浏览器只在这一刻放行音频
      if (!context) context = createContext()
      if (context.state === 'suspended' && !pausedByUser) {
        void context.resume().catch(() => undefined)
      }
    },
    async schedule(samples, mark) {
      if (samples.length === 0) return
      // 本句已被回滚（响应体中断后重试）：迟到的排段整块丢弃。断流前还挂在
      // 排段链条 / 上下文恢复等待里的块会在回滚之后才进时间轴，不丢弃的话
      // 重试会把半句播两遍
      if (mark !== undefined && rolledBackTokens.has(mark)) return
      pendingCount += 1
      try {
        if (!context) context = createContext()
        if (context.state === 'suspended' && !pausedByUser) {
          await context.resume().catch(() => undefined)
          // 恢复等待期间本句可能已被回滚（失败重试发生在等待窗口里）：
          // 复查一次，迟到的块整块丢弃，否则它会照常落进时间轴，
          // 重试又排一份（多播一块，不涉及计费）
          if (mark !== undefined && rolledBackTokens.has(mark)) return
        }
        if (context.state === 'closed') throw new Error('AudioContext 已关闭，无法播放朗读音频')
        const buffer = context.createBuffer(1, samples.length, SPEECH_SAMPLE_RATE)
        buffer.copyToChannel(samples, 0)
        const source = context.createBufferSource()
        source.buffer = buffer
        source.connect(context.destination)
        const entry: TimelineEntry = {
          source,
          startedAt: 0,
          duration: buffer.duration,
          settled: false,
          token: mark,
        }
        source.onended = () => markSettled(entry)
        // 首段即刻起播（留 50ms 缓冲），后续段落接在前一段的时间轴尾部，无缝衔接
        const startAt = Math.max(context.currentTime + 0.05, nextStartTime)
        entry.startedAt = startAt
        nextStartTime = startAt + entry.duration
        source.start(startAt)
        entries.add(entry)
        playingCount += 1
      } finally {
        pendingCount -= 1
        tryResolveIdle()
      }
    },
    whenIdle() {
      if (playingCount === 0 && pendingCount === 0) return Promise.resolve()
      return new Promise<void>((resolve) => {
        idleWaiters.push(resolve)
      })
    },
    queuedSeconds() {
      if (!context) return 0
      return Math.max(0, nextStartTime - context.currentTime)
    },
    isRunning() {
      // 手势层等它确认上下文真正 running 后才摘兜底监听：resume 被自动播放
      // 策略拒绝时，后续手势还要能继续重试
      return context?.state === 'running'
    },
    markTimeline() {
      // 返回值本身就是本句令牌：回滚按「句子归属」判定，不按成员快照判定
      // ——取标记时上一句可能还有块挂在排段链条里（不在任何快照里），按
      // 快照判定会把它们误掐掉，上一句结尾被静默截掉。快照只留重试对齐
      // 时间轴要用的 nextStartTime：条目集合回滚判定用不到，随令牌留在
      // rolledBackTokens 里还会间接持有上一句的音频缓冲
      return { nextStartTime }
    },
    rollbackTimeline(mark) {
      const snapshot = mark as { nextStartTime: number } | undefined
      if (!snapshot) return
      // 标记对象本身即句子令牌：迟到的排段（还在链条 / 恢复等待里）据此整块丢弃
      rolledBackTokens.add(mark)
      // 只掐「令牌相同且未起播」的块（本句自己的尾块）；其余（上一句的块、
      // 失败句已起播的半块——听感上无法撤回）随它播完。快照里的
      // nextStartTime 是失败句首块的排队起点、已在过去，重试块必须排到
      // 仍在播的保留块结束之后，否则新旧两块叠着播会重复半句
      let resumeAt = snapshot.nextStartTime
      for (const entry of [...entries]) {
        const sameSentence = mark !== undefined && entry.token === mark
        if (sameSentence && context && context.currentTime < entry.startedAt) {
          try {
            entry.source.stop()
          } catch {
            /* 尚未 start 或已 stop 时忽略 */
          }
          markSettled(entry)
          continue
        }
        resumeAt = Math.max(resumeAt, entry.startedAt + entry.duration)
      }
      nextStartTime = Math.min(nextStartTime, resumeAt)
      tryResolveIdle()
    },
    async pause() {
      pausedByUser = true
      if (context && context.state === 'running') await context.suspend().catch(() => undefined)
    },
    async resume() {
      pausedByUser = false
      if (context && context.state === 'suspended') await context.resume().catch(() => undefined)
    },
    reset() {
      clearTimeline()
    },
    dispose() {
      clearTimeline()
      if (context && context.state !== 'closed') void context.close().catch(() => undefined)
      context = null
    },
  }
}
