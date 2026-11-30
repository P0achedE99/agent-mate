package com.poachedegg.agentmate.ui.knowledge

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
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Add
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Switch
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
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBase
import com.poachedegg.agentmate.data.remote.dto.KnowledgeBaseVisibility
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.formatApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.ZoneId

/**
 * 知识库列表页（规划书 N14）：分页列表（下拉刷新、加载更多）、新建（名称、
 * 描述、可见范围；向量与分块配置缺省由服务端取默认，与网站端「使用默认」
 * 一致）与删除（仍被智能体挂载时按业务码给出级联删除入口）。进入某个
 * 知识库查看文档列表走 onOpenKb。
 */
@Composable
fun KnowledgeScreen(
    onBack: () -> Unit,
    onOpenKb: (String) -> Unit,
    /** 抽屉「全部功能」进入为 true（汉堡按钮）；设置进入保持返回箭头 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: KnowledgeBaseListViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val zone = remember { ZoneId.systemDefault() }
    val context = LocalContext.current
    val snackbar = remember { SnackbarHostState() }

    LaunchedEffect(state.actionError) {
        state.actionError?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }
    LaunchedEffect(state.infoRes) {
        state.infoRes?.let { res ->
            snackbar.showSnackbar(context.getString(res))
            viewModel.clearInfo()
        }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = stringResource(R.string.knowledge_title),
                onBack = onBack,
                menu = if (topLevel) onOpenDrawer else null,
                actions = {
                    IconButton(onClick = viewModel::openCreate) {
                        Icon(Icons.Outlined.Add, contentDescription = stringResource(R.string.knowledge_cd_create))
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
                state.items.isEmpty() -> EmptyView(
                    text = stringResource(R.string.knowledge_empty),
                    hint = stringResource(R.string.knowledge_empty_hint),
                    icon = Icons.Outlined.Folder,
                    modifier = Modifier.weight(1f),
                )
                else -> KnowledgeBaseList(
                    state = state,
                    viewModel = viewModel,
                    zone = zone,
                    onOpenKb = onOpenKb,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }

    state.form?.let { form ->
        KnowledgeFormSheet(
            form = form,
            state = state,
            viewModel = viewModel,
        )
    }

    state.deleteTarget?.let { target ->
        KnowledgeDeleteDialog(
            target = target,
            state = state,
            viewModel = viewModel,
        )
    }
}

/** 列表：下拉刷新 + 分页卡片 + 底部「加载更多」 */
@Composable
private fun KnowledgeBaseList(
    state: KnowledgeBaseListUiState,
    viewModel: KnowledgeBaseListViewModel,
    zone: ZoneId,
    onOpenKb: (String) -> Unit,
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
                KnowledgeBaseCard(
                    item = item,
                    zone = zone,
                    onOpen = { onOpenKb(item.id) },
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

/** 单张知识库卡片：名称、描述、徽标（我的 / 共享 / 处理中）、统计与更新时间 */
@Composable
private fun KnowledgeBaseCard(
    item: KnowledgeBase,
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
                    text = item.name,
                    style = MaterialTheme.typography.titleMedium,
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
            if (item.description.isNotEmpty()) {
                Text(
                    text = item.description,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = Spacing.xxs),
                )
            }
            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier.padding(top = Spacing.xs),
            ) {
                if (item.isOwner) {
                    KnowledgeBadge(text = stringResource(R.string.knowledge_badge_owner))
                    Spacer(Modifier.width(Spacing.xs))
                }
                if (item.visibility == KnowledgeBaseVisibility.SHARED) {
                    KnowledgeBadge(text = stringResource(R.string.knowledge_badge_shared))
                    Spacer(Modifier.width(Spacing.xs))
                }
                val processing = processingCountOf(item)
                if (processing > 0) {
                    KnowledgeBadge(text = stringResource(R.string.knowledge_card_processing, processing))
                }
            }
            Text(
                text = stringResource(R.string.knowledge_card_stats, item.documentCount, item.chunkCount),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xs),
            )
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

/** 卡片上的小徽标（我的 / 共享 / 处理中） */
@Composable
private fun KnowledgeBadge(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelSmall,
        fontWeight = FontWeight.Medium,
        color = MaterialTheme.colorScheme.primary,
    )
}

