#!/usr/bin/env node
// 准备桌面版运行时资源，输出到 resources/<platform>-<arch>/（与 electron-builder 的宏同名）：
//
//   bin/   Go 三服务（gateway / market-data / strategy），按目标平台交叉编译
//   pg/    内嵌 PostgreSQL（从 npm 发行包里裁出 initdb / pg_ctl / postgres 及其依赖闭包）
//
// 用法：
//   node scripts/prepare-backend.mjs                      仅当前平台
//   node scripts/prepare-backend.mjs all                  全部目标
//   node scripts/prepare-backend.mjs linux-x64 mac-arm64  指定目标
//
// 环境变量：
//   STOCKER_SKIP_GO=1   跳过 Go 编译（只准备 PostgreSQL）
import fs from 'node:fs/promises'
import { existsSync } from 'node:fs'
import path from 'node:path'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { parseElf, parseMachO, parsePeImports, thinMachO } from './lib/binary.mjs'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const REPO_DIR = path.resolve(DESKTOP_DIR, '..')
const RESOURCES_DIR = path.join(DESKTOP_DIR, 'resources')
const CACHE_DIR = path.join(DESKTOP_DIR, '.cache')

const GOOS = { linux: 'linux', darwin: 'darwin', win32: 'windows' }
const GOARCH = { x64: 'amd64', arm64: 'arm64' }
const GO_SERVICES = ['gateway', 'market-data', 'strategy']
const ALL_TARGETS = ['linux-x64', 'linux-arm64', 'darwin-x64', 'darwin-arm64', 'win32-x64']

// 内嵌 PostgreSQL 发行包（npm @embedded-postgres/*，底层为 zonky embedded-postgres-binaries，Apache-2.0）。
// 五个平台包都发布到 18.4；darwin 包内是通用二进制（x86_64 + arm64），两个 mac 目标共用一个包。
// integrity 固定为 npm registry 元数据里的 sha512，防止镜像内容被替换。
const PG_VERSION = '18.4.0-beta.17'
const DARWIN_PKG = { name: '@embedded-postgres/darwin-arm64', file: 'darwin', integrity: 'sha512-Kg1ZMNFzkVIJs3g4V2UYEc5X005km9rGinxFBH8R1sOU2Rblvz4pt2Uf93Pu8Rk273Ue9HIdrbMPpgUqwjUi0Q==' }
const PG_PACKAGES = {
  'linux-x64': { name: '@embedded-postgres/linux-x64', file: 'linux-x64', integrity: 'sha512-jVw/MdDtIX/vICH/DKIe6/mHpiCggdx6QVyza4vt/NbcZFsL0KhwglF6F1Koqx3gRBZ9XtN+vi63EsqSyqOSxA==' },
  'linux-arm64': { name: '@embedded-postgres/linux-arm64', file: 'linux-arm64', integrity: 'sha512-TIzjtGnDGSD/LbdW0OWCEcbI+YVT0WKSfSr20TCkkP4UR8zeKe+QCZbO0/CM4hS9EWyZ4cDebjRvpRc3iMi6wg==' },
  'darwin-x64': DARWIN_PKG,
  'darwin-arm64': DARWIN_PKG,
  'win32-x64': { name: '@embedded-postgres/windows-x64', file: 'windows-x64', integrity: 'sha512-AwRerliA4IGWyW5jWBvHt5vidVUSB0QQW9Tt2y7ScnmifnCb/awfxZr4BkBSTv+gNt8Djcddqs+xSF5Z6/CkTg==' },
}

// Linux 发行包未自带、由操作系统提供的库（PostgreSQL 运行所需的系统依赖，需写进安装包依赖）。
const LINUX_SYSTEM_LIBS = new Set([
  'libc.so.6', 'libm.so.6', 'libpthread.so.0', 'libdl.so.2', 'librt.so.1', 'libresolv.so.2',
  'libgcc_s.so.1', 'libstdc++.so.6', 'ld-linux-x86-64.so.2', 'ld-linux-aarch64.so.1',
])
// Windows 发行包依赖但不自带的 VC++ 运行库（ICU 是 C++ 库）；可随包补上，缺失时应用会提示安装。
const VC_RUNTIME_DLLS = ['vcruntime140.dll', 'vcruntime140_1.dll', 'msvcp140.dll']
// initdb 阶段按名字动态加载（不出现在依赖表里）的内置模块：plpgsql 由 CREATE EXTENSION 安装，
// dict_snowball 被 snowball_create.sql 里的 CREATE FUNCTION 校验符号。
const BOOT_MODULES = ['plpgsql', 'dict_snowball']
const BOOT_SHARE = ['plpgsql.control', 'plpgsql--1.0.sql']

