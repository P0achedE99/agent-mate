import { clsx, type ClassValue } from 'clsx'

/** 合并类名（shadcn 惯例入口） */
export function cn(...inputs: ClassValue[]) {
  return clsx(inputs)
}

/** 防抖：间隔内的重复调用只保留最后一次（搜索框用） */
export function debounce<Args extends unknown[]>(
  fn: (...args: Args) => void,
  waitMs: number,
): ((...args: Args) => void) & { cancel(): void } {
  let timer: ReturnType<typeof setTimeout> | null = null
  const wrapped = (...args: Args) => {
    if (timer) clearTimeout(timer)
    timer = setTimeout(() => {
      timer = null
      fn(...args)
    }, waitMs)
  }
  return Object.assign(wrapped, {
    cancel() {
      if (timer) clearTimeout(timer)
      timer = null
    },
  })
}
