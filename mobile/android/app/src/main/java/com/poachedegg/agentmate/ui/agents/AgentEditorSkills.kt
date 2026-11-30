package com.poachedegg.agentmate.ui.agents

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Skill
import com.poachedegg.agentmate.model.SKILL_CONTENT_MAX
import com.poachedegg.agentmate.model.SKILL_MOUNT_MAX
import com.poachedegg.agentmate.model.SkillFormErrors
import com.poachedegg.agentmate.ui.components.AppTopBarSpec
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing
import kotlinx.coroutines.withContext

/**
 * 智能体编辑页的「技能包」区：列出本人的技能包（勾选 = 挂载；已停用的带徽标
 * 且不可勾选；满 20 个其余置灰），新建（粘贴或导入 .md）、编辑、删除（带确认）、
 * 启停开关。挂载清单随智能体保存整体替换提交。
 */
@Composable
internal fun SkillsSection(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    SectionTitle(stringResource(R.string.agent_field_skills))
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = stringResource(R.string.agent_skills_count, state.fields.mountedSkillIds.size, SKILL_MOUNT_MAX),
            style = MaterialTheme.typography.labelMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        TextButton(onClick = viewModel::openSkillCreate) {
            Text(stringResource(R.string.agent_skill_create))
        }
    }

    // 挂载清单没同步成功（加载失败/仍在加载就保存了）：如实提示，不冒充「没挂载」
    if (state.mountNotSynced) {
        Text(
            text = stringResource(R.string.agent_mount_not_synced),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.error,
        )
        TextButton(onClick = viewModel::retryMountedSkills) {
            Text(stringResource(R.string.common_retry))
        }
    }

    when (state.skillsState) {
        CapabilityListState.LOADING -> Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
        }
        CapabilityListState.FAILED -> TextButton(
            onClick = viewModel::retrySkills,
            modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
        ) {
            Text(stringResource(R.string.agents_list_load_failed))
        }
        CapabilityListState.READY -> {
            if (state.skills.isEmpty()) {
                Text(
                    text = stringResource(R.string.agent_skills_empty),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else {
                val limitReached = state.fields.mountedSkillIds.size >= SKILL_MOUNT_MAX
                state.skills.forEach { skill ->
                    val checked = skill.id in state.fields.mountedSkillIds
                    SkillRow(
                        skill = skill,
                        checked = checked,
                        // 停用的不可勾选；满 20 后其余置灰
                        checkEnabled = skill.enabled && (checked || !limitReached),
                        dimmed = !checked && limitReached,
                        onCheckedChange = { viewModel.onSkillToggle(skill.id, it) },
                        onEdit = { viewModel.openSkillEdit(skill) },
                        onDelete = { viewModel.confirmDeleteSkill(skill) },
                        onToggleEnabled = { viewModel.toggleSkillEnabled(skill) },
                        // 启停在途：开关行禁点，防连点叠加请求
                        toggleEnabled = state.skillTogglingId == null,
                    )
                }
                Text(
                    text = stringResource(R.string.agent_skills_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
    }

    state.skillActionError?.let { message ->
        Text(
            text = message,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.error,
        )
    }

    if (state.skillDialogOpen) {
        SkillEditorDialog(state = state, viewModel = viewModel)
    }
    if (state.deletingSkill != null) {
        SkillDeleteConfirmDialog(state = state, viewModel = viewModel)
    }
}

/** 单个技能包行：勾选 + 名称（停用带徽标）+ 描述 + 编辑 / 删除 + 启停开关 */
@Composable
private fun SkillRow(
    skill: Skill,
    checked: Boolean,
    checkEnabled: Boolean,
    dimmed: Boolean,
    onCheckedChange: (Boolean) -> Unit,
    onEdit: () -> Unit,
    onDelete: () -> Unit,
    onToggleEnabled: () -> Unit,
    toggleEnabled: Boolean,
) {
    val alpha = if (dimmed) 0.55f else 1f
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .alpha(alpha)
            .padding(vertical = Spacing.xs),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp)
                .toggleable(
                    value = checked,
                    role = Role.Checkbox,
                    enabled = checkEnabled,
                    onValueChange = onCheckedChange,
                ),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            // Checkbox 自身 onCheckedChange 置空：避免外层行与勾选框各响应一次
            Checkbox(checked = checked, onCheckedChange = null, enabled = checkEnabled)
            Column(
                modifier = Modifier
                    .weight(1f)
                    .padding(start = Spacing.xs),
                verticalArrangement = Arrangement.spacedBy(Spacing.xxs),
            ) {
                Row(horizontalArrangement = Arrangement.spacedBy(Spacing.xs)) {
                    Text(
                        text = skill.name,
                        style = MaterialTheme.typography.bodyMedium,
                        modifier = Modifier.weight(1f, fill = false),
                    )
                    if (!skill.enabled) {
                        Text(
                            text = stringResource(R.string.agent_skill_badge_disabled),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
                if (skill.description.isNotBlank()) {
                    Text(
                        text = skill.description,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            TextButton(onClick = onEdit) {
                Text(stringResource(R.string.common_edit))
            }
            TextButton(onClick = onDelete) {
                Text(stringResource(R.string.common_delete))
            }
        }
        // 启停开关整行可点；停用的技能包整行以半透明呈现区分；在途时禁点防连点
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp)
                .toggleable(
                    value = skill.enabled,
                    role = Role.Switch,
                    enabled = toggleEnabled,
                    onValueChange = { onToggleEnabled() },
                )
                .padding(start = Spacing.xxl),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = stringResource(R.string.agent_skill_enable_label),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f),
            )
            Switch(checked = skill.enabled, onCheckedChange = null)
        }
        HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant.copy(alpha = alpha * 0.5f))
    }
}

/**
 * 技能包新建 / 编辑对话框：名称、正文（粘贴或导入 .md）、描述与触发词（留空
 * 由服务端自动生成一次）；正文 ≤20000 字的前端校验与提示。
 */
@Composable
private fun SkillEditorDialog(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    val context = LocalContext.current
    // 导入 .md：限定文档类型。选中后先查显示名与 MIME（打开流之前就判断类型，
    // 不接受的类型不读内容）；读取走 IO 线程且按上限截断（提供方不报 SIZE 也有界），
    // 实际读取由 ViewModel 的协程执行
    val pickMd = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocument(),
    ) { uri ->
        if (uri == null) return@rememberLauncherForActivityResult
        val fileName = queryFileName(context, uri)
        val mimeType = context.contentResolver.getType(uri)
        viewModel.onSkillFileSelected(fileName, mimeType) {
            withContext(kotlinx.coroutines.Dispatchers.IO) {
                context.contentResolver.openInputStream(uri)?.use { input ->
                    readBounded(input, com.poachedegg.agentmate.model.SKILL_FILE_MAX_BYTES)
                }
            }
        }
    }

    Dialog(onDismissRequest = viewModel::dismissSkillDialog) {
        Surface(
            shape = RoundedCornerShape(Radii.card),
            color = MaterialTheme.colorScheme.surface,
            modifier = Modifier.fillMaxWidth(),
        ) {
            Column(
                modifier = Modifier
                    .verticalScroll(rememberScrollState())
                    .padding(Spacing.xl),
                verticalArrangement = Arrangement.spacedBy(Spacing.sm),
            ) {
                Text(
                    text = stringResource(
                        if (state.skillEditingId == null) R.string.agent_skill_create else R.string.agent_skill_edit,
                    ),
                    style = MaterialTheme.typography.titleMedium,
                )

                if (state.skillMetaFallback) {
                    Text(
                        text = stringResource(R.string.agent_skill_meta_fallback),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.error,
                    )
                }

                SkillField(
                    label = stringResource(R.string.agent_skill_field_name),
                    value = state.skillName,
                    onValueChange = viewModel::onSkillNameChange,
                    errorText = skillNameErrorText(state.skillErrors),
                    singleLine = true,
                )

                SkillField(
                    label = stringResource(R.string.agent_skill_field_content),
                    value = state.skillContent,
                    onValueChange = viewModel::onSkillContentChange,
                    errorText = skillContentErrorText(state.skillErrors),
                    minLines = 6,
                    supportingText = stringResource(
                        R.string.agent_skill_content_counter,
                        state.skillContent.length,
                        SKILL_CONTENT_MAX,
                    ),
                )
                TextButton(onClick = { pickMd.launch(arrayOf("text/markdown", "text/plain")) }) {
                    Text(stringResource(R.string.agent_skill_pick_file))
                }
                if (state.skillFileTooLarge) {
                    InlineErrorText(stringResource(R.string.agent_skill_file_too_large))
                }
                if (state.skillFileTypeUnsupported) {
                    InlineErrorText(stringResource(R.string.agent_skill_file_type_unsupported))
                }
                if (state.skillFileReadFailed) {
                    InlineErrorText(stringResource(R.string.agent_skill_file_read_failed))
                }

                SkillField(
                    label = stringResource(R.string.agent_skill_field_description),
                    value = state.skillDescription,
                    onValueChange = viewModel::onSkillDescriptionChange,
                    errorText = skillDescriptionErrorText(state.skillErrors),
                    singleLine = true,
                )
                SkillField(
                    label = stringResource(R.string.agent_skill_field_triggers),
                    value = state.skillTriggersText,
                    onValueChange = viewModel::onSkillTriggersChange,
                    errorText = skillTriggersErrorText(state.skillErrors),
                    minLines = 2,
                )

                state.skillError?.let { message -> InlineErrorText(message) }

                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.End,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (state.skillSaving) {
                        CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                    }
                    // 保存中不允许取消/关闭：创建中途关掉再建会撞「名称唯一」的 422
                    TextButton(
                        onClick = viewModel::dismissSkillDialog,
                        enabled = !state.skillSaving,
                    ) {
                        Text(stringResource(R.string.common_cancel))
                    }
                    TextButton(onClick = viewModel::saveSkill, enabled = !state.skillSaving) {
                        Text(stringResource(R.string.common_save))
                    }
                }
            }
        }
    }
}

