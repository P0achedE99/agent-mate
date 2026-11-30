package com.poachedegg.agentmate.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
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
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.ArrowDropDown
import androidx.compose.material.icons.outlined.Visibility
import androidx.compose.material.icons.outlined.VisibilityOff
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.model.ProviderCapability
import com.poachedegg.agentmate.model.ProviderType
import com.poachedegg.agentmate.ui.components.AppTopBar
import com.poachedegg.agentmate.ui.components.InlineErrorView
import com.poachedegg.agentmate.ui.components.LoadingView
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 渠道表单页（新建与编辑共用）：名称、类型、接口地址、密钥、能力、模型列表。
 * 编辑模式下密钥留空表示保持原密钥；测试连通性展示成功与否、耗时与原因。
 */
@Composable
fun ProviderFormScreen(
    onBack: () -> Unit,
    viewModel: ProviderFormViewModel = hiltViewModel(),
) {
    val state by viewModel.uiState.collectAsStateWithLifecycle()

    LaunchedEffect(Unit) {
        viewModel.saved.collect { onBack() }
    }

    Scaffold(
        topBar = {
            AppTopBar(
                title = stringResource(
                    if (state.isEditMode) R.string.providers_form_title_edit else R.string.providers_form_title_create,
                ),
                onBack = onBack,
            )
        },
    ) { innerPadding ->
        Surface(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding),
            color = MaterialTheme.colorScheme.surface,
        ) {
            when {
                state.isLoading -> LoadingView()
                // 加载失败的「重试」实际只会返回（问题清单 #19），按钮文案改成「返回」；
                // 真正的重载要动 ProviderFormViewModel（本切片范围外），暂不引入
                state.error != null -> Column(
                    modifier = Modifier
                        .fillMaxSize()
                        .padding(Spacing.xl),
                    verticalArrangement = Arrangement.Center,
                    horizontalAlignment = Alignment.CenterHorizontally,
                ) {
                    Text(
                        text = state.error.orEmpty(),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(bottom = Spacing.md),
                    )
                    TextButton(onClick = onBack) {
                        Text(stringResource(R.string.settings_action_back))
                    }
                }
                else -> ProviderForm(state = state, viewModel = viewModel)
            }
        }
    }
}

