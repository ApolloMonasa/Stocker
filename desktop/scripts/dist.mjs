#!/usr/bin/env node
// 打包编排：图标 → 前端 → 后端资源 → 主进程 → electron-builder → 校验和。
//
//   npm run dist                 # 当前平台的全部安装包
//   npm run dist all             # Windows + Linux + macOS
//   npm run dist linux win       # 指定平台（linux | win | mac）
//
// 环境变量（反复打包时省时间）：
//   STOCKER_SKIP_WEB_BUILD=1     不重新构建前端，只复制已有的 frontend/dist
//   STOCKER_SKIP_GO=1            不重新交叉编译 Go 服务
//   STOCKER_SKIP_PREPARE=1       跳过全部资源准备（resources/ 已就绪）
//
// electron-builder 也可以放进容器里跑——本机没有 wine 却要出 Windows 安装包时用它
// （NSIS 卸载器需要在 wine 里执行一次才能生成，见 docs/desktop.md）：
//   STOCKER_BUILDER_IMAGE=docker.m.daocloud.io/electronuserland/builder:wine npm run dist win
//   STOCKER_CONTAINER_RUNTIME   podman（已安装则默认）或 docker
//
// 网络受限时依赖 desktop/.npmrc 里的镜像源，请经 `npm run dist` 调用本脚本（npm 会把 .npmrc 转成环境变量）。
import { execFileSync, spawnSync } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const RELEASE_DIR = path.join(DESKTOP_DIR, 'release')
const BUILDER_CLI = path.join(DESKTOP_DIR, 'node_modules', 'electron-builder', 'cli.js')

// CI 里没有配置签名 Secrets 时，这些变量是空字符串。electron-builder 把空的 CSC_LINK 当成"给了证书"去解析
// （按相对路径落到项目目录上，报 "not a file"），所以值为空的变量一律删掉，等同于没设置。
for (const name of ['CSC_LINK', 'CSC_KEY_PASSWORD', 'WIN_CSC_LINK', 'WIN_CSC_KEY_PASSWORD', 'APPLE_ID', 'APPLE_APP_SPECIFIC_PASSWORD', 'APPLE_TEAM_ID']) {
  if (process.env[name] === '') delete process.env[name]
}

// 各平台需要准备的后端资源目录、electron-builder 的目标，以及该平台产物在 release/ 下的文件名特征
// （每次只清理本次要构建的平台，便于在不同环境里分平台构建后汇总到同一个 release/）
const PLATFORMS = {
  linux: {
    targets: ['linux-x64', 'linux-arm64'],
    builder: ['--linux', 'deb', 'rpm', '--x64', '--arm64'],
    artifacts: /\.(deb|rpm|AppImage)$/i,
    unpacked: /^linux-(arm64-)?unpacked$/,
  },
  win: {
    targets: ['win32-x64'],
    builder: ['--win', 'nsis', '--x64'],
    artifacts: /\.exe(\.blockmap)?$/i,
    unpacked: /^win(-[^/]+)?-unpacked$/,
  },
  mac: {
    targets: ['darwin-arm64', 'darwin-x64'],
    // dmg 依赖 macOS 自带的 hdiutil，只能在 Mac 上生成；其它系统出 zip
    builder: ['--mac', 'zip', ...(process.platform === 'darwin' ? ['dmg'] : []), '--arm64', '--x64'],
    artifacts: /-mac\.(zip|dmg)(\.blockmap)?$/i,
    unpacked: /^mac(-[^/]+)?(-unpacked)?$/,
  },
}

const log = (...args) => console.log('[dist]', ...args)
const step = (name, file, args = [], env = {}) => {
  log(`===== ${name} =====`)
  execFileSync(process.execPath, [path.join(DESKTOP_DIR, 'scripts', file), ...args], { cwd: DESKTOP_DIR, stdio: 'inherit', env: { ...process.env, ...env } })
}

/** 清掉某平台上一次的产物（文件与解包目录），其它平台的产物保持不动。 */
function cleanPlatform(name) {
  const { artifacts, unpacked } = PLATFORMS[name]
  if (!fs.existsSync(RELEASE_DIR)) return
  for (const entry of fs.readdirSync(RELEASE_DIR, { withFileTypes: true })) {
    if (artifacts.test(entry.name) || (entry.isDirectory() && unpacked.test(entry.name))) {
      fs.rmSync(path.join(RELEASE_DIR, entry.name), { recursive: true, force: true })
    }
  }
}

