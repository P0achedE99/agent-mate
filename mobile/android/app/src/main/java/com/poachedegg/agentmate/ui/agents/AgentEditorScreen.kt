package com.poachedegg.agentmate.ui.agents

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.ArrowDropDown
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.TextButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.launch
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.Provider
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.AppTopBarSpec
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 智能体编辑页（新建与编辑共用）。表单字段：名称、描述、系统提示词、模型配置
 * （渠道、模型、温度、Top-P、最大输出 token）、开场白、推荐问题、启用的工具
 * （内置 / 自定义 / MCP / 失效引用）、知识库挂载、记忆与子 agent 开关。
 * 没有对话渠道时给出引导，链接到服务渠道页。
 */
@Composable
fun AgentEditorScreen(
    onBack: () -> Unit,
    onGoProviders: () -> Unit,
    viewModel: AgentEditorViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()
    val context = androidx.compose.ui.platform.LocalContext.current

    LaunchedEffect(Unit) {
        viewModel.saved.collect { onBack() }
    }

    // 一次性提示（生成已受理 / 已完成）：Toast 呈现，不阻塞表单
    LaunchedEffect(Unit) {
        viewModel.notices.collect { resId ->
            android.widget.Toast.makeText(context, context.getString(resId), android.widget.Toast.LENGTH_LONG).show()
        }
    }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(
                    if (state.isEditMode) R.string.agents_editor_title_edit else R.string.agents_editor_title_create,
                ),
                onBack = onBack,
            )
        },
    ) { innerPadding ->
        if (state.avatarGenerateDialogOpen) {
            AvatarGenerateDialog(state = state, viewModel = viewModel)
        }
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            when {
                state.isLoading -> LoadingView()
                state.error != null -> EditorLoadError(
                    message = state.error.orEmpty(),
                    onBack = onBack,
                )
                else -> EditorForm(
                    state = state,
                    viewModel = viewModel,
                    onGoProviders = onGoProviders,
                )
            }
        }
    }
}

/** 编辑页加载失败：没有重载入口，按钮如实叫「返回」而不是「重试」 */
@Composable
private fun EditorLoadError(
    message: String,
    onBack: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(Spacing.xl),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text(
            text = message,
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(bottom = Spacing.md),
        )
        TextButton(
            onClick = onBack,
            modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
        ) {
            Text(stringResource(R.string.agents_editor_error_back))
        }
    }
}

