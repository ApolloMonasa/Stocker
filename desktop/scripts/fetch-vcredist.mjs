#!/usr/bin/env node
// 取出 Windows 版 PostgreSQL 依赖的 VC++ 2015-2022 运行库（vcruntime140 / vcruntime140_1 / msvcp140），
// 放到 .cache/vcredist/，由 prepare-backend.mjs 打进安装包。Windows 系统不自带这三个 DLL，
// 缺少时 postgres.exe 会以 0xC0000135 退出。
//
// 做法：下载微软官方 VC_redist.x64.exe（WiX Burn 包），不运行它，直接按 CAB 签名切出负载柜，
// 再用 7-Zip 解出 amd64 核心柜里的三个 DLL。微软许可允许随应用分发这些文件。
//
// 环境变量：
//   VC_REDIST_PATH   已下载好的 VC_redist.x64.exe 路径（离线场景，跳过下载）
import fs from 'node:fs/promises'
import { existsSync, globSync } from 'node:fs'
import path from 'node:path'
import os from 'node:os'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const CACHE_DIR = path.join(DESKTOP_DIR, '.cache', 'vcredist')
const WANTED = ['vcruntime140.dll', 'vcruntime140_1.dll', 'msvcp140.dll']
// 固定为已校验的版本（aka.ms/vs/17/release/vc_redist.x64.exe 当时指向的地址；哈希即地址里的大写串）
const VC_REDIST_URL = 'https://download.visualstudio.microsoft.com/download/pr/e9604e21-4b79-4096-a4b3-1b63d4b55b4d/CC0FF0EB1DC3F5188AE6300FAEF32BF5BEEBA4BDD6E8E445A9184072096B713B/VC_redist.x64.exe'
const VC_REDIST_SHA256 = 'cc0ff0eb1dc3f5188ae6300faef32bf5beeba4bdd6e8e445a9184072096b713b'

const log = (...args) => console.log('[vcredist]', ...args)

// 7-Zip 可执行文件：优先用 PATH 里的，其次 electron-builder 缓存的工具包（打包时本就会下载）
function sevenZip() {
  for (const name of ['7zz', '7z', '7za']) {
    for (const dir of (process.env.PATH ?? '').split(path.delimiter)) {
      const file = path.join(dir, name + (process.platform === 'win32' ? '.exe' : ''))
      if (existsSync(file)) return file
    }
  }
  const home = process.env.HOME ?? process.env.USERPROFILE
  if (home) {
    const root = path.join(home, '.cache', 'electron-builder')
    for (const ver of globSync('7zip@*', { cwd: root })) {
      for (const tool of globSync(`7zip-*/bin/7zz`, { cwd: path.join(root, ver) })) {
        return path.join(root, ver, tool)
      }
    }
  }
  throw new Error('找不到 7-Zip：请安装 p7zip / 7-Zip（命令 7zz、7z 或 7za），或先运行一次 electron-builder 让它下载工具包')
}

async function download(url, attempts = 8) {
  let lastError
  for (let i = 1; i <= attempts; i++) {
    try {
      const res = await fetch(url, { redirect: 'follow' })
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      return Buffer.from(await res.arrayBuffer())
    } catch (err) {
      lastError = err
      log(`下载失败（第 ${i}/${attempts} 次）：${err.message}`)
      await new Promise((r) => setTimeout(r, 5000))
    }
  }
  throw lastError
}

async function getRedist() {
  if (process.env.VC_REDIST_PATH) {
    log(`使用本地文件 ${process.env.VC_REDIST_PATH}`)
    return fs.readFile(process.env.VC_REDIST_PATH)
  }
  const cached = path.join(CACHE_DIR, 'VC_redist.x64.exe')
  if (!existsSync(cached)) {
    log('下载 VC_redist.x64.exe（微软 CDN，约 25MB）')
    const data = await download(VC_REDIST_URL)
    await fs.mkdir(CACHE_DIR, { recursive: true })
    await fs.writeFile(cached, data)
  }
  return fs.readFile(cached)
}

// 在 Burn 包里找出最大的内嵌柜（负载柜；另一个是 UX 界面柜）并切出来
function carvePayloadCabinet(buf) {
  let best = null
  for (let at = buf.indexOf('MSCF'); at !== -1; at = buf.indexOf('MSCF', at + 4)) {
    const size = buf.readUInt32LE(at + 8)
    if (size < 4 || at + size > buf.length) continue
    if (!best || size > best.size) best = { at, size }
  }
  if (!best) throw new Error('VC_redist 里没有找到内嵌柜，文件可能已损坏')
  return buf.subarray(best.at, best.at + best.size)
}

async function extractDlls(redist) {
  const sz = sevenZip()
  const work = await fs.mkdtemp(path.join(os.tmpdir(), 'stocker-vcredist-'))
  const run = (args) => execFileSync(sz, args, { stdio: ['ignore', 'pipe', 'ignore'] }).toString()
  try {
    const payloadCab = path.join(work, 'payload.cab')
    await fs.writeFile(payloadCab, carvePayloadCabinet(redist))
    await fs.mkdir(path.join(work, 'payload'))
    run(['x', '-y', `-o${path.join(work, 'payload')}`, payloadCab])

    // 负载是匿名文件：逐个试探，含有 amd64 核心运行库的柜即目标（排除 arm64 柜）
    let coreCab = null
    for (const name of await fs.readdir(path.join(work, 'payload'))) {
      const file = path.join(work, 'payload', name)
      const head = Buffer.alloc(4)
      const fh = await fs.open(file, 'r')
      await fh.read(head, 0, 4, 0)
      await fh.close()
      if (head.toString('latin1') !== 'MSCF') continue
      const listing = run(['l', '-ba', file])
      if (listing.includes('vcruntime140_1.dll_amd64') && listing.includes('msvcp140.dll_amd64')) {
        coreCab = file
        break
      }
    }
    if (!coreCab) throw new Error('负载柜里没有找到 amd64 核心运行库柜')

    const out = path.join(work, 'out')
    await fs.mkdir(out)
    run(['x', '-y', `-o${out}`, coreCab, ...WANTED.map((d) => `-ir!${d.replace('.dll', '.dll_amd64')}`)])
    await fs.mkdir(CACHE_DIR, { recursive: true })
    for (const dll of WANTED) {
      const src = path.join(out, `${dll.replace('.dll', '.dll_amd64')}`)
      const data = await fs.readFile(src)
      if (data.toString('latin1', 0, 2) !== 'MZ') throw new Error(`${dll} 不是有效的 PE 文件`)
      await fs.writeFile(path.join(CACHE_DIR, dll), data)
      log(`取出 ${dll}（${(data.length / 1024).toFixed(0)} KB）`)
    }
  } finally {
    await fs.rm(work, { recursive: true, force: true })
  }
}

async function main() {
  const have = (await Promise.all(WANTED.map((d) => existsSync(path.join(CACHE_DIR, d))))).every(Boolean)
  if (have) {
    log(`已存在：${CACHE_DIR}`)
    return
  }
  const redist = await getRedist()
  const sha256 = createHash('sha256').update(redist).digest('hex')
  // 本地自备的文件不核对哈希（允许用别的版本），下载的必须与固定版本一致
  if (!process.env.VC_REDIST_PATH && sha256 !== VC_REDIST_SHA256) {
    throw new Error(`VC_redist.x64.exe 校验失败：期望 ${VC_REDIST_SHA256}，实际 ${sha256}`)
  }
  await extractDlls(redist)
  log(`完成：${CACHE_DIR}`)
}

main().catch((err) => {
  console.error(err.message)
  process.exit(1)
})
