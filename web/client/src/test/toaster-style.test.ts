import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

/**
 * 提示条样式守卫（界面验收 D1）：vue-sonner v2 不再自动注入样式，App 入口
 * 必须显式引入 `vue-sonner/style.css`，否则 Toaster 渲染在视口之外——登录成功、
 * 分享已撤销、「登录已过期」等提示全站不可见。升级依赖时若导出路径变化，
 * 第二条用例会在包文件缺失处失败，提示同步改 App.vue 的引入。
 */

/** vitest 的工作目录是包根（web/client）；从仓库根直跑时落到 web/client 下 */
function clientRoot(): string {
  const direct = join(process.cwd(), 'src', 'App.vue')
  if (existsSync(direct)) return process.cwd()
  return join(process.cwd(), 'web', 'client')
}

describe('vue-sonner 样式引入守卫（D1）', () => {
  it('App.vue 显式引入了 vue-sonner/style.css', () => {
    const source = readFileSync(join(clientRoot(), 'src', 'App.vue'), 'utf8')
    expect(source).toMatch(/import\s+'vue-sonner\/style\.css'/)
  })

  it('样式文件在安装的 vue-sonner 包里真实存在（导出路径未变）', () => {
    // 与包 manifest 的 exports['./style.css'] 对齐：lib/index.css
    const css = join(clientRoot(), 'node_modules', 'vue-sonner', 'lib', 'index.css')
    expect(existsSync(css)).toBe(true)
  })
})
