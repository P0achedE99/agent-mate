package com.poachedegg.agentmate.ui.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * 视频播放器会话的进入 / 释放配对（接口隔离，不构造真实 Media3 播放器）：
 * 组合侧构造会话即建播放器、bind 换绑地址、release 释放；加载就绪状态透传
 * 给来源绑定决策（videoBindTarget）。
 */
class VideoPlayerSessionTest {

    /** 假播放器：只记录调用，不触碰 android.view / Media3 */
    private class FakePlayer : MessageVideoPlayer {
        val boundUrls = mutableListOf<String>()
        var released = false
        var loaded = false

        override val view: android.view.View
            get() = error("单测不触碰真实视图")

        override val hasLoadedMedia: Boolean
            get() = loaded

        override fun bind(url: String) {
            boundUrls += url
        }

        override fun release() {
            released = true
        }
    }

    /** 假工厂：记录创建出的播放器 */
    private class FakeFactory : MessageVideoPlayerFactory {
        val players = mutableListOf<FakePlayer>()

        override fun createPlayer(): MessageVideoPlayer {
            val player = FakePlayer()
            players += player
            return player
        }
    }

    @Test
    fun `进入组合建一个播放器并绑定地址`() {
        val factory = FakeFactory()
        val session = VideoPlayerSession(factory)
        assertEquals(1, factory.players.size)

        session.bind("https://example.com/demo.mp4")
        assertEquals(listOf("https://example.com/demo.mp4"), factory.players.single().boundUrls)
        assertFalse(factory.players.single().released)
    }

    @Test
    fun `离开组合释放且只释放一次`() {
        val factory = FakeFactory()
        val session = VideoPlayerSession(factory)
        session.bind("https://example.com/demo.mp4")

        session.release()

        assertTrue(factory.players.single().released)
    }

    @Test
    fun `会话透传播放器的加载就绪状态`() {
        val factory = FakeFactory()
        val session = VideoPlayerSession(factory)
        val player = factory.players.single()

        assertFalse(session.hasLoadedMedia)
        player.loaded = true
        assertTrue(session.hasLoadedMedia)
    }
}

/**
 * 来源绑定决策的固化测试（C1 回归）：已成功加载的源保持不切（在播不被本地
 * 落盘重建）；从未绑定、或上次加载失败的，来源一变就绑新源——「同一个文件」
 * 也不沿用死掉的绑定；没有可用来源返回空（组合层显示占位）。
 */
class VideoBindTargetTest {

    @Test
    fun `从未绑定过有源就绑`() {
        assertEquals(
            "file:///data/media/v.mp4",
            videoBindTarget(lastBound = null, hasLoadedMedia = false, source = "file:///data/media/v.mp4"),
        )
    }

    @Test
    fun `已成功加载的源不被本地落盘切走`() {
        assertEquals(
            "https://example.com/v.mp4",
            videoBindTarget(
                lastBound = "https://example.com/v.mp4",
                hasLoadedMedia = true,
                source = "file:///data/media/v.mp4",
            ),
        )
    }

    @Test
    fun `上次加载失败来源一变就绑新源_同一文件也不沿用`() {
        assertEquals(
            "file:///data/media/v.mp4",
            videoBindTarget(
                lastBound = "https://example.com/v.mp4",
                hasLoadedMedia = false,
                source = "file:///data/media/v.mp4",
            ),
        )
    }

    @Test
    fun `无可用来源返回空_组合层显示占位`() {
        assertNull(videoBindTarget("https://example.com/v.mp4", hasLoadedMedia = true, source = null))
        assertNull(videoBindTarget(null, hasLoadedMedia = false, source = null))
    }
}
