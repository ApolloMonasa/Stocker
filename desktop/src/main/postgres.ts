// 内嵌 PostgreSQL 的生命周期：首次初始化数据目录、启停、回收上次异常退出遗留的进程。
// 只监听 127.0.0.1 的随机端口且不开 Unix socket，数据库不对本机以外暴露，也不与开发环境常驻的 5432 冲突。
import fs from 'node:fs/promises'
import path from 'node:path'
import type { Logger } from './logger'
import { describeExit, exitCodeOf, run, sleep, tail } from './proc'

export interface PostgresOptions {
  /** PostgreSQL 安装目录（bin/ lib/ share/） */
  home: string
  dataDir: string
  port: number
  password: string
  /** PostgreSQL 服务端日志（pg_ctl -l） */
  serverLog: string
  log: Logger
}

const PG_USER = 'stocker'
// 直接使用 initdb 自带的 postgres 库：这个实例由应用独占，没有必要再单独建库；
// 而建库要么需要单用户模式（Windows 上直接运行 postgres.exe 在提权令牌下会被拒绝，pg_ctl 启动时才会自动降权），
// 要么需要在主进程里实现一份数据库协议客户端，都不值得。
const PG_DATABASE = 'postgres'
// 全系统业务时区为北京时间（见 AGENTS.md），不随操作系统时区变化
export const BUSINESS_TIMEZONE = 'Asia/Shanghai'
// STATUS_DLL_NOT_FOUND：Windows 上缺运行库时进程的退出码
const STATUS_DLL_NOT_FOUND = 0xc0000135
const VC_REDIST_URL = 'https://aka.ms/vs/17/release/vc_redist.x64.exe'

/** 带用户可读处置建议的启动失败。 */
export class PostgresRuntimeError extends Error {
  constructor(message: string, readonly hint?: string) {
    super(message)
  }
}

export class EmbeddedPostgres {
  private readonly pgCtl: string
  private readonly postgres: string
  private readonly initdb: string

  constructor(private readonly o: PostgresOptions) {
    const exe = (name: string) => path.join(o.home, 'bin', name + (process.platform === 'win32' ? '.exe' : ''))
    this.pgCtl = exe('pg_ctl')
    this.postgres = exe('postgres')
    this.initdb = exe('initdb')
  }

  get dsn(): string {
    const password = encodeURIComponent(this.o.password)
    return `postgres://${PG_USER}:${password}@127.0.0.1:${this.o.port}/${PG_DATABASE}?sslmode=disable`
  }

  /** 数据目录尚未初始化（首次运行，或上次初始化失败被 initdb 回滚）。 */
  async isUninitialized(): Promise<boolean> {
    try {
      await fs.access(path.join(this.o.dataDir, 'PG_VERSION'))
      return false
    } catch {
      return true
    }
  }

  /** initdb：独立实例、C 排序规则 + UTF8 编码、scram-sha-256 认证。 */
  async init(): Promise<void> {
    // 口令经 pwfile 传入，避免出现在进程命令行里；文件放在数据目录外（initdb 要求其为空）且用完即删
    const pwfile = `${this.o.dataDir}.pwfile`
    await fs.writeFile(pwfile, this.o.password + '\n', { mode: 0o600 })
    try {
      const res = await run(this.initdb, [
        '-D', this.o.dataDir,
        '-U', PG_USER,
        '-A', 'scram-sha-256',
        '--pwfile', pwfile,
        '--locale=C',
        '--encoding=UTF8',
        '--no-instructions',
      ])
      if (res.code !== 0) {
        throw new PostgresRuntimeError(`初始化本地数据库失败（initdb ${describeExit(res)}）\n${tail(res.stderr || res.stdout)}`)
      }
    } finally {
      await fs.rm(pwfile, { force: true })
    }
    this.o.log.info('database initialized', { dataDir: this.o.dataDir })
  }

  async status(): Promise<'running' | 'stopped'> {
    const res = await run(this.pgCtl, ['-D', this.o.dataDir, 'status'])
    return res.code === 0 ? 'running' : 'stopped'
  }

