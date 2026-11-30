package com.poachedegg.agentmate.data.media

import android.content.Context
import androidx.hilt.work.HiltWorker
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import dagger.assisted.Assisted
import dagger.assisted.AssistedInject
import dagger.hilt.android.qualifiers.ApplicationContext
import java.util.concurrent.TimeUnit
import javax.inject.Inject
import javax.inject.Singleton

/**
 * 媒体本地保存的后台下载：每个文件一个唯一任务（media_save_<fileId>，已存在
 * 则不重复入队），网络约束按 [networkRequirementFor] 决策（图片任何网络、
 * 视频可限定 Wi-Fi），失败指数退避、重试次数与过期判定由仓库收口。
 * WorkManager 的网络约束天然兼容离线模式：断网时任务挂起，恢复在线后继续。
 */

/** 输入键与任务名（仓库登记与 Worker 两处共用，收口在这里） */
const val MEDIA_KEY_FILE_ID = "file_id"
const val MEDIA_KEY_KIND = "kind"
const val MEDIA_KEY_MIME = "mime"

/** 全部媒体下载任务的公共标签：登出 / 注销 / 被下线时一键取消在途与排队 */
const val MEDIA_SAVE_WORK_TAG = "agentmate.media_save"

/** 唯一任务名前缀： media_save_<fileId> */
fun mediaSaveWorkName(fileId: String): String = "media_save_$fileId"

/** 决策结果 → WorkManager 网络类型（纯函数 [networkRequirementFor] 的落地映射） */
fun networkTypeOf(requirement: NetworkRequirement): NetworkType =
    when (requirement) {
        NetworkRequirement.CONNECTED -> NetworkType.CONNECTED
        NetworkRequirement.UNMETERED -> NetworkType.UNMETERED
    }

/** Worker 的动作决策（纯函数产出，doWork 里映射成 WorkManager.Result） */
enum class WorkerDecision {
    SUCCEED,
    RETRY,
    FAIL,
}

/**
 * outcome → 动作的纯映射（JVM 单测固化）：
 * - 终态与作废（SAVED/EXPIRED/DISCARDED）成功收尾，不打扰 WorkManager；
 * - RETRY 在仓库次数之内退避重试，同时用 runAttemptCount 兜底——仓库的
 *   attempt_count 写库万一失败不能导致无限重试；
 * - FAILED 失败收尾，任务链到此为止（后续重试只由用户进入会话的刷新发起）。
 */
fun workerDecisionFor(outcome: MediaSaveOutcome, runAttemptCount: Int): WorkerDecision =
    when (outcome) {
        MediaSaveOutcome.SAVED,
        MediaSaveOutcome.EXPIRED,
        MediaSaveOutcome.DISCARDED,
        -> WorkerDecision.SUCCEED

        MediaSaveOutcome.RETRY ->
            if (runAttemptCount + 1 >= com.poachedegg.agentmate.data.media.MediaRepositoryImpl.MAX_ATTEMPTS) {
                WorkerDecision.FAIL
            } else {
                WorkerDecision.RETRY
            }

        MediaSaveOutcome.FAILED -> WorkerDecision.FAIL
    }

@HiltWorker
class MediaSaveWorker @AssistedInject constructor(
    @Assisted appContext: Context,
    @Assisted params: WorkerParameters,
    private val mediaRepository: MediaRepository,
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result {
        val fileId = inputData.getString(MEDIA_KEY_FILE_ID) ?: return Result.failure()
        val kind = MediaKind.fromWire(inputData.getString(MEDIA_KEY_KIND)) ?: return Result.failure()
        val mime = inputData.getString(MEDIA_KEY_MIME)
        // 状态流转（ready / expired / 重试计数）在仓库里收口；Worker 只做映射
        val outcome = mediaRepository.saveNow(fileId, kind, mime)
        return when (workerDecisionFor(outcome, runAttemptCount)) {
            WorkerDecision.SUCCEED -> Result.success()
            WorkerDecision.RETRY -> Result.retry()
            WorkerDecision.FAIL -> Result.failure()
        }
    }
}

/** 下载任务入队抽象：JVM 单测注入桩，验证去重与约束参数 */
interface MediaSaveScheduler {

    fun enqueue(reference: MediaReference, videoUnmeteredOnly: Boolean)

    /**
     * 开关变化后的重排：排队中的任务换上新约束（REPLACE），运行中的下载
     * 不打断。挂起函数：实现里要同步查询任务状态
     */
    suspend fun reenqueue(reference: MediaReference, videoUnmeteredOnly: Boolean)

    /** 取消全部在途与排队的下载任务（登出 / 注销 / 设备被下线时调用） */
    fun cancelAll()

    companion object {
        /** 测试与无 WorkManager 的场合用 */
        val NONE: MediaSaveScheduler = object : MediaSaveScheduler {
            override fun enqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) = Unit
            override suspend fun reenqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) = Unit
            override fun cancelAll() = Unit
        }
    }
}

/** 生产实现：唯一任务名 KEEP 去重、公共标签可整批取消，网络约束按偏好决策，指数退避 */
@Singleton
class WorkManagerMediaSaveScheduler @Inject constructor(
    @ApplicationContext private val context: Context,
) : MediaSaveScheduler {

    override fun enqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
        // KEEP：同一文件已在队（或运行中）就不重复入队
        WorkManager.getInstance(context).enqueueUniqueWork(
            mediaSaveWorkName(reference.fileId),
            ExistingWorkPolicy.KEEP,
            buildRequest(reference, videoUnmeteredOnly),
        )
    }

    override suspend fun reenqueue(reference: MediaReference, videoUnmeteredOnly: Boolean) {
        val workManager = WorkManager.getInstance(context)
        // 运行中的下载不打断：中断只浪费已传字节，落盘结果不受网络约束影响；
        // 排队中的用 REPLACE 换上新约束（开「仅 Wi-Fi」改挂约束、关掉立刻开跑）
        val running = workManager
            .getWorkInfosForUniqueWork(mediaSaveWorkName(reference.fileId))
            .get()
            .orEmpty()
            .any { it.state == WorkInfo.State.RUNNING }
        if (running) return
        workManager.enqueueUniqueWork(
            mediaSaveWorkName(reference.fileId),
            ExistingWorkPolicy.REPLACE,
            buildRequest(reference, videoUnmeteredOnly),
        )
    }

    override fun cancelAll() {
        WorkManager.getInstance(context).cancelAllWorkByTag(MEDIA_SAVE_WORK_TAG)
    }

    /** 任务请求的统一装配（入队与重排共用同一份约束与退避参数） */
    private fun buildRequest(reference: MediaReference, videoUnmeteredOnly: Boolean) =
        OneTimeWorkRequestBuilder<MediaSaveWorker>()
            .setInputData(
                workDataOf(
                    MEDIA_KEY_FILE_ID to reference.fileId,
                    MEDIA_KEY_KIND to reference.kind.wire,
                    MEDIA_KEY_MIME to reference.mime,
                ),
            )
            .addTag(MEDIA_SAVE_WORK_TAG)
            .setConstraints(
                Constraints.Builder()
                    .setRequiredNetworkType(networkTypeOf(networkRequirementFor(reference.kind, videoUnmeteredOnly)))
                    .build(),
            )
            // 失败退避从 30 秒起指数拉长：服务端瞬时抖动不至于立刻打第二轮
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, BACKOFF_SECONDS, TimeUnit.SECONDS)
            .build()

    private companion object {
        const val BACKOFF_SECONDS = 30L
    }
}
