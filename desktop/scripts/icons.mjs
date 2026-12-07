#!/usr/bin/env node
// 由 build/icon.svg 生成各平台图标：icon.png（Linux，electron-builder 据此生成整套尺寸）、
// icons/（Linux 图标集）、icon.ico（Windows）、icon.icns（macOS）。栅格化借助 Electron 渲染进程。
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const BUILD_DIR = path.join(DESKTOP_DIR, 'build')
const SIZES = [16, 24, 32, 48, 64, 128, 256, 512, 1024]

// 渲染结果经文件回传：几 MB 的 base64 走 stdout 管道在 Electron 下会被截断
const workDir = fs.mkdtempSync(path.join(os.tmpdir(), 'stocker-icons-'))
const input = path.join(workDir, 'in.json')
const output = path.join(workDir, 'out.json')
fs.writeFileSync(input, JSON.stringify({ svg: fs.readFileSync(path.join(BUILD_DIR, 'icon.svg'), 'utf8'), sizes: SIZES }))
const electron = path.join(DESKTOP_DIR, 'node_modules', 'electron', 'cli.js')
// 在 Electron 里跑过这个脚本时环境带有 ELECTRON_RUN_AS_NODE，必须去掉，否则子进程不会以 Electron 方式启动
const env = { ...process.env }
delete env.ELECTRON_RUN_AS_NODE
// Linux 上 Electron 要有可用的沙箱与显示服务：CI / 容器里通常两者都没有——没有 setuid 沙箱时 Chromium 一启动就中止，
// 没有显示服务时连不上 Wayland / X。这一步只渲染仓库自己的 SVG，关掉沙箱没有安全代价；没有显示服务时走无显示模式。
// 开关必须排在脚本路径前面，icons-render.cjs 取参数时考虑到了这一点。
const switches = []
if (process.platform === 'linux') {
  switches.push('--no-sandbox')
  if (!process.env.DISPLAY && !process.env.WAYLAND_DISPLAY) switches.push('--ozone-platform=headless')
}
try {
  execFileSync(process.execPath, [electron, ...switches, path.join(DESKTOP_DIR, 'scripts', 'icons-render.cjs'), input, output], { stdio: 'inherit', env })
  var images = JSON.parse(fs.readFileSync(output, 'utf8'))
} finally {
  fs.rmSync(workDir, { recursive: true, force: true })
}

const png = (size) => Buffer.from(images[size].split(',')[1], 'base64')

fs.writeFileSync(path.join(BUILD_DIR, 'icon.png'), png(1024))
fs.rmSync(path.join(BUILD_DIR, 'icons'), { recursive: true, force: true })
fs.mkdirSync(path.join(BUILD_DIR, 'icons'))
for (const size of SIZES.filter((s) => s <= 512)) fs.writeFileSync(path.join(BUILD_DIR, 'icons', `${size}x${size}.png`), png(size))

// ICO：目录 + 各尺寸 PNG（Vista 起支持 PNG 压缩条目）
function buildIco() {
  const sizes = [16, 24, 32, 48, 64, 128, 256]
  const blobs = sizes.map(png)
  const header = Buffer.alloc(6 + 16 * sizes.length)
  header.writeUInt16LE(1, 2)
  header.writeUInt16LE(sizes.length, 4)
  let offset = header.length
  sizes.forEach((size, i) => {
    const entry = 6 + i * 16
    header.writeUInt8(size === 256 ? 0 : size, entry)
    header.writeUInt8(size === 256 ? 0 : size, entry + 1)
    header.writeUInt16LE(1, entry + 4)
    header.writeUInt16LE(32, entry + 6)
    header.writeUInt32LE(blobs[i].length, entry + 8)
    header.writeUInt32LE(offset, entry + 12)
    offset += blobs[i].length
  })
  return Buffer.concat([header, ...blobs])
}
fs.writeFileSync(path.join(BUILD_DIR, 'icon.ico'), buildIco())

// ICNS：'icns' 头 + 若干条目（类型 4 字节、含头总长 4 字节大端、PNG 数据）
function buildIcns() {
  // [类型, 像素尺寸]；ic11~ic14 是 Retina（@2x）条目
  const entries = [
    ['icp4', 16], ['icp5', 32], ['icp6', 64], ['ic07', 128], ['ic08', 256], ['ic09', 512], ['ic10', 1024],
    ['ic11', 32], ['ic12', 64], ['ic13', 256], ['ic14', 512],
  ]
  const parts = entries.map(([type, size]) => {
    const data = png(size)
    const head = Buffer.alloc(8)
    head.write(type, 0, 'latin1')
    head.writeUInt32BE(data.length + 8, 4)
    return Buffer.concat([head, data])
  })
  const head = Buffer.alloc(8)
  head.write('icns', 0, 'latin1')
  head.writeUInt32BE(8 + parts.reduce((sum, part) => sum + part.length, 0), 4)
  return Buffer.concat([head, ...parts])
}
fs.writeFileSync(path.join(BUILD_DIR, 'icon.icns'), buildIcns())
console.log('[icons] 已生成 icon.png / icons/ / icon.ico / icon.icns')
