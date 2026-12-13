#!/usr/bin/env node
// 用独立用户目录驱动真实安装包。只提交格式错误的示例，不请求行情供应商。
import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import fs from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { parseArgs } from 'node:util'
import { _electron as electron } from 'playwright-core'

const { values } = parseArgs({ options: {
  app: { type: 'string' },
  output: { type: 'string' },
  rounds: { type: 'string', default: '3' },
  gap: { type: 'string', default: '2' },
  reference: { type: 'boolean' },
} })
const rounds = Number(values.rounds)
const gap = Number(values.gap) * 1000
assert(values.app && Number.isSafeInteger(rounds) && rounds >= 2 && gap >= 0,
  '用法：node scripts/check-interactions.mjs --app <可执行文件> [--rounds 21 --gap 15 --output result.json]')

const profile = await fs.mkdtemp(path.join(os.tmpdir(), 'stocker-interactions-'))
const report = { samples: [], escape: {} }
let app
try {
  await fs.writeFile(path.join(profile, '.first-run-done'), 'test')
  const args = ['--user-data-dir=' + profile, '--force-device-scale-factor=2']
  if (process.platform === 'linux' && process.env.STOCKER_SMOKE_HEADLESS) {
    args.push('--ozone-platform=headless', '--disable-gpu', '--no-sandbox')
  }
  const env = { ...process.env }
  delete env.TUSHARE_TOKEN
  app = await electron.launch({ executablePath: path.resolve(values.app), args, env })
  const page = await app.firstWindow()
  page.setDefaultTimeout(30_000)
  const button = name => page.getByRole('button', { name })
  const dialog = page.getByRole('dialog')
  const field = page.locator('#tushare-token')
  const open = button('配置 Tushare')
  const close = dialog.getByRole('button', { name: /关\s*闭/ }).last()

  await page.getByRole('tab', { name: /注\s*册/ }).click()
  await page.locator('#username').fill('qa_' + randomBytes(6).toString('hex'))
  await page.locator('#password').fill(randomBytes(16).toString('hex'))
  await button('注册并登录').click()
  await page.getByRole('menuitem', { name: /运行状态/ }).click()
  await open.waitFor()
  report.platform = await app.evaluate(({ app, BrowserWindow }) => {
    const win = BrowserWindow.getAllWindows()[0]
    win.setContentSize(1280, 840)
    win.show()
    win.focus()
    return { os: process.platform, arch: process.arch, version: app.getVersion(), gpu: app.getGPUFeatureStatus().gpu_compositing }
  })

  // 等弹窗打开动画结束再提交，避免动画完成后的自动聚焦掩盖校验失焦。
  for (const how of ['click', 'Enter']) {
    await open.click()
    await field.pressSequentially('TUSHARE_TOKEN=invalid-example', { delay: 30 })
    if (how === 'click') await button('验证并保存').click()
    else await field.press('Enter')
    const error = page.getByText(/请只粘贴完整的 Token/)
    await error.waitFor()
    await page.keyboard.press('Escape')
    const closed = await dialog.waitFor({ state: 'hidden', timeout: 2500 }).then(() => true, () => false)
    report.escape[how] = closed
    if (!closed) {
      assert(values.reference, how + ' 提交后 Esc 没有关掉弹窗')
      await close.click()
      await dialog.waitFor({ state: 'hidden' })
    }
    await open.click()
    await field.waitFor()
    assert.equal(await field.inputValue(), '', '重开弹窗应清空输入')
    assert.equal(await error.count(), 0, '重开弹窗不应保留错误')
    await close.click()
    await dialog.waitFor({ state: 'hidden' })
  }

  // 空闲时取合成进程的 CPU 秒数，便于区分持续背景绘制与点击本身的开销。
  const gpuSeconds = () => app.evaluate(({ app }) =>
    app.getAppMetrics().find(m => m.type === 'GPU')?.cpu.cumulativeCPUUsage)
  const before = await gpuSeconds()
  await delay(4000)
  const after = await gpuSeconds()
  if (before != null && after != null) report.idleGpuProcessCpuSeconds = after - before

  // Event Timing 包含排队、处理和下一帧呈现。未上报的短事件用状态变化后两帧的耗时估计。
  report.viewport = await page.evaluate(() => {
    window.clickTimes = []
    document.addEventListener('click', e => {
      if (e.isTrusted) window.clickTimes.push({ start: e.timeStamp })
    }, true)
    new PerformanceObserver(list => {
      for (const event of list.getEntries()) {
        if (event.name !== 'click') continue
        const sample = window.clickTimes.findLast(s => Math.abs(s.start - event.startTime) < 1)
        if (sample) sample.paint = event.duration
      }
    }).observe({ type: 'event', durationThreshold: 16 })
    return { width: innerWidth, height: innerHeight, scale: devicePixelRatio }
  })
  async function measure(round, action, target, waitForChange) {
    const count = await page.evaluate(() => window.clickTimes.length)
    await target.click()
    await waitForChange()
    const settled = await page.evaluate(i => new Promise(resolve => {
      requestAnimationFrame(() => requestAnimationFrame(() => {
        const click = window.clickTimes[i]
        resolve(click && Math.round(performance.now() - click.start))
      }))
    }), count)
    assert(Number.isFinite(settled), '没有收到真实点击事件')
    report.samples.push({ round, action, count, settled })
  }
  const start = Date.now()
  for (let i = 0; i < rounds; i++) {
    if (i === Math.floor(rounds / 2)) {
      await app.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows()[0].hide())
      await delay(gap)
      await app.evaluate(({ BrowserWindow }) => {
        const win = BrowserWindow.getAllWindows()[0]
        win.show()
        win.focus()
      })
      await page.waitForFunction(() => !document.hidden)
    } else if (i) {
      await delay(gap)
    }
    const theme = await page.evaluate(() => document.documentElement.dataset.theme)
    await measure(i, 'theme', button('切换主题'), () =>
      page.waitForFunction(previous => document.documentElement.dataset.theme !== previous, theme))
    await measure(i, 'open', open, () => field.waitFor())
    await measure(i, 'close', close, () => dialog.waitFor({ state: 'hidden' }))
    console.log('已完成', i + 1, '/', rounds, '轮')
  }
  // 在一轮交互和动画结束后再读取异步上报的绘制结果。
  const clicks = await page.evaluate(() => window.clickTimes)
  for (const sample of report.samples) {
    sample.paint = clicks[sample.count].paint
    delete sample.count
  }
  report.elapsed = Math.round((Date.now() - start) / 1000)
  const times = report.samples.map(s => s.paint ?? s.settled).sort((a, b) => a - b)
  report.p95 = times[Math.ceil(times.length * 0.95) - 1]
  report.max = times.at(-1)
  console.log(report.platform, report.viewport, report.escape, { p95: report.p95, max: report.max })
  if (!values.reference) assert(report.max < 1000, '有点击等待超过 1 秒')
} finally {
  const child = app?.process()
  if (child && child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit')
    child.kill('SIGTERM')
    await exited
  }
  await fs.rm(profile, { recursive: true, force: true })
  if (values.output) await fs.writeFile(values.output, JSON.stringify(report, null, 2) + '\n')
}