/** 删除确认：删除会从所有智能体上取消挂载，对话历史不受影响 */
@Composable
private fun SkillDeleteConfirmDialog(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    AlertDialog(
        onDismissRequest = viewModel::dismissDeleteSkill,
        title = { Text(stringResource(R.string.agent_skill_delete_confirm_title)) },
        text = {
            Text(
                stringResource(
                    R.string.agent_skill_delete_confirm_text,
                    state.deletingSkill?.name.orEmpty(),
                ),
            )
        },
        confirmButton = {
            TextButton(onClick = viewModel::deleteSkill, enabled = !state.skillDeleting) {
                Text(stringResource(R.string.common_delete))
            }
        },
        dismissButton = {
            TextButton(onClick = viewModel::dismissDeleteSkill, enabled = !state.skillDeleting) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}

@Composable
private fun SkillField(
    label: String,
    value: String,
    onValueChange: (String) -> Unit,
    errorText: String?,
    singleLine: Boolean = false,
    minLines: Int = 1,
    supportingText: String? = null,
) {
    OutlinedTextField(
        value = value,
        onValueChange = onValueChange,
        label = { Text(label) },
        isError = errorText != null,
        supportingText = {
            when {
                errorText != null -> Text(
                    text = errorText,
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.error,
                )
                supportingText != null -> Text(
                    text = supportingText,
                    style = MaterialTheme.typography.labelMedium,
                )
            }
        },
        singleLine = singleLine,
        minLines = minLines,
        shape = RoundedCornerShape(Radii.control),
        keyboardOptions = androidx.compose.foundation.text.KeyboardOptions(
            imeAction = ImeAction.Next,
        ),
        modifier = Modifier.fillMaxWidth(),
    )
}

/** 对话框内的就地错误行 */
@Composable
private fun InlineErrorText(message: String) {
    Text(
        text = message,
        style = MaterialTheme.typography.bodySmall,
        color = MaterialTheme.colorScheme.error,
        textAlign = TextAlign.Start,
        modifier = Modifier.fillMaxWidth(),
    )
}

/** 表单错误位 → 文案（限额数字带进提示，随资源走） */
@Composable
private fun skillNameErrorText(errors: SkillFormErrors?): String? = when {
    errors == null -> null
    errors.nameRequired -> stringResource(R.string.agent_skill_error_name_required)
    errors.nameTooLong -> stringResource(R.string.agent_skill_error_name_too_long, com.poachedegg.agentmate.model.SKILL_NAME_MAX)
    else -> null
}

@Composable
private fun skillContentErrorText(errors: SkillFormErrors?): String? = when {
    errors == null -> null
    errors.contentRequired -> stringResource(R.string.agent_skill_error_content_required)
    errors.contentTooLong -> stringResource(R.string.agent_skill_error_content_too_long, SKILL_CONTENT_MAX)
    else -> null
}

@Composable
private fun skillDescriptionErrorText(errors: SkillFormErrors?): String? = when {
    errors == null -> null
    errors.descriptionTooLong -> stringResource(
        R.string.agent_skill_error_description_too_long,
        com.poachedegg.agentmate.model.SKILL_DESCRIPTION_MAX,
    )
    else -> null
}

@Composable
private fun skillTriggersErrorText(errors: SkillFormErrors?): String? = when {
    errors == null -> null
    // 个数 / 单条长度超上限优先展示；低于下限（中文 ≥2 字、字母数字 ≥3）单独提示
    errors.triggerCountTooMany || errors.triggerTooLong -> stringResource(
        R.string.agent_skill_error_triggers_invalid,
        com.poachedegg.agentmate.model.SKILL_TRIGGER_MAX_COUNT,
        com.poachedegg.agentmate.model.SKILL_TRIGGER_MAX_LENGTH,
    )
    errors.triggerTooShort -> stringResource(R.string.agent_skill_error_trigger_too_short)
    else -> null
}

/** 查询所选文件的显示名（导入提示与类型兜底用） */
private fun queryFileName(context: android.content.Context, uri: android.net.Uri): String? =
    runCatching {
        context.contentResolver.query(
            uri,
            arrayOf(android.provider.OpenableColumns.DISPLAY_NAME),
            null,
            null,
            null,
        )?.use { cursor ->
            val idx = cursor.getColumnIndex(android.provider.OpenableColumns.DISPLAY_NAME)
            if (idx >= 0 && cursor.moveToFirst()) cursor.getString(idx) else null
        }
    }.getOrNull()

/**
 * 有界读取：至多读 [maxBytes] + 1 字节（多读 1 字节用于区分「正好上限」与「超限」），
 * 不依赖提供方上报 SIZE。逐块循环而不用 InputStream.readNBytes——后者要在
 * API 34+ 才有，本项目 minSdk 26。
 */
private fun readBounded(input: java.io.InputStream, maxBytes: Long): ByteArray {
    val buffer = java.io.ByteArrayOutputStream()
    val chunk = ByteArray(64 * 1024)
    var total = 0L
    while (total <= maxBytes) {
        val toRead = minOf(chunk.size.toLong(), maxBytes + 1 - total).toInt()
        val n = input.read(chunk, 0, toRead)
        if (n < 0) break
        buffer.write(chunk, 0, n)
        total += n
    }
    return buffer.toByteArray()
}
