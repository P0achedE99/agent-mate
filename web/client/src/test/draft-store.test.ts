import { beforeEach, describe, expect, it } from 'vitest'
import {
  clearAllDrafts,
  clearDraft,
  clearUserDrafts,
  isDraftWriteBlocked,
  loadDraft,
  markDraftSessionActive,
  saveDraft,
} from '@/lib/chat/draft-store'

/**
 * 会话草稿存取（B7）的纯存储逻辑：键名、大小上限、损坏数据、登出清理。
 */

const ATTACHMENT = {
  fileId: 'file-1',
  fileName: '截图.png',
  mimeType: 'image/png',
  sizeBytes: 1024,
}

beforeEach(() => {
  localStorage.clear()
})

describe('草稿存取（B7 存储）', () => {
  it('按「用户 + 会话」存取，文字与附件元数据都保留', () => {
    saveDraft('u1', 'c-1', { text: '帮我看看这段代码', attachments: [ATTACHMENT] })

    const draft = loadDraft('u1', 'c-1')
    expect(draft).toEqual({ text: '帮我看看这段代码', attachments: [ATTACHMENT] })

    // 不同用户 / 不同会话互不可见
    expect(loadDraft('u2', 'c-1')).toBeNull()
    expect(loadDraft('u1', 'c-2')).toBeNull()
  })

  it('空内容不落键，已存在的空草稿清键', () => {
    saveDraft('u1', 'c-1', { text: '  ', attachments: [] })
    expect(localStorage.getItem('am.draft.u1.c-1')).toBeNull()

    saveDraft('u1', 'c-1', { text: '有内容', attachments: [] })
    expect(localStorage.getItem('am.draft.u1.c-1')).not.toBeNull()

    saveDraft('u1', 'c-1', { text: '', attachments: [] })
    expect(localStorage.getItem('am.draft.u1.c-1')).toBeNull()
    expect(loadDraft('u1', 'c-1')).toBeNull()
  })

  it('文字超过 2 万字上限时只保留文字，丢弃附件元数据', () => {
    const longText = '长'.repeat(20_001)
    saveDraft('u1', 'c-1', { text: longText, attachments: [ATTACHMENT] })

    const draft = loadDraft('u1', 'c-1')
    expect(draft?.text).toBe(longText)
    expect(draft?.attachments).toEqual([])
  })

  it('损坏的旧数据直接清掉并返回 null', () => {
    localStorage.setItem('am.draft.u1.c-1', '{not-json')
    expect(loadDraft('u1', 'c-1')).toBeNull()
    expect(localStorage.getItem('am.draft.u1.c-1')).toBeNull()

    localStorage.setItem('am.draft.u1.c-2', JSON.stringify({ text: 123, attachments: 'no' }))
    expect(loadDraft('u1', 'c-2')).toBeNull()
    expect(localStorage.getItem('am.draft.u1.c-2')).toBeNull()
  })

  it('附件缺字段的数据按白名单过滤，不会带出脏数据', () => {
    localStorage.setItem(
      'am.draft.u1.c-1',
      JSON.stringify({
        text: '有附件',
        attachments: [ATTACHMENT, { fileName: '没有文件ID.png' }, '垃圾项'],
      }),
    )
    const draft = loadDraft('u1', 'c-1')
    expect(draft?.attachments).toEqual([ATTACHMENT])
  })

  it('clearDraft 删键；clearUserDrafts 只清该用户的草稿', () => {
    saveDraft('u1', 'c-1', { text: 'a', attachments: [] })
    saveDraft('u1', 'c-2', { text: 'b', attachments: [] })
    saveDraft('u2', 'c-1', { text: 'c', attachments: [] })

    clearUserDrafts('u1')
    expect(loadDraft('u1', 'c-1')).toBeNull()
    expect(loadDraft('u1', 'c-2')).toBeNull()
    // 其他用户的草稿不动
    expect(loadDraft('u2', 'c-1')?.text).toBe('c')

    saveDraft('u1', 'c-1', { text: 'a', attachments: [] })
    clearDraft('u1', 'c-1')
    expect(loadDraft('u1', 'c-1')).toBeNull()
  })
})

