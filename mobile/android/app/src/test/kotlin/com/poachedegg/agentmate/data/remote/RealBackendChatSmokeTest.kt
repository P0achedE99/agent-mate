package com.poachedegg.agentmate.data.remote

import com.poachedegg.agentmate.data.network.AuthInterceptor
import com.poachedegg.agentmate.data.network.InMemoryTokenStore
import com.poachedegg.agentmate.data.network.RefreshOutcome
import com.poachedegg.agentmate.data.network.refreshOutcomeOf
import com.poachedegg.agentmate.data.network.TokenAuthenticator
import com.poachedegg.agentmate.data.network.TokenPair
import com.poachedegg.agentmate.data.remote.dto.MessageStartEventData
import com.poachedegg.agentmate.data.remote.dto.RefreshTokenRequest
import com.poachedegg.agentmate.data.remote.dto.SendMessageRequest
import com.poachedegg.agentmate.data.repository.AgentRepositoryImpl
import com.poachedegg.agentmate.data.repository.AuthRepositoryImpl
import com.poachedegg.agentmate.data.repository.ChatStreamOutcome
import com.poachedegg.agentmate.data.repository.ChatStreamRequest
import com.poachedegg.agentmate.data.repository.ConversationRepositoryImpl
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.AgentForm
import com.poachedegg.agentmate.model.ChatEvent
import com.poachedegg.agentmate.model.FeedbackRating
import com.poachedegg.agentmate.model.FinishReason
import com.poachedegg.agentmate.model.MessageRole
import com.poachedegg.agentmate.model.MessageStatus
import com.poachedegg.agentmate.model.MessageTree
import com.poachedegg.agentmate.model.SyncEvent
import com.poachedegg.agentmate.ui.chat.ChatStreamSession
import kotlinx.coroutines.CoroutineName
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelChildren
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancelChildren
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Assume
import org.junit.Test
import retrofit2.Retrofit
import retrofit2.converter.kotlinx.serialization.asConverterFactory
import java.io.IOException
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.TimeUnit

/**
 * 真实后端对话冒烟测试（联调用）。
 *
 * 只在设置 AGENTMATE_REAL_BASE_URL / AGENTMATE_REAL_EMAIL / AGENTMATE_REAL_PASSWORD
 * 时运行，凭据只经环境变量传入，不写进任何文件、夹具或日志。
 * 走真实网络层与仓库层：Retrofit + OkHttp SSE + ConversationRepository +
 * SseParser + ChatStreamSession + MessageTree + SyncChannelManager。
 * 调试包 BuildConfig.API_BASE_URL 指向模拟器地址，这里一律用环境变量地址组网。
 */
class RealBackendChatSmokeTest {

    private val baseUrl: String? = System.getenv("AGENTMATE_REAL_BASE_URL")
    private val email: String? = System.getenv("AGENTMATE_REAL_EMAIL")
    private val password: String? = System.getenv("AGENTMATE_REAL_PASSWORD")

    /** 测试中创建、结束后要清理的资源（凭据之外不落任何敏感数据） */
    private val conversationIdsToClean = mutableListOf<String>()
    private val folderIdsToClean = mutableListOf<String>()

    /** 组网结果：真实网络栈 + 真实仓库层 */
    private class Stack(
        val repo: ConversationRepositoryImpl,
        val agentRepo: AgentRepositoryImpl,
        val authRepo: AuthRepositoryImpl,
        val sse: SseClient,
        val store: InMemoryTokenStore,
        val scope: CoroutineScope,
    )

