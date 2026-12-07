// Stocker 桌面版入口：单实例、主窗口、启动页、后端编排与退出清理。
//
// 启动流程：打开启动页 → 起内嵌 PostgreSQL → 起 market-data / strategy / gateway → 等健康检查 → 加载 app://stocker。
// 退出流程（关窗 / 菜单退出 / 信号）统一走 shutdown：先停 Go 服务再关数据库，完成后才真正退出进程。
import { app, BrowserWindow, dialog, ipcMain, nativeTheme, session, shell } from 'electron'
import fs from 'node:fs'
import path from 'node:path'
import type { BootProgress, OpenTarget } from '../preload/preload'
import { Backend, BackendCancelledError } from './backend'
import { Logger } from './logger'
import { installMenu, openDirectory } from './menu'
import { APP_ORIGIN, closeGatewayConnections, installAppProtocol, registerAppScheme } from './proxy'
import { dataDir, envFile, logsDir } from './paths'
import { sleep } from './proc'
import { flagValue, runSmoke } from './smoke'

const APP_ID = 'com.stocker.desktop'
const SPLASH_FILE = path.join(__dirname, 'splash.html')
const FIRST_RUN_MARKER = '.first-run-done'
// 冒烟测试模式：--smoke-report=<文件>（见 smoke.ts）。测试时通常配合 --user-data-dir=<目录> 使用独立数据目录。
const SMOKE_REPORT = flagValue('--smoke-report')
const USER_DATA_DIR = flagValue('--user-data-dir')
const SERVICE_LABELS: Record<string, string> = { gateway: '网关服务', 'market-data': '行情服务', strategy: '策略服务' }
// 渲染进程可以请求打开的位置：白名单，不接受任意路径
const OPEN_TARGETS = new Map<OpenTarget, () => string>([
  ['logs', logsDir],
  ['data', dataDir],
  ['config', envFile],
])

// 自定义协议必须在 ready 之前注册；userData 也必须在任何模块读取之前改掉
registerAppScheme()
if (USER_DATA_DIR) app.setPath('userData', USER_DATA_DIR)

const log = new Logger(!app.isPackaged)
let backend: Backend | null = null
let mainWindow: BrowserWindow | null = null
let booting = false
let quitting = false
let shuttingDown = false
let bootState: BootProgress = { step: 'starting', message: '正在准备…' }
// 页面里的报错（含内容安全策略的拦截）只会出现在控制台：从窗口创建起就开始收集，冒烟测试的报告里要带上它们
const consoleIssues: string[] = []

void acquireSingleInstanceLock().then((acquired) => {
  if (!acquired) {
    app.quit()
    return
  }
  // 数据库目录不能被两个实例共用：拿到锁的那个才是主实例，其余的退出并把窗口交给主实例
  app.on('second-instance', showMainWindow)
  app.on('activate', () => {
    if (!mainWindow) openWindow()
  })
  app.on('window-all-closed', () => {
    // macOS 惯例：关掉窗口后应用常驻，后台定时任务继续运行
    if (process.platform !== 'darwin') app.quit()
  })
  app.on('before-quit', interceptQuit)
  app.on('will-quit', interceptQuit)
  for (const signal of ['SIGINT', 'SIGTERM'] as const) {
    process.on(signal, () => {
      quitting = true
      shutdown(130)
    })
  }
  app.whenReady().then(onReady).catch((err) => {
    console.error('应用启动失败', err)
    app.exit(1)
  })
})

/**
 * 上一个实例"窗口已关、进程还在收尾"的几秒里锁还没释放，关掉马上重开（比如改完配置重启）会拿不到锁。
 * 这时短暂重试等它退出，而不是让这次启动悄悄没反应；重试的时长要盖过 shutdown 最坏的耗时。
 */
async function acquireSingleInstanceLock(): Promise<boolean> {
  for (let attempt = 0; attempt < 80; attempt++) {
    if (app.requestSingleInstanceLock()) return true
    await sleep(150)
  }
  return false
}

function onReady(): void {
  app.setAppUserModelId(APP_ID)
  app.setAboutPanelOptions({
    applicationName: 'Stocker',
    applicationVersion: app.getVersion(),
    copyright: '个人研究用途，不构成投资建议',
  })
  fs.mkdirSync(logsDir(), { recursive: true })
  log.open(path.join(logsDir(), 'desktop.log'))
  log.info('starting', {
    version: app.getVersion(),
    electron: process.versions.electron,
    platform: `${process.platform}-${process.arch}`,
    dataDir: dataDir(),
  })

  const allowed = new Set(['clipboard-sanitized-write', 'fullscreen'])
  session.defaultSession.setPermissionRequestHandler((_contents, permission, callback) => callback(allowed.has(permission)))
  session.defaultSession.setPermissionCheckHandler((_contents, permission) => allowed.has(permission))

  installMenu({ restartBackend: () => void boot() })
  backend = new Backend(log, onServiceCrash)
  installAppProtocol(() => backend?.gatewayUrl() ?? null)

  ipcMain.on('boot:state', (event) => {
    event.returnValue = bootState
  })
  ipcMain.handle('boot:retry', () => {
    void boot()
  })
  ipcMain.on('app:quit', () => app.quit())
  ipcMain.handle('app:open', (_event, target: OpenTarget) => {
    const resolve = OPEN_TARGETS.get(target)
    return resolve ? shell.openPath(resolve()) : Promise.reject(new Error(`未知目标：${String(target)}`))
  })

  openWindow()
}

