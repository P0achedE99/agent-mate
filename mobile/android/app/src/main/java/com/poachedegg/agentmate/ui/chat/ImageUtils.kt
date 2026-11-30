package com.poachedegg.agentmate.ui.chat

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import java.io.ByteArrayOutputStream

/**
 * 图片压缩：选图后先在本地压到目标大小以内再上传。
 * 策略：先按最长边采样缩放（头像另做居中裁方），再从 90 起逐档降质量转 JPEG 直到达标。
 */
object ImageUtils {

    private const val MAX_BYTES = 4L * 1024 * 1024
    private const val MAX_DIMENSION = 2048

    /** 压缩失败（如无法解码）返回 null */
    fun compress(context: Context, uri: Uri): ByteArray? =
        compress(context, uri, maxBytes = MAX_BYTES, maxDimension = MAX_DIMENSION, square = false)

    /**
     * 头像压缩：居中裁成正方形、缩到 [maxDimension] 边长以内、压到 [maxBytes]（2MB）以内。
     */
    fun compressAvatar(context: Context, uri: Uri): ByteArray? =
        compress(context, uri, maxBytes = 2L * 1024 * 1024, maxDimension = 512, square = true)

    private fun compress(
        context: Context,
        uri: Uri,
        maxBytes: Long,
        maxDimension: Int,
        square: Boolean,
    ): ByteArray? = runCatching {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        context.contentResolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null

        val sampleSize = sampleSizeFor(bounds.outWidth, bounds.outHeight, maxDimension)
        val options = BitmapFactory.Options().apply { inSampleSize = sampleSize }
        val bitmap = context.contentResolver.openInputStream(uri)?.use {
            BitmapFactory.decodeStream(it, null, options)
        } ?: return null

        val cropped = if (square) centerCropSquare(bitmap) else bitmap
        val scaled = scaleDown(cropped, maxDimension)
        var quality = 90
        var bytes = toJpeg(scaled, quality)
        while (bytes.size > maxBytes && quality > 40) {
            quality -= 15
            bytes = toJpeg(scaled, quality)
        }
        if (cropped !== bitmap) cropped.recycle()
        if (scaled !== cropped && scaled !== bitmap) scaled.recycle()
        bytes
    }.getOrNull()

    /** 居中裁成正方形 */
    private fun centerCropSquare(bitmap: Bitmap): Bitmap {
        val side = minOf(bitmap.width, bitmap.height)
        if (bitmap.width == side && bitmap.height == side) return bitmap
        val left = (bitmap.width - side) / 2
        val top = (bitmap.height - side) / 2
        return Bitmap.createBitmap(bitmap, left, top, side, side)
    }

    private fun sampleSizeFor(width: Int, height: Int, maxDimension: Int): Int {
        var sample = 1
        var longest = maxOf(width, height)
        while (longest / 2 >= maxDimension) {
            sample *= 2
            longest /= 2
        }
        return sample
    }

    private fun scaleDown(bitmap: Bitmap, maxDimension: Int): Bitmap {
        val longest = maxOf(bitmap.width, bitmap.height)
        if (longest <= maxDimension) return bitmap
        val ratio = maxDimension.toFloat() / longest
        return Bitmap.createScaledBitmap(
            bitmap,
            (bitmap.width * ratio).toInt().coerceAtLeast(1),
            (bitmap.height * ratio).toInt().coerceAtLeast(1),
            true,
        )
    }

    private fun toJpeg(bitmap: Bitmap, quality: Int): ByteArray {
        val output = ByteArrayOutputStream()
        bitmap.compress(Bitmap.CompressFormat.JPEG, quality, output)
        return output.toByteArray()
    }
}
