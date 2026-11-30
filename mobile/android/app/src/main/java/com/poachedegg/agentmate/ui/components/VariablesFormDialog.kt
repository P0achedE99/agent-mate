package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import com.poachedegg.agentmate.R
import com.poachedegg.agentmate.ui.theme.Radii
import com.poachedegg.agentmate.ui.theme.Spacing

/**
 * 提示词变量填写对话框（C2）：新建会话时给带变量的智能体填初值、
 * 对话页查看/修改变量共用。允许留空提交——留空的变量之后按空字符串替换，
 * 界面用固定提示写明这一语义。
 */
@Composable
fun VariablesFormDialog(
    title: String,
    variables: List<String>,
    initialValues: Map<String, String>,
    confirmLabel: String,
    onConfirm: (Map<String, String>) -> Unit,
    onDismiss: () -> Unit,
) {
    // 键集固定为声明的变量名；值可编辑（remember 不带 key：对话框生命周期内保持输入）
    val values = remember(variables) {
        mutableStateMapOf<String, String>().apply {
            variables.forEach { name -> put(name, initialValues[name].orEmpty()) }
        }
    }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            Column(
                modifier = Modifier.verticalScroll(rememberScrollState()),
            ) {
                if (variables.isEmpty()) {
                    Text(
                        text = stringResource(R.string.agent_variables_none_hint),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                variables.forEach { name ->
                    OutlinedTextField(
                        value = values[name].orEmpty(),
                        onValueChange = { values[name] = it.take(500) },
                        label = { Text(name) },
                        singleLine = true,
                        // 跨切片规格：文本框统一 10dp 圆角，显式指定防主题槽位调整回退默认 4dp
                        shape = RoundedCornerShape(Radii.control),
                        modifier = Modifier
                            .fillMaxWidth()
                            .padding(vertical = Spacing.xxs),
                    )
                }
                Text(
                    text = stringResource(R.string.agent_variables_empty_hint),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(top = Spacing.xs),
                )
            }
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(values.toMap()) }) {
                Text(confirmLabel)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.common_cancel))
            }
        },
    )
}
