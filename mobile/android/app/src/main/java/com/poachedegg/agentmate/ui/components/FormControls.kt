package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Visibility
import androidx.compose.material.icons.outlined.VisibilityOff
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii

/**
 * 密码输入框：统一显隐切换、密码键盘与「前往」提交动作。
 * 供登录、注册、修改密码等表单复用。
 */
@Composable
fun PasswordTextField(
    value: String,
    onValueChange: (String) -> Unit,
    label: String,
    placeholder: String,
    isError: Boolean,
    supportingText: @Composable (() -> Unit)?,
    imeAction: ImeAction,
    onImeAction: () -> Unit,
    modifier: Modifier = Modifier,
) {
    var visible by rememberSaveable { mutableStateOf(false) }
    OutlinedTextField(
        value = value,
        onValueChange = onValueChange,
        label = { Text(label) },
        placeholder = { Text(placeholder) },
        isError = isError,
        supportingText = supportingText,
        singleLine = true,
        // 跨切片规格：文本框统一 10dp 圆角。显式指定而不是依赖
        // MaterialTheme.shapes 槽位，防止主题槽位调整时回退到 M3 默认 4dp
        shape = RoundedCornerShape(Radii.control),
        visualTransformation = if (visible) VisualTransformation.None else PasswordVisualTransformation(),
        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = imeAction),
        keyboardActions = KeyboardActions(onGo = { onImeAction() }, onDone = { onImeAction() }),
        trailingIcon = {
            IconButton(onClick = { visible = !visible }) {
                val description = if (visible) {
                    stringResource(R.string.field_password_hide)
                } else {
                    stringResource(R.string.field_password_show)
                }
                Icon(
                    imageVector = if (visible) Icons.Outlined.VisibilityOff else Icons.Outlined.Visibility,
                    contentDescription = description,
                )
            }
        },
        modifier = modifier,
    )
}

/** 表单字段错误文案：错误枚举到字符串的统一出口 */
@Composable
fun FieldErrorText(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelMedium,
        color = MaterialTheme.colorScheme.error,
    )
}
