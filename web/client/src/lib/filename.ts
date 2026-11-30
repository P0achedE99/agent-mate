/**
 * 下载文件名清洗：Content-Disposition 解析出的名字与用户数据拼接的兜底名都不可信，
 * 路径分隔符会被浏览器当目录、Windows 保留字符与控制字符会产生非法文件名。
 */
const FILENAME_UNSAFE = /[/\\:*?"<>|\u0000-\u001f\u007f]/g

const FILENAME_FALLBACK = 'agent.json'

/** 去掉路径分隔符、Windows 保留字符与控制字符；清完为空时用 fallback 兜底 */
export function sanitizeDownloadName(
  raw: string | null | undefined,
  fallback: string = FILENAME_FALLBACK,
): string {
  const cleaned = (raw ?? '').replace(FILENAME_UNSAFE, '').trim()
  return cleaned || fallback
}