/** desktop/.npmrc 里的键值 → npm_config_* 环境变量（容器里不经 npm 启动，镜像源要手动带上）。 */
function npmrcEnv() {
  const env = {}
  try {
    for (const line of fs.readFileSync(path.join(DESKTOP_DIR, '.npmrc'), 'utf8').split('\n')) {
      const match = /^\s*([a-zA-Z0-9_.-]+)\s*=\s*(\S+)\s*$/.exec(line)
      if (match && match[1] !== 'registry') env[`npm_config_${match[1].toLowerCase()}`] = match[2]
    }
  } catch {
    // 没有 .npmrc 就用官方源
  }
  return env
}

/**
 * Linux 上 electron-builder 靠系统的 wine 运行 NSIS 卸载程序（它自带的 wine 工具包缺文件、起不来）。
 * 没有 wine 时给出去向，而不是让人去读一串看不出原因的报错。
 */
function assertWineForWindows(platform) {
  if (platform !== 'win' || process.platform !== 'linux') return
  if (spawnSync('wine', ['--version'], { stdio: 'ignore' }).status === 0) return
  throw new Error(
    [
      '本机没有可用的 wine，无法生成 Windows 安装包（NSIS 卸载程序需要在 wine 里运行一次）。',
      '  · make desktop-win            放进 electronuserland/builder:wine 容器里构建（需要 podman 或 docker，推荐）',
      '  · 安装 wine（含 32 位支持）后重试，或用 STOCKER_BUILDER_IMAGE 指定自己的构建镜像',
    ].join('\n'),
  )
}

/** 运行 electron-builder：默认在本机，设置了 STOCKER_BUILDER_IMAGE 时放进容器。 */
function runBuilder(args) {
  // 发布由 .github/workflows/desktop.yml 的 Release 任务负责（上传 release/ 下的安装包）。不显式关掉的话，
  // electron-builder 在 CI 里会"隐式发布"——自己另建一个 Release，与流水线重复。
  args = [...args, '--publish', 'never']
  const image = process.env.STOCKER_BUILDER_IMAGE
  if (!image) {
    execFileSync(process.execPath, [BUILDER_CLI, ...args], { cwd: DESKTOP_DIR, stdio: 'inherit' })
    return
  }
  const runtime = process.env.STOCKER_CONTAINER_RUNTIME || (fs.existsSync('/usr/bin/podman') ? 'podman' : 'docker')
  const uid = process.getuid?.() ?? 0
  const gid = process.getgid?.() ?? 0
  // 容器内以当前用户身份运行，产物归属不变。HOME 指向临时目录（wine 需要可写的家目录建 prefix），用完即删；
  // Electron 与 electron-builder 的下载缓存从本机挂载进来共用。挂载点放在 HOME 之外：
  // 挂载点目录由容器运行时创建，放在 HOME 里的话会变成宿主机普通用户删不掉的子用户属主目录。
  const home = path.join(os.tmpdir(), `stocker-builder-home-${uid}`)
  fs.rmSync(home, { recursive: true, force: true })
  fs.mkdirSync(home, { recursive: true })
  const cache = (name) => {
    const dir = path.join(os.homedir(), '.cache', name)
    fs.mkdirSync(dir, { recursive: true })
    return ['--volume', `${dir}:/cache/${name}`]
  }
  // SELinux（Fedora 等）默认禁止容器访问家目录文件：关闭标签隔离，而不是给整个仓库重新打标签
  const command = [
    'run', '--rm',
    ...(uid !== 0 ? (runtime === 'podman' ? ['--userns=keep-id'] : ['--user', `${uid}:${gid}`]) : []),
    '--security-opt', 'label=disable',
    '--volume', `${DESKTOP_DIR}:/work`,
    '--workdir', '/work',
    '--volume', `${home}:/home/builder`,
    '--env', 'HOME=/home/builder',
    // XDG_CACHE_HOME 决定 @electron/get 的缓存位置（<根>/electron）；electron-builder 的缓存目录由它自己的变量指定
    '--env', 'XDG_CACHE_HOME=/cache',
    '--env', 'ELECTRON_BUILDER_CACHE=/cache/electron-builder',
    ...cache('electron'),
    ...cache('electron-builder'),
    ...Object.entries({ ...npmrcEnv(), WINEDEBUG: '-all' }).flatMap(([key, value]) => ['--env', `${key}=${value}`]),
    ...['CSC_LINK', 'CSC_KEY_PASSWORD', 'WIN_CSC_LINK', 'WIN_CSC_KEY_PASSWORD'].filter((key) => process.env[key]).flatMap((key) => ['--env', `${key}=${process.env[key]}`]),
    image,
    // 容器里项目挂在 /work，不能沿用主机的绝对路径
    'node', 'node_modules/electron-builder/cli.js', ...args,
  ]
  log(`electron-builder 运行在容器里：${runtime} run ${image}`)
  try {
    execFileSync(runtime, command, { cwd: DESKTOP_DIR, stdio: 'inherit' })
  } finally {
    fs.rmSync(home, { recursive: true, force: true })
  }
}

