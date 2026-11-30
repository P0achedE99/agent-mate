package com.poachedegg.agentmate.data.repository

import android.content.Context
import android.provider.DocumentsContract
import com.poachedegg.agentmate.data.network.TokenStore
import com.poachedegg.agentmate.data.remote.AccountApi
import com.poachedegg.agentmate.data.remote.ApiException
import com.poachedegg.agentmate.data.remote.FallbackText
import com.poachedegg.agentmate.data.remote.unwrap
import com.poachedegg.agentmate.data.remote.dto.AccountPasswordRequest
import com.poachedegg.agentmate.data.remote.dto.AccountStorageClearRequest
import com.poachedegg.agentmate.data.remote.dto.ErrorEnvelope
import com.poachedegg.agentmate.data.sync.SyncChannelManager
import com.poachedegg.agentmate.model.contentDispositionFileName
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import java.io.File
import java.time.LocalDate
import java.time.ZoneId
import javax.inject.Inject
import javax.inject.Singleton

/** 导出草稿：已完整落盘的缓存文件与建议文件名（来自响应头或缺省名） */
data class AccountExportDraft(
    val draftFile: File,
    val fileName: String,
)

/** 存储概览里单个类别的小计 */
data class AccountStorageBucket(
    val bytes: Long,
    val count: Long,
)

/** 存储概览：总额度（固定 500 MB，所有用途计入）与四类别小计 */
data class AccountStorageSummary(
    val limitBytes: Long,
    val usedBytes: Long,
    /** 键为 conversation / voice / knowledge_base / avatar；缺键按 0 处理 */
    val categories: Map<String, AccountStorageBucket>,
)

/** 一轮一键清除的结果（幂等，可重复调用直到清完） */
data class AccountStorageClearOutcome(
    val releasedBytes: Long,
    val releasedCount: Long,
    /** 尚未清除的剩余件数；大于 0 时可再次调用 */
    val remaining: Long,
)

/**
 * 账号与数据（数据自主权）仓库：存储概览与一键清除、导出全部数据、
 * 清空全部对话、注销账号。清除与后三个操作都要当前密码二次确认；错误
 * 业务码 15200 密码不正确（可就地重试）、15201 账号已注销（全局信号接管，
 * 不需要调用方处理）、15203 限频。
 */
interface AccountRepository {

    /**
     * 导出全部数据：在 IO 线程上把响应体流式写入缓存目录（不物化成内存字节数组，
     * 导出体积没有上限假设），返回草稿文件与建议文件名。调用方拿到草稿后让用户
     * 选保存位置，草稿的生命周期见 [ExportCache]。
     */
    suspend fun exportData(password: String): Result<AccountExportDraft>

    /** 清空全部对话，返回删除的会话数（主对话下次进入自动重建） */
    suspend fun clearConversations(password: String): Result<Int>

    /** 注销账号：受理即吊销全部登录态，本地清理由界面层走 [AccountLocalCleanup] */
    suspend fun deleteAccount(password: String): Result<Unit>

    /** 存储概览：已用 / 上限与四类别小计 */
    suspend fun storageSummary(): Result<AccountStorageSummary>

    /**
     * 一键清除对话文件与语音（类别省略 = 默认 conversation + voice），执行
     * **一轮**清除并返回结果。单轮最多处理 5000 个文件，没清完的留在
     * remaining；「循环调用直到清完」的分批推进策略由界面层 ViewModel 收口。
     */
    suspend fun clearStorage(password: String): Result<AccountStorageClearOutcome>
}

