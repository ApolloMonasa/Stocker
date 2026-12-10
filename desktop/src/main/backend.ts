// 后端编排：内嵌 PostgreSQL → market-data / strategy / gateway 三个 Go 服务 → 等待健康检查通过。
// 与服务器部署同一套服务和同一份代码，只是进程由桌面应用拉起并监管。
import { readFileSync } from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import type { Logger } from './logger'
import { dataDir, logsDir, pgDataDir, pgHomeDir, runDir, serviceBinDir, webDir } from './paths'
import { APP_ORIGIN } from './proxy'
import { run, sleep, tail } from './proc'
import { BUSINESS_TIMEZONE, EmbeddedPostgres } from './postgres'
import { ensureUserFiles, readSecrets } from './settings'
import { reapOrphanHelpers, ServiceManager, type ServiceExitListener } from './services'

export interface Ports {
  postgres: number
  marketData: number
  strategy: number
  gateway: number
}

export type Progress = (step: string) => void

/** 启动过程中应用开始退出，本次启动作废。 */
export class BackendCancelledError extends Error {
  constructor() {
    super('启动已被取消')
    this.name = 'BackendCancelledError'
  }
}

// gateway 惰性连接两个内部服务，启动顺序不构成硬依赖；按依赖顺序拉起只为日志易读
const START_ORDER = ['market-data', 'strategy', 'gateway']

export class Backend {
  readonly services: ServiceManager
  private pg: EmbeddedPostgres | null = null
  private ports: Ports | null = null
  private booted = false
  private startupFailure: Error | null = null
  // 每次 start / stop 递增，用来识别"启动到一半被 stop 打断"
  private generation = 0

  constructor(
    private readonly log: Logger,
    onServiceExit: ServiceExitListener,
  ) {
    this.services = new ServiceManager({
      // 工作目录即 userData：Go 服务从这里读 .env，ML 模型存档写到 data/models/
      cwd: dataDir(),
      logsDir: logsDir(),
      pidFile: path.join(runDir(), 'services.json'),
      log,
    })
    this.services.onExit((name, code, signal, error) => {
      // 启动阶段的退出由 waitHealthy 转成失败原因；运行阶段的退出让后端回到"未运行"，等待用户重启
      this.booted = false
      this.startupFailure = new Error(`${name} 启动后即退出（${error?.message ?? `退出码 ${code ?? signal}`}）\n${this.logTail(name)}`)
      onServiceExit(name, code, signal, error)
    })
  }

  get running(): boolean {
    return this.booted
  }

  gatewayUrl(): string | null {
    return this.ports ? `http://127.0.0.1:${this.ports.gateway}` : null
  }

  async start(progress: Progress): Promise<void> {
    this.startupFailure = null
    // 每次 start / stop 都会递增代号：启动过程中用户退出（stop 被调用）时，后续步骤据此中止，
    // 否则应用退出后还可能有服务被拉起、变成孤儿进程
    const generation = ++this.generation
    const ensureCurrent = () => {
      if (generation !== this.generation) throw new BackendCancelledError()
    }

    progress('准备运行目录')
    await ensureUserFiles()
    ensureCurrent()
    const provision = await run(path.join(serviceBinDir(), process.platform === 'win32' ? 'gateway.exe' : 'gateway'),
      ['-init-pki'], { cwd: dataDir(), env: { ...process.env, STOCKER_PKI_DIR: path.join(dataDir(), 'pki') } })
    if (provision.code !== 0) throw new Error(`无法初始化服务凭据：${provision.stderr || provision.error?.message}`)
    ensureCurrent()
    const orphans = await this.services.reapOrphans(serviceBinDir())
    if (orphans) this.log.warn('orphaned services terminated', { count: orphans })
    const helpers = await reapOrphanHelpers(process.execPath, this.log)
    if (helpers) this.log.warn('orphaned helper processes terminated', { count: helpers })
    ensureCurrent()

    // 端口全部动态分配：不占用开发环境常驻的 8080 / 9091 / 9092 / 5432
    const [postgres, marketData, strategy, gateway] = await Promise.all([freePort(), freePort(), freePort(), freePort()])
    const pg = new EmbeddedPostgres({
      home: pgHomeDir(),
      dataDir: pgDataDir(),
      port: postgres,
      password: (await readSecrets()).pgPassword,
      serverLog: path.join(logsDir(), 'postgresql.log'),
      log: this.log,
    })
    this.pg = pg

    const fresh = await pg.isUninitialized()
    progress(fresh ? '首次运行：正在创建本地数据库…' : '正在启动本地数据库…')
    if (fresh) await pg.init()
    ensureCurrent()
    await pg.start()
    ensureCurrent()

    progress('正在启动行情与策略服务…')
    this.ports = { postgres, marketData, strategy, gateway }
    this.startServices()
    progress('正在等待服务就绪…')
    await this.waitHealthy(90_000, ensureCurrent)
    this.booted = true
    this.log.info('backend ready', { ...this.ports })
  }

