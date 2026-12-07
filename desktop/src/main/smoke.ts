// 冒烟测试模式（打包后验证与 CI 用）：--smoke-report=<文件>
// 正常走完启动流程后，检查页面渲染与接口连通，导出报告（JSON）与截图，然后退出；退出码 0 表示通过。
import { app, type BrowserWindow } from 'electron'
import fs from 'node:fs'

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
  /** 策略注册表概览（/api/v1/strategies）：按运行方式计数 */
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
): Promise<void> {
  const report: SmokeReport = { ok: false, version: app.getVersion(), platform: `${process.platform}-${process.arch}`, booted }
  const warnings: string[] = []
  // 页面里的报错（含 CSP 拦截）只会出现在控制台，收集进报告
  win.webContents.on('console-message', (event) => {
    if (event.level === 'error' || event.level === 'warning') warnings.push(`[${event.level}] ${event.message} (${event.sourceId}:${event.lineNumber})`)
  })

  let exitCode = 1
  try {
    if (!booted) throw new Error(bootFailure || '后端未能启动')
    // 导航菜单渲染出来即认为前端已加载
    report.pageText = await waitText(win)
    report.meta = await evaluate(win, "fetch('/api/v1/meta').then((r) => r.json())")
    report.healthz = await evaluate(win, "fetch('/healthz').then((r) => r.json())")
    report.strategies = await evaluate<SmokeReport['strategies']>(win, `fetch('/api/v1/strategies')
      .then((r) => r.json())
      .then((d) => {
        const list = d.strategies || []
        const count = (kind) => list.filter((s) => s.kind === kind).length
        return { total: list.length, stock: count('stock'), etf: count('etf'), event: count('event') }
      })`)
    report.screenshot = await capture(win, `${reportFile}.png`)
    report.ok = true
    exitCode = 0
  } catch (err) {
    report.error = err instanceof Error ? err.message : String(err)
  } finally {
    report.consoleWarnings = warnings.slice(0, 30)
    fs.writeFileSync(reportFile, JSON.stringify(report, null, 2) + '\n')
    done(exitCode)
  }
}

async function waitText(win: BrowserWindow, timeoutMs = 30_000): Promise<string> {
  const deadline = Date.now() + timeoutMs
  let last = ''
  while (Date.now() < deadline && !win.isDestroyed()) {
    last = await evaluate<string>(win, 'document.body.innerText')
    if (last.includes('选股策略推荐') && last.includes('ETF 策略') && last.includes('运行状态')) return last.slice(0, 300)
    await new Promise((resolve) => setTimeout(resolve, 300))
  }
  throw new Error(`页面未在 ${timeoutMs / 1000} 秒内渲染出导航菜单，当前内容：${JSON.stringify(last.slice(0, 200))}`)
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
