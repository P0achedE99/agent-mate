// 从 OpenAPI 文档生成接口类型（src/api/schema.d.ts）。
// 文档尚不存在时给出提示并以成功退出，不阻塞其余流程。
// 注意：redocly 解析器会对非 ASCII 路径做百分号编码（项目根目录含中文会失败），
// 因此先把文档拷到临时 ASCII 路径再生成。
import { existsSync, mkdtempSync, copyFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { execSync } from 'node:child_process'

const clientRoot = path.dirname(path.dirname(fileURLToPath(import.meta.url)))
// web/client 的上一级是 web/，server/ 与 web/ 同级
const specPath = path.resolve(clientRoot, '../../server/api/openapi.yaml')
const outPath = path.join(clientRoot, 'src', 'api', 'schema.d.ts')

if (!existsSync(specPath)) {
  console.log(`未找到 OpenAPI 文档：${specPath}`)
  console.log('后端交付 server/api/openapi.yaml 后再运行本命令即可生成类型。')
  process.exit(0)
}

const tempDir = mkdtempSync(path.join(tmpdir(), 'agentmate-openapi-'))
const tempSpec = path.join(tempDir, 'openapi.yaml')

try {
  copyFileSync(specPath, tempSpec)
  console.log(`生成接口类型：${specPath} -> ${outPath}`)
  execSync(`pnpm exec openapi-typescript "${tempSpec}" -o "${outPath}"`, {
    stdio: 'inherit',
    cwd: clientRoot,
  })
  console.log('接口类型已生成。')
} catch {
  // 文档存在但尚不可生成（如后端正在编写、内容不完整）时不阻塞流程
  console.warn('警告：OpenAPI 文档暂时无法生成类型（可能仍在编写中），本次跳过。')
  console.warn('待 server/api/openapi.yaml 完整后再运行 pnpm gen:api。')
} finally {
  rmSync(tempDir, { recursive: true, force: true })
}
