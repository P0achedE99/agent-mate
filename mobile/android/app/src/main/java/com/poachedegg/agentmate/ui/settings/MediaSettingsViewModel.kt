package com.poachedegg.agentmate.ui.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.poachedegg.agentmate.data.media.MediaRepository
import com.poachedegg.agentmate.data.media.MediaSettingsRepository
import com.poachedegg.agentmate.data.media.MediaUsage
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import javax.inject.Inject

/** 「图片与视频」设置页状态 */
data class MediaSettingsUiState(
    /** 视频只在 Wi-Fi 下自动保存（默认关：任何网络都保存） */
    val videoUnmeteredOnly: Boolean = false,
    /** 本地空间上限（字节）；0 = 不限制（默认） */
    val mediaCapBytes: Long = 0L,
    /** 当前缓存占用；null 表示尚未读到（占用行先显示占位，不显示成 0） */
    val usage: MediaUsage? = null,
    /** 清空中：按钮转圈并防重复点击 */
    val isClearing: Boolean = false,
)

/**
 * 「图片与视频」设置页 ViewModel：开关与上限改动即刻写本地 DataStore（下次
 * 登记下载就按新值决策）。上限调低后立即按新上限淘汰；上调或取消时清除淘汰
 * 墓碑恢复自动保存。「视频仅在 Wi-Fi」开关变化时重排排队中的视频任务换上新
 * 网络约束（KEEP 去重不更新既有任务的约束）。占用行走仓库的观察流，后台
 * 下载完成 / 淘汰 / 清空都随数据刷新；清空调用仓库的 clearAll（只清应用私有
 * 目录与登记表，不碰相册），失败给中文提示、不误报成功。
 */
@HiltViewModel
class MediaSettingsViewModel @Inject constructor(
    private val settings: MediaSettingsRepository,
    private val mediaRepository: MediaRepository,
) : ViewModel() {

    private val _uiState = MutableStateFlow(MediaSettingsUiState())
    val uiState: StateFlow<MediaSettingsUiState> = _uiState.asStateFlow()

    /** 一次性事件：清空成功（界面弹中文提示） */
    private val _cleared = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val cleared: SharedFlow<Unit> = _cleared.asSharedFlow()

    /** 一次性事件：清空失败（界面弹中文失败提示；clearAll 失败绝不能报成功） */
    private val _clearFailed = MutableSharedFlow<Unit>(extraBufferCapacity = 1, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    val clearFailed: SharedFlow<Unit> = _clearFailed.asSharedFlow()

    init {
        // 偏好即时回显：DataStore 变化（含本页与未来的其他入口写入）都同步到界面
        viewModelScope.launch {
            settings.videoUnmeteredOnly.collect { enabled ->
                _uiState.update { it.copy(videoUnmeteredOnly = enabled) }
            }
        }
        viewModelScope.launch {
            settings.mediaCapBytes.collect { cap ->
                _uiState.update { it.copy(mediaCapBytes = cap) }
            }
        }
        // 占用行随数据变化刷新：后台下载完成 / 淘汰 / 清空都会推新值进来
        viewModelScope.launch {
            mediaRepository.observeUsage().collect { usage ->
                _uiState.update { it.copy(usage = usage) }
            }
        }
    }

    /** 「视频仅在 Wi-Fi 下自动保存」开关；写入即生效，已入队的视频任务随之重排约束 */
    fun onVideoUnmeteredOnlyChange(enabled: Boolean) {
        viewModelScope.launch {
            settings.setVideoUnmeteredOnly(enabled)
            runCatching { mediaRepository.onVideoNetworkPreferenceChanged(enabled) }
        }
    }

    /**
     * 上限改动：写入偏好后立即按新上限淘汰（复用仓库的容量淘汰，占用行走
     * 观察流自动刷新）。真上调（旧上限 > 0 且新值更大）或取消时清除淘汰墓碑
     * 恢复自动保存；调低（含从不限改设上限）不清——被淘汰的文件不自动重下，
     * 避免重新陷入「互相挤掉又互相重下」。
     */
    fun onMediaCapChange(capBytes: Long) {
        viewModelScope.launch {
            // 写入前从偏好现读旧值：界面状态的回填靠收集器异步完成，快速连点
            // 两档时 _uiState 里还是上一档，读它会误判上调 / 调低、漏清墓碑
            val previous = settings.mediaCapBytes.first()
            settings.setMediaCapBytes(capBytes)
            runCatching { mediaRepository.enforceCap() }
            if (capBytes <= 0L || (previous > 0L && capBytes > previous)) {
                runCatching { mediaRepository.restoreEvictedMedia() }
            }
        }
    }

    /** 清空（界面已确认过）：清应用内缓存副本；成功弹提示，失败弹失败提示 */
    fun clearMedia() {
        if (_uiState.value.isClearing) return
        _uiState.update { it.copy(isClearing = true) }
        viewModelScope.launch {
            val result = runCatching { mediaRepository.clearAll() }
            // 占用行走观察流，清空后 Room 会推归零值，无需手动刷新
            _uiState.update { it.copy(isClearing = false) }
            if (result.isSuccess) {
                _cleared.tryEmit(Unit)
            } else {
                _clearFailed.tryEmit(Unit)
            }
        }
    }
}

/** 本地空间上限的可选项（字节，升序）；0 = 不限制（默认档） */
val MEDIA_CAP_OPTIONS: List<Long> = listOf(0L, 512L * MB, GB, 2 * GB, 5 * GB, 10 * GB)

/** 占用的人类可读格式：B 整数，KB/MB/GB 一位小数并去掉尾随 .0（与文档附件同一口径，补 GB 档） */
fun formatMediaBytes(bytes: Long): String {
    if (bytes < KB) return "${bytes}B"
    val kb = bytes / KB.toDouble()
    if (kb < KB) return trimMediaFraction(kb) + "KB"
    val mb = kb / KB
    if (mb < KB) return trimMediaFraction(mb) + "MB"
    return trimMediaFraction(mb / KB) + "GB"
}

/** 保留一位小数并去掉尾随 .0（1.0 → 1，1.5 → 1.5） */
private fun trimMediaFraction(value: Double): String {
    val rounded = Math.round(value * 10) / 10.0
    return if (rounded == Math.floor(rounded)) rounded.toLong().toString() else rounded.toString()
}

private const val KB = 1024L
private const val MB = KB * 1024
private const val GB = MB * 1024
