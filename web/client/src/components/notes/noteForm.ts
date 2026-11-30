/**
 * 笔记新建/编辑表单的状态与提交转换。
 * patch 按「只提交变化的字段」diff：tags 是整组替换语义，按数组相等判断
 * 是否变化；来源（source）不可修改，不在表单里。
 */
import type { NoteCreateInput, NoteItem, NotePatchInput } from '@/api/notes'

export interface NoteFormState {
  title: string
  content: string
  tags: string[]
}

export function emptyNoteForm(): NoteFormState {
  return { title: '', content: '', tags: [] }
}

export function noteToForm(note: NoteItem): NoteFormState {
  return { title: note.title, content: note.content, tags: [...note.tags] }
}

export function noteFormToCreateInput(form: NoteFormState): NoteCreateInput {
  return {
    title: form.title.trim(),
    content: form.content,
    tags: form.tags,
  }
}

/** 最小 patch：只包含与原值不同的字段；没有任何改动时为空对象 */
export function noteFormToPatch(form: NoteFormState, original: NoteItem): NotePatchInput {
  const patch: NotePatchInput = {}
  const title = form.title.trim()
  if (title !== original.title) patch.title = title
  if (form.content !== original.content) patch.content = form.content
  if (JSON.stringify(form.tags) !== JSON.stringify(original.tags)) patch.tags = form.tags
  return patch
}