const PG_EXES = ['initdb', 'pg_ctl', 'postgres']

const log = (...args) => console.log('[prepare]', ...args)

function exec(cmd, args, opts = {}) {
  return execFileSync(cmd, args, { stdio: ['ignore', 'pipe', 'inherit'], maxBuffer: 64 << 20, ...opts })
}

// npm 在 Windows 上是 npm.cmd，要经 shell 启动才找得到（go、tar 是可执行文件，不受影响）
const npm = (args, opts) => exec('npm', args, { shell: process.platform === 'win32', ...opts })

// ---------- 下载与解压 ----------

async function fetchWithRetry(url, attempts = 4) {
  let lastError
  for (let i = 1; i <= attempts; i++) {
    try {
      const res = await fetch(url, { redirect: 'follow' })
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      return Buffer.from(await res.arrayBuffer())
    } catch (err) {
      lastError = err
      log(`下载失败（第 ${i}/${attempts} 次）：${err.message}`)
      if (i < attempts) await new Promise((r) => setTimeout(r, 3000 * i))
    }
  }
  throw lastError
}

/** 下载并校验发行包，解压到 .cache/pg/<file>-<version>/，返回 package/native 目录。 */
async function ensurePgNative(pkg) {
  const extractDir = path.join(CACHE_DIR, 'pg', `${pkg.file}-${PG_VERSION}`)
  const native = path.join(extractDir, 'package', 'native')
  if (existsSync(path.join(native, 'bin'))) return native

  let tarball = `https://registry.npmjs.org/${pkg.name}/-/${pkg.file}-${PG_VERSION}.tgz`
  try {
    tarball = JSON.parse(npm(['view', `${pkg.name}@${PG_VERSION}`, 'dist.tarball', '--json']).toString().trim())
  } catch {
    log('npm view 失败，回退到官方 registry 地址')
  }
  log(`下载 ${pkg.name}@${PG_VERSION}`)
  const data = await fetchWithRetry(tarball)
  const integrity = 'sha512-' + createHash('sha512').update(data).digest('base64')
  if (integrity !== pkg.integrity) throw new Error(`${pkg.name}@${PG_VERSION} 校验失败：期望 ${pkg.integrity}，实际 ${integrity}`)

  await fs.rm(extractDir, { recursive: true, force: true })
  await fs.mkdir(extractDir, { recursive: true })
  const tgz = path.join(CACHE_DIR, 'pg', `${pkg.file}-${PG_VERSION}.tgz`)
  await fs.writeFile(tgz, data)
  exec('tar', ['-xzf', tgz, '-C', extractDir])
  return native
}