@Composable
private fun ProviderForm(
    state: ProviderFormUiState,
    viewModel: ProviderFormViewModel,
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .imePadding()
            .padding(horizontal = Spacing.xl, vertical = Spacing.md),
        verticalArrangement = Arrangement.spacedBy(Spacing.md),
        // 限宽 520dp 的表单在宽屏上水平居中（问题清单 #44）
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 520.dp)
                .fillMaxWidth(),
            verticalArrangement = Arrangement.spacedBy(Spacing.md),
        ) {
            FormTextField(
                value = state.fields.name,
                onValueChange = viewModel::onNameChange,
                label = stringResource(R.string.providers_field_name),
                isError = state.nameError,
                errorText = stringResource(R.string.providers_error_name_required),
                imeAction = androidx.compose.ui.text.input.ImeAction.Next,
            )

            TypePicker(
                selectedName = state.fields.typeName,
                onSelect = viewModel::onTypeChange,
            )

            FormTextField(
                value = state.fields.baseUrl,
                onValueChange = viewModel::onBaseUrlChange,
                label = stringResource(R.string.providers_field_base_url),
                isError = state.baseUrlError,
                errorText = stringResource(R.string.providers_error_base_url),
                imeAction = androidx.compose.ui.text.input.ImeAction.Next,
                keyboardType = KeyboardType.Uri,
            )

            FormTextField(
                value = state.fields.apiKey,
                onValueChange = viewModel::onApiKeyChange,
                label = stringResource(R.string.providers_field_api_key),
                isError = state.apiKeyError,
                errorText = stringResource(R.string.providers_error_api_key),
                imeAction = androidx.compose.ui.text.input.ImeAction.Next,
                keyboardType = KeyboardType.Password,
                isPassword = true,
                supportingText = if (state.isEditMode) {
                    stringResource(R.string.providers_field_api_key_edit_hint)
                } else {
                    null
                },
            )

            // 能力多选
            Text(
                text = stringResource(R.string.providers_field_capabilities),
                style = MaterialTheme.typography.titleSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Column {
                ProviderCapability.entries.forEach { capability ->
                    CapabilityCheckbox(
                        capability = capability,
                        checked = capability in state.selectedCapabilities,
                        onCheckedChange = { checked ->
                            viewModel.onCapabilityToggle(capability, checked)
                        },
                    )
                }
            }
            if (state.capabilityError) {
                InlineErrorView(stringResource(R.string.providers_error_capabilities))
            }

            // 默认音色：只在渠道具备语音合成能力时可配置（问题：渠道级默认音色）
            if (ProviderCapability.TTS in state.selectedCapabilities) {
                SpeechVoicePicker(
                    selected = state.fields.speechVoice,
                    onSelect = viewModel::onSpeechVoiceChange,
                )
            }

            FormTextField(
                value = state.fields.modelsText,
                onValueChange = viewModel::onModelsTextChange,
                label = stringResource(R.string.providers_field_models),
                isError = false,
                errorText = null,
                imeAction = androidx.compose.ui.text.input.ImeAction.Default,
                minLines = 2,
                supportingText = stringResource(R.string.providers_field_models_hint),
            )

            state.submitError?.let { message ->
                InlineErrorView(message)
            }

            // 编辑模式提供连通性测试
            if (state.isEditMode) {
                OutlinedButton(
                    onClick = viewModel::testConnectivity,
                    enabled = !state.isTesting,
                    shape = RoundedCornerShape(Radii.control),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    if (state.isTesting) {
                        CircularProgressIndicator(modifier = Modifier.size(20.dp), strokeWidth = 2.dp)
                    } else {
                        Text(stringResource(R.string.providers_test))
                    }
                }
                state.testResult?.let { result ->
                    val successText = stringResource(R.string.providers_test_success, result.durationMs)
                    val failureText = stringResource(R.string.providers_test_failure)
                    Text(
                        text = if (result.success) {
                            successText
                        } else {
                            failureText + (result.errorMessage?.let { "：$it" } ?: "")
                        },
                        style = MaterialTheme.typography.bodyMedium,
                        color = if (result.success) {
                            MaterialTheme.colorScheme.primary
                        } else {
                            MaterialTheme.colorScheme.error
                        },
                    )
                }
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

/** 单行/多行文本字段（含错误提示与可选说明）；[isPassword] 时带显隐切换（问题清单 #45） */
@Composable
private fun FormTextField(
    value: String,
    onValueChange: (String) -> Unit,
    label: String,
    isError: Boolean,
    errorText: String?,
    imeAction: androidx.compose.ui.text.input.ImeAction,
    modifier: Modifier = Modifier,
    keyboardType: KeyboardType = KeyboardType.Text,
    minLines: Int = 1,
    supportingText: String? = null,
    isPassword: Boolean = false,
) {
    var passwordVisible by rememberSaveable { mutableStateOf(false) }
    OutlinedTextField(
        value = value,
        onValueChange = onValueChange,
        label = { Text(label) },
        isError = isError,
        supportingText = {
            when {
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
        visualTransformation = if (isPassword && !passwordVisible) {
            PasswordVisualTransformation()
        } else {
            VisualTransformation.None
        },
        trailingIcon = if (isPassword) {
            {
                IconButton(onClick = { passwordVisible = !passwordVisible }) {
                    Icon(
                        imageVector = if (passwordVisible) {
                            Icons.Outlined.VisibilityOff
                        } else {
                            Icons.Outlined.Visibility
                        },
                        contentDescription = stringResource(
                            if (passwordVisible) R.string.field_password_hide else R.string.field_password_show,
                        ),
                    )
                }
            }
        } else {
            null
        },
        keyboardOptions = KeyboardOptions(keyboardType = keyboardType, imeAction = imeAction),
        modifier = modifier.fillMaxWidth(),
    )
}

/** 渠道类型下拉 */
@Composable
private fun TypePicker(
    selectedName: String,
    onSelect: (String) -> Unit,
) {
    var expanded by rememberSaveable { mutableStateOf(false) }
    val selected = ProviderType.valueOf(selectedName)
    val label = stringResource(R.string.providers_field_type)

    Column {
        Box {
            OutlinedTextField(
                value = typeLabel(selected),
                onValueChange = { },
                readOnly = true,
                label = { Text(label) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                // 下拉箭头让「能点」看得见（问题清单 #18）；点击仍由透明覆盖层接管
                trailingIcon = {
                    Icon(
                        Icons.Outlined.ArrowDropDown,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                },
                modifier = Modifier.fillMaxWidth(),
            )
            Box(
                Modifier
                    .matchParentSize()
                    .clickable { expanded = true },
            )
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            ProviderType.entries.forEach { type ->
                DropdownMenuItem(
                    text = { Text(typeLabel(type)) },
                    onClick = {
                        expanded = false
                        onSelect(type.name)
                    },
                )
            }
        }
    }
}

@Composable
private fun typeLabel(type: ProviderType): String = when (type) {
    ProviderType.OPENAI_COMPATIBLE -> stringResource(R.string.provider_type_openai_compatible)
    ProviderType.ANTHROPIC -> stringResource(R.string.provider_type_anthropic)
    ProviderType.GEMINI -> stringResource(R.string.provider_type_gemini)
    ProviderType.DEEPSEEK_TOOLS -> stringResource(R.string.provider_type_deepseek_tools)
}

/** 默认音色的可读名（与设置页音色清单、渠道列表同一套文案） */
@Composable
internal fun speechVoiceLabel(voiceId: String): String = when (voiceId) {
    "stella" -> stringResource(R.string.voice_name_stella)
    "tide" -> stringResource(R.string.voice_name_tide)
    else -> voiceId
}

/** 带说明的下拉标签文案（选中项与菜单项文案一致；未设置时提示回退内置默认） */
@Composable
private fun speechVoiceValueLabel(voiceId: String?): String = when (voiceId) {
    null -> stringResource(R.string.providers_speech_voice_unset)
    "stella" -> stringResource(R.string.providers_speech_voice_stella)
    "tide" -> stringResource(R.string.providers_speech_voice_tide)
    else -> voiceId
}

/**
 * 渠道默认音色下拉：不设置（用内置默认：星遥）/ 星遥（女声）/ 潮汐（男声）。
 * 结构与 TypePicker 相同：readOnly 字段 + 透明覆盖层接管点击（问题清单 #18）。
 */
@Composable
private fun SpeechVoicePicker(
    selected: String?,
    onSelect: (String?) -> Unit,
) {
    var expanded by rememberSaveable { mutableStateOf(false) }
    val label = stringResource(R.string.providers_field_speech_voice)

    Column {
        Box {
            OutlinedTextField(
                value = speechVoiceValueLabel(selected),
                onValueChange = { },
                readOnly = true,
                label = { Text(label) },
                singleLine = true,
                shape = RoundedCornerShape(Radii.control),
                supportingText = {
                    Text(
                        text = stringResource(R.string.providers_field_speech_voice_hint),
                        style = MaterialTheme.typography.labelMedium,
                    )
                },
                trailingIcon = {
                    Icon(
                        Icons.Outlined.ArrowDropDown,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                },
                modifier = Modifier.fillMaxWidth(),
            )
            Box(
                Modifier
                    .matchParentSize()
                    .clickable { expanded = true },
            )
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            // null = 不设置：服务端在合成请求未指定音色时用渠道默认，渠道未配置回退内置星遥
            DropdownMenuItem(
                text = { Text(stringResource(R.string.providers_speech_voice_unset)) },
                onClick = {
                    expanded = false
                    onSelect(null)
                },
            )
            SpeechVoiceOption.entries.forEach { option ->
                DropdownMenuItem(
                    text = { Text(optionLabel(option)) },
                    onClick = {
                        expanded = false
                        onSelect(option.wire)
                    },
                )
            }
        }
    }
}

/** 表单可选择的音色（wire 值与后端契约一致） */
private enum class SpeechVoiceOption(val wire: String) {
    STELLA("stella"),
    TIDE("tide"),
}

@Composable
private fun optionLabel(option: SpeechVoiceOption): String = when (option) {
    SpeechVoiceOption.STELLA -> stringResource(R.string.providers_speech_voice_stella)
    SpeechVoiceOption.TIDE -> stringResource(R.string.providers_speech_voice_tide)
}

@Composable
private fun CapabilityCheckbox(
    capability: ProviderCapability,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    // 只保留整行一处响应：Checkbox 本身 onCheckedChange = null，避免外层行与
    // Checkbox 各响应一次、水波纹和语义重复（问题清单 #40）
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = 48.dp)
            .toggleable(
                value = checked,
                role = Role.Checkbox,
                onValueChange = onCheckedChange,
            ),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Checkbox(checked = checked, onCheckedChange = null)
        Text(text = capabilityLabel(capability), style = MaterialTheme.typography.bodyMedium)
    }
}
