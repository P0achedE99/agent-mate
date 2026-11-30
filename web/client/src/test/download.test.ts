import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

/* 全站下载入口：Blob → 临时链接 → 触发保存 → 延迟释放 objectURL；
 * Content-Disposition 文件名解析（导出 Word 与文件内容下载共用）也在这里 */
import { DOWNLOAD_REVOKE_DELAY_MS, downloadBlob, parseDownloadFilename } from '@/lib/download'

describe('downloadBlob（统一下载入口）', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  function stubUrls() {
    const revokeSpy = vi.fn()
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: vi.fn(() => 'blob:mock'),
    })
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      value: revokeSpy,
    })
    return revokeSpy
  }

  it('按给定文件名触发下载，objectURL 延迟释放（立即释放会被部分浏览器取消下载）', () => {
    const revoke = stubUrls()
    const clicks: string[] = []
    const click = HTMLAnchorElement.prototype.click
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      clicks.push(this.download)
    }
    try {
      downloadBlob(new Blob(['data']), '周报.docx')
      expect(clicks).toEqual(['周报.docx'])
      // 立即不释放，到延迟点才释放
      expect(revoke).not.toHaveBeenCalled()
      vi.advanceTimersByTime(DOWNLOAD_REVOKE_DELAY_MS)
      expect(revoke).toHaveBeenCalledWith('blob:mock')
    } finally {
      HTMLAnchorElement.prototype.click = click
    }
  })

  it('释放实现缺失或抛错时静默跳过，不影响已触发的下载', () => {
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: vi.fn(() => 'blob:mock'),
    })
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      value: undefined,
    })
    expect(() => {
      downloadBlob(new Blob(['data']), 'a.json')
      vi.advanceTimersByTime(DOWNLOAD_REVOKE_DELAY_MS)
    }).not.toThrow()

    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      value: () => {
        throw new Error('not implemented')
      },
    })
    expect(() => {
      downloadBlob(new Blob(['data']), 'b.json')
      vi.advanceTimersByTime(DOWNLOAD_REVOKE_DELAY_MS)
    }).not.toThrow()
  })
})

describe('parseDownloadFilename（Content-Disposition 文件名解析）', () => {
  it('优先 filename*（RFC 5987）并解码中文', () => {
    expect(
      parseDownloadFilename(
        "attachment; filename=export.docx; filename*=UTF-8''%E5%91%A8%E6%8A%A5.docx",
        'fallback.docx',
      ),
    ).toBe('周报.docx')
  })

  it('没有 filename* 时回退 filename（带引号与不带引号都认）', () => {
    expect(parseDownloadFilename('attachment; filename="a b.docx"', 'f.docx')).toBe('a b.docx')
    expect(parseDownloadFilename('attachment; filename=plain.docx', 'f.docx')).toBe('plain.docx')
  })

  it('两者都没有时用兜底名', () => {
    expect(parseDownloadFilename('attachment', '对话.docx')).toBe('对话.docx')
    expect(parseDownloadFilename('', '对话.docx')).toBe('对话.docx')
  })

  it('filename* 百分号编码异常时回退 filename', () => {
    expect(
      parseDownloadFilename("attachment; filename=ok.docx; filename*=UTF-8''%.docx", 'f.docx'),
    ).toBe('ok.docx')
  })
})
