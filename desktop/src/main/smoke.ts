// 冒烟测试模式（打包后验证与 CI 用）：--smoke-report=<文件>
// 正常走完启动流程后，检查页面渲染与接口连通，导出报告（JSON）与截图，然后退出；退出码 0 表示通过。
import { app, type BrowserWindow } from 'electron'
import fs from 'node:fs'
import { randomBytes } from 'node:crypto'

export interface SmokeReport {
  ok: boolean
  version: string
  platform: string
  /** 后端是否启动成功（数据库 + 三个服务 + 健康检查） */
  booted: boolean
  error?: string
  pageText?: string
  meta?: unknown
  healthz?: unknown
  screenshot?: string
  consoleWarnings?: string[]
  loginCover?: { width: number; height: number }
  /** 策略注册表概览（/api/v1/strategies）：按运行方式计数 */
  reconnectBacktest?: boolean
  username?: string
  strategies?: { total: number; stock: number; etf: number; event: number }
}

/** 取 `--flag=value` 形式的命令行参数值。 */
export function flagValue(flag: string): string | null {
  const prefix = `${flag}=`
  const arg = process.argv.find((item) => item.startsWith(prefix))
  return arg ? arg.slice(prefix.length) || null : null
}

export async function runSmoke(
  win: BrowserWindow,
  reportFile: string,
  booted: boolean,
  bootFailure: string | undefined,
  done: (exitCode: number) => void,
  /** 窗口创建以来页面控制台里的报错与警告（含内容安全策略的拦截），由主进程从页面开始加载就收集 */
  consoleIssues: string[],
): Promise<void> {
  const report: SmokeReport = { ok: false, version: app.getVersion(), platform: `${process.platform}-${process.arch}`, booted }

  let exitCode = 1
  try {
    if (!booted) throw new Error(bootFailure || '后端未能启动')
    // 第二次启动必须直接恢复上次的账号，不能通过重新登录掩盖持久化问题。
    if (process.argv.includes('--smoke-register')) {
      const username = 'smoke_' + randomBytes(6).toString('hex')
      const password = randomBytes(18).toString('hex')
      await waitText(win, ['用户名', '密码'])
      report.loginCover = await evaluate(win, `(async () => {
        const page = document.querySelector('main.login-page')
        const rect = page?.getBoundingClientRect()
        if (!rect || rect.left !== 0 || rect.top !== 0 ||
            Math.abs(rect.width - document.documentElement.clientWidth) > 1 || rect.height + 1 < innerHeight) {
          throw new Error('登录页未铺满窗口')
        }
        const url = /^url\\("([^"]+)"\\)$/.exec(getComputedStyle(page).backgroundImage)
        if (!url) throw new Error('登录页缺少封面背景')
        const image = new Image()
        image.src = url[1]
        await image.decode()
        return { width: image.naturalWidth, height: image.naturalHeight }
      })()`)
      if (process.env.STOCKER_SMOKE_EVIDENCE_DIR) await capture(win, `${reportFile}.login.png`)
      await evaluate(win, `document.querySelector('[data-node-key="register"] [role="tab"]').click()`)
      await submitCredentials(win, username, password)
      await waitText(win, ['退出登录', username])
      await evaluate(win, `Array.from(document.querySelectorAll('button')).find(b => b.textContent.includes('退出登录')).click()`)
      await waitText(win, ['用户名', '密码'])
      await submitCredentials(win, username, password)
    }
    report.pageText = await waitText(win, ['选股策略推荐', 'ETF 策略', '运行状态'])
    report.username = await evaluate(win, "fetch('/api/v1/auth/me').then(r => r.json()).then(d => d.username)")
    report.meta = await evaluate(win, "fetch('/api/v1/meta').then((r) => r.json())")
    report.healthz = await evaluate(win, "fetch('/healthz').then((r) => r.json())")
    report.strategies = await evaluate<SmokeReport['strategies']>(win, `fetch('/api/v1/strategies')
      .then((r) => r.json())
      .then((d) => {
        const list = d.strategies || []
        const count = (kind) => list.filter((s) => s.kind === kind).length
        return { total: list.length, stock: count('stock'), etf: count('etf'), event: count('event') }
      })`)
    if (process.argv.includes('--smoke-reconnect')) {
      await checkReconnect(win, report.username)
      report.reconnectBacktest = true
    }
    report.screenshot = await capture(win, `${reportFile}.png`)
    report.ok = true
    exitCode = 0
  } catch (err) {
    report.error = err instanceof Error ? err.message : String(err)
  } finally {
    report.consoleWarnings = consoleIssues.slice(0, 30)
    fs.writeFileSync(reportFile, JSON.stringify(report, null, 2) + '\n')
    done(exitCode)
  }
}

