/**
 * 口述速记录音封装（V1–V3）统一出口：
 * - VoiceRecorder：分段、计时、WAV 编码（可注入设备与时钟）；
 * - createMicrophoneDevice：真实麦克风（AudioWorklet，ScriptProcessor 兜底）；
 * - computeCutPoints：切段点纯函数（测试用）；
 * - encodeWav / resampleLinear：底层纯函数。
 */
export { VoiceRecorder, MAX_SEGMENTS } from './recorder'
export type {
  AudioChunk,
  AudioDevice,
  RecordedSegment,
  RecorderClock,
  RecorderStatus,
  RecorderTick,
  VoiceRecorderOptions,
} from './recorder'
export { createMicrophoneDevice, MicDeviceError } from './device'
export type { MicrophoneDeviceOptions, MicErrorReason } from './device'
export { computeCutPoints, DEFAULT_SEGMENTER_OPTIONS, LEVEL_FRAME_MS, SegmentPlanner } from './segmenter'
export type { SegmenterOptions } from './segmenter'
export { encodeWav, TARGET_SAMPLE_RATE, WAV_HEADER_BYTES, wavDurationMs, samplesDurationMs } from './wav'
export { resampleLinear } from './resample'
