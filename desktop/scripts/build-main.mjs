#!/usr/bin/env node
// 编译 Electron 主进程与预加载脚本（TypeScript → CommonJS），并把启动页复制到产物目录。
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const outDir = path.join(DESKTOP_DIR, 'dist')

// 直接用当前 Node 跑 tsc 的入口，避开 Windows 下 .bin/tsc.cmd 的调用差异
execFileSync(process.execPath, [path.join(DESKTOP_DIR, 'node_modules', 'typescript', 'bin', 'tsc'), '-p', 'tsconfig.json'], {
  cwd: DESKTOP_DIR,
  stdio: 'inherit',
})
fs.copyFileSync(path.join(DESKTOP_DIR, 'src', 'main', 'splash.html'), path.join(outDir, 'main', 'splash.html'))
console.log('[build] dist/ 已更新')
