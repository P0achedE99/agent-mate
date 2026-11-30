package com.poachedegg.agentmate.media

import java.io.IOException
import java.io.InputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 朗读播放器（G4）：PCM 分块写入、暂停/继续、停止清队、句子串行合成、
 * 失败终止与剩余句子丢弃、音频焦点失去自动暂停、停止时输出恰好释放一次。
 * 全部用假合成源与假输出；合成源用 CompletableDeferred 造真实挂起点，
 * 时序由测试调度器完全确定，不碰 android.media。
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpeechPlayerTest {

    /** 记录全部交互的假输出 */
    private class FakeSink : SpeechAudioSink {
        val writes = mutableListOf<ByteArray>()
        var started = 0
        var drains = 0
        var pauses = 0
        var resumes = 0
        var released = false
        var releaseCalls = 0

        override fun start(sampleRate: Int) {
            started += 1
        }

        override fun write(pcm: ByteArray) {
            writes += pcm
        }

        override suspend fun drain() {
            drains += 1
        }

        override fun pause() {
            pauses += 1
        }

        override fun resume() {
            resumes += 1
        }

        override fun release() {
            released = true
            releaseCalls += 1
        }
    }

    /** 按块返回的假音频流：每次 read 最多吐出一个块，模拟流式到达 */
    private class FakeStream(private val chunks: List<ByteArray>) : InputStream() {
        private var chunkIndex = 0
        private var posInChunk = 0

        override fun read(): Int {
            val b = ByteArray(1)
            return if (read(b, 0, 1) <= 0) -1 else b[0].toInt()
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (chunkIndex >= chunks.size) return -1
            val chunk = chunks[chunkIndex]
            if (posInChunk >= chunk.size) {
                chunkIndex += 1
                posInChunk = 0
                return read(b, off, len)
            }
            val n = minOf(len, chunk.size - posInChunk)
            System.arraycopy(chunk, posInChunk, b, off, n)
            posInChunk += n
            return n
        }
    }

    /**
     * 可脚本化的假合成源：记录请求顺序；某句配了 gate 就真实挂起等待放行
     * （模拟网络中的合成请求），failOn 里的句子抛错模拟 429/网络失败。
     */
    private class FakeSynthesizer : SpeechSynthesizer {
        val calls = mutableListOf<String>()
        val streamsBySentence = mutableMapOf<String, List<ByteArray>>()
        val failOn = mutableSetOf<String>()
        val gates = mutableMapOf<String, CompletableDeferred<Unit>>()

        override suspend fun synthesize(text: String): SpeechAudioStream {
            calls += text
            gates[text]?.await()
            if (text in failOn) throw RuntimeException("synthesis failed: $text")
            return SpeechAudioStream(FakeStream(streamsBySentence[text] ?: listOf(byteArrayOf(1))))
        }
    }

    /** 可手动触发的假焦点控制器 */
    private class FakeFocus : SpeechFocusController {
        var acquireCalls = 0
        var releaseCalls = 0
        var granted = true
        private var onLoss: (() -> Unit)? = null

        override fun acquire(onLoss: () -> Unit): Boolean {
            acquireCalls += 1
            this.onLoss = onLoss
            return granted
        }

        override fun release() {
            releaseCalls += 1
            onLoss = null
        }

        fun simulateLoss() {
            onLoss?.invoke()
        }
    }

    private val sink = FakeSink()

    /** 被测播放器：worker 与调度器都挂到当前 TestScope 的调度器上，时序确定 */
    private fun TestScope.newPlayer(
        synthesizer: SpeechSynthesizer,
        focus: SpeechFocusController? = null,
    ): SpeechPlayer = SpeechPlayer(
        synthesizer = synthesizer,
        scope = CoroutineScope(StandardTestDispatcher(testScheduler)),
        sinkFactory = { sink },
        dispatcher = StandardTestDispatcher(testScheduler),
        focus = focus,
    )

    @Test
    fun `分块流式写入按序到达`() = runTest {
        val synth = FakeSynthesizer().apply {
            streamsBySentence["第一句"] = listOf(byteArrayOf(1, 2), byteArrayOf(3), byteArrayOf(4, 5, 6))
        }
        val player = newPlayer(synth)
        player.enqueue("第一句")
        advanceUntilIdle()

        assertEquals(1, sink.started)
        assertEquals(3, sink.writes.size)
        assertTrue(sink.writes[0] contentEquals byteArrayOf(1, 2))
        assertTrue(sink.writes[1] contentEquals byteArrayOf(3))
        assertTrue(sink.writes[2] contentEquals byteArrayOf(4, 5, 6))
        assertEquals(1, sink.drains)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    @Test
    fun `多句串行合成按入队顺序请求`() = runTest {
        val synth = FakeSynthesizer().apply {
            streamsBySentence["甲。"] = listOf(byteArrayOf(1))
            streamsBySentence["乙。"] = listOf(byteArrayOf(2))
            streamsBySentence["丙。"] = listOf(byteArrayOf(3))
        }
        val player = newPlayer(synth)
        player.enqueue("甲。")
        player.enqueue("乙。")
        player.enqueue("丙。")
        advanceUntilIdle()

        assertEquals(listOf("甲。", "乙。", "丙。"), synth.calls)
        assertEquals(3, sink.drains)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    @Test
    fun `暂停后停写恢复后继续`() = runTest {
        val synth = FakeSynthesizer().apply {
            streamsBySentence["长句"] = listOf(byteArrayOf(1), byteArrayOf(2), byteArrayOf(3))
        }
        val player = newPlayer(synth)
        player.pause()
        player.enqueue("长句")
        advanceUntilIdle()

        // 暂停期间一块都不写也不合成，状态停在暂停态
        assertEquals(0, sink.writes.size)
        assertEquals(0, synth.calls.size)
        assertTrue(player.state.value is SpeechPlayer.State.Paused)

        player.resume()
        advanceUntilIdle()

        assertEquals(3, sink.writes.size)
        // 恢复时输出已存在，AudioTrack 被唤醒
        assertEquals(1, sink.resumes)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    @Test
    fun `停止清空剩余句子并释放输出`() = runTest {
        val synth = FakeSynthesizer().apply {
            gates["第一句"] = CompletableDeferred()
            gates["第二句"] = CompletableDeferred()
            gates["第三句"] = CompletableDeferred()
        }
        val player = newPlayer(synth)
        player.enqueue("第一句")
        player.enqueue("第二句")
        player.enqueue("第三句")
        // worker 推进到第一句的合成挂起点
        advanceUntilIdle()
        assertEquals(listOf("第一句"), synth.calls)
        assertTrue(player.isActive)

        player.stop()
        advanceUntilIdle()

        // 停止：挂起的合成被取消，未读的句子被丢弃，输出释放
        // （sink 已创建但还没收到音频，released 照样复位）
        assertFalse(player.isActive)
        assertTrue(sink.released)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertEquals(0, sink.started)
        assertFalse("第二句不应再送合成", synth.calls.contains("第二句"))

        // 停止后重新入队可以继续（worker 重新拉起，输出重建）
        player.enqueue("新的一句")
        advanceUntilIdle()
        assertEquals(listOf("第一句", "新的一句"), synth.calls)
        assertEquals(1, sink.started)
    }

    @Test
    fun `合成失败终止朗读并丢弃剩余句子`() = runTest {
        val synth = FakeSynthesizer().apply {
            failOn += "第二句"
            streamsBySentence["第一句"] = listOf(byteArrayOf(1))
        }
        val player = newPlayer(synth)
        val failures = mutableListOf<Throwable>()
        player.enqueue("第一句")
        player.enqueue("第二句")
        player.enqueue("第三句")
        advanceUntilIdle()
        // 失败流带 replay：订阅发生在失败之后也能拿到最近一次失败
        val collectorScope = CoroutineScope(StandardTestDispatcher(testScheduler))
        collectorScope.launch { player.failures.collect { failures += it } }
        advanceUntilIdle()

        // 只请求到失败的那句；第三句被丢弃；状态与输出复位
        assertEquals(listOf("第一句", "第二句"), synth.calls)
        assertEquals(1, failures.size)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertFalse(player.isActive)
        assertTrue(sink.released)
    }

    @Test
    fun `失去音频焦点自动暂停`() = runTest {
        val focus = FakeFocus()
        val synth = FakeSynthesizer().apply {
            // 首句合成挂起，让失焦发生在朗读进行中：
            // 自然播完后焦点已随本轮释放，不会再有失焦回调
            gates["甲"] = CompletableDeferred()
            streamsBySentence["甲"] = listOf(byteArrayOf(1))
            streamsBySentence["乙"] = listOf(byteArrayOf(2))
        }
        val player = newPlayer(synth, focus)
        player.enqueue("甲")
        advanceUntilIdle()

        assertEquals(1, focus.acquireCalls)
        assertEquals(listOf("甲"), synth.calls)

        focus.simulateLoss()
        assertTrue(player.state.value is SpeechPlayer.State.Paused)

        // 失焦期间新句子只入队：不合成也不播放
        player.enqueue("乙")
        advanceUntilIdle()
        assertEquals(listOf("甲"), synth.calls)
        assertEquals(0, sink.resumes)

        // 恢复放行首句合成并继续读完
        player.resume()
        synth.gates["甲"]?.complete(Unit)
        advanceUntilIdle()
        assertEquals(listOf("甲", "乙"), synth.calls)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    @Test
    fun `拿不到焦点时放弃本次朗读并报错`() = runTest {
        val focus = FakeFocus().apply { granted = false }
        val synth = FakeSynthesizer()
        val player = newPlayer(synth, focus)
        val failures = mutableListOf<Throwable>()
        player.enqueue("句子")
        advanceUntilIdle()
        // 失败流带 replay：订阅发生在失败之后也能拿到最近一次失败；
        // 收集器挂到与 worker 同款的独立测试作用域上（不阻塞 runTest 收尾）
        val collectorScope = CoroutineScope(StandardTestDispatcher(testScheduler))
        collectorScope.launch { player.failures.collect { failures += it } }
        advanceUntilIdle()

        assertEquals(0, synth.calls.size)
        assertEquals(1, failures.size)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    @Test
    fun `空白句子不入队`() = runTest {
        val synth = FakeSynthesizer()
        val player = newPlayer(synth)
        player.enqueue("   ")
        advanceUntilIdle()
        assertEquals(0, synth.calls.size)
        assertFalse(player.isActive)
    }

    /**
     * 模拟旧实现的卡死场景：drain 里的等待像 Thread.sleep 一样不被协程取消
     * 打断，只有 stop() 同步释放输出后才能退出；释放必须恰好发生一次。
     */
    private class StuckDrainSink : SpeechAudioSink {
        val drainEntered = CompletableDeferred<Unit>()
        var releaseCalls = 0
        private var released = false

        override fun start(sampleRate: Int) = Unit

        override fun write(pcm: ByteArray) = Unit

        override suspend fun drain() {
            drainEntered.complete(Unit)
            while (!released) {
                withContext(NonCancellable) { delay(20) }
            }
        }

        override fun pause() = Unit

        override fun resume() = Unit

        override fun release() {
            releaseCalls += 1
            released = true
        }
    }

    @Test
    fun `drain 卡住时停止后 worker 结束且释放恰好一次`() = runTest {
        val stuckSink = StuckDrainSink()
        val synth = FakeSynthesizer().apply { streamsBySentence["卡住句"] = listOf(byteArrayOf(1)) }
        val player = SpeechPlayer(
            synthesizer = synth,
            scope = CoroutineScope(StandardTestDispatcher(testScheduler)),
            sinkFactory = { stuckSink },
            dispatcher = StandardTestDispatcher(testScheduler),
        )
        player.enqueue("卡住句")
        // worker 推进到 drain 并挂住（此刻只有 stop 能解开）
        runCurrent()
        assertTrue(stuckSink.drainEntered.isCompleted)

        player.stop()
        advanceUntilIdle()

        // worker 在 drain 中被停掉后必须结束；同步释放 + finally 只放行一次
        assertFalse(player.isActive)
        assertEquals(1, stuckSink.releaseCalls)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
    }

    /** 第 2 块抛 IOException 的音频流：模拟流式响应读取中途断开 */
    private class ExplodingStream : InputStream() {
        private var reads = 0

        override fun read(): Int = throw IOException()

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            reads += 1
            if (reads >= 2) throw IOException("流中途断开")
            b[off] = 1
            return 1
        }
    }

    @Test
    fun `流中途读取失败发出失败释放输出并转空闲`() = runTest {
        val synth = object : SpeechSynthesizer {
            override suspend fun synthesize(text: String): SpeechAudioStream =
                SpeechAudioStream(ExplodingStream())
        }
        val player = newPlayer(synth)
        player.enqueue("断流句")
        advanceUntilIdle()
        val failures = mutableListOf<Throwable>()
        val collectorScope = CoroutineScope(StandardTestDispatcher(testScheduler))
        collectorScope.launch { player.failures.collect { failures += it } }
        advanceUntilIdle()

        assertEquals(1, failures.size)
        assertTrue(sink.released)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertFalse(player.isActive)
    }

    @Test
    fun `自然播完后释放输出与焦点再次朗读重建输出`() = runTest {
        val focus = FakeFocus()
        val created = mutableListOf<FakeSink>()
        val synth = FakeSynthesizer().apply {
            streamsBySentence["第一轮"] = listOf(byteArrayOf(1))
            streamsBySentence["第二轮"] = listOf(byteArrayOf(2))
        }
        // sink 工厂每轮造新实例：验证自然播完后旧实例确实释放、新一轮另起新实例
        val player = SpeechPlayer(
            synthesizer = synth,
            scope = CoroutineScope(StandardTestDispatcher(testScheduler)),
            sinkFactory = { FakeSink().also { created += it } },
            dispatcher = StandardTestDispatcher(testScheduler),
            focus = focus,
        )
        val failures = mutableListOf<Throwable>()
        val collectorScope = CoroutineScope(StandardTestDispatcher(testScheduler))
        collectorScope.launch { player.failures.collect { failures += it } }
        player.enqueue("第一轮")
        advanceUntilIdle()

        // 自然播完：worker 退出，输出恰好释放一次、焦点释放、无失败提示
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertFalse(player.isActive)
        assertEquals(1, created.size)
        assertEquals("自然播完应恰好释放一次", 1, created[0].releaseCalls)
        assertEquals(1, focus.releaseCalls)
        assertTrue("自然播完不应报失败", failures.isEmpty())

        // 再次入队：重新拿焦点、重建输出并完整播完
        player.enqueue("第二轮")
        advanceUntilIdle()
        assertEquals(2, focus.acquireCalls)
        assertEquals(listOf("第一轮", "第二轮"), synth.calls)
        assertEquals(1, created[1].started)
        assertEquals(1, created[1].writes.size)
        assertTrue(created[1].writes[0] contentEquals byteArrayOf(2))
        assertEquals(1, created[1].drains)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertFalse(player.isActive)
    }

    /** 一直阻塞在 read 上的假流：只有 close 放行，模拟挂在网络读上的真实阻塞 */
    private class HangingStream : InputStream() {
        val readEntered = CountDownLatch(1)
        val closeCalls = AtomicInteger(0)
        private val closed = CountDownLatch(1)

        override fun read(): Int = -1

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            readEntered.countDown()
            closed.await()
            throw IOException("输入流已被关闭")
        }

        override fun close() {
            // close 幂等（stop 与 use 的清理都会调），只记第一次
            if (closed.count == 0L) return
            closeCalls.incrementAndGet()
            closed.countDown()
        }
    }

    @Test
    fun `停止时立即关闭在途流且不报失败`() = runTest {
        val stream = HangingStream()
        val synth = object : SpeechSynthesizer {
            override suspend fun synthesize(text: String): SpeechAudioStream =
                SpeechAudioStream(stream)
        }
        // read 是真阻塞（CountDownLatch），worker 必须跑在真实线程上；
        // 断言间的同步全靠闭锁与轮询，不依赖脆弱时序
        val player = SpeechPlayer(
            synthesizer = synth,
            scope = CoroutineScope(Dispatchers.IO),
            sinkFactory = { sink },
            dispatcher = Dispatchers.IO,
        )
        val failures = mutableListOf<Throwable>()
        val collectorScope = CoroutineScope(StandardTestDispatcher(testScheduler))
        collectorScope.launch { player.failures.collect { failures += it } }
        player.enqueue("慢句")

        // worker 阻塞在 read 上（真实场景是挂在网络读），停止前流不该被关
        assertTrue("worker 应已进入 read", stream.readEntered.await(5, TimeUnit.SECONDS))
        assertTrue(player.isActive)
        assertEquals(0, stream.closeCalls.get())

        player.stop()

        // 关流让 read 立即醒来，worker 应在一个读周期内退出而不是等流结束
        val deadline = System.currentTimeMillis() + 5_000
        while (player.isActive && System.currentTimeMillis() < deadline) {
            delay(10)
        }
        advanceUntilIdle()

        // stop 关闭在途输入（幂等：use 的清理不再重复计数），读异常不算合成失败
        assertEquals(1, stream.closeCalls.get())
        assertFalse(player.isActive)
        assertTrue(sink.released)
        assertEquals(SpeechPlayer.State.Idle, player.state.value)
        assertTrue("停止引发的读异常不应进失败流", failures.isEmpty())
    }
}