@Singleton
class AccountRepositoryImpl @Inject constructor(
    private val accountApi: AccountApi,
    private val exportCache: ExportCache,
    private val json: Json,
    private val zoneId: ZoneId,
) : AccountRepository {

    override suspend fun exportData(password: String): Result<AccountExportDraft> =
        withContext(Dispatchers.IO) {
            runCatching {
                val response = accountApi.exportAccountData(AccountPasswordRequest(password))
                if (!response.isSuccessful) {
                    throw exportHttpError(response)
                }
                val body = response.body() ?: throw ApiException(0, FallbackText.requestFailed)
                // 建议文件名取附件头里的；没有就按契约缺省名（agentmate-export-<日期>.json）
                val fileName = contentDispositionFileName(
                    response.headers().get("Content-Disposition"),
                ) ?: com.poachedegg.agentmate.model.defaultExportFileName(LocalDate.now(zoneId))
                val draft = exportCache.newDraftFile()
                try {
                    // 流式写盘：响应体可能很大，且 suspend 调用返回时已在调用方
                    // 调度器上，这里的阻塞读必须留在 IO 块里
                    body.byteStream().use { input ->
                        draft.outputStream().use { output -> input.copyTo(output) }
                    }
                } catch (t: Throwable) {
                    // 半截草稿不留盘（磁盘满等），失败交由调用方提示
                    runCatching { exportCache.delete(draft) }
                    throw t
                }
                AccountExportDraft(draftFile = draft, fileName = fileName)
            }
        }

    override suspend fun clearConversations(password: String): Result<Int> = runCatching {
        unwrap(json) { accountApi.clearConversations(AccountPasswordRequest(password)) }
            .deletedConversations
    }

    override suspend fun deleteAccount(password: String): Result<Unit> = runCatching {
        unwrap(json) { accountApi.deleteAccount(AccountPasswordRequest(password)) }
    }.map { }

    override suspend fun storageSummary(): Result<AccountStorageSummary> = runCatching {
        val dto = unwrap(json) { accountApi.storageSummary() }
        AccountStorageSummary(
            limitBytes = dto.limitBytes,
            usedBytes = dto.usedBytes,
            // 服务端恒带四键；缓存/旧载荷缺键时按 0 处理，界面不用判空
            categories = dto.categories.mapValues { (_, bucket) ->
                AccountStorageBucket(bytes = bucket.bytes, count = bucket.count)
            },
        )
    }

    override suspend fun clearStorage(password: String): Result<AccountStorageClearOutcome> = runCatching {
        val dto = unwrap(json) {
            accountApi.clearStorage(AccountStorageClearRequest(password = password))
        }
        AccountStorageClearOutcome(
            releasedBytes = dto.releasedBytes,
            releasedCount = dto.releasedCount,
            remaining = dto.remaining,
        )
    }

    /** 导出的失败响应不是统一壳包在 HttpException 里，这里按统一壳手工解析业务码 */
    private fun exportHttpError(response: retrofit2.Response<okhttp3.ResponseBody>): ApiException {
        val body = runCatching { response.errorBody()?.string() }.getOrNull()
        val parsed = body?.let {
            runCatching { json.decodeFromString<ErrorEnvelope>(it) }.getOrNull()
        }
        return ApiException(
            businessCode = parsed?.code ?: response.code(),
            message = parsed?.message ?: FallbackText.requestFailed,
            httpStatus = response.code(),
            data = parsed?.data,
        )
    }
}

/**
 * 导出文件的缓存暂存：导出先落应用缓存目录，用户再选保存位置；
 * 成功、取消、失败与页面销毁都要把草稿删掉（里面是全部账号数据）。
 * 只认文件路径，不持 Context——VM 与 JVM 单测都能直接用。
 */
interface ExportCache {

    /** 新建一个缓存草稿文件（仓库的 IO 块里写入内容） */
    fun newDraftFile(): File

    /** 删除草稿文件（尽力而为；null 直接忽略） */
    fun delete(file: File?)
}

/**
 * 导出交付：把缓存草稿写到用户选的目标位置。实现持有 ApplicationContext
 * （经 SAF 打开输出流），VM 只传字符串，测试里用桩替换。
 */
interface ExportDelivery {

    /**
     * 把草稿流式拷贝到目标位置。返回 false 表示拷贝失败——系统选择器可能已在
     * 目标位置创建了空文件或半截文件，调用方应提示用户删除。
     */
    fun copyTo(draftPath: String, targetUri: String): Boolean

    /** 尽力删除目标位置上的文档（拿不到草稿时清理系统已创建的空文档） */
    fun deleteTarget(targetUri: String)
}

