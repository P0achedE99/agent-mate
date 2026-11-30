/**
 * 消息图片附件的本地处理（B1 附件约定）。
 *
 * 单张上限 4 MB：超出的在本地压缩（降分辨率 + 降质量）到上限以内，
 * 压不进上限的最后一个结果也照常返回（由后端决定是否拒绝）。
 */

export const MAX_IMAGE_BYTES = 4 * 1024 * 1024

/** 是否是聊天可附加的图片（后端目前只接受图片） */
export function isSupportedImage(file: File): boolean {
  return file.type.startsWith('image/')
}

async function drawToBlob(
  bitmap: ImageBitmap,
  width: number,
  height: number,
  mime: string,
  quality: number,
): Promise<Blob | null> {
  const canvas = document.createElement('canvas')
  canvas.width = width
  canvas.height = height
  const ctx = canvas.getContext('2d')
  if (!ctx) return null
  ctx.drawImage(bitmap, 0, 0, width, height)
  return new Promise((resolve) => canvas.toBlob((blob) => resolve(blob), mime, quality))
}

export interface PreparedImage {
  file: File
  /** 是否经过了本地压缩 */
  compressed: boolean
}

/** 把图片压到 4 MB 以内（已经是小图时原样返回） */
export async function prepareImageFile(file: File): Promise<PreparedImage> {
  if (file.size <= MAX_IMAGE_BYTES) return { file, compressed: false }
  const bitmap = await createImageBitmap(file)
  try {
    // PNG 有透明通道时保住格式，其余统一压成 JPEG（压缩率高）
    const png = file.type === 'image/png'
    let width = bitmap.width
    let height = bitmap.height
    const mime = png ? 'image/png' : 'image/jpeg'
    let quality = 0.9
    let blob = await drawToBlob(bitmap, width, height, mime, quality)
    for (let step = 0; step < 8 && blob && blob.size > MAX_IMAGE_BYTES; step++) {
      width = Math.max(64, Math.round(width * 0.8))
      height = Math.max(64, Math.round(height * 0.8))
      if (!png) quality = Math.max(0.5, quality - 0.08)
      blob = await drawToBlob(bitmap, width, height, mime, quality)
    }
    if (!blob) return { file, compressed: false }
    const ext = png ? '.png' : '.jpg'
    const baseName = file.name.replace(/\.[^.]+$/, '') || 'image'
    return { file: new File([blob], `${baseName}${ext}`, { type: blob.type }), compressed: true }
  } finally {
    bitmap.close()
  }
}

/** 头像上限（契约之外的产品约束）：2 MB */
export const MAX_AVATAR_BYTES = 2 * 1024 * 1024

/** 头像输出边长：方形，覆盖常见展示尺寸即可 */
const AVATAR_EDGE = 512

export interface PreparedAvatar {
  file: File
}

/**
 * 头像处理（C1）：居中裁成正方形，缩到 512×512，再压到 2 MB 以内。
 * 统一输出 JPEG（头像不透明，压得最小）。
 */
export async function prepareSquareAvatar(file: File): Promise<PreparedAvatar> {
  const bitmap = await createImageBitmap(file)
  try {
    const side = Math.min(bitmap.width, bitmap.height)
    const cropX = (bitmap.width - side) / 2
    const cropY = (bitmap.height - side) / 2
    const canvas = document.createElement('canvas')
    canvas.width = AVATAR_EDGE
    canvas.height = AVATAR_EDGE
    const ctx = canvas.getContext('2d')
    if (!ctx) throw new Error('canvas 不可用')
    ctx.drawImage(bitmap, cropX, cropY, side, side, 0, 0, AVATAR_EDGE, AVATAR_EDGE)
    let quality = 0.9
    let blob = await new Promise<Blob | null>((resolve) =>
      canvas.toBlob((b) => resolve(b), 'image/jpeg', quality),
    )
    for (let step = 0; step < 6 && blob && blob.size > MAX_AVATAR_BYTES; step++) {
      quality = Math.max(0.5, quality - 0.08)
      blob = await new Promise<Blob | null>((resolve) =>
        canvas.toBlob((b) => resolve(b), 'image/jpeg', quality),
      )
    }
    if (!blob) throw new Error('头像处理失败')
    const baseName = file.name.replace(/\.[^.]+$/, '') || 'avatar'
    return { file: new File([blob], `${baseName}.jpg`, { type: 'image/jpeg' }) }
  } finally {
    bitmap.close()
  }
}
