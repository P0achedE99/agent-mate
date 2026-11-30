package com.poachedegg.agentmate.ui.components

import androidx.compose.foundation.layout.Row
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Edit
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.DatePicker
import androidx.compose.material3.DatePickerDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TimePicker
import androidx.compose.material3.rememberDatePickerState
import androidx.compose.material3.rememberTimePickerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import com.poachedegg.agentmate.R
import java.time.Instant
import java.time.LocalDate
import java.time.LocalDateTime
import java.time.LocalTime
import java.time.ZoneId
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter

/**
 * 可清空的日期时间选择字段（待办的截止 / 提醒 / 重复结束、记账的发生时间共用）：
 * 点击唤起日期选择，确认后再接时间选择，两步合成一个本地 LocalDateTime。
 * DatePicker 的选中值是 UTC 毫秒，换算日期必须按 UTC 取墙上时间，否则东八区
 * 会把日期偏移一天。展示用固定 yyyy-MM-dd HH:mm（纯格式不涉文案，无需本地化）。
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun DateTimeField(
    label: String,
    value: LocalDateTime?,
    onValueChange: (LocalDateTime?) -> Unit,
    modifier: Modifier = Modifier,
    /** 值为空时输入框里的占位说明（如记账发生时间留空 = 按现在） */
    emptyHint: String? = null,
    /** 校验错误时输入框标红（自动化「只跑一次」等表单用） */
    isError: Boolean = false,
    /** 错误或提示的说明文字，渲染在输入框下方 */
    supportingText: (@Composable () -> Unit)? = null,
) {
    var showDatePicker by remember { mutableStateOf(false) }
    var showTimePicker by remember { mutableStateOf(false) }
    // 日期确认后先暂存，等时间选完再合成完整值回传
    var pickedDate by remember { mutableStateOf<LocalDate?>(null) }

    OutlinedTextField(
        value = value?.format(DISPLAY_FORMAT) ?: "",
        onValueChange = {},
        readOnly = true,
        label = { Text(label) },
        placeholder = { emptyHint?.let { Text(it) } },
        isError = isError,
        supportingText = supportingText,
        singleLine = true,
        trailingIcon = {
            Row {
                if (value != null) {
                    IconButton(onClick = { onValueChange(null) }) {
                        Icon(
                            Icons.Outlined.Close,
                            contentDescription = stringResource(R.string.field_datetime_clear),
                        )
                    }
                }
                IconButton(onClick = { showDatePicker = true }) {
                    Icon(
                        Icons.Outlined.Edit,
                        contentDescription = stringResource(R.string.field_datetime_pick),
                    )
                }
            }
        },
        modifier = modifier,
    )

    if (showDatePicker) {
        val initialMillis = (value ?: LocalDateTime.now()).toLocalDate()
            .atStartOfDay(ZoneOffset.UTC).toInstant().toEpochMilli()
        val dateState = rememberDatePickerState(initialSelectedDateMillis = initialMillis)
        DatePickerDialog(
            onDismissRequest = { showDatePicker = false },
            confirmButton = {
                TextButton(onClick = {
                    // DatePicker 的毫秒值是 UTC 当日零点，按 UTC 换算日期
                    val millis = dateState.selectedDateMillis
                    if (millis != null) {
                        pickedDate = Instant.ofEpochMilli(millis).atZone(ZoneOffset.UTC).toLocalDate()
                        showDatePicker = false
                        showTimePicker = true
                    }
                }) {
                    Text(stringResource(R.string.common_save))
                }
            },
            dismissButton = {
                TextButton(onClick = { showDatePicker = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        ) {
            DatePicker(state = dateState)
        }
    }

    if (showTimePicker) {
        val initial = value?.toLocalTime() ?: LocalTime.now()
        val timeState = rememberTimePickerState(
            initialHour = initial.hour,
            initialMinute = initial.minute,
            is24Hour = true,
        )
        AlertDialog(
            onDismissRequest = { showTimePicker = false },
            title = { Text(stringResource(R.string.field_datetime_pick_time)) },
            text = { TimePicker(state = timeState) },
            confirmButton = {
                TextButton(onClick = {
                    val date = pickedDate
                    if (date != null) {
                        onValueChange(LocalDateTime.of(date, LocalTime.of(timeState.hour, timeState.minute)))
                    }
                    showTimePicker = false
                }) {
                    Text(stringResource(R.string.common_save))
                }
            },
            dismissButton = {
                TextButton(onClick = { showTimePicker = false }) {
                    Text(stringResource(R.string.common_cancel))
                }
            },
        )
    }
}

/** 带时区的 ISO-8601 → 展示文本（yyyy-MM-dd HH:mm 本地时区）；解析失败返回 null */
fun formatApiDateTime(iso: String?, zone: ZoneId): String? {
    if (iso == null) return null
    val local = parseApiDateTime(iso, zone) ?: return null
    return DISPLAY_FORMAT.format(local)
}

private val DISPLAY_FORMAT: DateTimeFormatter = DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm")
