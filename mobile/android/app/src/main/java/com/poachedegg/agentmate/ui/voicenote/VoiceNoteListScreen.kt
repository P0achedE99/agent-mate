package com.poachedegg.agentmate.ui.voicenote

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
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.EditNote
import androidx.compose.material.icons.outlined.Mic
import androidx.compose.material.icons.outlined.Search
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.VoiceNote
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.EmptyView
import com.poachedegg.agentmate.ui.components.ErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.components.parseApiDateTime
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle
import java.util.Locale

/** 列表条目创建时间的展示格式：跟随系统语言，不再硬编码中文模板 */
private val CreatedAtFormat: DateTimeFormatter =
    DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)
        .withLocale(Locale.getDefault())

/**
 * 速记列表页（V2）：搜索、分页、三态，点条目进详情，右下角进录音页；
 * 顶栏「写文字速记」不打录音直接记一条（文字速记，创建即就绪）。
 */
@Composable
fun VoiceNoteListScreen(
    onBack: () -> Unit,
    onGoRecord: () -> Unit,
    onOpenNote: (String) -> Unit,
    /** 顶级入口（抽屉「全部功能」/「＋」面板进入）：左上角汉堡按钮替代返回箭头 */
    topLevel: Boolean = false,
    onOpenDrawer: () -> Unit = {},
    viewModel: VoiceNoteListViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val snackbar = remember { SnackbarHostState() }
    val context = LocalContext.current

    // 回到列表时重载（详情里删除/新建后数据可能变了）；首屏加载中会自动跳过
    LaunchedEffect(Unit) {
        viewModel.onResumed()
    }

    // 行内错误提示（翻页失败等后端中文说明）
    val actionErrorText = state.actionError
    LaunchedEffect(actionErrorText) {
        actionErrorText?.let {
            snackbar.showSnackbar(it)
            viewModel.clearActionError()
        }
    }

    // 文字速记创建成功：轻提示并跳详情页（创建即就绪，详情里直接看全文）
    LaunchedEffect(Unit) {
        viewModel.events.collect { noteId ->
            snackbar.showSnackbar(context.getString(R.string.voicenote_text_created_toast))
            viewModel.refresh()
            onOpenNote(noteId)
        }
    }

    // 滑到底部附近（末尾可见下标 ≥ 总数 − 3，与首页一致）预取下一页
    // （ViewModel 内部有去重与 hasMore 守卫）
    val listState = rememberLazyListState()
    LaunchedEffect(listState) {
        snapshotFlow { listState.layoutInfo.visibleItemsInfo.lastOrNull()?.index }
            .collect { lastVisible ->
                val total = listState.layoutInfo.totalItemsCount
                if (lastVisible != null && total > 0 && lastVisible >= total - 3) {
                    viewModel.loadMore()
                }
            }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbar) },
        topBar = {
            AppTopBar(
                title = stringResource(R.string.voicenote_title),
                onBack = onBack,
                menu = if (topLevel) onOpenDrawer else null,
                actions = {
                    // 写文字速记：不打录音也能记一条（与网站端列表页同一入口）
                    IconButton(onClick = viewModel::openTextForm) {
                        Icon(
                            Icons.Outlined.EditNote,
                            contentDescription = stringResource(R.string.voicenote_text_open),
                        )
                    }
                },
            )
        },
        floatingActionButton = {
            FloatingActionButton(
                onClick = onGoRecord,
                containerColor = MaterialTheme.colorScheme.primary,
                contentColor = MaterialTheme.colorScheme.onPrimary,
            ) {
                Icon(Icons.Outlined.Mic, contentDescription = stringResource(R.string.voicenote_entry))
            }
        },
    ) { innerPadding ->
        when {
            state.isLoading -> LoadingView(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            )
            state.error != null -> ErrorView(
                message = state.error.orEmpty(),
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
                onRetry = viewModel::refresh,
            )
            state.items.isEmpty() -> EmptyView(
                text = if (state.searchQuery.isNotBlank()) {
                    stringResource(R.string.voicenote_empty_search)
                } else {
                    stringResource(R.string.voicenote_empty)
                },
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            )
            else -> Column(
                modifier = Modifier
                    .fillMaxSize()
                    .padding(innerPadding),
            ) {
                OutlinedTextField(
                    value = state.searchInput,
                    onValueChange = viewModel::onSearchInputChanged,
                    placeholder = { Text(stringResource(R.string.voicenote_search_hint)) },
                    leadingIcon = { Icon(Icons.Outlined.Search, contentDescription = null) },
                    singleLine = true,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = Spacing.xl),
                )
                Spacer(Modifier.height(Spacing.sm))
                LazyColumn(
                    state = listState,
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(horizontal = Spacing.xl, vertical = Spacing.xs),
                    verticalArrangement = Arrangement.spacedBy(Spacing.xs),
                ) {
                    items(state.items, key = { it.id }) { note ->
                        VoiceNoteCard(note = note, onClick = { onOpenNote(note.id) })
                    }
                    if (state.isLoadingMore) {
                        item {
                            Text(
                                text = stringResource(R.string.voicenote_loading_more),
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(vertical = Spacing.sm),
                                textAlign = androidx.compose.ui.text.style.TextAlign.Center,
                            )
                        }
                    }
                }
            }
        }
    }

    // 写文字速记弹层：标题可选、正文必填（≤4000 字）、标签可选
    state.textForm?.let { form ->
        VoiceNoteTextFormSheet(
            form = form,
            state = state,
            viewModel = viewModel,
        )
    }
}