@Composable
private fun EditorForm(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
    onGoProviders: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            // 键盘弹起时压缩可视高度，否则开场白、推荐问题等下半部分字段被遮住
            .imePadding()
            .padding(horizontal = Spacing.xl, vertical = Spacing.md),
        verticalArrangement = Arrangement.spacedBy(Spacing.md),
    ) {
        Column(
            modifier = Modifier
                .align(Alignment.CenterHorizontally)
                .widthIn(max = 520.dp)
                .fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Spacing.md),
        ) {
            // 无对话渠道引导：模型配置需要对话渠道
            if (state.chatProviders.isEmpty()) {
                NoChatProviderGuide(onGoProviders = onGoProviders)
            }

            // 头像：相册选图（裁方压到 2MB 内，purpose=avatar 上传），可清除。
            // 压缩是重活，放 IO 协程，不在主线程解码大图
            val avatarContext = androidx.compose.ui.platform.LocalContext.current
            val avatarScope = androidx.compose.runtime.rememberCoroutineScope()
            val pickAvatar = androidx.activity.compose.rememberLauncherForActivityResult(
                androidx.activity.result.contract.ActivityResultContracts.PickVisualMedia(),
            ) { uri ->
                if (uri != null) {
                    avatarScope.launch {
                        val bytes = kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
                            com.poachedegg.agentmate.ui.chat.ImageUtils.compressAvatar(avatarContext, uri)
                        }
                        if (bytes != null) viewModel.onAvatarPicked(bytes) else viewModel.onAvatarPickFailed()
                    }
                }
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                com.poachedegg.agentmate.ui.components.Avatar(
                    nickname = state.fields.name.ifBlank { "A" },
                    // 清除后不再显示原头像；手动选图后预览所选图片（avatarPreviewModel），
                    // 生成完成后预览服务端返回的展示地址
                    avatarUrl = if (state.avatarCleared) null else state.avatarPreviewUrl,
                    size = 56.dp,
                    borderColor = com.poachedegg.agentmate.ui.components.agentThemeColorOrNone(state.themeColor),
                    imageModel = state.avatarPreviewModel,
                )
                Column(Modifier.padding(start = Spacing.md)) {
                    TextButton(onClick = { pickAvatar.launch(
                        androidx.activity.result.PickVisualMediaRequest(
                            androidx.activity.result.contract.ActivityResultContracts.PickVisualMedia.ImageOnly,
                        ),
                    ) }, enabled = !state.avatarUploading) {
                        if (state.avatarUploading) {
                            CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                            Text(stringResource(R.string.agent_avatar_pick), modifier = Modifier.padding(start = Spacing.xs))
                        } else {
                            Text(stringResource(R.string.agent_avatar_pick))
                        }
                    }
                    // 用 AI 生成：编辑态、智能体已保存、非内置（与网站端一致）
                    if (state.canGenerateAvatar) {
                        TextButton(onClick = viewModel::openAvatarGenerateDialog, enabled = !state.avatarGenerating) {
                            Text(stringResource(R.string.agent_avatar_generate))
                        }
                    }
                    if (state.avatarFileId != null || state.avatarCleared || state.original?.avatarUrl != null) {
                        TextButton(onClick = viewModel::onAvatarClear) {
                            Text(
                                stringResource(R.string.agent_avatar_clear),
                                color = MaterialTheme.colorScheme.error,
                            )
                        }
                    }
                }
            }
            // 202 已转后台：头像区标出「生成中」；agent.updated 到达或 90 秒后自动清除
            if (state.avatarGenerating) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    CircularProgressIndicator(modifier = Modifier.size(14.dp), strokeWidth = 2.dp)
                    Text(
                        text = stringResource(R.string.agent_avatar_generate_generating),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(start = Spacing.xs),
                    )
                }
            }
            if (state.avatarPickFailed) {
                InlineErrorView(stringResource(R.string.agent_avatar_upload_failed))
            }
            state.avatarError?.let { message ->
                InlineErrorView(stringResource(R.string.agent_avatar_upload_failed) + "：" + message)
            }
            // 存储总额超限（413/11310）：确定性失败，编辑中途跳去设置会丢草稿，
            // 不做跳转，只补一句到「账号与数据」清理的指引
            if (state.avatarQuotaExceeded && state.avatarError != null) {
                Text(
                    text = stringResource(R.string.agent_avatar_quota_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = 2.dp),
                )
            }

            Labeled(
                label = stringResource(R.string.agents_field_name),
                isError = state.nameError,
                errorText = stringResource(R.string.agents_error_name_required),
                value = state.fields.name,
                onValueChange = viewModel::onNameChange,
                imeAction = ImeAction.Next,
            )

            Labeled(
                label = stringResource(R.string.agents_field_description),
                isError = false,
                errorText = null,
                value = state.fields.description,
                onValueChange = viewModel::onDescriptionChange,
                imeAction = ImeAction.Next,
                minLines = 2,
            )

            Labeled(
                label = stringResource(R.string.agents_field_system_prompt),
                isError = state.variables.hasInvalid,
                errorText = if (state.variables.hasInvalid) {
                    stringResource(R.string.agents_error_variables_invalid, state.variables.invalid.joinToString("、"))
                } else {
                    null
                },
                value = state.fields.systemPrompt,
                onValueChange = viewModel::onSystemPromptChange,
                imeAction = ImeAction.Next,
                minLines = 3,
            )

            // 提示词变量（C2）：从系统提示词实时解析，按首次出现顺序。
            // 「占位符不合法」只在系统提示词字段的辅助文字报一次，字段下方与变量区不再重复
            SectionTitle(stringResource(R.string.agent_variables_title))
            if (state.variables.valid.isEmpty() && !state.variables.hasInvalid) {
                Text(
                    text = stringResource(R.string.agent_variables_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            } else if (state.variables.valid.isNotEmpty()) {
                Text(
                    text = state.variables.valid.joinToString("、"),
                    style = MaterialTheme.typography.bodyMedium,
                )
            }

            // 模型配置区
            SectionTitle(stringResource(R.string.agents_field_model_config))

            ProviderPicker(
                providers = state.chatProviders,
                selectedId = state.fields.providerId,
                enabled = state.chatProviders.isNotEmpty(),
                onSelect = viewModel::onProviderChange,
            )

            val selectedProvider = state.chatProviders.firstOrNull { it.id == state.fields.providerId }
            ModelPicker(
                models = selectedProvider?.models.orEmpty(),
                selectedModelId = state.fields.modelId,
                enabled = selectedProvider?.models?.isNotEmpty() == true,
                onSelect = viewModel::onModelIdChange,
            )
            if (state.modelConfigError) {
                InlineErrorView(stringResource(R.string.agents_error_model_required))
            }

            Row(horizontalArrangement = Arrangement.spacedBy(Spacing.md)) {
                Labeled(
                    label = stringResource(R.string.agents_field_temperature),
                    isError = state.numericError,
                    errorText = stringResource(R.string.agents_error_numeric),
                    value = state.fields.temperatureText,
                    onValueChange = viewModel::onTemperatureChange,
                    imeAction = ImeAction.Next,
                    keyboardType = KeyboardType.Number,
                    modifier = Modifier.weight(1f),
                )
                Labeled(
                    label = stringResource(R.string.agents_field_top_p),
                    isError = state.numericError,
                    errorText = stringResource(R.string.agents_error_numeric),
                    value = state.fields.topPText,
                    onValueChange = viewModel::onTopPChange,
                    imeAction = ImeAction.Next,
                    keyboardType = KeyboardType.Number,
                    modifier = Modifier.weight(1f),
                )
            }

            Labeled(
                label = stringResource(R.string.agents_field_max_tokens),
                isError = state.numericError,
                errorText = stringResource(R.string.agents_error_numeric),
                value = state.fields.maxTokensText,
                onValueChange = viewModel::onMaxTokensChange,
                imeAction = ImeAction.Next,
                keyboardType = KeyboardType.Number,
            )

            SectionTitle(stringResource(R.string.agents_field_greeting))
            Labeled(
                label = stringResource(R.string.agents_field_greeting),
                isError = false,
                errorText = null,
                value = state.fields.greeting,
                onValueChange = viewModel::onGreetingChange,
                imeAction = ImeAction.Next,
                minLines = 2,
            )

            Labeled(
                label = stringResource(R.string.agents_field_suggested_questions),
                isError = false,
                errorText = null,
                value = state.fields.suggestedQuestionsText,
                onValueChange = viewModel::onSuggestedQuestionsChange,
                imeAction = ImeAction.Default,
                minLines = 3,
                supportingText = stringResource(R.string.agents_suggested_questions_hint),
            )

            // 分区标题由 ToolsSection 自己画（编排者在设备上看到标题重复出现两次）
            ToolsSection(state = state, viewModel = viewModel)

            KnowledgeSection(state = state, viewModel = viewModel)

            // 技能包区：内置智能体不能挂技能包（挂载接口对内置 404），整区隐藏
            val showSkills = !state.isEditMode || state.original?.isBuiltin == false
            if (showSkills) {
                SkillsSection(state = state, viewModel = viewModel)
            }

            when {
                state.submitError != null && state.mountFailed ->
                    InlineErrorView(
                        stringResource(R.string.agent_skill_mount_failed_prefix, state.submitError.orEmpty()),
                    )
                state.submitError != null -> InlineErrorView(state.submitError.orEmpty())
            }

            Button(
                onClick = viewModel::submit,
                enabled = !state.isSubmitting,
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(52.dp),
            ) {
                if (state.isSubmitting) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(20.dp),
                        strokeWidth = 2.dp,
                        color = MaterialTheme.colorScheme.onPrimary,
                    )
                } else {
                    Text(stringResource(R.string.common_save), style = MaterialTheme.typography.titleMedium)
                }
            }
            Spacer(Modifier.height(Spacing.lg))
        }
    }
}

