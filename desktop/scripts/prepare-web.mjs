#!/usr/bin/env node
// 构建前端并复制到 resources/web/：桌面版与服务器部署一样，由 gateway 托管前端静态文件。
//
// 环境变量：
//   STOCKER_SKIP_WEB_BUILD=1   不重新构建，只复制已有的 frontend/dist（反复打包时省时间）
import { execFileSync } from 'node:child_process'
import fs from 'node:fs/promises'
import { existsSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const FRONTEND_DIR = path.join(DESKTOP_DIR, '..', 'frontend')
const DIST_DIR = path.join(FRONTEND_DIR, 'dist')
const OUT_DIR = path.join(DESKTOP_DIR, 'resources', 'web')

const log = (...args) => console.log('[web]', ...args)

// Windows 上 npm 是 npm.cmd：不经 shell 直接 spawn 找不到它（ENOENT），必须由 cmd.exe 来解析
const npm = (args) => execFileSync('npm', args, { cwd: FRONTEND_DIR, stdio: 'inherit', shell: process.platform === 'win32' })

if (!process.env.STOCKER_SKIP_WEB_BUILD) {
  if (!existsSync(path.join(FRONTEND_DIR, 'node_modules'))) {
    log('安装前端依赖（npm ci）')
    npm(['ci', '--no-audit', '--no-fund'])
  }
  log('构建前端（npm run build）')
  npm(['run', 'build'])
}
if (!existsSync(path.join(DIST_DIR, 'index.html'))) {
  throw new Error(`前端产物不存在：${DIST_DIR}\n请先去掉 STOCKER_SKIP_WEB_BUILD 后重试`)
}

await fs.rm(OUT_DIR, { recursive: true, force: true })
await fs.cp(DIST_DIR, OUT_DIR, { recursive: true })
log(`前端产物 → ${path.relative(DESKTOP_DIR, OUT_DIR)}`)
