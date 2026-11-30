package com.poachedegg.agentmate.media

import android.media.AudioTrack
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * AudioTrack 输出的播完判定（drain）在 JVM 里的真实验证：注入假轨道句柄，
 * 复现旧缺陷的条件——播放态恒为 PLAYING、缓冲容量恒定——并断言头位置到达
 * 已写入帧数后 drain 必须返回；暂停/停止/释放在一个轮询周期内生效。
 * AudioTrack.PLAYSTATE_* 是编译期内联常量，JVM 单测可直接引用。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class AudioTrackSinkTest {

    /** 假轨道句柄：播放态/头位置可脚本化，缓冲容量模拟真机恒为 12000 帧 */
    private class FakeTrack : AudioTrackHandle {
        var state = AudioTrack.PLAYSTATE_PLAYING
        var head = 0
        val writes = mutableListOf<ByteArray>()
        var pauseCalls = 0
        var playCalls = 0
        var flushCalls = 0
        var releaseCalls = 0

        override val playState: Int get() = state

        // 模拟真机：容量上限恒定，不随播放变化（旧实现误把它当剩余量）
        override val bufferSizeInFrames: Int = 12_000

        override val playbackHeadPosition: Int get() = head

        override fun write(pcm: ByteArray, offsetInBytes: Int, sizeInBytes: Int): Int {
            writes += pcm.copyOfRange(offsetInBytes, offsetInBytes + sizeInBytes)
            return sizeInBytes
        }

        override fun play() {
            playCalls += 1
            state = AudioTrack.PLAYSTATE_PLAYING
        }

        override fun pause() {
            pauseCalls += 1
            state = AudioTrack.PLAYSTATE_PAUSED
        }

        override fun flush() {
            flushCalls += 1
        }

        override fun release() {
            releaseCalls += 1
        }
    }

    /** 4800 字节 @24kHz 16 位单声道 = 2400 帧 = 100ms 音频 */
    private val chunk = ByteArray(4_800)

    @Test
    fun `播放态与缓冲不变头位置到达已写入帧数后返回`() = runTest {
        val track = FakeTrack()
        val sink = AudioTrackSink { track }
        sink.start(24_000)
        sink.write(chunk)
        assertEquals(1, track.writes.size)

        // 本 bug 的原样条件：播放态恒 PLAYING、缓冲大小恒 12000，
        // 旧实现的循环条件恒真永不退出；新实现靠头位置在 50ms（虚拟时间）追平后返回
        launch {
            delay(50)
            track.head = 2_400
        }
        sink.drain()

        assertTrue("头位置应已追平已写入帧数", track.head >= 2_400)
    }

    @Test
    fun `轨道暂停后 drain 一个轮询周期内返回`() = runTest {
        val track = FakeTrack()
        val sink = AudioTrackSink { track }
        sink.start(24_000)
        sink.write(chunk)
        sink.pause()

        val start = testScheduler.currentTime
        sink.drain()

        assertEquals(AudioTrack.PLAYSTATE_PAUSED, track.state)
        assertTrue(
            "应在首个轮询周期（${DrainPoll.MS}ms）内返回，实际耗时 ${testScheduler.currentTime - start}ms",
            testScheduler.currentTime - start <= DrainPoll.MS,
        )
    }

    @Test
    fun `轨道停止后 drain 一个轮询周期内返回`() = runTest {
        val track = FakeTrack()
        val sink = AudioTrackSink { track }
        sink.start(24_000)
        sink.write(chunk)
        track.state = AudioTrack.PLAYSTATE_STOPPED

        val start = testScheduler.currentTime
        sink.drain()

        assertTrue(
            "应在首个轮询周期（${DrainPoll.MS}ms）内返回，实际耗时 ${testScheduler.currentTime - start}ms",
            testScheduler.currentTime - start <= DrainPoll.MS,
        )
    }

    @Test
    fun `释放后 drain 一个轮询周期内返回且只释放一次`() = runTest {
        val track = FakeTrack()
        val sink = AudioTrackSink { track }
        sink.start(24_000)
        sink.write(chunk)
        // 头位置永不推进：只有 stop() 的同步释放路径能结束 drain
        launch {
            delay(60)
            sink.release()
        }
        sink.drain()

        assertEquals(1, track.releaseCalls)
    }

    /** 让断言与实现共用同一个轮询周期口径 */
    private object DrainPoll {
        const val MS = 20L
    }
}
