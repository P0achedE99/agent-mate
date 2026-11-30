/**
 * 登录 / 强制改密后回跳地址的站内校验（P3）。
 *
 * redirect 参数可能被外部构造（邮件、其他站点跳转），放行任意字符串会把用户
 * 送去 //evil.com 这类协议相对地址。规则：
 * - 只接受以单个 / 开头的站内绝对路径：第二个字符是 / 或 \ 的都拒绝
 *   （//evil.com 是协议相对地址；\evil.example 会被浏览器当同源路径解析，
 *   结果落 404）；
 * - 含控制字符或空格的一律拒绝：浏览器解析地址前会先删掉制表符、换行与
 *   回车，/\t/evil.example 因此等价于 //evil.example；
 * - 路径部分是 /first-password 或 /login 的不是落点（会形成循环），
 *   带 query / hash 也一样，视为回首页。
 */
const CONTROL_CHARS = /[\u0000-\u0020\u007f]/

export function safeInternalRedirect(raw: string): string {
  if (CONTROL_CHARS.test(raw)) return '/'
  if (!raw.startsWith('/') || raw[1] === '/' || raw[1] === '\\') return '/'
  // 只比较路径部分：/login?x 与 /login 一样是循环落点
  const path = raw.split(/[?#]/, 1)[0]!
  if (path === '/first-password' || path === '/login') return '/'
  return raw
}