/** 写文字速记弹层（底部抽屉）：与网站端同一套字段与说法 */
@OptIn(androidx.compose.material3.ExperimentalMaterial3Api::class)
@Composable
private fun VoiceNoteTextFormSheet(
    form: VoiceNoteTextFormState,
    state: VoiceNoteListUiState,
    viewModel: VoiceNoteListViewModel,
) {
    ModalBottomSheet(onDismissRequest = viewModel::dismissTextForm) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = stringResource(R.string.voicenote_text_open),
                style = MaterialTheme.typography.titleLarge,
            )
            Text(
                text = stringResource(R.string.voicenote_text_description),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = Spacing.xxs),
            )
            Spacer(Modifier.height(Spacing.sm))

            OutlinedTextField(
                value = form.title,
                onValueChange = { value -> viewModel.updateTextForm { it.copy(title = value) } },
                label = { Text(stringResource(R.string.voicenote_field_title)) },
                placeholder = { Text(stringResource(R.string.voicenote_text_title_placeholder)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            OutlinedTextField(
                value = form.text,
                onValueChange = { value ->
                    if (value.length <= VOICE_NOTE_TEXT_MAX) viewModel.updateTextForm { it.copy(text = value) }
                },
                label = { Text(stringResource(R.string.voicenote_text_text_label)) },
                placeholder = { Text(stringResource(R.string.voicenote_text_text_placeholder)) },
                isError = state.textFormValidationError != null,
                supportingText = {
                    val errorText = state.textFormValidationError?.let {
                        stringResource(
                            when (it) {
                                VoiceNoteTextFormError.TEXT_REQUIRED -> R.string.voicenote_text_error_required
                                VoiceNoteTextFormError.TEXT_TOO_LONG -> R.string.voicenote_text_error_too_long
                            },
                        )
                    }
                    Column {
                        errorText?.let {
                            Text(
                                text = it,
                                color = MaterialTheme.colorScheme.error,
                                style = MaterialTheme.typography.labelSmall,
                            )
                        }
                        Text(
                            text = "${form.text.length}/$VOICE_NOTE_TEXT_MAX",
                            style = MaterialTheme.typography.labelSmall,
                        )
                    }
                },
                minLines = 4,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )
            OutlinedTextField(
                value = form.tagsInput,
                onValueChange = { value -> viewModel.updateTextForm { it.copy(tagsInput = value) } },
                label = { Text(stringResource(R.string.voicenote_field_tags)) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = Spacing.sm),
            )

            state.textFormError?.let {
                Text(
                    text = it,
                    style = MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(vertical = Spacing.xs),
                )
            }
            Button(
                onClick = viewModel::saveTextForm,
                enabled = !state.textFormSaving,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(vertical = Spacing.sm, horizontal = Spacing.xl),
            ) {
                Text(stringResource(R.string.voicenote_text_submit))
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 速记卡片：标题、来源/状态徽标、时长（文字速记不显示）、创建时间与标签 */
@Composable
private fun VoiceNoteCard(note: VoiceNote, onClick: () -> Unit) {
    Card(
        shape = RoundedCornerShape(Radii.card),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick),
    ) {
        Column(modifier = Modifier.padding(Spacing.sm)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    text = note.title,
                    style = MaterialTheme.typography.titleSmall,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                // 文字速记来源徽标（录音速记不标，避免噪音）；状态徽标照常
                if (isTextNote(note)) {
                    Text(
                        text = stringResource(R.string.voicenote_source_badge),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(start = Spacing.xs),
                    )
                }
                VoiceNoteBadgeChip(note = note)
            }
            Spacer(Modifier.height(Spacing.xs))
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (showsDuration(note)) {
                    Text(
                        text = stringResource(R.string.voicenote_duration_label, formatDuration(note.durationMs)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    Spacer(Modifier.width(Spacing.sm))
                }
                parseApiDateTime(note.createdAt)?.let { time ->
                    // 文字速记不是「录制」的，创建时间换「创建于」的说法
                    val labelRes = if (isTextNote(note)) {
                        R.string.voicenote_created_at_text
                    } else {
                        R.string.voicenote_created_at
                    }
                    Text(
                        text = stringResource(labelRes, CreatedAtFormat.format(time)),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                    )
                }
            }
            if (note.tags.isNotEmpty()) {
                Spacer(Modifier.height(Spacing.xs))
                Row(
                    horizontalArrangement = Arrangement.spacedBy(Spacing.xs),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    note.tags.take(TAG_PREVIEW_LIMIT).forEach { tag ->
                        Text(
                            text = "#$tag",
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.primary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }
        }
    }
}

/** 列表卡片最多展示的标签数（多了挤爆一行，全量在详情页看） */
private const val TAG_PREVIEW_LIMIT = 3

/** 状态徽标：颜色随折算结果变化，文案走 strings */
@Composable
private fun VoiceNoteBadgeChip(note: VoiceNote) {
    val badge = badgeOf(note)
    val (label, color) = when (badge) {
        VoiceNoteBadge.TRANSCRIBING -> stringResource(R.string.voicenote_status_transcribing) to MaterialTheme.colorScheme.tertiary
        VoiceNoteBadge.READY -> stringResource(R.string.voicenote_status_ready) to MaterialTheme.colorScheme.primary
        VoiceNoteBadge.FAILED -> stringResource(R.string.voicenote_status_failed) to MaterialTheme.colorScheme.error
        VoiceNoteBadge.REFINE_ONGOING -> stringResource(R.string.voicenote_refine_ongoing) to MaterialTheme.colorScheme.tertiary
        VoiceNoteBadge.REFINE_FAILED -> stringResource(R.string.voicenote_refine_failed) to MaterialTheme.colorScheme.error
    }
    Text(
        text = label,
        style = MaterialTheme.typography.labelMedium,
        color = color,
        modifier = Modifier.padding(start = Spacing.xs),
    )
}
