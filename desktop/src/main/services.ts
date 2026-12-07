// Go 服务子进程：日志落盘、优雅退出、以及清理上次主进程被强杀后遗留的孤儿进程。
import { spawn, type ChildProcess } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import type { Logger } from './logger'
import { run, sleep } from './proc'

export interface ServiceSpec {
  name: string
  file: string
  env: NodeJS.ProcessEnv
}

export type ServiceExitListener = (name: string, code: number | null, signal: string | null, error?: Error) => void

interface Running {
  child: ChildProcess
  logFd: number
}

export class ServiceManager {
  private readonly running = new Map<string, Running>()
  private exitListener: ServiceExitListener | null = null
  private stopping = false
  // pid 文件只由"写过它的那个实例"负责删除：上一轮遗留的 pid 文件要留给 reapOrphans 读
  private pidsRecorded = false

  constructor(private readonly o: { cwd: string; logsDir: string; pidFile: string; log: Logger }) {}

  /** 服务意外退出时的回调（正常停机过程中的退出不触发）。 */
  onExit(listener: ServiceExitListener) {
    this.exitListener = listener
  }

  start(spec: ServiceSpec): void {
    const logFd = fs.openSync(path.join(this.o.logsDir, `${spec.name}.log`), 'a')
    // stdout 与 stderr 写同一个日志文件（Go 服务输出 JSON 行，日志里自带时间戳）
    const child = spawn(spec.file, [], { cwd: this.o.cwd, env: spec.env, stdio: ['ignore', logFd, logFd], windowsHide: true })
    this.running.set(spec.name, { child, logFd })

    const finish = (code: number | null, signal: string | null, error?: Error) => {
      if (!this.running.delete(spec.name)) return
      fs.closeSync(logFd)
      this.o.log.info('service exited', { service: spec.name, code, signal, error: error?.message })
      if (!this.stopping) this.exitListener?.(spec.name, code, signal, error)
    }
    // spawn 失败（文件不存在、无执行权限）时只会触发 error，不会有 exit
    child.once('error', (error) => finish(null, null, error))
    child.once('exit', (code, signal) => finish(code, signal))
    this.o.log.info('service started', { service: spec.name, pid: child.pid, file: spec.file })
  }

  /** 记录本次启动的服务 pid，供下次启动时回收孤儿进程。 */
  recordPids(): void {
    const pids = [...this.running.values()].map(({ child }) => child.pid).filter((pid): pid is number => typeof pid === 'number')
    fs.writeFileSync(this.o.pidFile, JSON.stringify(pids))
    this.pidsRecorded = true
  }

  /** 终止全部服务：先 SIGTERM 让 Go 服务走优雅关停，超时后强杀。 */
  async stopAll(timeoutMs = 8000): Promise<void> {
    this.stopping = true
    try {
      const pending = [...this.running.values()]
      for (const { child } of pending) child.kill('SIGTERM')
      await Promise.all(
        pending.map(async ({ child }) => {
          if (!(await waitForExit(child, timeoutMs))) child.kill('SIGKILL')
        }),
      )
      if (this.pidsRecorded) fs.rmSync(this.o.pidFile, { force: true })
      this.pidsRecorded = false
    } finally {
      this.stopping = false
    }
  }

  /**
   * 清理上一次异常退出（主进程被强杀）遗留的服务进程。
   * 逐个核对命令行确实指向本应用的 bin 目录，避免误杀 pid 被系统复用后的无关进程。
   */
  async reapOrphans(binDir: string): Promise<number> {
    let pids: number[] = []
    try {
      pids = JSON.parse(fs.readFileSync(this.o.pidFile, 'utf8')) as number[]
    } catch {
      return 0
    }
    let reaped = 0
    for (const pid of pids) {
      if (!Number.isInteger(pid) || pid <= 0 || !isAlive(pid)) continue
      const command = await commandLine(pid)
      if (!command?.includes(binDir)) {
        this.o.log.warn('stale pid now belongs to another process, leaving it alone', { pid })
        continue
      }
      this.o.log.warn('terminating orphaned service from a previous run', { pid, command })
      try {
        process.kill(pid, 'SIGTERM')
      } catch {
        continue
      }
      for (let i = 0; i < 40 && isAlive(pid); i++) await sleep(200)
      if (isAlive(pid)) {
        try {
          process.kill(pid, 'SIGKILL')
        } catch {
          // 已退出
        }
      }
      reaped++
    }
    fs.rmSync(this.o.pidFile, { force: true })
    return reaped
  }
}

/**
 * 主进程被强杀后，Chromium 的辅助进程（GPU、网络服务等）会被托孤给 init 继续驻留。
 * 把"父进程已不是同一个可执行文件的主进程"的辅助进程终止掉。仅类 Unix（依赖 ps）。
 */
export async function reapOrphanHelpers(execPath: string, log: Logger): Promise<number> {
  if (process.platform === 'win32') return 0
  const res = await run('ps', ['-eo', 'pid=,ppid=,args='])
  if (res.code !== 0) return 0
  const procs = new Map<number, { ppid: number; args: string }>()
  for (const line of res.stdout.split('\n')) {
    const match = /^\s*(\d+)\s+(\d+)\s(.*)$/.exec(line)
    if (match) procs.set(Number(match[1]), { ppid: Number(match[2]), args: match[3] })
  }
  let reaped = 0
  for (const [pid, proc] of procs) {
    if (!proc.args.startsWith(`${execPath} --type=`)) continue
    const parent = procs.get(proc.ppid)
    if (parent?.args.startsWith(execPath)) continue
    log.warn('terminating orphaned helper process from a previous run', { pid, parent: proc.ppid })
    try {
      process.kill(pid, 'SIGKILL')
      reaped++
    } catch {
      // 已退出
    }
  }
  return reaped
}

function isAlive(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch (err) {
    // EPERM 表示进程存在但属于别的用户
    return (err as NodeJS.ErrnoException).code === 'EPERM'
  }
}

function waitForExit(child: ChildProcess, timeoutMs: number): Promise<boolean> {
  return new Promise((resolve) => {
    if (child.exitCode !== null || child.signalCode !== null) {
      resolve(true)
      return
    }
    const timer = setTimeout(() => {
      child.off('exit', onExit)
      resolve(false)
    }, timeoutMs)
    const onExit = () => {
      clearTimeout(timer)
      resolve(true)
    }
    child.once('exit', onExit)
  })
}

/** 取进程的完整命令行；进程已不存在或查询失败时返回 null。 */
async function commandLine(pid: number): Promise<string | null> {
  if (process.platform === 'win32') {
    const res = await run('powershell.exe', [
      '-NoProfile', '-NonInteractive', '-Command',
      `(Get-CimInstance Win32_Process -Filter "ProcessId=${pid}").CommandLine`,
    ])
    return res.code === 0 ? res.stdout.trim() || null : null
  }
  const res = await run('ps', ['-o', 'command=', '-p', String(pid)])
  return res.code === 0 ? res.stdout.trim() || null : null
}
