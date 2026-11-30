/**
 * 真实麦克风设备：getUserMedia + AudioWorklet（ScriptProcessor 兜底）采集
 * Float32 采样，推给录音机做重采样与编码。
 *
 * AudioContext 工厂与 getUserMedia 都可注入——测试与特殊环境用假实现，
 * 不真的开麦克风。音量电平不用 AnalyserNode：AudioWorklet 已经把 Float32
 * 采样送到了主线程，直接在采样上算 RMS 即可，还免掉第二条音频通路。
 */

import type { AudioDevice, AudioChunk } from './recorder'

/** 麦克风打开失败的归类：界面据此给出对应的说明文案（文案在 locales，不在设备层） */
export type MicErrorReason = 'denied' | 'notFound' | 'busy' | 'unsupported' | 'unknown'

/** 麦克风不可用（授权被拒、无设备、被占用等）；只带原因码，不带展示文案 */
export class MicDeviceError extends Error {
  constructor(
    readonly reason: MicErrorReason,
  ) {
    super(`mic device error: ${reason}`)
    this.name = 'MicDeviceError'
  }

  /** 授权被明确拒绝——界面据此给「去设置里允许」的说明与重试入口 */
  get permissionDenied(): boolean {
    return this.reason === 'denied'
  }
}

export interface MicrophoneDeviceOptions {
  /** AudioContext 工厂注入点；缺省用浏览器构造函数 */
  audioContextFactory?: () => AudioContext
  /** getUserMedia 注入点；缺省 navigator.mediaDevices.getUserMedia */
  getUserMedia?: typeof navigator.mediaDevices.getUserMedia
}

/** AudioWorklet 处理器源码：把输入第 0 通道拷贝后发回主线程（Blob URL 加载，免打包配置） */
const WORKLET_CODE = `
class AmPcmCapture extends AudioWorkletProcessor {
  process(inputs) {
    const channel = inputs[0] && inputs[0][0]
    if (channel) this.port.postMessage(new Float32Array(channel))
    return true
  }
}
registerProcessor('am-pcm-capture', AmPcmCapture)
`

function mapGetUserMediaError(error: unknown): MicDeviceError {
  const name = error instanceof Error ? error.name : ''
  if (name === 'NotAllowedError' || name === 'SecurityError') {
    return new MicDeviceError('denied')
  }
  if (name === 'NotFoundError' || name === 'OverconstrainedError') {
    return new MicDeviceError('notFound')
  }
  if (name === 'NotReadableError') {
    return new MicDeviceError('busy')
  }
  return new MicDeviceError('unknown')
}

export function createMicrophoneDevice(options: MicrophoneDeviceOptions = {}): AudioDevice {
  let stream: MediaStream | null = null
  let context: AudioContext | null = null
  let source: MediaStreamAudioSourceNode | null = null
  let worklet: AudioWorkletNode | null = null
  let processor: ScriptProcessorNode | null = null
  let sink: GainNode | null = null
  let workletUrl: string | null = null

  const getMedia =
    options.getUserMedia ??
    ((constraints: MediaStreamConstraints) => navigator.mediaDevices.getUserMedia(constraints))

  /** 释放所有已取得的资源；start 失败路径与 stop 共用，保证麦克风不留挂着 */
  async function release(): Promise<void> {
    // 代数守卫：先把当前这组引用捕获并同步清掉，再按捕获值异步释放。
    // release 在 await context.close() 期间可能已有新的 start 装好下一组资源，
    // 若收尾时再无条件清空闭包变量，旧实例会把新引用也清掉（麦克风失控、
    // 无法再 stop），甚至把新 context 当成自己的关掉。
    const workletRef = worklet
    const processorRef = processor
    const sinkRef = sink
    const sourceRef = source
    const streamRef = stream
    const contextRef = context
    const workletUrlRef = workletUrl
    worklet = null
    processor = null
    sink = null
    source = null
    stream = null
    context = null
    workletUrl = null
    // 断开顺序无所谓，逐个容错清理即可；目的是彻底释放麦克风
    try {
      workletRef?.disconnect()
      processorRef?.disconnect()
      sinkRef?.disconnect()
      sourceRef?.disconnect()
    } catch {
      /* 已断开或节点失效时忽略 */
    }
    streamRef?.getTracks().forEach((track) => track.stop())
    if (contextRef && contextRef.state !== 'closed') {
      await contextRef.close().catch(() => undefined)
    }
    if (workletUrlRef) URL.revokeObjectURL(workletUrlRef)
  }

  return {
    async start(onChunk: (chunk: AudioChunk) => void) {
      try {
        stream = await getMedia({ audio: true })
      } catch (error) {
        throw mapGetUserMediaError(error)
      }
      // 拿到媒体流之后的任何失败都要自己释放轨道：授权弹窗已通过，
      // 调用方未必会（或来得及）调 stop，麦克风不能一直开着
      try {
        context = (options.audioContextFactory ?? (() => new AudioContext()))()
        // 用户手势触发的 start 可能落在挂起状态，先恢复再接线
        if (context.state === 'suspended') await context.resume().catch(() => undefined)
        source = context.createMediaStreamSource(stream)

        const forward = (samples: Float32Array) =>
          onChunk({ samples, sampleRate: context!.sampleRate })

        const connected = await connectCaptureNode(forward)
        if (!connected) throw new MicDeviceError('unsupported')
      } catch (error) {
        await release()
        throw error
      }
    },

    async stop() {
      await release()
    },
  }

  /** 接采集节点：优先 AudioWorklet，环境不支持或加载失败时退回 ScriptProcessor */
  async function connectCaptureNode(forward: (samples: Float32Array) => void): Promise<boolean> {
    if (!context || !source) return false
    // 采集通路不发声：统一接一个 0 增益节点到 destination，保证节点被调度
    sink = context.createGain()
    sink.gain.value = 0
    sink.connect(context.destination)

    if (context.audioWorklet) {
      try {
        const blob = new Blob([WORKLET_CODE], { type: 'application/javascript' })
        workletUrl = URL.createObjectURL(blob)
        await context.audioWorklet.addModule(workletUrl)
        worklet = new AudioWorkletNode(context, 'am-pcm-capture')
        worklet.port.onmessage = (event) => {
          const samples = event.data as Float32Array
          if (samples?.length) forward(samples)
        }
        source.connect(worklet)
        worklet.connect(sink)
        return true
      } catch {
        // 某些内核的 worklet 不可用：清掉半成品走兜底
        try {
          worklet?.disconnect()
        } catch {
          /* 忽略 */
        }
        worklet = null
        if (workletUrl) URL.revokeObjectURL(workletUrl)
        workletUrl = null
      }
    }

    if (typeof context.createScriptProcessor !== 'function') return false
    processor = context.createScriptProcessor(4096, 1, 1)
    processor.onaudioprocess = (event) => {
      const input = event.inputBuffer.getChannelData(0)
      if (input.length) forward(new Float32Array(input))
    }
    source.connect(processor)
    processor.connect(sink)
    return true
  }
}