  async stop(): Promise<void> {
    this.generation++
    this.booted = false
    // 先停业务服务（释放数据库连接），再关数据库
    await this.services.stopAll()
    if (this.pg) await this.pg.stop()
  }

  private startServices(): void {
    if (!this.pg || !this.ports) throw new Error('backend not initialized')
    const p = this.ports
    const env: NodeJS.ProcessEnv = {
      ...process.env,
      // 以下由应用分配，优先级高于用户在 .env 里的配置（godotenv 不覆盖已存在的环境变量）
      DATABASE_URL: this.pg.dsn,
      GATEWAY_HTTP_ADDR: `127.0.0.1:${p.gateway}`,
      MARKET_DATA_GRPC_ADDR: `127.0.0.1:${p.marketData}`,
      STRATEGY_GRPC_ADDR: `127.0.0.1:${p.strategy}`,
      GATEWAY_STATIC_DIR: webDir(),
      CORS_ORIGINS: APP_ORIGIN,
      SESSION_COOKIE_SECURE: 'false',
      STOCKER_PKI_DIR: path.join(dataDir(), 'pki'),
      // 调度与日期口径固定为北京时间：TZ 供类 Unix 与 PostgreSQL 使用，TZ_NAME 供 Go 服务在 Windows 上使用
      TZ: BUSINESS_TIMEZONE,
      TZ_NAME: BUSINESS_TIMEZONE,
    }
    for (const name of START_ORDER) {
      this.services.start({ name, file: path.join(serviceBinDir(), name + (process.platform === 'win32' ? '.exe' : '')), env })
    }
    this.services.recordPids()
  }

  /** 轮询 gateway 的 /healthz（它并行探测两个内部服务）；任一服务在启动阶段退出或启动被取消则立即失败。 */
  private async waitHealthy(timeoutMs: number, ensureCurrent: () => void): Promise<void> {
    const base = this.gatewayUrl()
    if (!base) throw new Error('backend not initialized')
    const deadline = Date.now() + timeoutMs
    let last = '尚无响应'
    while (Date.now() < deadline) {
      ensureCurrent()
      if (this.startupFailure) throw this.startupFailure
      try {
        const body = (await getJson(`${base}/healthz`)) as { status?: string }
        if (body.status === 'ok') return
        last = JSON.stringify(body)
      } catch (err) {
        last = (err as Error).message
      }
      await sleep(250)
    }
    throw new Error(`服务在 ${Math.round(timeoutMs / 1000)} 秒内未就绪：${last}`)
  }

  private logTail(name: string): string {
    try {
      return tail(readFileSync(path.join(logsDir(), `${name}.log`), 'utf8'), 6)
    } catch {
      return ''
    }
  }
}

function getJson(url: string): Promise<unknown> {
  return new Promise((resolve, reject) => {
    const req = http.get(url, { timeout: 2000 }, (res) => {
      const chunks: Buffer[] = []
      res.on('data', (chunk: Buffer) => chunks.push(chunk))
      res.on('end', () => {
        try {
          resolve(JSON.parse(Buffer.concat(chunks).toString('utf8')))
        } catch (err) {
          reject(err)
        }
      })
    })
    req.on('timeout', () => req.destroy(new Error('请求超时')))
    req.on('error', reject)
  })
}

/** 在 127.0.0.1 上挑一个当前空闲的 TCP 端口。 */
function freePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const server = http.createServer()
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => {
      const address = server.address()
      const port = typeof address === 'object' && address ? address.port : 0
      server.close(() => (port ? resolve(port) : reject(new Error('未能分配端口'))))
    })
  })
}