/** 从 {initdb,pg_ctl,postgres} 出发求依赖闭包，按"被引用的名字"把文件复制到目标目录（不产生符号链接）。 */
async function stageBinaries({ native, dest, os, arch }) {
  const binSrc = path.join(native, 'bin')
  const libSrc = path.join(native, 'lib')
  // Windows 的布局不同：运行库 DLL 与 exe 同在 bin/，扩展模块直接在 lib/ 下（没有 lib/postgresql 子目录）
  const libDirs = os === 'win32' ? [binSrc] : [libSrc]
  const pkglibSrc = os === 'win32' ? libSrc : path.join(libSrc, 'postgresql')
  const ext = os === 'win32' ? '.exe' : ''
  const libExt = { linux: '.so', darwin: '.dylib', win32: '.dll' }[os]

  // 引用名 → 源文件。依次登记真实文件名、发行包记录的链接名、SONAME，覆盖三种命名方式。
  const byName = new Map()
  const register = (name, file) => {
    const key = os === 'win32' ? name.toLowerCase() : name
    if (!byName.has(key)) byName.set(key, file)
  }
  for (const dir of libDirs) {
    for (const entry of await fs.readdir(dir, { withFileTypes: true })) {
      if (entry.isFile()) register(entry.name, path.join(dir, entry.name))
    }
  }
  const symlinkManifest = path.join(native, 'pg-symlinks.json')
  if (existsSync(symlinkManifest)) {
    for (const { source, target } of JSON.parse(await fs.readFile(symlinkManifest, 'utf8'))) {
      register(path.basename(target), path.join(native, source.replace(/^native\//, '')))
    }
  }
  if (os === 'linux') {
    for (const [key, file] of byName) {
      if (!key.endsWith('.so') && !/\.(so|dylib)\./.test(key)) continue
      const { soname } = parseElf(await fs.readFile(file))
      if (soname) register(soname, file)
    }
  }

  const readDeps = async (file) => {
    const buf = await fs.readFile(file)
    if (os === 'linux') return parseElf(buf).needed
    if (os === 'darwin') {
      const names = parseMachO(buf).slices[0].needed
      return names.filter((n) => n.startsWith('@loader_path/') || n.startsWith('@executable_path/')).map((n) => n.slice(n.lastIndexOf('/') + 1))
    }
    return parsePeImports(buf)
  }

  const placed = new Map() // 目标相对路径 → 源文件
  const queue = []
  const enqueue = async (rel, file) => {
    if (placed.has(rel)) return
    placed.set(rel, file)
    queue.push(file)
  }
  for (const exe of PG_EXES) await enqueue(`bin/${exe}${ext}`, path.join(binSrc, exe + ext))
  for (const mod of BOOT_MODULES) {
    const file = path.join(pkglibSrc, mod + libExt)
    await enqueue(`lib/${os === 'win32' ? '' : 'postgresql/'}${mod}${libExt}`, file)
  }

  const missingVcRuntime = new Set()
  while (queue.length) {
    for (const dep of await readDeps(queue.shift())) {
      const key = os === 'win32' ? dep.toLowerCase() : dep
      if (os === 'linux' && LINUX_SYSTEM_LIBS.has(dep)) continue
      if (os === 'win32' && VC_RUNTIME_DLLS.includes(dep.toLowerCase())) {
        if (!byName.has(key)) missingVcRuntime.add(dep.toLowerCase())
        continue
      }
      const file = byName.get(key)
      if (!file) {
        if (os === 'win32') continue // 系统自带 DLL（KERNEL32、api-ms-win-crt-* 等）
        throw new Error(`在发行包里找不到依赖 ${dep}`)
      }
      // Windows 按 exe 所在目录查找 DLL，运行库要与 exe 同放 bin/；
      // 类 Unix 发行包自带 RUNPATH（$ORIGIN/../lib、@loader_path/../lib），放 lib/ 即可。
      await enqueue(`${os === 'win32' ? 'bin' : 'lib'}/${key}`, file)
    }
  }

  for (const [rel, file] of placed) {
    const dst = path.join(dest, rel)
    await fs.mkdir(path.dirname(dst), { recursive: true })
    await fs.copyFile(file, dst)
    await fs.chmod(dst, (await fs.stat(file)).mode & 0o777)
  }

  // share：运行所需的引导脚本、时区数据与文本检索数据；extension 目录只保留 plpgsql 的控制文件。
  const shareSrc = path.join(native, 'share', os === 'win32' ? '' : 'postgresql')
  const shareDst = path.join(dest, 'share', os === 'win32' ? '' : 'postgresql')
  await fs.cp(shareSrc, shareDst, {
    recursive: true,
    filter: (src) => {
      const base = path.basename(src)
      if (base === 'extension' || base === 'locale' || base === 'doc') return false
      return true
    },
  })
  await fs.mkdir(path.join(shareDst, 'extension'), { recursive: true })
  for (const f of BOOT_SHARE) await fs.copyFile(path.join(shareSrc, 'extension', f), path.join(shareDst, 'extension', f))
  await fs.chmod(shareDst, 0o755)

  if (os === 'darwin') {
    // 发行包是通用二进制；按目标架构抽出切片，安装包体积约减半。
    const machoArch = arch === 'arm64' ? 'arm64' : 'x86_64'
    for (const rel of placed.keys()) {
      const file = path.join(dest, rel)
      if (parseMachO(await fs.readFile(file)).kind === 'fat') {
        const tmp = file + '.fat'
        await fs.rename(file, tmp)
        thinMachO(tmp, file, machoArch)
        await fs.rm(tmp)
        await fs.chmod(file, 0o755)
      }
    }
  }
  return { missingVcRuntime }
}

/** Windows 的 PostgreSQL 依赖 VC++ 2015-2022 运行库；若本地已备好 DLL（.cache/vcredist/）则一并打入。 */
async function addVcRuntime(dest) {
  const dir = path.join(CACHE_DIR, 'vcredist')
  const found = []
  for (const dll of VC_RUNTIME_DLLS) {
    const file = path.join(dir, dll)
    if (existsSync(file)) {
      await fs.copyFile(file, path.join(dest, 'bin', dll))
      found.push(dll)
    }
  }
  return found
}

async function preparePostgres(target) {
  const [os, arch] = target.split('-')
  const pkg = PG_PACKAGES[target]
  if (!pkg) throw new Error(`目标 ${target} 没有对应的 PostgreSQL 发行包`)
  const dest = path.join(RESOURCES_DIR, target, 'pg')
  await fs.rm(dest, { recursive: true, force: true })
  await fs.mkdir(dest, { recursive: true })
  const native = await ensurePgNative(pkg)
  const { missingVcRuntime } = await stageBinaries({ native, dest, os, arch })
  if (os === 'win32') {
    const bundled = await addVcRuntime(dest)
    if (bundled.length === VC_RUNTIME_DLLS.length) log('已打入 VC++ 运行库：', bundled.join(', '))
    else if (missingVcRuntime.size) {
      log(`警告：未找到 VC++ 运行库（${[...missingVcRuntime].join(', ')}），安装包将依赖系统自带；`, `可把这三个 DLL 放到 ${path.join(CACHE_DIR, 'vcredist')} 后重新执行`)
    }
  }
  log(`PostgreSQL ${PG_VERSION} → ${path.relative(DESKTOP_DIR, dest)}`)
}

async function buildGoServices(target) {
  const [os, arch] = target.split('-')
  const dest = path.join(RESOURCES_DIR, target, 'bin')
  await fs.mkdir(dest, { recursive: true })
  const env = { ...process.env, GOOS: GOOS[os], GOARCH: GOARCH[arch], CGO_ENABLED: '0' }
  const flags = ['-trimpath', '-ldflags', '-s -w']
  for (const svc of GO_SERVICES) {
    const out = path.join(dest, os === 'win32' ? `${svc}.exe` : svc)
    exec('go', ['build', ...flags, '-o', out, `./cmd/${svc}`], { cwd: path.join(REPO_DIR, 'backend'), env })
  }
  log(`Go 服务（${GOOS[os]}/${GOARCH[arch]}）→ ${path.relative(DESKTOP_DIR, dest)}`)
}

async function prepareTarget(target) {
  await fs.mkdir(path.join(RESOURCES_DIR, target), { recursive: true })
  if (!process.env.STOCKER_SKIP_GO) await buildGoServices(target)
  await preparePostgres(target)
}

const args = process.argv.slice(2)
const targets = args.length === 0 || args[0] === 'current'
  ? [`${process.platform}-${process.arch}`]
  : args[0] === 'all' ? ALL_TARGETS : args
for (const t of targets) {
  if (!ALL_TARGETS.includes(t)) throw new Error(`未知目标 ${t}，可选：${ALL_TARGETS.join(' | all | current')}`)
}

const info = { builtAt: new Date().toISOString(), pgVersion: PG_VERSION, goVersion: exec('go', ['version']).toString().trim().replace(/^go version /, ''), targets: {} }
for (const target of targets) {
  log(`===== ${target} =====`)
  await prepareTarget(target)
  const dir = path.join(RESOURCES_DIR, target)
  let files = 0
  let bytes = 0
  const walk = async (d) => {
    for (const e of await fs.readdir(d, { withFileTypes: true })) {
      const p = path.join(d, e.name)
      if (e.isDirectory()) await walk(p)
      else { files++; bytes += (await fs.stat(p)).size }
    }
  }
  await walk(dir)
  info.targets[target] = { files, bytes }
}
await fs.writeFile(path.join(RESOURCES_DIR, 'build-info.json'), JSON.stringify(info, null, 2) + '\n')
log('完成：', JSON.stringify(info.targets))
