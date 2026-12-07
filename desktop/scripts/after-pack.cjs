// electron-builder 的 afterPack 钩子。
//
// 1. 校验后端资源：electron-builder 对不存在的资源目录只会静默跳过，这里逐个确认 Go 服务与内嵌
//    PostgreSQL 确实是目标平台、目标架构的可执行文件，避免打出"看起来正常"却跑不起来的包。
// 2. macOS：打包时主程序与各 Helper 的 Info.plist 会被改写，原有签名随之失效；Apple Silicon 要求每个
//    可执行文件都带有效签名，否则直接拒绝运行。这里先做 ad-hoc 签名（不需要开发者证书）让 .app 自洽；
//    若随后 electron-builder 找到了开发者身份，会用正式签名覆盖它（本钩子在它的签名步骤之前执行）。
//
// 在 Linux / Windows 上给 macOS 打包时无法签名（没有 codesign），产物需要用户在 Mac 上放行，
// 说明见 docs/desktop.md。
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const path = require('node:path')
const { pathToFileURL } = require('node:url')

/** electron-builder 的 Arch 枚举值 → 本项目资源目录用的架构名 */
const ARCH_NAMES = { 1: 'x64', 3: 'arm64' }

/** @param {import('electron-builder').AfterPackContext} context */
module.exports = async function afterPack(context) {
  const platform = context.electronPlatformName
  const arch = ARCH_NAMES[context.arch]
  if (arch) {
    const { verifyBackendResources } = await import(pathToFileURL(path.join(__dirname, 'lib', 'verify.mjs')).href)
    const resources = platform === 'darwin'
      ? path.join(context.appOutDir, `${context.packager.appInfo.productFilename}.app`, 'Contents', 'Resources')
      : path.join(context.appOutDir, 'resources')
    const { problems, warnings } = verifyBackendResources(resources, { platform, arch })
    for (const warning of warnings) console.warn(`  • warning: ${warning}`)
    if (problems.length) {
      throw new Error(
        `打包产物里的后端资源不正确（${platform}-${arch}）：\n` +
          problems.map((p) => `  - ${p}`).join('\n') +
          '\n请确认 resources/<platform>-<arch> 已由 scripts/prepare-backend.mjs 生成，且 electron-builder.yml 里的 extraResources 路径正确。',
      )
    }
  }

  if (platform !== 'darwin' || process.platform !== 'darwin') return
  const appBundle = path.join(context.appOutDir, `${context.packager.appInfo.productFilename}.app`)
  console.log(`  • ad-hoc signing ${path.basename(appBundle)} (no Developer ID required)`)
  execFileSync('codesign', ['--force', '--deep', '--sign', '-', appBundle], { stdio: 'inherit' })
  execFileSync('codesign', ['--verify', '--deep', '--strict', appBundle], { stdio: 'inherit' })
}
