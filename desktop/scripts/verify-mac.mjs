#!/usr/bin/env node
// 校验 macOS 产物（.app 的 zip）：在非 Mac 主机上打包时无法实际运行，这里做静态检查——
// 整个 .app 里的 Mach-O 文件都是目标架构的单一切片、可执行位齐全、没有坏掉的符号链接，
// 后端与前端资源齐全且属于目标平台（详见 lib/verify.mjs）。
//
//   node scripts/verify-mac.mjs release/Stocker-1.0.0-arm64-mac.zip
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileFormat, parseMachO } from './lib/binary.mjs'
import { verifyBackendResources } from './lib/verify.mjs'

const zip = process.argv[2]
if (!zip || !fs.existsSync(zip)) {
  console.error('用法：node scripts/verify-mac.mjs <…-mac.zip>')
  process.exit(2)
}
const arch = /arm64/.test(path.basename(zip)) ? 'arm64' : /x64/.test(path.basename(zip)) ? 'x64' : null
if (!arch) {
  console.error(`无法从文件名判断架构（需要包含 arm64 或 x64）：${zip}`)
  process.exit(2)
}

// Mach-O 头里的架构名（x86_64）与本项目资源目录的架构名（x64）不同
const machoArch = arch === 'arm64' ? 'arm64' : 'x86_64'

const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'stocker-verify-mac-'))
try {
  // unzip 会还原符号链接与可执行位（与 macOS 自带解压的行为一致）
  execFileSync('unzip', ['-q', '-o', path.resolve(zip), '-d', dir], { stdio: 'inherit' })
  const app = fs.readdirSync(dir).map((name) => path.join(dir, name)).find((p) => p.endsWith('.app'))
  if (!app) throw new Error('压缩包里没有 .app')

  const problems = []
  const walk = (d) =>
    fs.readdirSync(d, { withFileTypes: true }).flatMap((entry) => {
      const p = path.join(d, entry.name)
      if (entry.isSymbolicLink()) {
        if (!fs.existsSync(p)) problems.push(`坏掉的符号链接：${path.relative(dir, p)} -> ${fs.readlinkSync(p)}`)
        return []
      }
      return entry.isDirectory() ? walk(p) : [p]
    })

  let machoCount = 0
  for (const file of walk(app)) {
    const buf = fs.readFileSync(file)
    if (fileFormat(buf) !== 'macho') continue
    const rel = path.relative(app, file)
    const info = parseMachO(buf)
    machoCount++
    if (info.kind !== 'thin' || info.slices[0].arch !== machoArch) {
      problems.push(`架构不符（需要 ${arch} 单一切片）：${rel} 是 ${info.kind} ${info.slices.map((s) => s.arch).join('+')}`)
    }
    if ((fs.lstatSync(file).mode & 0o111) === 0) problems.push(`缺少可执行位：${rel}`)
    for (const dep of info.slices[0].needed) {
      if (!dep.startsWith('@loader_path/') && !dep.startsWith('@executable_path/')) continue
      if (!fs.existsSync(path.resolve(path.dirname(file), dep.replace(/^@[a-z_]+\//, '')))) problems.push(`${rel} 引用的库不存在：${dep}`)
    }
  }

  const contents = path.join(app, 'Contents')
  problems.push(...verifyBackendResources(path.join(contents, 'Resources'), { platform: 'darwin', arch }).problems)
  for (const rel of ['MacOS/Stocker', 'Resources/app.asar']) {
    if (!fs.existsSync(path.join(contents, rel))) problems.push(`缺少 ${rel}`)
  }

  const plist = fs.readFileSync(path.join(contents, 'Info.plist'), 'utf8')
  const plistString = (key) => new RegExp(`<key>${key}</key>\\s*<string>([^<]*)</string>`).exec(plist)?.[1] ?? null
  for (const [key, value] of [
    ['CFBundleExecutable', 'Stocker'],
    ['CFBundleIdentifier', 'com.stocker.desktop'],
  ]) {
    if (plistString(key) !== value) problems.push(`Info.plist 的 ${key} 应为 ${value}，实际为 ${plistString(key)}`)
  }
  const icon = plistString('CFBundleIconFile')
  if (!icon || !fs.existsSync(path.join(contents, 'Resources', icon.endsWith('.icns') ? icon : `${icon}.icns`))) {
    problems.push(`Info.plist 的 CFBundleIconFile（${icon}）在 Resources 里不存在`)
  }

  // 只设置退出码：在这里直接 process.exit 会跳过 finally，解包的临时目录就留下了
  if (problems.length) {
    console.error(`✗ ${path.basename(zip)}：${problems.length} 个问题`)
    for (const p of problems) console.error(`  - ${p}`)
    process.exitCode = 1
  } else {
    console.log(`✓ ${path.basename(zip)}：${machoCount} 个 Mach-O 均为 ${arch}，动态库引用与资源齐全`)
  }
} finally {
  fs.rmSync(dir, { recursive: true, force: true })
}