/** 只在冒烟窗口阻断业务请求，恢复后由真实网关重新校验账号。 */
async function checkReconnect(win: BrowserWindow, username: string | undefined): Promise<void> {
  await evaluate(win, `Array.from(document.querySelectorAll('[role="menuitem"]')).find(e => e.textContent.includes('策略回测')).click()`)
  await waitText(win, ['运行回测', '持仓数'])
  await evaluate(win, `(() => {
    const input = document.querySelector('input[role="spinbutton"]')
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, '7')
    input.dispatchEvent(new Event('input', { bubbles: true }))
    input.blur()
  })()`)

  const requests = win.webContents.session.webRequest
  requests.onBeforeRequest((request, callback) => {
    callback({ cancel: new URL(request.url).pathname.startsWith('/api/v1/') })
  })
  try {
    await evaluate(win, "window.dispatchEvent(new Event('offline'))")
    await waitText(win, ['暂时无法连接 Stocker'], 30_000, 'dialog:modal')
    if (!await evaluate(win, `document.querySelector('dialog:modal') !== null &&
        !document.querySelector('input[role="spinbutton"]').checkVisibility()`)) {
      throw new Error('网关断开时原页面仍可见')
    }
  } finally {
    requests.onBeforeRequest(null)
  }
  await evaluate(win, "document.querySelector('dialog button').click()")
  await waitText(win, ['运行回测', '持仓数'])
  const restored = await evaluate(win, `(async () => location.pathname === '/backtest' &&
    !document.querySelector('dialog:modal') && document.querySelector('input[role="spinbutton"]').value === '7' &&
    (await (await fetch('/api/v1/auth/me')).json()).username === ${JSON.stringify(username)})()`)
  if (!restored) throw new Error('重连后账号、回测页或持仓数未恢复')
  await evaluate(win, `Array.from(document.querySelectorAll('button')).find(b => b.textContent.includes('运行回测')).click()`)
  await waitText(win, ['%'], 30_000, '.ant-statistic-content')
}

async function submitCredentials(win: BrowserWindow, username: string, password: string): Promise<void> {
  await evaluate(win, `(() => {
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set
    for (const [id, value] of Object.entries(${JSON.stringify({ username, password })})) {
      const input = document.getElementById(id)
      set.call(input, value)
      input.dispatchEvent(new Event('input', { bubbles: true }))
    }
    document.querySelector('button[type="submit"]').click()
  })()`)
}

async function waitText(win: BrowserWindow, labels: string[], timeoutMs = 30_000, selector = 'body'): Promise<string> {
  const deadline = Date.now() + timeoutMs
  let last = ''
  while (Date.now() < deadline && !win.isDestroyed()) {
    last = await evaluate<string>(win, `document.querySelector(${JSON.stringify(selector)})?.innerText ?? ''`)
    if (labels.every(label => last.includes(label))) return last.slice(0, 300)
    await new Promise((resolve) => setTimeout(resolve, 300))
  }
  throw new Error(`页面未在 ${timeoutMs / 1000} 秒内显示预期内容，当前内容：${JSON.stringify(last.slice(0, 200))}`)
}

async function evaluate<T>(win: BrowserWindow, script: string): Promise<T> {
  return win.webContents.executeJavaScript(script, true) as Promise<T>
}

/** 截图尽力而为：无显示环境（headless）下可能拿不到帧，不作为失败条件。 */
async function capture(win: BrowserWindow, file: string): Promise<string | undefined> {
  try {
    const image = await Promise.race([win.webContents.capturePage(), new Promise<never>((_, reject) => setTimeout(() => reject(new Error('截图超时')), 10_000))])
    fs.writeFileSync(file, image.toPNG())
    return file
  } catch {
    return undefined
  }
}