@Singleton
class CacheDirExportCache @Inject constructor(
    @dagger.hilt.android.qualifiers.ApplicationContext private val appContext: Context,
) : ExportCache {

    override fun newDraftFile(): File =
        File.createTempFile("agentmate_export_", ".json", appContext.cacheDir)

    override fun delete(file: File?) {
        if (file == null) return
        runCatching { file.delete() }
    }
}

@Singleton
class ContentResolverExportDelivery @Inject constructor(
    @dagger.hilt.android.qualifiers.ApplicationContext private val appContext: Context,
) : ExportDelivery {

    override fun copyTo(draftPath: String, targetUri: String): Boolean =
        runCatching {
            val draft = File(draftPath)
            appContext.contentResolver.openOutputStream(android.net.Uri.parse(targetUri))?.use { output ->
                draft.inputStream().use { input -> input.copyTo(output) }
                true
            } ?: false
        }.getOrDefault(false)

    override fun deleteTarget(targetUri: String) {
        runCatching {
            DocumentsContract.deleteDocument(
                appContext.contentResolver,
                android.net.Uri.parse(targetUri),
            )
        }
    }
}

/**
 * 注销（或等价的登录态作废）后的本地清理：与登出动作同一套——同步通道、
 * 令牌、后台补拉、提醒闹钟与快照、分享草稿、入口落点、主对话缓存、会话草稿。
 * 收口成一个接口：注销页与应用级 15201 信号共用，测试里用桩替换。
 */
interface AccountLocalCleanup {
    suspend fun clearAll()
}

@Singleton
class AccountLocalCleanupImpl @Inject constructor(
    private val tokenStore: TokenStore,
    private val syncChannelManager: SyncChannelManager,
    private val backgroundSyncController: com.poachedegg.agentmate.notifications.BackgroundSyncController,
    private val reminderAlarmCoordinator: com.poachedegg.agentmate.notifications.ReminderAlarmCoordinator,
    private val shareInboundBus: com.poachedegg.agentmate.entrypoints.ShareInboundBus,
    private val appEntryBus: com.poachedegg.agentmate.entrypoints.AppEntryBus,
    private val mainConversationCache: com.poachedegg.agentmate.ui.main.MainConversationCache,
    private val chatDraftMemory: com.poachedegg.agentmate.ui.chat.ChatDraftMemory,
    // 注销同样清离线缓存库：账号没了，本地缓存的对话一并删除
    private val conversationCacheStore: com.poachedegg.agentmate.data.local.cache.ConversationCacheStore,
    // 缓存的账号资料同库同时机清空，注销后不残留昵称头像
    private val profileCacheStore: com.poachedegg.agentmate.data.local.cache.AccountProfileCacheStore,
    // 本地保存的媒体（对话图片/视频）同样不跨账号：media/ 目录与登记表一并清空
    private val mediaRepository: com.poachedegg.agentmate.data.media.MediaRepository =
        com.poachedegg.agentmate.data.media.NoopMediaRepository,
) : AccountLocalCleanup {

    override suspend fun clearAll() {
        // 先关同步通道再清令牌，避免连接拿着已失效令牌重连
        syncChannelManager.stop()
        tokenStore.clear()
        // 登录态没了：后台补拉周期任务取消，本地提醒闹钟与快照一并清掉（不跨账号复用）
        backgroundSyncController.cancel()
        reminderAlarmCoordinator.clearAll()
        // 分享暂存与入口落点不跨账号复用
        shareInboundBus.clear()
        appEntryBus.consume()
        // 主对话缓存一并清：下一个账号登录后引导页重新取或建
        mainConversationCache.conversationId = null
        // 离线缓存库整库清空（离线缓存）：对话内容是账号隐私，注销后不残留；
        // 缓存的账号资料一并清空
        conversationCacheStore.clearAll()
        profileCacheStore.clear()
        // 本地媒体（对话图片/视频的私有目录副本）一并清空
        mediaRepository.clearAll()
        // 各会话的未发送草稿是上一账号的输入，一并丢弃
        chatDraftMemory.clearAll()
    }
}