/** 删除确认：仍被智能体挂载被拒（409）后，确认框内给出级联删除入口 */
@Composable
private fun KnowledgeDeleteDialog(
    target: KnowledgeBase,
    state: KnowledgeBaseListUiState,
    viewModel: KnowledgeBaseListViewModel,
) {
    AlertDialog(
        onDismissRequest = viewModel::dismissDelete,
        title = { Text(stringResource(R.string.knowledge_delete_confirm_title)) },
        text = {
            Column {
                Text(stringResource(R.string.knowledge_delete_confirm_text, target.name))
                state.deleteBlockedAgentCount?.let { count ->
                    Text(
                        text = stringResource(R.string.knowledge_delete_blocked_text, count),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.error,
                        modifier = Modifier.padding(top = Spacing.xs),
                    )
                }
            }
        },
        confirmButton = {
            if (state.deleteBlockedAgentCount != null) {
                TextButton(onClick = viewModel::confirmDeleteCascade, enabled = !state.deleting) {
                    Text(
                        stringResource(R.string.knowledge_delete_cascade),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            } else {
                TextButton(onClick = viewModel::confirmDelete, enabled = !state.deleting) {
                    Text(
                        stringResource(R.string.common_delete),
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
        },
        dismissButton = {
            TextButton(onClick = viewModel::dismissDelete) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

// ---- 新建表单 ----

/**
 * 新建表单（底部抽屉）：名称、描述、可见范围开关。向量渠道与分块配置
 * 建库时锁定但手机首版不在此指定，缺省由服务端取当前用户的默认配置
 * （与网站端「使用默认」一致），建库后可在网站端调整。
 */
@OptIn(androidx.compose.material3.ExperimentalMaterial3Api::class)
@Composable
private fun KnowledgeFormSheet(
    form: KnowledgeFormState,
    state: KnowledgeBaseListUiState,
    viewModel: KnowledgeBaseListViewModel,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.knowledge_create_title),
                style = MaterialTheme.typography.titleLarge,
            )
            Text(
                text = stringResource(R.string.knowledge_create_description),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Spacer(Modifier.height(Spacing.sm))

            OutlinedTextField(
                value = form.name,
                onValueChange = { value -> viewModel.updateForm { it.copy(name = value) } },
                label = { Text(stringResource(R.string.knowledge_field_name)) },
                placeholder = { Text(stringResource(R.string.knowledge_name_placeholder)) },
                isError = state.formValidationError == KnowledgeFormError.NAME_REQUIRED ||
                    state.formValidationError == KnowledgeFormError.NAME_TOO_LONG,
                supportingText = state.formValidationError?.let { error -> { Text(errorText(error)) } },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )

            OutlinedTextField(
                value = form.description,
                onValueChange = { value -> viewModel.updateForm { it.copy(description = value) } },
                label = { Text(stringResource(R.string.knowledge_field_description)) },
                placeholder = { Text(stringResource(R.string.knowledge_description_placeholder)) },
                isError = state.formValidationError == KnowledgeFormError.DESCRIPTION_TOO_LONG,
                supportingText = state.formValidationError?.let { error -> { Text(errorText(error)) } },
                minLines = 2,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            Row(
                verticalAlignment = Alignment.CenterVertically,
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            ) {
                Column(Modifier.weight(1f)) {
                    Text(
                        text = stringResource(R.string.knowledge_visibility),
                        style = MaterialTheme.typography.labelLarge,
                    )
                    Text(
                        text = stringResource(
                            if (form.shared) R.string.knowledge_visibility_shared else R.string.knowledge_visibility_private,
                        ),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    if (form.shared) {
                        Text(
                            text = stringResource(R.string.knowledge_visibility_shared_hint),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                Switch(
                    checked = form.shared,
                    onCheckedChange = { checked -> viewModel.updateForm { it.copy(shared = checked) } },
                )
            }

            state.formError?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            Button(
                onClick = viewModel::saveForm,
                enabled = !state.formSaving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.sm, horizontal = Spacing.xl),
            ) {
                Text(stringResource(R.string.knowledge_create_submit))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 表单前置校验错误 → 文案资源 */
@Composable
private fun errorText(error: KnowledgeFormError): String = stringResource(
    when (error) {
        KnowledgeFormError.NAME_REQUIRED -> R.string.knowledge_error_name_required
        KnowledgeFormError.NAME_TOO_LONG -> R.string.knowledge_error_name_too_long
        KnowledgeFormError.DESCRIPTION_TOO_LONG -> R.string.knowledge_error_description_too_long
    },
)