/** 无对话渠道引导 */
@Composable
private fun NoChatProviderGuide(onGoProviders: () -> Unit) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = Spacing.xs),
    ) {
        Text(
            text = stringResource(R.string.agents_no_chat_provider),
            style = MaterialTheme.typography.bodyMedium,
        )
        // 裸文字只有一行高，够不到 48dp 触控标准；TextButton + heightIn 补足
        TextButton(
            onClick = onGoProviders,
            contentPadding = PaddingValues(horizontal = Spacing.xs),
            modifier = Modifier.heightIn(min = AppTopBarSpec.TOUCH_TARGET_DP.dp),
        ) {
            Text(stringResource(R.string.agents_no_chat_provider_action))
        }
    }
}

@Composable
internal fun SectionTitle(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
    )
}

/** 单行文本字段（含错误提示与可选说明） */
@Composable
private fun Labeled(
    label: String,
    isError: Boolean,
    errorText: String?,
    value: String,
    onValueChange: (String) -> Unit,
    imeAction: ImeAction,
    modifier: Modifier = Modifier,
    keyboardType: KeyboardType = KeyboardType.Text,
    minLines: Int = 1,
    supportingText: String? = null,
) {
    OutlinedTextField(
        value = value,
        onValueChange = onValueChange,
        label = { Text(label) },
        isError = isError,
        supportingText = {
            when {
                // 错误说明只在出错时显示：调用方总是传入说明文字，以前不看 isError，
                // 一进编辑页就在没碰过的字段下面摆着红字（设备实测）
                isError && errorText != null -> Text(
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
        singleLine = minLines <= 1,
        minLines = minLines,
        shape = RoundedCornerShape(Radii.control),
        keyboardOptions = KeyboardOptions(keyboardType = keyboardType, imeAction = imeAction),
        modifier = modifier.fillMaxWidth(),
    )
}

/** 渠道下拉：使用稳定版 DropdownMenu，不用实验性组件 */
@Composable
private fun ProviderPicker(
    providers: List<Provider>,
    selectedId: String,
    enabled: Boolean,
    onSelect: (String) -> Unit,
) {
    var expanded by rememberSaveable { mutableStateOf(false) }
    val selected = providers.firstOrNull { it.id == selectedId }
    val label = stringResource(R.string.agents_field_provider)

    Column {
        Box {
            OutlinedTextField(
                value = selected?.name.orEmpty(),
                onValueChange = { },
                readOnly = true,
                label = { Text(label) },
                enabled = enabled,
                singleLine = true,
                // 箭头让「可下拉」看得出来；点击仍由透明覆盖层统一接住
                trailingIcon = {
                    Icon(Icons.Outlined.ArrowDropDown, contentDescription = null)
                },
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            // 只读文本框自身会吃掉点击，用一层透明覆盖层接住点击打开菜单
            Box(
                Modifier
                    .matchParentSize()
                    .clickable(enabled = enabled) { expanded = true },
            )
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            providers.forEach { provider ->
                DropdownMenuItem(
                    text = { Text(provider.name) },
                    onClick = {
                        expanded = false
                        onSelect(provider.id)
                    },
                )
            }
        }
    }
}

/** 模型下拉：列出所选渠道的模型 */
@Composable
private fun ModelPicker(
    models: List<com.poachedegg.agentmate.model.ProviderModel>,
    selectedModelId: String,
    enabled: Boolean,
    onSelect: (String) -> Unit,
) {
    var expanded by rememberSaveable { mutableStateOf(false) }
    val label = stringResource(R.string.agents_field_model)

    Column {
        Box {
            OutlinedTextField(
                value = models.firstOrNull { it.modelId == selectedModelId }?.displayName
                    ?: selectedModelId,
                onValueChange = { },
                readOnly = true,
                label = { Text(label) },
                enabled = enabled,
                singleLine = true,
                trailingIcon = {
                    Icon(Icons.Outlined.ArrowDropDown, contentDescription = null)
                },
                shape = RoundedCornerShape(Radii.control),
                modifier = Modifier.fillMaxWidth(),
            )
            Box(
                Modifier
                    .matchParentSize()
                    .clickable(enabled = enabled) { expanded = true },
            )
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            models.forEach { model ->
                DropdownMenuItem(
                    text = { Text(model.displayName) },
                    onClick = {
                        expanded = false
                        onSelect(model.modelId)
                    },
                )
            }
        }
    }
}


/**
 * 「用 AI 生成头像」对话框：输入画面描述（契约 1–500 字，超限本地先行截断）
 * 后调用生成接口。请求在途带加载态且不允许关（服务端同步等待约 50 秒）；
 * 失败就地展示（422 用服务端说明），不关对话框，可改描述重试。
 */
@Composable
private fun AvatarGenerateDialog(
    state: AgentEditorUiState,
    viewModel: AgentEditorViewModel,
) {
    AlertDialog(
        onDismissRequest = viewModel::dismissAvatarGenerateDialog,
        title = { Text(stringResource(R.string.agent_avatar_generate_title)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(Spacing.sm)) {
                Text(
                    text = stringResource(R.string.agent_avatar_generate_prompt_hint),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                OutlinedTextField(
                    value = state.avatarGeneratePrompt,
                    onValueChange = viewModel::onAvatarGeneratePromptChange,
                    label = { Text(stringResource(R.string.agent_avatar_generate_prompt_label)) },
                    isError = state.avatarGeneratePromptEmpty,
                    supportingText = {
                        Text(
                            text = if (state.avatarGeneratePromptEmpty) {
                                stringResource(R.string.agent_avatar_generate_prompt_required)
                            } else {
                                stringResource(R.string.agent_avatar_generate_prompt_count, state.avatarGeneratePrompt.length)
                            },
                            style = MaterialTheme.typography.labelMedium,
                        )
                    },
                    minLines = 3,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.fillMaxWidth(),
                )
                state.avatarGenerateError?.let { failure ->
                    Text(
                        text = when (failure) {
                            AvatarGenerateFailure.NotAllowed ->
                                stringResource(R.string.agent_avatar_generate_error_not_allowed)
                            is AvatarGenerateFailure.InvalidPrompt -> failure.message
                            AvatarGenerateFailure.RateLimited ->
                                stringResource(R.string.agent_avatar_generate_error_rate_limited)
                            AvatarGenerateFailure.ServiceUnavailable ->
                                stringResource(R.string.agent_avatar_generate_error_unavailable)
                            is AvatarGenerateFailure.Other ->
                                failure.message?.takeIf { it.isNotBlank() }
                                    ?: stringResource(R.string.agent_avatar_generate_error_generic)
                        },
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
        },
        confirmButton = {
            if (state.avatarGenerateBusy) {
                CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
            } else {
                TextButton(onClick = viewModel::submitAvatarGenerate) {
                    Text(stringResource(R.string.agent_avatar_generate_submit))
                }
            }
        },
        dismissButton = {
            TextButton(onClick = viewModel::dismissAvatarGenerateDialog, enabled = !state.avatarGenerateBusy) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}