    /** 与 NetworkModule 相同的装配：令牌内存存 + 真实 401 刷新重放 + Retrofit + OkHttp SSE */
    private suspend fun buildStack(base: String, json: Json): Stack {
        val store = InMemoryTokenStore()
        val refreshApi = plainRetrofit(base, json, OkHttpClient()).create(AuthApi::class.java)
        val authenticator = TokenAuthenticator(
            tokenStore = store,
            refresher = com.poachedegg.agentmate.data.network.TokenRefresher(store),
            refresh = { refreshToken ->
                runCatching {
                    val envelope = refreshApi.refresh(RefreshTokenRequest(refreshToken))
                    if (envelope.code == 0 && envelope.data != null) {
                        RefreshOutcome.Success(TokenPair(envelope.data.accessToken, envelope.data.refreshToken))
                    } else {
                        RefreshOutcome.Invalid
                    }
                }.getOrElse(::refreshOutcomeOf)
            },
        )
        val client = OkHttpClient.Builder()
            .addInterceptor(AuthInterceptor(store))
            .authenticator(authenticator)
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(60, TimeUnit.SECONDS)
            .build()
        val sse = SseClient(client.newBuilder().readTimeout(90, TimeUnit.SECONDS).build())
        val authedRetrofit = plainRetrofit(base, json, client)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO + CoroutineName("smoke-sync"))
        return Stack(
            repo = ConversationRepositoryImpl(
                chatApi = authedRetrofit.create(ChatApi::class.java),
                fileApi = authedRetrofit.create(FileApi::class.java),
                sseClient = sse,
                json = json,
                baseUrl = base,
            ),
            agentRepo = AgentRepositoryImpl(
                agentApi = authedRetrofit.create(AgentApi::class.java),
                agentAvatarApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.AgentAvatarApi::class.java),
                fileApi = authedRetrofit.create(FileApi::class.java),
                json = json,
            ),
            authRepo = AuthRepositoryImpl(
                tokenStore = store,
                authApi = TestRetrofit.authApi(base),
                authedAuthApi = authedRetrofit.create(AuthApi::class.java),
                userApi = authedRetrofit.create(com.poachedegg.agentmate.data.remote.UserApi::class.java),
                json = json,
                tokenRefresher = com.poachedegg.agentmate.data.network.TokenRefresher(store),
                syncChannelManager = SyncChannelManager(
                    sseClient = sse,
                    tokenStore = store,
                    json = json,
                    baseUrl = base,
                    sessionGate = com.poachedegg.agentmate.data.sync.SessionGate(),
                    ioDispatcher = Dispatchers.IO,
                    scope = scope,
                ),
                mustChangePasswordSignal = com.poachedegg.agentmate.data.network.MustChangePasswordSignal(),
            accountRevokedSignal = com.poachedegg.agentmate.data.network.AccountRevokedSignal(),
            cacheUserIdProvider = com.poachedegg.agentmate.data.local.cache.UserCacheUserIdProvider(
                persisted = com.poachedegg.agentmate.data.local.cache.InMemoryCacheUserIdPersistedStore(),
            ),
            ),
            sse = sse,
            store = store,
            scope = scope,
        )
    }

    @Test
    fun `真实后端对话全流程冒烟`() = runBlocking {
        Assume.assumeNotNull(baseUrl, email, password)
        val base = baseUrl!!
        val json = TestRetrofit.json
        val stack = buildStack(base, json)
        val repo = stack.repo
        val agentRepo = stack.agentRepo
        val authRepo = stack.authRepo
        val sse = stack.sse
        val scope = stack.scope

        // ---- 0. 登录 ----
        val login = authRepo.login(email!!, password!!)
        assertTrue("登录失败: ${login.exceptionOrNull()?.message}", login.isSuccess)

        try {
            // ---- 1. 建会话（带联网搜索的内置智能体）→ 流式发送 ----
            val agents = agentRepo.listAgents().getOrThrow()
            // 取值位置用 error()（返回 Nothing）：JUnit 的 fail() 返回 void，会把类型退化成 Any
            val agent = agents.firstOrNull { it.isBuiltin && "web_search" in it.enabledTools }
                ?: agents.firstOrNull { it.isBuiltin }
                ?: error("没有可用的内置智能体")
            val conv = repo.createConversation(agent.id).getOrThrow()
            conversationIdsToClean += conv.id

            val (events1, outcome1) = runStream(repo, ChatStreamRequest.Send(conv.id, "请只回复：一"), "场景1首问")
            assertTrue("事件序列未正常终止", outcome1.reachedEnd)
            assertTrue("第一个事件应是 message.start", events1.first() is ChatEvent.MessageStart)
            assertTrue("最后一个事件应是 message.done", events1.last() is ChatEvent.MessageDone)
            assertEquals(FinishReason.STOP, (events1.last() as ChatEvent.MessageDone).finishReason)
            val content1 = joinedDeltas(events1)
            assertTrue("回答应包含「一」，实际：$content1", content1.contains("一"))
            val assistantId1 = (events1.first() as ChatEvent.MessageStart).messageId

            // 收到 done 后立刻读历史：消息已是最终状态（后端时序缺陷已修）
            val saved1 = historyOf(repo, conv.id).first { it.id == assistantId1 }
            assertEquals("流结束后历史里应为已完成状态", MessageStatus.COMPLETED, saved1.status)
            assertEquals("正文拼接应等于落库正文", content1, saved1.content)

            // ---- 2. 上一条刚结束立刻追问：不被 409 拒绝，记得上文 ----
            val second = runCatching {
                runStream(
                    repo,
                    ChatStreamRequest.Send(
                        conv.id,
                        "我上一条消息让你只回复哪个字？直接回复那个字。",
                        parentMessageId = assistantId1,
                    ),
                    "场景2追问",
                )
            }
            assertTrue("上一条刚结束的追问被拒绝: ${second.exceptionOrNull()?.message}", second.isSuccess)
            val (events2, _) = second.getOrThrow()
            val content2 = joinedDeltas(events2)
            assertTrue("追问应记得上文（包含「一」），实际：$content2", content2.contains("一"))
            val history2 = historyOf(repo, conv.id)
            val user2 = history2.first {
                it.role == MessageRole.USER && it.parentMessageId == assistantId1
            }

            // ---- 3. 停止：流以 cancelled 结束，保留部分正文 ----
            val stopEvents = ConcurrentLinkedQueue<ChatEvent>()
            var stopOutcome: ChatStreamOutcome? = null
            val stopJob = launch {
                stopOutcome = repo.openChatStream(
                    ChatStreamRequest.Send(conv.id, STOP_PROMPT),
                    lastEventId = null,
                ) { stopEvents.add(it) }
            }
            withTimeoutOrNull(45_000) {
                while (stopEvents.none { it is ChatEvent.MessageDelta }) delay(100)
            } ?: error("[场景3停止] 45s 内未收到正文增量")
            delay(200)
            repo.stopGeneration(conv.id).getOrThrow()
            stopJob.join()
            val stopped = stopOutcome ?: error("停止场景未取到流结果")
            assertTrue(stopped.reachedEnd)
            val done3 = stopEvents.lastOrNull { it is ChatEvent.MessageDone } as? ChatEvent.MessageDone
                ?: error("停止场景应以 message.done 结束")
            assertEquals("停止后 finish_reason 应为 cancelled", FinishReason.CANCELLED, done3.finishReason)
            val stoppedAssistantId = (stopEvents.firstOrNull { it is ChatEvent.MessageStart }
                as? ChatEvent.MessageStart)?.messageId ?: fail("停止场景缺少 message.start")
            val savedStopped = historyOf(repo, conv.id).first { it.id == stoppedAssistantId }
            assertEquals("停止后消息状态应为 stopped", MessageStatus.STOPPED, savedStopped.status)
            assertTrue("停止后应保留部分正文", savedStopped.content.isNotEmpty())

            // ---- 4. 重新生成：新消息 ID、兄弟关系、路径切换 ----
            val (events4, outcome4) = runStream(repo, ChatStreamRequest.Regenerate(conv.id, assistantId1), "场景4重新生成")
            assertTrue(outcome4.reachedEnd)
            val regeneratedId = (events4.first() as ChatEvent.MessageStart).messageId
            assertFalse("重新生成应产生新的消息 ID", regeneratedId == assistantId1)
            val tree4 = MessageTree.build(historyOf(repo, conv.id))
            val siblings4 = MessageTree.siblingsOf(tree4, tree4.byId.getValue(regeneratedId))
            assertTrue("重新生成应是原回答的兄弟", siblings4.any { it.id == assistantId1 })
            assertEquals("默认路径应切到新分支", regeneratedId, MessageTree.defaultPath(tree4).last().id)
            // 切回旧分支：树的语义是沿旧分支最新后代到叶子，所以断言分叉节点本身
            val oldPath = MessageTree.pathSwitchingToSibling(tree4, assistantId1)
            assertEquals("切回后路径的分叉节点应是旧回答", assistantId1, oldPath.getOrNull(1)?.id)
            assertTrue("切回后不应再包含新分支", oldPath.none { it.id == regeneratedId })

            // ---- 5. 编辑后重发（edit_of）：新消息父节点 = 被编辑消息的父节点 ----
            val (events5, outcome5) = runStream(
                repo,
                ChatStreamRequest.Send(conv.id, "请只回复：五", editOf = user2.id),
                "场景5编辑重发",
            )
            assertTrue(outcome5.reachedEnd)
            val history5 = historyOf(repo, conv.id)
            val editedUser = history5.first {
                it.role == MessageRole.USER && it.id != user2.id && it.content == "请只回复：五"
            }
            assertEquals(
                "编辑重发的新消息父节点应等于被编辑消息的父节点",
                user2.parentMessageId,
                editedUser.parentMessageId,
            )

            // ---- 6. 省略 parent_message_id：落库父节点 = 发送前最新消息 ----
            val newestBefore = history5.maxByOrNull { it.createdAt.orEmpty() }!!.id
            val (events6, outcome6) = runStream(repo, ChatStreamRequest.Send(conv.id, "请只回复：六"), "场景6省略父节点")
            assertTrue(outcome6.reachedEnd)
            val history6 = historyOf(repo, conv.id)
            val user6 = history6.first {
                it.role == MessageRole.USER && it.id != editedUser.id && it.content == "请只回复：六"
            }
            assertEquals("省略父节点时应接到发送前最新消息上", newestBefore, user6.parentMessageId)

            // ---- 7. 反馈：点赞可回读，撤销后为 none ----
            repo.rateMessage(assistantId1, FeedbackRating.LIKE).getOrThrow()
            assertEquals(
                FeedbackRating.LIKE,
                historyOf(repo, conv.id).first { it.id == assistantId1 }.rating,
            )
            repo.rateMessage(assistantId1, FeedbackRating.NONE).getOrThrow()
            assertEquals(
                FeedbackRating.NONE,
                historyOf(repo, conv.id).first { it.id == assistantId1 }.rating,
            )

            // ---- 8. 断线续传：读若干事件后断开，带 Last-Event-ID 重开 ----
            val rawFrames = ConcurrentLinkedQueue<SseParser.Frame>()
            val rawEvents = ConcurrentLinkedQueue<ChatEvent>()
            val resumeBody = json.encodeToString(
                SendMessageRequest.serializer(),
                SendMessageRequest(content = RESUME_PROMPT),
            )
            val rawRequest = Request.Builder()
                .url(base + "conversations/" + conv.id + "/messages")
                .header("Accept", "text/event-stream")
                .post(resumeBody.toRequestBody("application/json".toMediaType()))
                .build()
            val rawJob = launch {
                // 主动断开会以 IOException 结束，属预期
                runCatching { sse.open(rawRequest) { frame ->
                    rawFrames.add(frame)
                    SseEventDecoder.decodeChat(json, frame)?.let { rawEvents.add(it) }
                } }
            }
            // 只等首个正文增量就断开：长回答提示词保证重连时生成仍在进行
            withTimeoutOrNull(30_000) {
                while (rawEvents.none { it is ChatEvent.MessageDelta }) delay(100)
            } ?: error("[场景8断线续传] 30s 内未收到正文增量")
            rawJob.cancel()
            rawJob.join()
            val lastFrameId = rawFrames.last { it.id != null }.id!!
            val rawStartId = json.decodeFromString(
                MessageStartEventData.serializer(),
                rawFrames.first { it.event == "message.start" }.data,
            ).messageId

            val resumeEvents = mutableListOf<ChatEvent>()
            val outcome8 = try {
                withTimeoutOrNull(90_000) {
                    repo.openChatStream(
                        ChatStreamRequest.Send(conv.id, content = ""),
                        lastEventId = lastFrameId,
                    ) { resumeEvents.add(it) }
                }
            } catch (e: IOException) {
                throw IllegalStateException("[场景8续传] SSE 读取异常: ${e.message}", e)
            } ?: error("[场景8续传] 续传流 90s 未结束")
            assertTrue("续传应读到结尾", outcome8.reachedEnd)
            assertTrue("续传不应出现新的 message.start", resumeEvents.none { it is ChatEvent.MessageStart })
            val resumedContent = joinedDeltas(rawEvents.toList()) + joinedDeltas(resumeEvents)
            val savedResumed = historyOf(repo, conv.id).first { it.id == rawStartId }
            assertEquals("续传补齐后的落库正文应等于两段拼接", resumedContent, savedResumed.content)
            assertEquals(MessageStatus.COMPLETED, savedResumed.status)

            // ---- 9. 同步通道：订阅后改名，收到 conversation.updated ----
            val manager = SyncChannelManager(sse, stack.store, json, base, com.poachedegg.agentmate.data.sync.SessionGate().apply { open() }, Dispatchers.IO, scope)
            val received = ConcurrentLinkedQueue<SyncEvent>()
            val collector = launch { manager.events.collect { received.add(it) } }
            manager.start()
            var gotUpdate = false
            for (attempt in 0 until 5) {
                if (gotUpdate) break
                repo.updateConversation(conv.id, title = "联调改名$attempt").getOrThrow()
                withTimeoutOrNull(5_000) {
                    while (!gotUpdate) {
                        if (received.any {
                                it is SyncEvent.ConversationUpdated &&
                                    it.conversationId == conv.id && it.action == "updated"
                            }
                        ) {
                            gotUpdate = true
                        }
                        if (!gotUpdate) delay(200)
                    }
                }
            }
            manager.stop()
            collector.cancel()
            assertTrue("同步通道未收到 conversation.updated", gotUpdate)

            // ---- 10. E1 删除消息（连带后代）----
            val historyBeforeDelete = historyOf(repo, conv.id)
            val childOfUser6 = historyBeforeDelete.first { it.parentMessageId == user6.id }
            repo.deleteMessage(user6.id).getOrThrow()
            val historyAfterDelete = historyOf(repo, conv.id)
            assertFalse("被删消息应从历史移除", historyAfterDelete.any { it.id == user6.id })
            assertFalse("后代消息应一并删除", historyAfterDelete.any { it.id == childOfUser6.id })

            // ---- 10. E4 会话内切换智能体 ----
            val otherAgent = agents.first { it.id != agent.id }
            val switched = repo.updateConversation(conv.id, agentId = otherAgent.id).getOrThrow()
            assertEquals(otherAgent.id, switched.agentId)
            assertEquals(otherAgent.id, repo.getConversation(conv.id).getOrThrow().agentId)

            // ---- 10. E2 批量删除 ----
            val batch1 = repo.createConversation(agent.id).getOrThrow()
            val batch2 = repo.createConversation(agent.id).getOrThrow()
            conversationIdsToClean += batch1.id
            conversationIdsToClean += batch2.id
            val batchResult = repo.batchDeleteConversations(listOf(batch1.id, batch2.id)).getOrThrow()
            assertEquals(2, batchResult.deleted)
            val remainingIds = repo.listConversations(page = 1, pageSize = 100).getOrThrow()
                .conversations.map { it.id }
            assertFalse("批量删除后不应还在列表", remainingIds.contains(batch1.id))
            assertFalse(remainingIds.contains(batch2.id))

            // ---- 10. E3 文件夹：新建、移入、筛选、重命名、删除后会话保留 ----
            val folder = repo.createFolder(FOLDER_NAME).getOrThrow()
            folderIdsToClean += folder.id
            val moved = repo.moveConversationToFolder(conv.id, folder.id).getOrThrow()
            assertEquals(folder.id, moved.folderId)
            val filtered = repo.listConversations(page = 1, pageSize = 20, folderId = folder.id).getOrThrow()
            assertTrue("按文件夹筛选应包含该会话", filtered.conversations.any { it.id == conv.id })
            assertEquals("联调文件夹改", repo.renameFolder(folder.id, "联调文件夹改").getOrThrow().name)
            repo.deleteFolder(folder.id).getOrThrow()
            folderIdsToClean.remove(folder.id)
            val convAfterFolderDeleted = repo.getConversation(conv.id).getOrThrow()
            assertNull("文件夹删除后会话应保留且回到未归类", convAfterFolderDeleted.folderId)

            // ---- 移出文件夹（folder_id=null，后端已修复，按正常断言）----
            val folder2 = repo.createFolder("移出测试").getOrThrow()
            folderIdsToClean += folder2.id
            repo.moveConversationToFolder(conv.id, folder2.id).getOrThrow()
            val movedOut = repo.moveConversationToFolder(conv.id, null).getOrThrow()
            assertNull("移出文件夹后 folder_id 应为 null", movedOut.folderId)
            repo.deleteFolder(folder2.id).getOrThrow()
            folderIdsToClean.remove(folder2.id)
        } finally {
            // ---- 11. 清理：删除测试创建的会话与文件夹（尽力而为）----
            folderIdsToClean.toList().forEach { runCatching { repo.deleteFolder(it) } }
            conversationIdsToClean.toList().forEach { runCatching { repo.deleteConversation(it) } }
            scope.coroutineContext.cancelChildren()
            scope.cancel()
        }
        Unit
    }

    /**
     * 独立断言（对应已知服务端缺陷的验收项）：回答生成完成后，带「最后一个事件 ID」
     * 重连续传应立即返回——服务端没有补发事件时应立即关流。
     * 服务端修复前预期失败（开流后无事件也不关流，15s 超时），由编排者重启服务后重跑确认。
     */
    @Test
    fun `真实后端_回答完成后以最后事件ID重连应立即返回`() = runBlocking {
        Assume.assumeNotNull(baseUrl, email, password)
        val base = baseUrl!!
        val stack = buildStack(base, TestRetrofit.json)
        try {
            val login = stack.authRepo.login(email!!, password!!)
            assertTrue("登录失败: ${login.exceptionOrNull()?.message}", login.isSuccess)

            val agents = stack.agentRepo.listAgents().getOrThrow()
            val agent = agents.firstOrNull { it.isBuiltin }
                ?: error("没有可用的内置智能体")
            val conv = stack.repo.createConversation(agent.id).getOrThrow()
            conversationIdsToClean += conv.id

            // 完整读完一次流，拿到最后一个事件 ID
            val events = mutableListOf<ChatEvent>()
            val first = withTimeoutOrNull(120_000) {
                stack.repo.openChatStream(ChatStreamRequest.Send(conv.id, "请只回复：一"), null) { events.add(it) }
            } ?: error("[回答完成后重连] 首次流 120s 未结束")
            assertTrue(first.reachedEnd)
            val lastId = first.lastEventId ?: error("未收到任何带 ID 的事件")

            // 回答完成后以最后事件 ID 重连：应立即返回（无补发事件时服务端应立即关流）
            // 已知服务端缺陷：开流后无事件也不关流——表现为 15s 超时，或取消掐断调用后
            // SocketException 冒出，两种表现都折算成同一条标记断言
            val resumeEvents = mutableListOf<ChatEvent>()
            val reopened = try {
                withTimeoutOrNull(15_000) {
                    stack.repo.openChatStream(
                        ChatStreamRequest.Send(conv.id, content = ""),
                        lastEventId = lastId,
                    ) { resumeEvents.add(it) }
                }
            } catch (e: IOException) {
                null
            }
            assertNotNull(
                "回答完成后以最后事件ID重连应在 15s 内返回" +
                    "（已知服务端缺陷：开流后无事件也不关流）",
                reopened,
            )
            assertTrue("重连不应出现新的 message.start", resumeEvents.none { it is ChatEvent.MessageStart })
        } finally {
            conversationIdsToClean.toList().forEach { runCatching { stack.repo.deleteConversation(it) } }
            stack.scope.cancel()
        }
        Unit
    }

    /**
     * 第二批冒烟（C1/C2）：上传头像（purpose=avatar）→ 克隆内置智能体并把系统提示词
     * 改为带 {{名字}} → variables 回显、avatar_url 回读 → 带变量建会话并填值 →
     * 回答体现变量值 → 整体替换变量后再次回答体现新值。
     */
    @Test
    fun `真实后端_提示词变量与头像`() = runBlocking {
        Assume.assumeNotNull(baseUrl, email, password)
        val base = baseUrl!!
        val stack = buildStack(base, TestRetrofit.json)
        val repo = stack.repo
        val agentRepo = stack.agentRepo
        val conversationIdsToClean = mutableListOf<String>()
        val agentIdsToClean = mutableListOf<String>()
        try {
            val login = stack.authRepo.login(email!!, password!!)
            assertTrue("登录失败: ${login.exceptionOrNull()?.message}", login.isSuccess)

            // C1：上传头像（1x1 PNG，purpose=avatar）
            val avatarFileId = agentRepo.uploadAvatar(TINY_PNG, "avatar.png", "image/png").getOrThrow()

            // 克隆内置智能体为私有副本，系统提示词改为带变量
            val agents = agentRepo.listAgents().getOrThrow()
            val builtin = agents.firstOrNull { it.isBuiltin } ?: error("没有可用的内置智能体")
            val cloned = agentRepo.cloneAgent(builtin.id, name = "变量冒烟助手").getOrThrow()
            agentIdsToClean += cloned.id
            val updated = agentRepo.updateAgent(
                cloned.id,
                AgentForm(
                    name = "变量冒烟助手",
                    description = "",
                    avatarFileId = avatarFileId,
                    systemPrompt = "你的名字是{{名字}}。无论如何请只回答你的名字本身，不要说其他内容。",
                    modelConfig = null,
                    greeting = "",
                    suggestedQuestions = emptyList(),
                    enabledTools = emptyList(),
                ),
            ).getOrThrow()

            assertEquals("variables 应按提示词回显", listOf("名字"), updated.variables)
            assertNotNull("设置头像后 avatar_url 应回读", updated.avatarUrl)
            assertEquals("头像文件 ID 应回读", avatarFileId, updated.avatarFileId)

            // C2：带变量建会话并填值
            val conv = repo.createConversation(updated.id, variables = mapOf("名字" to "小安")).getOrThrow()
            conversationIdsToClean += conv.id
            assertEquals("小安", conv.variables["名字"])

            val (events, outcome) = runStream(
                repo,
                ChatStreamRequest.Send(conv.id, "你的名字是什么？只回答名字本身。"),
                "变量场景回答",
            )
            assertTrue(outcome.reachedEnd)
            val content = joinedDeltas(events)
            assertTrue("回答应体现变量值（含「小安」），实际：$content", content.contains("小安"))

            // 整体替换变量：改名为大安后再问
            repo.updateConversation(conv.id, variables = mapOf("名字" to "大安")).getOrThrow()
            val (events2, outcome2) = runStream(
                repo,
                ChatStreamRequest.Send(conv.id, "你的名字现在是什么？只回答名字本身。"),
                "变量场景替换",
            )
            assertTrue(outcome2.reachedEnd)
            val content2 = joinedDeltas(events2)
            assertTrue("替换后回答应体现新值（含「大安」），实际：$content2", content2.contains("大安"))
        } finally {
            conversationIdsToClean.toList().forEach { runCatching { repo.deleteConversation(it) } }
            agentIdsToClean.toList().forEach { runCatching { agentRepo.deleteAgent(it, force = true) } }
            stack.scope.cancel()
        }
        Unit
    }

    /** 流式发送/重新生成并收集事件；超时按失败处理。label 把超时/失败落到具体场景 */
    private suspend fun runStream(
        repo: ConversationRepositoryImpl,
        request: ChatStreamRequest,
        label: String,
        timeoutMs: Long = 120_000L,
    ): Pair<List<ChatEvent>, ChatStreamOutcome> {
        val events = mutableListOf<ChatEvent>()
        val outcome = try {
            withTimeoutOrNull(timeoutMs) {
                repo.openChatStream(request, lastEventId = null) { events.add(it) }
            }
        } catch (e: IOException) {
            // 网络层异常（含读超时）也带上场景名，便于定位落在哪一步
            throw IllegalStateException("[$label] SSE 读取异常: ${e.message}", e)
        } ?: error("[$label] 流式请求 ${timeoutMs}ms 内未结束")
        return events to outcome
    }

    private suspend fun historyOf(
        repo: ConversationRepositoryImpl,
        conversationId: String,
    ) = repo.listMessages(conversationId, beforeId = null, limit = 100).getOrThrow().messages

    private fun joinedDeltas(events: List<ChatEvent>): String =
        events.filterIsInstance<ChatEvent.MessageDelta>().joinToString("") { it.delta }

    private fun plainRetrofit(base: String, json: Json, client: OkHttpClient): Retrofit =
        Retrofit.Builder()
            .baseUrl(base)
            .client(client)
            .addConverterFactory(json.asConverterFactory("application/json".toMediaType()))
            .build()

    /** 最小可用 1x1 透明 PNG（头像上传用标准图像，不含任何真实数据） */
    private val TINY_PNG = byteArrayOf(
        0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
        0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
        0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
        0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4.toByte(), 0x89.toByte(),
        0x00, 0x00, 0x00, 0x0D, 0x49, 0x44, 0x41, 0x54,
        0x78, 0x9C.toByte(), 0x62, 0x00, 0x01, 0x00, 0x00, 0x05,
        0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4.toByte(),
        0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44,
        0xAE.toByte(), 0x42, 0x60, 0x82.toByte(),
    )

    private companion object {
        // 数数类提示词：几乎不触发工具与思考，正文增量立刻开始且足够长，适合在生成中途叫停
        const val STOP_PROMPT = "请从 1 数到 300，用顿号分隔，不要添加任何解释，不要提前结束。"
        const val RESUME_PROMPT = "请写五百字左右介绍茶的历史，不要分段，不要停顿。"
        const val FOLDER_NAME = "联调文件夹"
    }
}