describe('附件白名单收紧（P3）', () => {
  it('mimeType / sizeBytes 类型不对的附件被过滤', () => {
    localStorage.setItem(
      'am.draft.u1.c-1',
      JSON.stringify({
        text: '脏附件',
        attachments: [
          ATTACHMENT,
          { fileId: 'f2', fileName: '类型是数字.png', mimeType: 42, sizeBytes: 1 },
          { fileId: 'f3', fileName: '大小是字符串.png', mimeType: 'image/png', sizeBytes: '1024' },
        ],
      }),
    )
    const draft = loadDraft('u1', 'c-1')
    expect(draft?.attachments).toEqual([ATTACHMENT])
  })

  it('文件名超长（>255）或为空的附件被过滤', () => {
    localStorage.setItem(
      'am.draft.u1.c-1',
      JSON.stringify({
        text: '超长文件名',
        attachments: [
          { fileId: 'f1', fileName: '超'.repeat(256), mimeType: null, sizeBytes: null },
          { fileId: 'f2', fileName: '', mimeType: null, sizeBytes: null },
          ATTACHMENT,
        ],
      }),
    )
    expect(loadDraft('u1', 'c-1')?.attachments).toEqual([ATTACHMENT])
  })

  it('附件数量最多保留 9 个（与输入栏上限一致）', () => {
    const many = Array.from({ length: 12 }, (_, i) => ({
      fileId: `f-${i}`,
      fileName: `图-${i}.png`,
      mimeType: 'image/png',
      sizeBytes: 1,
    }))
    saveDraft('u1', 'c-1', { text: '太多附件', attachments: many })
    // 保存侧不截断（输入栏已限制），读取侧白名单兜底
    const draft = loadDraft('u1', 'c-1')
    expect(draft?.attachments).toHaveLength(9)
  })
})

describe('clearAllDrafts（P2：游客态 / 401 兜底）', () => {
  it('不分用户清掉全部草稿', () => {
    saveDraft('u1', 'c-1', { text: 'a', attachments: [] })
    saveDraft('u2', 'c-2', { text: 'b', attachments: [] })
    clearAllDrafts()
    expect(loadDraft('u1', 'c-1')).toBeNull()
    expect(loadDraft('u2', 'c-2')).toBeNull()
  })
})

describe('跨标签页登出信号（P2：storage 守卫）', () => {
  /** 模拟其他标签页改动 localStorage 引发的 storage 事件（本标签页收到） */
  function storageEvent(key: string | null, newValue: string | null) {
    window.dispatchEvent(new StorageEvent('storage', { key, newValue }))
  }

  it('其他标签页登出（am.session 被删）：停止写入并清掉已有草稿', () => {
    saveDraft('u1', 'c-1', { text: '登出前的草稿', attachments: [] })
    expect(loadDraft('u1', 'c-1')?.text).toBe('登出前的草稿')

    storageEvent('am.session', null)

    expect(isDraftWriteBlocked()).toBe(true)
    expect(loadDraft('u1', 'c-1')).toBeNull()
    // 封锁期间 saveDraft 静默丢弃
    saveDraft('u1', 'c-1', { text: '封锁中还想写', attachments: [] })
    expect(loadDraft('u1', 'c-1')).toBeNull()
  })

  it('重新登录（am.session 重新写入）后解除封锁，恢复写入', () => {
    storageEvent('am.session', null)
    expect(isDraftWriteBlocked()).toBe(true)

    markDraftSessionActive()

    expect(isDraftWriteBlocked()).toBe(false)
    saveDraft('u1', 'c-1', { text: '重新登录后', attachments: [] })
    expect(loadDraft('u1', 'c-1')?.text).toBe('重新登录后')
  })

  it('其他键的 storage 事件不影响草稿写入', () => {
    storageEvent('am.ui.sidebar-collapsed', '1')
    expect(isDraftWriteBlocked()).toBe(false)
    saveDraft('u1', 'c-1', { text: '无关事件', attachments: [] })
    expect(loadDraft('u1', 'c-1')?.text).toBe('无关事件')
  })
})
