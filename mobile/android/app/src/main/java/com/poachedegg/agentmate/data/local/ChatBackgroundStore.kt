package com.poachedegg.agentmate.data.local

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import com.poachedegg.agentmate.ui.theme.ChatBackgroundMath
import dagger.hilt.android.qualifiers.ApplicationContext
import java.io.File
import javax.inject.Inject
import javax.inject.Singleton
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * 聊天背景图的本地文件存储：系统相册选图 → 拷进应用私有目录
 * （filesDir/chat_background/background.jpg），长边不超过约 1600px（先按
 * 2 的幂采样再缩放，控制内存与文件体积）。不申请任何存储权限——读 URI 走
 * 系统相册选择器（Photo Picker）授予的临时读权限，与对话发图同一通道。
 */
@Singleton
class ChatBackgroundStore @Inject constructor(
    @ApplicationContext private val context: Context,
) {
    private val dir: File get() = File(context.filesDir, DIR_NAME)
    private val file: File get() = File(dir, FILE_NAME)

    /** 图片本体是否在位（偏好标记为已导入但文件丢失时视为未设置） */
    fun exists(): Boolean = file.isFile

    /** 当前背景图路径；不存在返回 null（对话页据此不画背景） */
    fun pathOrNull(): String? = if (exists()) file.absolutePath else null

    /** 导入选图结果（URI 字符串，系统相册选择器授予的临时读权限）；失败返回 false */
    suspend fun import(uriString: String): Boolean = withContext(Dispatchers.IO) {
        val uri = Uri.parse(uriString) ?: return@withContext false
        runCatching {
            val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            context.contentResolver.openInputStream(uri)?.use {
                BitmapFactory.decodeStream(it, null, bounds)
            }
            val size = ChatBackgroundMath.targetSize(bounds.outWidth, bounds.outHeight)
                ?: return@runCatching false

            val options = BitmapFactory.Options().apply {
                var sample = 1
                var longest = maxOf(bounds.outWidth, bounds.outHeight)
                while (longest / 2 >= ChatBackgroundMath.IMPORT_MAX_LONG_EDGE) {
                    sample *= 2
                    longest /= 2
                }
                inSampleSize = sample
            }
            val source = context.contentResolver.openInputStream(uri)?.use {
                BitmapFactory.decodeStream(it, null, options)
            } ?: return@runCatching false

            val scaled = if (maxOf(source.width, source.height) > maxOf(size[0], size[1])) {
                Bitmap.createScaledBitmap(source, size[0], size[1], true)
            } else {
                source
            }

            dir.mkdirs()
            val tmp = File(dir, "$FILE_NAME.tmp")
            tmp.outputStream().use { out ->
                scaled.compress(Bitmap.CompressFormat.JPEG, JPEG_QUALITY, out)
            }
            if (scaled !== source) scaled.recycle()
            source.recycle()
            // 先写临时文件再原子替换：写一半失败不会留下坏图占位
            tmp.renameTo(file).also { ok -> if (!ok) tmp.delete() }
        }.getOrDefault(false)
    }

    /** 删除背景图本体；文件不存在也算成功 */
    suspend fun delete(): Boolean = withContext(Dispatchers.IO) {
        runCatching {
            val tmp = File(dir, "$FILE_NAME.tmp")
            if (tmp.exists()) tmp.delete()
            if (!file.exists()) true else file.delete()
        }.getOrDefault(false)
    }

    private companion object {
        const val DIR_NAME = "chat_background"
        const val FILE_NAME = "background.jpg"
        const val JPEG_QUALITY = 90
    }
}
