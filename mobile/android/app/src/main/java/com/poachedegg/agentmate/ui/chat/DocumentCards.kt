package com.poachedegg.agentmate.ui.chat

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Description
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.ErrorOutline
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.MessageAttachment
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 文档附件卡片：已发送消息里的文件卡片（图标 + 文件名 + 大小 + 读取状态）
 * 与输入区的待发送文档 chip（上传中 / 失败可重试 / 移除）。
 */

/** 文件卡片的状态行文案；页数文案由资源格式化后拼进「已读取 · N 页」 */
@Composable
internal fun documentStatusLabel(status: DocumentCardStatus): String = when (status) {
    is DocumentCardStatus.Ready -> status.pageCount
        ?.let { stringResource(R.string.chat_doc_status_ready_pages, it) }
        ?: stringResource(R.string.chat_doc_status_ready)
    DocumentCardStatus.Reading -> stringResource(R.string.chat_doc_status_reading)
    DocumentCardStatus.Failed -> stringResource(R.string.chat_doc_status_failed)
}

/** 用户消息里的文档文件卡片：提取状态来自消息快照或 attachment.status 事件 */
@Composable
internal fun DocumentCard(
    attachment: MessageAttachment,
    modifier: Modifier = Modifier,
) {
    // 到期口径与图片/视频缩略图一致：服务端 expired 标记优先，expires_at 时刻
    // 已过兜底（对话里的文档附件自服务端 v49 起同样带 expires_at；知识库引用
    // 的文档长期保留，expires_at 为 null，不会有提醒与占位）
    val nowMs = System.currentTimeMillis()
    val expired = isMediaExpired(attachment.expired, attachment.expiresAt, nowMs)
    val expiringSoon = isMediaExpiringSoon(attachment.expired, attachment.expiresAt, nowMs)
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        modifier = modifier,
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier
                .padding(horizontal = Spacing.sm, vertical = Spacing.xs)
                .heightIn(min = 40.dp),
        ) {
            Icon(
                Icons.Outlined.Description,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(20.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Column(Modifier.weight(1f)) {
                Text(
                    text = attachment.fileName,
                    style = MaterialTheme.typography.labelLarge,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = if (expired) {
                        // 已过期：文件不可再访问（410/11309），占位说明替换读取状态；
                        // 卡片本就没有点击与下载入口，占位即终态
                        stringResource(R.string.chat_media_document_expired)
                    } else {
                        documentStatusLabel(documentCardStatus(attachment))
                    },
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (expiringSoon) {
                    Text(
                        text = daysUntilMediaExpiry(attachment.expired, attachment.expiresAt, nowMs)
                            ?.let { stringResource(R.string.chat_media_expiring_days, it) }
                            ?: stringResource(R.string.chat_media_expiring_within_24h),
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
            attachment.sizeBytes?.let { size ->
                Spacer(Modifier.width(Spacing.xs))
                Text(
                    text = formatFileSize(size),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }
}

/** 输入区的待发送文档 chip：上传中 / 失败可重试 / 移除 */
@Composable
internal fun PendingDocumentChip(
    document: PendingDocument,
    onRetry: () -> Unit,
    onRemove: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(Radii.control),
        color = MaterialTheme.colorScheme.surfaceContainerHighest,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(start = Spacing.sm, top = Spacing.xxs, bottom = Spacing.xxs),
        ) {
            Icon(
                if (document.uploadFailed) Icons.Outlined.ErrorOutline else Icons.Outlined.Description,
                contentDescription = null,
                tint = if (document.uploadFailed) {
                    MaterialTheme.colorScheme.error
                } else {
                    MaterialTheme.colorScheme.onSurfaceVariant
                },
                modifier = Modifier.size(18.dp),
            )
            Spacer(Modifier.width(Spacing.xs))
            Column(Modifier.weight(1f)) {
                Text(
                    text = document.fileName,
                    style = MaterialTheme.typography.labelLarge,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = when {
                        document.uploadFailed -> stringResource(R.string.chat_doc_upload_failed)
                        document.fileId == null -> stringResource(R.string.chat_uploading)
                        else -> formatFileSize(document.sizeBytes)
                    },
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            if (document.uploadFailed) {
                TextButton(onClick = onRetry) {
                    Text(stringResource(R.string.common_retry))
                }
            }
            // 移除触控区 40dp，与待发送图片的删除按钮同规格
            IconButton(onClick = onRemove, modifier = Modifier.size(40.dp)) {
                Icon(
                    Icons.Outlined.Close,
                    contentDescription = stringResource(R.string.common_delete),
                    modifier = Modifier.size(16.dp),
                )
            }
        }
    }
}
