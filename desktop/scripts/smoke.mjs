#!/usr/bin/env node
// 桌面版冒烟测试：真实拉起应用（开发态或打包后的可执行文件），走完"启动后端 → 渲染页面 → 调接口 → 退出"，
// 并断言退出后没有遗留进程、再次启动能复用已有数据目录。
//
//   node scripts/smoke.mjs                                       # 开发态（electron .）
//   node scripts/smoke.mjs --app release/linux-unpacked/stocker   # 打包后的可执行文件
//
// 环境变量：
//   STOCKER_SMOKE_HEADLESS=1   Linux 无显示环境（CI / 容器）：追加 --ozone-platform=headless，并关掉沙箱
import { spawn, execFileSync } from 'node:child_process'
import fs from 'node:fs/promises'
import { existsSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const DESKTOP_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const args = process.argv.slice(2)
const appArg = args.includes('--app') ? args[args.indexOf('--app') + 1] : null
const keep = args.includes('--keep')

const log = (...parts) => console.log('[smoke]', ...parts)

function launch(userData, report, first) {
  const common = [`--user-data-dir=${userData}`, `--smoke-report=${report}`]
  common.push(first ? '--smoke-register' : '--smoke-reconnect')
  if (process.platform === 'linux' && process.env.STOCKER_SMOKE_HEADLESS) {
    // 这类环境里也没有可用的 SUID 沙箱：不关掉的话 Chromium 一启动就中止，到不了页面
    common.push('--ozone-platform=headless', '--disable-gpu', '--no-sandbox')
  }
  if (appArg) return spawn(path.resolve(DESKTOP_DIR, appArg), common, { stdio: ['ignore', 'pipe', 'pipe'] })
  return spawn(process.execPath, [path.join(DESKTOP_DIR, 'node_modules', 'electron', 'cli.js'), '.', ...common], {
    cwd: DESKTOP_DIR,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
}

async function run(label, userData) {
  const reportFile = path.join(userData, `smoke-${label}.json`)
  const started = Date.now()
  // 启动前先记下机器上已有的 Stocker 后端进程：同一台机器上可能正开着一个正常的 Stocker
  // （命令行里同样有 resources/backend/…），不能把它算成这次测试留下的
  const before = new Set(backendProcesses().map((line) => line.split(/\s/, 1)[0]))
  const child = launch(userData, reportFile, label === 'first')
  const output = []
  child.stdout.on('data', (d) => output.push(d.toString()))
  child.stderr.on('data', (d) => output.push(d.toString()))
  const timer = setTimeout(() => child.kill('SIGKILL'), 180_000)
  const code = await new Promise((resolve) => child.on('exit', (c, signal) => resolve(c ?? (signal ? -1 : 0))))
  clearTimeout(timer)
  const report = existsSync(reportFile) ? JSON.parse(await fs.readFile(reportFile, 'utf8')) : null
  const leftovers = backendProcesses().filter((line) => !before.has(line.split(/\s/, 1)[0]))
  log(`${label}: exit=${code} 用时 ${((Date.now() - started) / 1000).toFixed(1)}s`)
  if (code !== 0) {
    if (report?.error) log(report.error)
    console.log(output.join('').split('\n').slice(-25).join('\n'))
  }
  return { code, report, leftovers }
}

function assert(condition, message) {
  if (!condition) throw new Error(`断言失败：${message}`)
}

/**
 * 机器上与 Stocker 后端有关的进程，每项为 "pid 命令行"：
 * 命令行里出现后端资源目录的进程。资源目录有两种布局：开发态 resources/<platform>-<arch>/{bin,pg}，
 * 安装后 resources/backend/{bin,pg}。数据库进程的命令行里还带着数据目录（-D 参数）。
 */
function backendProcesses() {
  if (process.platform === 'win32') return [] // Windows 上以 postmaster.pid 是否残留为准
  const out = execFileSync('ps', ['-eo', 'pid=,args='], { encoding: 'utf8' })
  return out
    .split('\n')
    .filter((line) => /resources\/((linux|darwin)-[^/]+\/|backend\/)(bin|pg)\//.test(line))
    .filter((line) => !line.includes('ps -eo') && !line.includes('smoke.mjs'))
}

// 在首次正常退出后的临时数据库中准备回测行情，各平台的冒烟都无需调用外部行情接口。
function seedBacktest(userData) {
  const appDir = appArg && path.dirname(path.resolve(DESKTOP_DIR, appArg))
  const backendDir = appDir
    ? path.join(appDir, process.platform === 'darwin' ? '../Resources' : 'resources', 'backend')
    : path.join(DESKTOP_DIR, 'resources', `${process.platform}-${process.arch}`)
  const pgCtl = path.join(backendDir, 'pg/bin', process.platform === 'win32' ? 'pg_ctl.exe' : 'pg_ctl')
  execFileSync('go', ['run', path.join(DESKTOP_DIR, 'scripts/seed-smoke.go'), userData, pgCtl], {
    cwd: path.resolve(DESKTOP_DIR, '../backend'), stdio: 'inherit',
  })
}

const userData = await fs.mkdtemp(path.join(os.tmpdir(), 'stocker-smoke-'))
// 任何时区和运行时刻都只用隔离库中的固定样本。
for (const key of ['DAILY_SYNC_CRON', 'BASICS_SYNC_CRON', 'FINANCIAL_SYNC_CRON', 'STRATEGY_RUN_CRON', 'TRACK_CRON']) {
  process.env[key] = '0 0 31 2 *'
}
try {
  // 第一次启动：全新数据目录，走 initdb 建库
  const first = await run('first', userData)
  assert(first.code === 0, `首次启动失败（exit=${first.code}）`)
  const report = first.report ?? {}
  assert(report.ok === true, `首次启动报告未通过：${JSON.stringify(report)}`)
  assert(report.loginCover?.width > 0 && report.loginCover?.height > 0, '全窗口登录页的封面图未加载')
  assert(JSON.stringify(report.healthz).includes('"status":"ok"'), '健康检查未通过')
  assert(String(report.pageText).includes('选股策略推荐'), '页面未渲染出导航菜单')
  // 策略注册表在 strategy 服务启动时就写入，空库也应有全部策略：内置 3 + 社区选股 13 + ETF 11 + 涨停监测 1
  assert((report.strategies?.total ?? 0) >= 28, `策略注册表不完整：${JSON.stringify(report.strategies)}`)
  assert((report.strategies?.etf ?? 0) >= 11 && (report.strategies?.stock ?? 0) >= 16, `策略类型不齐：${JSON.stringify(report.strategies)}`)
  assert((report.consoleWarnings ?? []).length === 0, `控制台有报错：${JSON.stringify(report.consoleWarnings)}`)
  assert(first.leftovers.length === 0, `退出后有遗留进程：\n${first.leftovers.join('\n')}`)
  assert(!existsSync(path.join(userData, 'pgdata', 'postmaster.pid')), '数据库未正常关闭（postmaster.pid 残留）')
  assert(!existsSync(path.join(userData, 'run', 'services.json')), '服务 pid 文件未清理')

  // 第二次启动：复用数据目录，不应再次初始化数据库
  seedBacktest(userData)
  const again = await run('second', userData)
  assert(again.code === 0, `二次启动失败（exit=${again.code}）`)
  assert(again.report?.ok === true, '二次启动报告未通过')
  assert(report.username && again.report.username === report.username, '重启后应恢复首次登录的同一账号')
  assert(existsSync(path.join(userData, 'pgdata', 'PG_VERSION')), '数据目录应保持可用')
  assert(again.report.reconnectBacktest === true, '重连回测验收未通过')
  assert((again.report.consoleWarnings ?? []).length === 0, '二次启动控制台有报错')
  assert(again.leftovers.length === 0, `二次退出后有遗留进程：\n${again.leftovers.join('\n')}`)

  if (args.includes('--recommendations')) {
    assert(appArg, '推荐验收需要指定 --app')
    const { checkRecommendations } = await import('./check-recommendations.mjs')
    const result = await checkRecommendations(path.resolve(DESKTOP_DIR, appArg), userData)
    log('推荐验收通过', result)
    assert(!existsSync(path.join(userData, 'pgdata', 'postmaster.pid')), '推荐验收后数据库未退出')
    assert(!existsSync(path.join(userData, 'run', 'services.json')), '推荐验收后服务未退出')
    await fs.writeFile(path.join(userData, 'recommendations.json'), JSON.stringify(result, null, 2) + '\n')
  }

  log('全部通过；截图与报告：', path.join(userData, 'smoke-first.json'))
  if (process.env.STOCKER_SMOKE_EVIDENCE_DIR) {
    const evidence = process.env.STOCKER_SMOKE_EVIDENCE_DIR
    await fs.mkdir(evidence, { recursive: true })
    const loginScreenshot = path.join(userData, 'smoke-first.json.login.png')
    if (existsSync(loginScreenshot)) await fs.copyFile(loginScreenshot, path.join(evidence, 'login.png'))
    for (const label of ['first', 'second']) {
      await fs.copyFile(path.join(userData, `smoke-${label}.json`), path.join(evidence, `${label}.json`))
    }
    if (args.includes('--recommendations')) {
      await fs.copyFile(path.join(userData, 'recommendations.json'), path.join(evidence, 'recommendations.json'))
    }
  }
  if (!keep) await fs.rm(userData, { recursive: true, force: true })
} catch (err) {
  console.error(err.message)
  console.error(`现场保留在 ${userData}（日志在其 logs/ 下）`)
  process.exitCode = 1
}
