package com.poachedegg.agentmate.ui.knowledge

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
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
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
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocument
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentKind
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStage
import com.poachedegg.agentmate.data.remote.dto.KnowledgeDocumentStatus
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

/**
 * 文档详情页（规划书 N14）：基本信息（处理状态、进度、失败原因、来源）+
 * 分块预览（分页加载）。处理中的文档在前台每 3 秒轮询详情（repeatOnLifecycle，
 * 离开页面即停），处理完成自动补拉分块。删除二次确认，成功后回文档列表。
 */
@Composable
fun KnowledgeDocumentDetailScreen(
    onBack: () -> Unit,
    viewModel: KnowledgeDocumentDetailViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val zone = remember { ZoneId.systemDefault() }
    val context = LocalContext.current
    val snackbar = remember { SnackbarHostState() }

    // 处理状态轮询：文档在排队 / 处理中才拉，离开页面（STARTED 以下）即停
    val lifecycleOwner = LocalLifecycleOwner.current
    LaunchedEffect(Unit) {
        lifecycleOwner.repeatOnLifecycle(Lifecycle.State.STARTED) {
            viewModel.polling().collect { /* 状态经 uiState 到界面 */ }
        }
    }

    // 一次性事件：删除成功回文档列表
    LaunchedEffect(Unit) {
        viewModel.events.collect {
            onBack()
        }
    }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = state.doc?.title ?: stringResource(R.string.knowledge_doc_detail_title),
                onBack = onBack,
                actions = {
                    IconButton(onClick = viewModel::requestDelete) {
                        Icon(
                            Icons.Outlined.Delete,
                            contentDescription = stringResource(R.string.common_delete),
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
            when {
                state.isLoading -> LoadingView(Modifier.weight(1f))
                state.error != null -> ErrorView(
                    message = state.error.orEmpty(),
                    modifier = Modifier.weight(1f),
                    onRetry = viewModel::refresh,
                )
                else -> DocumentDetail(
                    state = state,
                    viewModel = viewModel,
                    zone = zone,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    if (state.deletePending) {
        AlertDialog(
            onDismissRequest = viewModel::dismissDelete,
            title = { Text(stringResource(R.string.knowledge_doc_delete_confirm_title)) },
            text = {
                Text(
                    stringResource(
                        R.string.knowledge_doc_delete_confirm_text,
                        state.doc?.title ?: "",
                    ),
                )
            },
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

/** 详情主体：信息卡 + 分块预览 */
@Composable
private fun DocumentDetail(
    state: KnowledgeDocumentDetailUiState,
    viewModel: KnowledgeDocumentDetailViewModel,
    zone: ZoneId,
    modifier: Modifier = Modifier,
) {
    val doc = state.doc
    if (doc == null) {
        EmptyView(
            text = stringResource(R.string.knowledge_doc_detail_title),
            modifier = modifier,
        )
        return
    }
    LazyColumn(
        modifier = modifier.fillMaxSize(),
        contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.xs),
        verticalArrangement = Arrangement.spacedBy(Spacing.xs),
    ) {
        item { DocumentInfoCard(doc = doc, zone = zone) }

        item {
            Text(
                text = stringResource(R.string.knowledge_chunks_title),
                style = MaterialTheme.typography.titleSmall,
                modifier = Modifier.padding(top = Spacing.sm),
            )
            if (state.chunkTotal > 0) {
                Text(
                    text = stringResource(R.string.knowledge_chunks_count, state.chunkTotal),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
        }

        when {
            state.chunksError != null -> item {
                ErrorView(
                    message = state.chunksError,
                    onRetry = viewModel::retryChunks,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            state.chunks.isEmpty() -> item {
                EmptyView(
                    text = stringResource(R.string.knowledge_chunks_empty),
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            else -> {
                items(state.chunks, key = { it.id }) { chunk ->
                    ChunkCard(chunk = chunk)
                }
                if (state.hasMoreChunks) {
                    item {
                        OutlinedButton(
                            onClick = viewModel::loadMoreChunks,
                            enabled = !state.isLoadingMoreChunks,
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(vertical = Spacing.sm),
                        ) {
                            Text(
                                stringResource(
                                    if (state.isLoadingMoreChunks) {
                                        R.string.knowledge_loading_more
                                    } else {
                                        R.string.knowledge_chunks_load_more
                                    },
                                ),
                            )
                        }
                    }
                }
            }
        }
    }
}

/** 文档信息卡：状态（含阶段与进度）、大小 / 类型 / 页数 / 分块 / Token / 字符 / 时间与来源 */
@Composable
private fun DocumentInfoCard(doc: KnowledgeDocument, zone: ZoneId) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            StatusLine(doc = doc)
            if (doc.status == KnowledgeDocumentStatus.PROCESSING && doc.progress in 1..99) {
                LinearProgressIndicator(
                    progress = { doc.progress / 100f },
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = Spacing.xs),
                )
            }
            if (doc.status == KnowledgeDocumentStatus.FAILED && doc.errorMessage != null) {
                Text(
                    text = stringResource(R.string.knowledge_failed_reason, doc.errorMessage),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(top = Spacing.xs),
                )
            }
            HorizontalDivider(modifier = Modifier.padding(vertical = Spacing.sm))

            InfoRow(labelRes = R.string.knowledge_doc_field_size, value = formatFileSize(doc.sizeBytes))
            InfoRow(labelRes = R.string.knowledge_doc_field_type, value = kindLabel(doc.kind))
            if (doc.pageCount > 0) {
                InfoRow(labelRes = R.string.knowledge_doc_field_pages, value = doc.pageCount.toString())
            }
            InfoRow(labelRes = R.string.knowledge_doc_field_chunks, value = doc.chunkCount.toString())
            if (doc.tokenCount > 0) {
                InfoRow(
                    labelRes = R.string.knowledge_doc_field_tokens,
                    value = stringResource(R.string.knowledge_chunk_tokens, doc.tokenCount),
                )
            }
            if (doc.charCount > 0) {
                InfoRow(labelRes = R.string.knowledge_doc_field_chars, value = doc.charCount.toString())
            }
            formatApiDateTime(doc.createdAt, zone)?.let {
                InfoRow(labelRes = R.string.knowledge_doc_field_created, value = it)
            }
            formatApiDateTime(doc.updatedAt, zone)?.let {
                InfoRow(labelRes = R.string.knowledge_doc_field_updated, value = it)
            }
            if (doc.sourceUrl != null) {
                InfoRow(labelRes = R.string.knowledge_doc_field_source_url, value = doc.sourceUrl)
            }
        }
    }
}

/** 状态行：状态徽标文案 + 处理中的阶段 + OCR 徽标 */
@Composable
private fun StatusLine(doc: KnowledgeDocument) {
    val success = LocalExtendedColors.current.success
    val (statusRes, color) = when (doc.status) {
        KnowledgeDocumentStatus.PENDING -> R.string.knowledge_status_pending to MaterialTheme.colorScheme.onSurfaceVariant
        KnowledgeDocumentStatus.PROCESSING -> R.string.knowledge_status_processing to MaterialTheme.colorScheme.primary
        KnowledgeDocumentStatus.READY -> R.string.knowledge_status_ready to success
        KnowledgeDocumentStatus.FAILED -> R.string.knowledge_status_failed to MaterialTheme.colorScheme.error
    }
    Row(verticalAlignment = Alignment.CenterVertically) {
        Text(
            text = stringResource(statusRes),
            style = MaterialTheme.typography.labelLarge,
            color = color,
        )
        if (doc.status == KnowledgeDocumentStatus.PROCESSING) {
            Spacer(Modifier.width(Spacing.sm))
            Text(
                text = stageRes(doc.stage),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (doc.ocrApplied) {
            Spacer(Modifier.width(Spacing.sm))
            Text(
                text = stringResource(R.string.knowledge_doc_ocr_badge),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.secondary,
            )
        }
    }
}

/** 信息行的通用形状：左标签右值，值过长省略 */
@Composable
private fun InfoRow(labelRes: Int, value: String) {
    Row(
        verticalAlignment = Alignment.CenterVertically,
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = Spacing.xxs),
    ) {
        Text(
            text = stringResource(labelRes),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.width(Spacing.lg))
        Text(
            text = value,
            style = MaterialTheme.typography.bodySmall,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
            textAlign = androidx.compose.ui.text.style.TextAlign.Right,
        )
    }
}

/** 单个分块卡片：序号、页码、token 数与正文 */
@Composable
private fun ChunkCard(chunk: com.poachedegg.agentmate.data.remote.dto.KnowledgeChunk) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.padding(Spacing.md)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = stringResource(R.string.knowledge_chunk_index, chunk.chunkIndex + 1),
                    style = MaterialTheme.typography.labelLarge,
                )
                chunk.page?.let { page ->
                    Spacer(Modifier.width(Spacing.sm))
                    Text(
                        text = stringResource(R.string.knowledge_chunk_page, page),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Spacer(Modifier.weight(1f))
                Text(
                    text = stringResource(R.string.knowledge_chunk_tokens, chunk.tokenCount),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            chunk.section?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.primary,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            Text(
                text = chunkPreviewText(chunk.content),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurface,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
        }
    }
}

/** 契约的 kind 枚举 → 文案资源 */
@Composable
private fun kindLabel(kind: KnowledgeDocumentKind): String = stringResource(
    when (kind) {
        KnowledgeDocumentKind.PDF -> R.string.knowledge_kind_pdf
        KnowledgeDocumentKind.DOCX -> R.string.knowledge_kind_docx
        KnowledgeDocumentKind.XLSX -> R.string.knowledge_kind_xlsx
        KnowledgeDocumentKind.PPTX -> R.string.knowledge_kind_pptx
        KnowledgeDocumentKind.TXT -> R.string.knowledge_kind_txt
        KnowledgeDocumentKind.MD -> R.string.knowledge_kind_md
        KnowledgeDocumentKind.HTML -> R.string.knowledge_kind_html
        KnowledgeDocumentKind.CSV -> R.string.knowledge_kind_csv
        KnowledgeDocumentKind.URL -> R.string.knowledge_kind_url
    },
)

/** 处理中的阶段文案：契约的 stage 枚举 → 文案资源 */
@Composable
private fun stageRes(stage: KnowledgeDocumentStage?): String = stringResource(
    when (stage) {
        KnowledgeDocumentStage.PARSE -> R.string.knowledge_stage_parse
        KnowledgeDocumentStage.OCR -> R.string.knowledge_stage_ocr
        KnowledgeDocumentStage.CHUNK -> R.string.knowledge_stage_chunk
        KnowledgeDocumentStage.EMBED -> R.string.knowledge_stage_embed
        KnowledgeDocumentStage.INDEX -> R.string.knowledge_stage_index
        null -> R.string.knowledge_status_processing
    },
)