const args = process.argv.slice(2)
const names = args.length === 0 ? [process.platform === 'darwin' ? 'mac' : process.platform === 'win32' ? 'win' : 'linux'] : args[0] === 'all' ? ['win', 'linux', 'mac'] : args
for (const name of names) if (!PLATFORMS[name]) throw new Error(`未知平台 ${name}，可选：linux | win | mac | all`)
// 前置检查放在最前面：任何一步失败都不该动到 release/ 里已有的产物
if (!process.env.STOCKER_BUILDER_IMAGE) for (const name of names) assertWineForWindows(name)

// 1. 图标（已生成过则跳过；改了 build/icon.svg 后删除 build/icon.ico 即可重新生成）
if (!fs.existsSync(path.join(DESKTOP_DIR, 'build', 'icon.ico'))) step('应用图标', 'icons.mjs')

// 2. 前端与后端资源
step('前端', 'prepare-web.mjs')
if (names.includes('win')) {
  // Windows 版 PostgreSQL 依赖 VC++ 运行库；下载失败不阻断打包（应用启动时会给安装提示）
  try {
    step('VC++ 运行库', 'fetch-vcredist.mjs')
  } catch (err) {
    log(`警告：VC++ 运行库准备失败（${err.message}），Windows 安装包将依赖系统自带的运行库`)
  }
}
if (!process.env.STOCKER_SKIP_PREPARE) {
  step('后端资源', 'prepare-backend.mjs', [...new Set(names.flatMap((n) => PLATFORMS[n].targets))])
}

// 3. 主进程编译 + electron-builder
step('主进程', 'build-main.mjs')
for (const name of names) cleanPlatform(name)
for (const name of names) {
  log(`===== electron-builder: ${name} =====`)
  runBuilder(PLATFORMS[name].builder)
  if (name === 'mac' && process.platform !== 'darwin') {
    // 非 Mac 主机上无法实际运行 macOS 产物，做一遍静态校验（架构、可执行位、动态库引用、后端资源）
    for (const zip of fs.readdirSync(RELEASE_DIR).filter((file) => /-mac\.zip$/.test(file))) {
      execFileSync(process.execPath, [path.join(DESKTOP_DIR, 'scripts', 'verify-mac.mjs'), path.join(RELEASE_DIR, zip)], { stdio: 'inherit' })
    }
  }
}

// 4. 校验和（覆盖 release/ 下现有的全部安装包，含此前在别的环境里构建的其它平台）
const artifacts = fs
  .readdirSync(RELEASE_DIR)
  .filter((file) => /\.(exe|deb|rpm|zip|dmg|AppImage)$/i.test(file) && !file.endsWith('.blockmap'))
  .sort()
const sums = artifacts.map((file) => {
  const digest = crypto.createHash('sha256').update(fs.readFileSync(path.join(RELEASE_DIR, file))).digest('hex')
  return `${digest}  ${file}`
})
fs.writeFileSync(path.join(RELEASE_DIR, 'SHA256SUMS'), sums.join('\n') + '\n')
log('安装包已生成：')
for (const file of artifacts) log(`  ${(fs.statSync(path.join(RELEASE_DIR, file)).size / 1048576).toFixed(1).padStart(7)} MB  release/${file}`)