  async start(): Promise<void> {
    await this.checkRuntime()

    // 上次主进程被强杀会遗留数据库进程。应用持有单实例锁，这个数据目录不可能有别的实例在用，直接回收。
    if ((await this.status()) === 'running') {
      this.o.log.warn('reclaiming postgres left by a previous run')
      await this.stop()
    }

    const options = [
      '-c listen_addresses=127.0.0.1',
      `-p ${this.o.port}`,
      `-c timezone=${BUSINESS_TIMEZONE}`,
      `-c log_timezone=${BUSINESS_TIMEZONE}`,
      '-c shared_buffers=64MB',
    ]
    // Windows 没有 Unix socket，也没有这个参数
    if (process.platform !== 'win32') options.push('-c unix_socket_directories=')

    const res = await run(this.pgCtl, ['-D', this.o.dataDir, '-l', this.o.serverLog, '-w', '-t', '60', '-o', options.join(' '), 'start'])
    if (res.code !== 0 || (await this.status()) !== 'running') {
      throw new PostgresRuntimeError(
        `启动本地数据库失败（pg_ctl ${describeExit(res)}）\n${tail(res.stderr || res.stdout)}${await this.serverLogTail()}`,
      )
    }
    this.o.log.info('postgres started', { port: this.o.port, dataDir: this.o.dataDir })
  }

  async stop(mode: 'fast' | 'immediate' = 'fast'): Promise<void> {
    if ((await this.status()) !== 'running') return
    const res = await run(this.pgCtl, ['-D', this.o.dataDir, 'stop', '-m', mode, '-w', '-t', '30'])
    if (res.code === 0 || (await this.status()) !== 'running') {
      this.o.log.info('postgres stopped')
      return
    }
    // pg_ctl 关不掉时按 pid 文件兜底：SIGQUIT 让 postmaster 立即关库并清理子进程。
    // 即便被 SIGKILL，WAL 也能保证下次启动自动恢复到一致状态。
    const pid = await this.postmasterPid()
    if (pid !== null) {
      this.o.log.warn('pg_ctl stop failed, signalling postmaster directly', { pid, stderr: tail(res.stderr) })
      try {
        process.kill(pid, process.platform === 'win32' ? undefined : 'SIGQUIT')
      } catch {
        // 进程已不存在
      }
      for (let i = 0; i < 30 && (await this.status()) === 'running'; i++) await sleep(200)
      if ((await this.status()) === 'running') {
        try {
          process.kill(pid, 'SIGKILL')
        } catch {
          // 忽略
        }
      }
    }
  }

  private async postmasterPid(): Promise<number | null> {
    try {
      const firstLine = (await fs.readFile(path.join(this.o.dataDir, 'postmaster.pid'), 'utf8')).split('\n')[0]
      const pid = Number.parseInt(firstLine, 10)
      return Number.isInteger(pid) && pid > 0 ? pid : null
    } catch {
      return null
    }
  }

  /** PostgreSQL 服务端日志里最近的异常行（FATAL / PANIC / ERROR），拼进启动失败的提示。 */
  private async serverLogTail(): Promise<string> {
    try {
      const lines = (await fs.readFile(this.o.serverLog, 'utf8')).split('\n').filter((line) => /FATAL|PANIC|ERROR/.test(line))
      return lines.length ? '\n' + lines.slice(-3).join('\n') : ''
    } catch {
      return ''
    }
  }

  /** 先确认 postgres 可执行文件能跑起来，把"缺运行库 / 被系统拦截"翻译成可处置的提示。 */
  private async checkRuntime(): Promise<void> {
    const res = await run(this.postgres, ['--version'])
    const code = exitCodeOf(res)
    if (code === 0) return

    const detail = tail(res.stderr || res.stdout) || res.error?.message || `退出码 ${res.code ?? res.signal}`
    if (code === STATUS_DLL_NOT_FOUND) {
      throw new PostgresRuntimeError(`本地数据库缺少运行库，无法启动。\n${detail}`, `请安装 Microsoft Visual C++ 2015-2022 运行库后重试：\n${VC_REDIST_URL}`)
    }
    if (process.platform === 'darwin' && (res.signal === 'SIGKILL' || res.error?.code === 'EACCES' || res.error?.code === 'EPERM')) {
      throw new PostgresRuntimeError(
        '系统拦截了未签名的数据库组件，本地数据库无法启动。',
        '这是未签名安装包在 macOS 上的限制：在终端执行\n\n  xattr -cr /Applications/Stocker.app && codesign --force --deep --sign - /Applications/Stocker.app\n\n后重新打开应用。',
      )
    }
    throw new PostgresRuntimeError(`本地数据库程序无法运行。\n${detail}`)
  }
}
