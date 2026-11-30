package com.poachedegg.agentmate.ui.common

import android.content.Context
import android.content.Intent
import androidx.core.content.FileProvider
import java.io.File

/**
 * 系统分享的公共入口：把应用缓存目录里的导出文件（记忆导出 JSON、对话导出
 * Word 等）经 FileProvider 生成 content URI 后交给系统分享面板。此前只有
 * 记忆导出一处内联实现（MemoryScreen），对话导出（S15）复用同一逻辑后
 * 收编到这里。仅用于 cacheDir/exports/ 下的文件——file_paths.xml 只暴露
 * 该路径。选择器标题由调用方传字符串（各自的导出文案）。
 */
fun shareExportFile(context: Context, file: File, mimeType: String, chooserTitle: String) {
    val uri = FileProvider.getUriForFile(
        context,
        context.packageName + ".fileprovider",
        file,
    )
    val intent = Intent(Intent.ACTION_SEND).apply {
        type = mimeType
        putExtra(Intent.EXTRA_STREAM, uri)
        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    }
    context.startActivity(Intent.createChooser(intent, chooserTitle))
}
