// 校验打包产物里的后端资源：Go 服务与内嵌 PostgreSQL 必须是"目标平台 + 目标架构"的可执行文件。
// electron-builder 对不存在的资源目录只会静默跳过（file source doesn't exist），宏写错时很容易打出
// 一个"看起来正常"却跑不起来的包，所以每次打包后都校验一遍。
import fs from 'node:fs'
import path from 'node:path'
import { fileFormat, isExecutableFor, parseMachO } from './binary.mjs'

const SERVICES = ['gateway', 'market-data', 'strategy']
const PG_EXES = ['initdb', 'pg_ctl', 'postgres']
// PostgreSQL 可执行文件与动态库所在目录（相对于 resources/backend），按目标平台
const PG_DIRS = { darwin: ['pg/bin', 'pg/lib', 'pg/lib/postgresql'], linux: ['pg/bin', 'pg/lib', 'pg/lib/postgresql'], win32: ['pg/bin', 'pg/lib'] }

/**
 * @typedef {{ platform: 'darwin' | 'linux' | 'win32', arch: 'x64' | 'arm64' }} VerifyTarget
 */

function describe(buf) {
  switch (fileFormat(buf)) {
    case 'elf':
      return 'ELF'
    case 'pe':
      return 'PE (Windows)'
    case 'macho': {
      const info = parseMachO(buf)
      return `Mach-O ${info.kind} ${info.slices.map((s) => s.arch).join('+')}`
    }
    default:
      return '无法识别的格式'
  }
}

/**
 * @param {string} resourcesDir 打包产物里的 resources 目录（macOS 为 .app/Contents/Resources）
 * @param {VerifyTarget} target
 * @returns {{ problems: string[], warnings: string[] }} 必须修复的问题 / 不阻断打包的提示
 */
export function verifyBackendResources(resourcesDir, target) {
  const problems = []
  const warnings = []
  const suffix = target.platform === 'win32' ? '.exe' : ''

  const checkExecutable = (rel) => {
    const file = path.join(resourcesDir, 'backend', rel)
    if (!fs.existsSync(file)) {
      problems.push(`缺少 backend/${rel}`)
      return
    }
    const buf = fs.readFileSync(file)
    if (!isExecutableFor(buf, target)) {
      problems.push(`backend/${rel} 实际是 ${describe(buf)}，应为 ${target.platform}-${target.arch} 的可执行文件`)
    }
  }
  for (const svc of SERVICES) checkExecutable(`bin/${svc}${suffix}`)
  for (const exe of PG_EXES) checkExecutable(`pg/bin/${exe}${suffix}`)

  for (const dir of PG_DIRS[target.platform]) {
    const full = path.join(resourcesDir, 'backend', dir)
    if (!fs.existsSync(full)) {
      problems.push(`缺少 backend/${dir}`)
      continue
    }
    for (const name of fs.readdirSync(full)) {
      const isLibrary = target.platform === 'win32' ? /\.dll$/i.test(name) : /\.(dylib|so)$/.test(name)
      if (!isLibrary) continue
      const file = path.join(full, name)
      const buf = fs.readFileSync(file)
      if (!isExecutableFor(buf, target)) {
        problems.push(`backend/${dir}/${name} 实际是 ${describe(buf)}，应为 ${target.platform}-${target.arch}`)
        continue
      }
      // macOS 发行包的库以 @loader_path 相对定位，逐一确认被引用的库就在同一目录
      if (target.platform === 'darwin') {
        for (const dep of parseMachO(buf).slices[0].needed) {
          if (!dep.startsWith('@loader_path/')) continue
          if (!fs.existsSync(path.resolve(path.dirname(file), dep.slice('@loader_path/'.length)))) {
            problems.push(`backend/${dir}/${name} 引用的库不存在：${dep}`)
          }
        }
      }
    }
  }

  if (!fs.existsSync(path.join(resourcesDir, 'web', 'index.html'))) problems.push('缺少 web/index.html（前端产物）')

  // Windows 版 PostgreSQL 的 ICU 依赖 VC++ 运行库；没打进去时应用启动会提示安装，不算打包失败
  if (target.platform === 'win32' && !fs.existsSync(path.join(resourcesDir, 'backend', 'pg', 'bin', 'vcruntime140.dll'))) {
    warnings.push('未打入 VC++ 运行库（vcruntime140.dll 等），系统缺少该运行库时应用会提示安装')
  }
  return { problems, warnings }
}
