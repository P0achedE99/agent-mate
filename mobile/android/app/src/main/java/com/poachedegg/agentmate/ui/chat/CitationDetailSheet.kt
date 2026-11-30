package com.poachedegg.agentmate.ui.chat

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Citation
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 引用片段底部弹层：展示该分块/文档附件引用的完整片段。数据取自引用本身，
 * 不再发请求。ModalBottomSheet 自带返回键处理：弹层打开时返回键只关弹层，不影响对话页。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun CitationDetailSheet(
    citation: Citation?,
    onDismiss: () -> Unit,
    /** 弹层标题：知识库引用用「引用片段」，文档附件引用用「附件引用片段」（由调用方按引用类型传入） */
    title: String = stringResource(R.string.chat_citation_snippet_title),
) {
    if (citation == null) return
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = Spacing.xl),
        ) {
            Text(
                text = title,
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Spacer(Modifier.height(Spacing.xxs))
            Text(
                text = citationCardTitleLine(
                    citation.title,
                    citation.pageNumber?.let { stringResource(R.string.chat_citation_page, it) },
                ),
                style = MaterialTheme.typography.titleSmall,
            )
            Spacer(Modifier.height(Spacing.sm))
            HorizontalDivider()
            Spacer(Modifier.height(Spacing.sm))
            citation.snippet?.let { snippet ->
                Text(
                    text = snippet,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurface,
                )
            }
            Spacer(Modifier.height(Spacing.xxl))
        }
    }
}
