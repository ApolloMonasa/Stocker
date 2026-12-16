// 在冒烟测试的临时账号中走完整的首页流程，校验真实安装包与内嵌数据库。
import assert from 'node:assert/strict'
import fs from 'node:fs/promises'
import path from 'node:path'
import { _electron as electron } from 'playwright-core'

// seed-smoke 使用北京时间和周一至周五开市的样本日历。用日期独立核对选股日和买入日。
function sampleDate(offset) {
  const today = new Intl.DateTimeFormat('sv-SE', { timeZone: 'Asia/Shanghai' }).format(new Date())
  const date = new Date(today + 'T00:00:00Z')
  date.setUTCDate(date.getUTCDate() - (date.getUTCDay() + 6) % 7 + offset)
  return date.toISOString().slice(0, 10)
}

export async function checkRecommendations(executablePath, profile) {
  assert(path.basename(profile).startsWith('stocker-smoke-'))
  await fs.writeFile(path.join(profile, '.first-run-done'), 'test')
  const args = ['--user-data-dir=' + profile]
  if (process.platform === 'linux' && process.env.STOCKER_SMOKE_HEADLESS) {
    args.push('--ozone-platform=headless', '--disable-gpu', '--no-sandbox')
  }
  const app = await electron.launch({ executablePath, args, timeout: 60_000 })
  try {
    const userData = await app.evaluate(({ app }) => app.getPath('userData'))
    assert.equal(await fs.realpath(userData), await fs.realpath(profile))
    const page = await app.firstWindow()
    page.setDefaultTimeout(30_000)
    const visible = text => page.getByText(text, { exact: true }).waitFor()
    const select = async (input, search) => {
      await input.locator('xpath=ancestor::div[contains(@class, "ant-select-selector")][1]').click()
      await input.fill(search)
      await page.locator('.ant-select-dropdown:visible .ant-select-item-option-content')
        .filter({ hasText: search }).first().click()
    }
    const run = async () => {
      const [response] = await Promise.all([
        page.waitForResponse(r => r.url().includes('/admin/run-strategy') && r.request().method() === 'POST'),
        page.getByRole('button', { name: '运行策略', exact: true }).click(),
      ])
      assert.equal(response.status(), 200)
      return response.json()
    }
    const checkList = async (name, offset) => {
      await visible(name)
      await visible(sampleDate(offset) + ' 收盘选股')
      await visible(sampleDate(offset + 3) + ' 开盘为买入基准')
    }
    await page.getByText('每周调仓', { exact: true }).first().waitFor({ timeout: 60_000 })
    await select(page.getByRole('combobox', { name: '选股策略' }), '低波动')
    await page.getByText(/本周和上周暂无名单，已显示历史记录/).waitFor()
    await checkList('历史样本', -10)
    const first = await run()
    assert(first.run_id > 0 && first.recommended === 1)
    const latest = '本周暂无名单，已显示上周 ' + first.week
    await visible(latest)
    await checkList('验收样本', -3)
    assert.equal((await run()).run_id, first.run_id, '重复运行应复用上周正式名单')

    const history = await page.evaluate(async () =>
      (await fetch('/api/v1/recommendations/performance?strategy=low_vol')).json())
    assert.equal(history.weeks.length, 10)
    assert.equal(history.weeks[0].week, first.week)
    const oldest = history.weeks.at(-1)
    assert.equal(oldest.decision_date, sampleDate(-66))
    await select(page.locator('#recommendation-week'), oldest.decision_date)
    await checkList('历史样本', -66)
    assert(page.url().includes(oldest.week))
    // 刷新后名单可能先于策略定义到达，此时不能把低波动指标当成多因子分数导出。
    const exportButton = page.getByRole('button', { name: /导出 CSV/ })
    await app.evaluate(({ BrowserWindow }) => {
      const requests = BrowserWindow.getAllWindows()[0].webContents.session.webRequest
      globalThis.strategyRequests = []
      requests.onBeforeRequest((request, resume) => {
        if (new URL(request.url).pathname === '/api/v1/strategies') globalThis.strategyRequests.push(resume)
        else resume({})
      })
    })
    try {
      await page.reload()
      await checkList('历史样本', -66)
      assert(await app.evaluate(() => globalThis.strategyRequests.length > 0))
      assert(await exportButton.isDisabled(), '策略定义未到达时应禁用导出')
      assert.equal(await page.getByRole('columnheader', { name: /综合分/ }).count(), 0)
    } finally {
      await app.evaluate(({ BrowserWindow }) => {
        BrowserWindow.getAllWindows()[0].webContents.session.webRequest.onBeforeRequest(null)
        for (const resume of globalThis.strategyRequests) resume({})
        delete globalThis.strategyRequests
      })
    }
    const csvPath = path.join(profile, 'history.csv')
    await app.evaluate(({ BrowserWindow }, file) => {
      const session = BrowserWindow.getAllWindows()[0].webContents.session
      globalThis.historyExport = new Promise(resolve => {
        const timer = setTimeout(() => resolve('timeout'), 30_000)
        session.once('will-download', (_, item) => {
          item.setSavePath(file)
          item.once('done', (_, state) => {
            clearTimeout(timer)
            resolve({ name: item.getFilename(), state })
          })
        })
      })
    }, csvPath)
    await exportButton.click()
    const csv = await app.evaluate(() => globalThis.historyExport)
    assert.deepEqual(csv, { name: 'stocker-' + oldest.week + '.csv', state: 'completed' })
    const [header, row] = (await fs.readFile(csvPath, 'utf8')).trim().split(/\r?\n/)
    assert.equal(header, '代码,名称,行业,排名,推荐价,近1周%,近1月%,至今%,60日波动率,20日涨幅,60日涨幅')
    assert.equal(row, 'HIST,历史样本,,1,10.00,,,,16.091,0.000,-2.350')
    await page.getByRole('button', { name: '回到最新' }).click()
    await visible(latest)
    await checkList('验收样本', -3)
    return {
      platform: process.platform, arch: process.arch, version: await app.evaluate(({ app }) => app.getVersion()),
      week: first.week, decisionDate: sampleDate(-3), buyDate: sampleDate(0), reused: true,
      historyCount: history.weeks.length, oldest: oldest.decision_date, reloaded: true, returnedToLatest: true,
      historyExport: csv.name,
    }
  } finally {
    await app.close()
  }
}
