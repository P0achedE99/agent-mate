/**
 * 对话媒体下载的在途记账（模块级单份）：同一时刻只允许一个在途下载。
 *
 * 下载经鉴权接口把文件整体读进内存（Blob），契约口径对话图片单张 ≤ 10 MB、
 * 视频 ≤ 200 MB，一次持有一份可以接受；进度与取消暂不提供。状态放在模块级
 * 而不是组件里：会话页同屏可能挂多条消息的附件网格，各自记账会同时把几个
 * 大文件拉进内存。有在途下载时其它下载按钮直接置灰（disabled），不静默忽略。
 */
import { ref } from 'vue'

const downloadingId = ref<string | null>(null)

export function useMediaDownload() {
  /**
   * 记账执行：拿到名额才跑 task。已有在途时直接返回（UI 层按钮已置灰，
   * 这里只作兜底，不排队）。返回是否真正执行了 task。
   */
  async function run(fileId: string, task: () => Promise<void>): Promise<boolean> {
    if (downloadingId.value !== null) return false
    downloadingId.value = fileId
    try {
      await task()
      return true
    } finally {
      downloadingId.value = null
    }
  }
  return { downloadingId, run }
}
