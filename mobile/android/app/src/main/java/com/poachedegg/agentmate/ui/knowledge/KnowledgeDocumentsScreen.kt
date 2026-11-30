package com.poachedegg.agentmate.ui.knowledge

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material.icons.outlined.UploadFile
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarResult
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.ui.chat.DOCUMENT_MIME_TYPES
import com.poachedegg.agentmate.ui.chat.formatFileSize
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.theme.LocalExtendedColors
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * 知识库文档列表页（规划书 N14）：文档分页列表（文件名、大小、处理状态、
 * 失败原因）、系统文件选择器上传（本地预判类型与大小上限后再上传）、删除
 * 二次确认。处理中的文档在前台每 3 秒轮询（repeatOnLifecycle，离开页面即停）。
 */
@Composable
fun KnowledgeDocumentsScreen(
    onBack: () -> Unit,
    onOpenDocument: (kbId: String, docId: String) -> Unit,
    /** 上传超存储总额（413/11310）提示里点「去清理」：进「账号与数据」的存储卡片 */
    onGoCleanStorage: () -> Unit = {},
    viewModel: KnowledgeDocumentsViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val zone = remember { ZoneId.systemDefault() }
    val context = LocalContext.current
    val snackbar = remember { SnackbarHostState() }
    val scope = androidx.compose.runtime.rememberCoroutineScope()

    // 处理状态轮询：有排队 / 处理中的文档才拉，离开页面（STARTED 以下）即停
    val lifecycleOwner = LocalLifecycleOwner.current
    LaunchedEffect(state.kbId) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            viewModel.polling().collect { /* 状态经 uiState 到界面 */ }
        }
    }

    // 选文档（系统文件选择器）：先按元数据做本地预判的元信息在 ViewModel 里做，
    // 这里只负责读名字 / 大小 / 字节（IO 协程），与对话页 pickDocument 同一套写法
    val pickContext = LocalContext.current
    val pickDocument = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocument(),
    ) { uri ->
        if (uri != null) {
            scope.launch {
                val name = withContext(kotlinx.coroutines.Dispatchers.IO) {
                    documentDisplayName(pickContext, uri)
                } ?: return@launch
                val size = withContext(kotlinx.coroutines.Dispatchers.IO) { documentSize(pickContext, uri) }
                if (size >= 0) {
                    // 大小拿得到：先本地预判（超限 / 类型不对不发请求），过判再读字节
                    val bytes = withContext(kotlinx.coroutines.Dispatchers.IO) { readDocumentBytes(pickContext, uri) }
                    viewModel.onFilePicked(name, size, bytes)
                } else {
                    // 提供方没给大小：读出字节后按真实大小预判；读不出字节就没有可传的东西
                    val bytes = withContext(kotlinx.coroutines.Dispatchers.IO) { readDocumentBytes(pickContext, uri) }
                        ?: return@launch
                    viewModel.onFilePicked(name, bytes.size.toLong(), bytes)
                }
            }
        }
    }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }
    // 存储超限（413/11310）：确定性失败不提示重试，Snackbar 带「去清理」动作
    LaunchedEffect(state.storageQuotaError) {
        state.storageQuotaError?.let { message ->
            val result = snackbar.showSnackbar(
                message,
                actionLabel = context.getString(R.string.common_go_clean_storage),
            )
            viewModel.clearStorageQuotaError()
            if (result == SnackbarResult.ActionPerformed) onGoCleanStorage()
        }
    }
    LaunchedEffect(state.infoRes) {
        state.infoRes?.let { res ->
            snackbar.showSnackbar(context.getString(res))
            viewModel.clearInfo()
        }
    }
    LaunchedEffect(state.uploadErrorRes) {
        state.uploadErrorRes?.let { res ->
            snackbar.showSnackbar(context.getString(res))
            viewModel.clearUploadError()
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = state.kb?.name ?: stringResource(R.string.knowledge_title),
                onBack = onBack,
                actions = {
                    IconButton(
                        onClick = { pickDocument.launch(DOCUMENT_MIME_TYPES) },
                        enabled = !state.uploading,
                    ) {
                        Icon(
                            Icons.Outlined.UploadFile,
                            contentDescription = stringResource(R.string.knowledge_cd_upload),
                        )
                    }
                },
            )
        },
    ) { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding),
        ) {
            if (state.uploading) {
                LinearProgressIndicator(Modifier.fillMaxWidth())
                Text(
                    text = stringResource(R.string.knowledge_uploading),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(horizontal = Spacing.xl, vertical = Spacing.xxs),
                )
            }
            state.kb?.let { kb ->
                Text(
                    text = stringResource(R.string.knowledge_docs_total, state.total),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(horizontal = Spacing.xl, vertical = Spacing.xxs),
                )
                val processing = processingCountOf(kb)
                if (processing > 0) {
                    Text(
                        text = stringResource(R.string.knowledge_card_processing, processing),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.padding(horizontal = Spacing.xl),
                    )
                }
            }
            when {
                state.isLoading -> LoadingView(Modifier.weight(1f))
                state.error != null -> ErrorView(
                    message = state.error.orEmpty(),
                    modifier = Modifier.weight(1f),
                    onRetry = viewModel::refresh,
                )
                state.items.isEmpty() -> EmptyView(
                    text = stringResource(R.string.knowledge_docs_empty),
                    hint = stringResource(R.string.knowledge_docs_empty_hint),
                    icon = Icons.Outlined.UploadFile,
                    modifier = Modifier.weight(1f),
                )
                else -> DocumentList(
                    state = state,
                    viewModel = viewModel,
                    zone = zone,
                    onOpenDocument = onOpenDocument,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    state.deleteTarget?.let { target ->
        AlertDialog(
            onDismissRequest = viewModel::dismissDelete,
            title = { Text(stringResource(R.string.knowledge_doc_delete_confirm_title)) },
            text = { Text(stringResource(R.string.knowledge_doc_delete_confirm_text, target.title)) },
            confirmButton = {
                TextButton(onClick = viewModel::confirmDelete, enabled = !state.deleting) {
                    Text(
                        stringResource(R.string.common_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            },
            dismissButton = {
                TextButton(onClick = viewModel::dismissDelete) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 文档列表：下拉刷新 + 分页卡片 + 底部「加载更多」 */
@Composable
private fun DocumentList(
    state: KnowledgeDocumentsUiState,
    viewModel: KnowledgeDocumentsViewModel,
    zone: ZoneId,
    onOpenDocument: (kbId: String, docId: String) -> Unit,
    modifier: Modifier = Modifier,
) {
    PullToRefreshBox(
        isRefreshing = state.isRefreshing,
        onRefresh = viewModel::pullRefresh,
        modifier = modifier.fillMaxSize(),
    ) {
        LazyColumn(
            modifier = Modifier.fillMaxSize(),
            contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.xs),
            verticalArrangement = Arrangement.spacedBy(Spacing.xs),
        ) {
            items(state.items, key = { it.id }) { item ->
                DocumentCard(
                    item = item,
                    zone = zone,
                    onOpen = { onOpenDocument(state.kbId, item.id) },
                    onDelete = { viewModel.requestDelete(item) },
                )
            }
            if (state.hasMore) {
                item {
                    OutlinedButton(
                        onClick = viewModel::loadMore,
                        enabled = !state.isLoadingMore && !state.isRefreshing,
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = Spacing.sm),
                    ) {
                        Text(
                            stringResource(
                                if (state.isLoadingMore) {
                                    R.string.knowledge_loading_more
                                } else {
                                    R.string.knowledge_load_more
                                },
                            ),
                        )
                    }
                }
            }
        }
    }
}

/** 单张文档卡片：标题、大小、处理状态（含阶段与失败原因）、更新时间 */
@Composable
private fun DocumentCard(
    item: KnowledgeDocument,
    zone: ZoneId,
    onOpen: () -> Unit,
    onDelete: () -> Unit,
) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onOpen),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = item.title,
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                IconButton(onClick = onDelete) {
                    Icon(
                        Icons.Outlined.Delete,
                        contentDescription = stringResource(R.string.common_delete),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.padding(top = Spacing.xxs),
            ) {
                StatusBadge(item = item)
                Spacer(Modifier.width(Spacing.sm))
                Text(
                    text = formatFileSize(item.sizeBytes),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (item.ocrApplied) {
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.knowledge_doc_ocr_badge),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.secondary,
                    )
                }
            }
            when (val shape = statusShapeOf(item)) {
                is KnowledgeStatusShape.Processing -> {
                    if (shape.progress in 1..99) {
                        LinearProgressIndicator(
                            progress = { shape.progress / 100f },
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(top = Spacing.xs),
                        )
                    }
                }
                is KnowledgeStatusShape.Failed -> {
                    shape.errorMessage?.let {
                        Text(
                            text = stringResource(R.string.knowledge_failed_reason, it),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.error,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.padding(top = Spacing.xxs),
                        )
                    }
                }
                else -> Unit
            }
            formatApiDateTime(item.updatedAt, zone)?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
        }
    }
}

/** 处理状态徽标：pending / processing（带阶段）/ ready / failed，颜色按状态区分 */
@Composable
private fun StatusBadge(item: KnowledgeDocument) {
    val shape = statusShapeOf(item)
    val success = LocalExtendedColors.current.success
    val (res, color) = when (shape) {
        is KnowledgeStatusShape.Pending -> R.string.knowledge_status_pending to MaterialTheme.colorScheme.onSurfaceVariant
        is KnowledgeStatusShape.Processing ->
            stageRes(shape.stage) to MaterialTheme.colorScheme.primary
        is KnowledgeStatusShape.Ready -> R.string.knowledge_status_ready to success
        is KnowledgeStatusShape.Failed -> R.string.knowledge_status_failed to MaterialTheme.colorScheme.error
    }
    Text(
        text = stringResource(res),
        style = MaterialTheme.typography.labelMedium,
        color = color,
    )
}

/** processing 的阶段文案：契约的 stage 枚举 → 文案资源；阶段未给出回退「处理中」 */
private fun stageRes(stage: com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage?): Int =
    when (stage) {
        com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage.PARSE -> R.string.knowledge_stage_parse
        com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage.OCR -> R.string.knowledge_stage_ocr
        com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage.CHUNK -> R.string.knowledge_stage_chunk
        com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage.EMBED -> R.string.knowledge_stage_embed
        com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage.INDEX -> R.string.knowledge_stage_index
        null -> R.string.knowledge_status_processing
    }

// ---- 文档选择的内容解析（IO 协程内调用；ViewModel 不碰 Uri/Context） ----

/** 选择器返回的 Uri 的展示名；查询不到时退回路径末段 */
private fun documentDisplayName(context: android.content.Context, uri: android.net.Uri): String? =
    runCatching {
        var name: String? = null
        context.contentResolver.query(
            uri,
            arrayOf(android.provider.OpenableColumns.DISPLAY_NAME),
            null,
            null,
            null,
        )?.use { cursor ->
            val idx = cursor.getColumnIndex(android.provider.OpenableColumns.DISPLAY_NAME)
            if (idx >= 0 && cursor.moveToFirst()) name = cursor.getString(idx)
        }
        name ?: uri.lastPathSegment
    }.getOrNull()

/** 文件大小（字节）；提供方没给时返回 -1，由调用方读字节后再预判 */
private fun documentSize(context: android.content.Context, uri: android.net.Uri): Long =
    runCatching {
        var size = -1L
        context.contentResolver.query(
            uri,
            arrayOf(android.provider.OpenableColumns.SIZE),
            null,
            null,
            null,
        )?.use { cursor ->
            val idx = cursor.getColumnIndex(android.provider.OpenableColumns.SIZE)
            if (idx >= 0 && cursor.moveToFirst() && !cursor.isNull(idx)) size = cursor.getLong(idx)
        }
        size
    }.getOrDefault(-1L)

/** 整读文件字节；读取失败返回 null（ViewModel 会给本地文案提示重选） */
private fun readDocumentBytes(context: android.content.Context, uri: android.net.Uri): ByteArray? =
    runCatching {
        context.contentResolver.openInputStream(uri)?.use { it.readBytes() }
    }.getOrNull()