function createWindow(): BrowserWindow {
  const win = new BrowserWindow({
    width: 1280,
    height: 840,
    minWidth: 960,
    minHeight: 620,
    show: false,
    // 底色跟随系统主题，避免启动页出现前闪白
    backgroundColor: nativeTheme.shouldUseDarkColors ? '#08080d' : '#f4f6fb',
    title: 'Stocker · A 股量化面板',
    webPreferences: {
      preload: path.join(__dirname, '..', 'preload', 'preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webviewTag: false,
      spellcheck: false,
      additionalArguments: [`--stocker-version=${app.getVersion()}`],
    },
  })
  win.once('ready-to-show', () => win.show())
  win.once('closed', () => {
    if (mainWindow === win) mainWindow = null
  })
  win.webContents.on('console-message', (event) => {
    if (event.level === 'error' || event.level === 'warning') {
      consoleIssues.push(`[${event.level}] ${event.message} (${event.sourceId}:${event.lineNumber})`)
    }
  })
  // 页面只允许停留在自己的源内；新窗口请求一律拒绝，外链交给系统浏览器
  win.webContents.on('will-navigate', (event, url) => {
    if (!url.startsWith(`${APP_ORIGIN}/`) && !url.startsWith('file://')) event.preventDefault()
  })
  win.webContents.setWindowOpenHandler(({ url }) => {
    if (/^https?:\/\//i.test(url)) void shell.openExternal(url)
    return { action: 'deny' }
  })
  if (process.argv.includes('--devtools')) win.webContents.openDevTools({ mode: 'detach' })
  return win
}

function openWindow(): void {
  const win = createWindow()
  mainWindow = win
  // 后台已在运行（macOS 关窗后重新激活）：直接回到页面，不重启服务
  if (backend?.running) void win.loadURL(`${APP_ORIGIN}/`).catch((err) => log.error('load app failed', { error: String(err) }))
  else {
    void boot().then((ok) => {
      if (SMOKE_REPORT) void runSmoke(win, SMOKE_REPORT, ok, bootState.step === 'failed' ? bootState.message : undefined, shutdown, consoleIssues)
    })
  }
}

function showMainWindow(): void {
  // 退出途中不再开新窗口：对方实例正在重试拿锁，等这个进程退出后它自己会正常启动
  if (shuttingDown || quitting) return
  if (!mainWindow) {
    openWindow()
    return
  }
  if (mainWindow.isMinimized()) mainWindow.restore()
  mainWindow.focus()
}

function setBootState(state: BootProgress): void {
  bootState = state
  if (mainWindow && !mainWindow.isDestroyed()) mainWindow.webContents.send('boot:progress', state)
}

/** 启动（或重启）整套后端并把窗口切到应用页；失败时停留在启动页展示原因。返回是否启动成功。 */
async function boot(): Promise<boolean> {
  const win = mainWindow
  if (!backend || !win || win.isDestroyed() || booting) return false
  booting = true
  try {
    // 重试 / 重启时先回到启动页并清掉上一轮进程，保证从干净状态开始
    await stopBackend('stopping previous backend')
    if (win.isDestroyed()) return false
    if (!win.webContents.getURL().startsWith('file://')) await win.loadFile(SPLASH_FILE)
    setBootState({ step: 'starting', message: '正在准备运行目录…' })
    await backend.start((message) => setBootState({ step: 'starting', message }))
    await win.loadURL(`${APP_ORIGIN}/`)
    setBootState({ step: 'ready', message: '' })
    await firstRunGuide(win)
    return true
  } catch (err) {
    // 退出过程中打断了启动：不当作故障展示，只需把这一轮已经拉起的进程收干净
    if (err instanceof BackendCancelledError) {
      log.info('boot cancelled by shutdown')
      await stopBackend('cleanup after cancelled boot')
      return false
    }
    const error = err as Error & { hint?: string }
    log.error('boot failed', { error: error.stack ?? String(err) })
    setBootState({ step: 'failed', message: error.message, hint: error.hint })
    // 回收这次已经拉起的进程，重试时从头开始
    await stopBackend('cleanup after failed boot')
    if (!win.isDestroyed() && !win.webContents.getURL().startsWith('file://')) {
      await win.loadFile(SPLASH_FILE).catch((loadErr) => log.error('load splash failed', { error: String(loadErr) }))
    }
    return false
  } finally {
    booting = false
  }
}

/**
 * 停后端前先断开页面到 gateway 的连接：Chromium 预留的备用连接会让 gateway 等到 5 秒关停超时才退出（见 proxy.ts）。
 * 停不掉只记日志，由调用方决定后续动作。
 */
async function stopBackend(reason: string): Promise<void> {
  await closeGatewayConnections()
  await backend?.stop().catch((err) => log.warn(reason, { error: String(err) }))
}

/** 无显示环境（冒烟测试、CI、SSH 里启动）：没有显示服务，原生对话框弹不出来，Chromium 会直接中止主进程，
 *  后台服务原样留在后台。Linux 上以 `--ozone-platform=headless` 启动、或既没有 DISPLAY 也没有 WAYLAND_DISPLAY 时，不弹对话框。 */
function canShowDialog(): boolean {
  if (process.platform !== 'linux') return true
  if (app.commandLine.getSwitchValue('ozone-platform') === 'headless') return false
  return Boolean(process.env.DISPLAY || process.env.WAYLAND_DISPLAY)
}

/** 首次运行（空库）时告诉用户冷启动步骤，可直接跳到「运行状态」页。 */
async function firstRunGuide(win: BrowserWindow): Promise<void> {
  const marker = path.join(dataDir(), FIRST_RUN_MARKER)
  // 冒烟测试没有人点对话框；无显示环境也不弹（不写标记，等有显示的时候再提示）
  if (SMOKE_REPORT || !canShowDialog() || fs.existsSync(marker)) return
  fs.writeFileSync(marker, new Date().toISOString())
  const { response } = await dialog.showMessageBox(win, {
    type: 'info',
    title: '欢迎使用 Stocker',
    message: '本地数据库已就绪，目前还是空库',
    detail:
      '首次使用需要回填行情数据。请在「运行状态」页依次执行：\n\n' +
      '  1. 同步股票列表（全市场股票基础信息，后面的行情、财务同步都以它为范围）\n' +
      '  2. 同步指数（生成交易日历，约 1 分钟）\n' +
      '  3. 增量同步（首次即全量回填，视数据源约 2~3 小时；中断后重新触发即可续抓）\n' +
      '  4. 同步财务（全市场约 20~30 分钟）\n' +
      '  5. 运行策略，生成本周推荐\n\n' +
      '回填期间请保持应用开启。\n\n' +
      '如果「同步股票列表」失败（东财接口限流），在「数据 → 打开配置文件」里填上 TUSHARE_TOKEN，' +
      '再用「数据 → 重启后台服务」重试。',
    buttons: ['打开运行状态页', '稍后再说'],
    defaultId: 0,
    cancelId: 1,
    noLink: true,
  })
  if (response === 0 && !win.isDestroyed()) {
    await win.loadURL(`${APP_ORIGIN}/status`).catch((err) => log.error('load status page failed', { error: String(err) }))
  }
}

/** 服务在正常运行期间意外退出：弹窗让用户选择重启或稍后处理。 */
function onServiceCrash(name: string, code: number | null, signal: string | null): void {
  if (quitting || booting) return
  const win = mainWindow
  if (!win || win.isDestroyed()) return
  if (!canShowDialog()) {
    // 无显示环境没有人处理弹窗：只记日志（见 logs/desktop.log），不打断后台的其余部分
    log.error('service exited unexpectedly; no display to show the crash dialog', { service: name, code, signal })
    return
  }
  const detail =
    `「${SERVICE_LABELS[name] ?? name}」意外退出（${code !== null ? `退出码 ${code}` : signal}）。\n\n` +
    '行情同步与策略计算暂时不可用，已入库的数据不会丢失。重新启动后台服务即可恢复。'
  dialog
    .showMessageBox(win, {
      type: 'warning',
      title: '后台服务异常',
      message: '后台服务已停止运行',
      detail,
      buttons: ['重启后台服务', '打开日志目录', '稍后处理'],
      defaultId: 0,
      cancelId: 2,
      noLink: true,
    })
    .then(({ response }) => {
      if (response === 1) void openDirectory(logsDir())
      if (response === 0) void boot()
    })
    .catch((err) => log.error('show crash dialog failed', { error: String(err) }))
}

function interceptQuit(event: Electron.Event): void {
  if (shuttingDown || !backend) return
  event.preventDefault()
  quitting = true
  shutdown(0)
}

/** 停完后台再退出进程；重复调用无副作用。 */
function shutdown(exitCode: number): void {
  if (shuttingDown) return
  shuttingDown = true
  log.info('shutdown started')
  const done = () => {
    log.info('shutdown complete')
    log.close()
    if (app.isReady()) app.exit(exitCode)
    else process.exit(exitCode)
  }
  if (!backend) {
    done()
    return
  }
  // 先断开页面到 gateway 的连接，否则 gateway 要等到 5 秒关停超时才退出
  closeGatewayConnections()
    .then(() => backend!.stop())
    .catch((err) => log.error('backend stop failed', { error: String(err) }))
    .finally(done)
}
