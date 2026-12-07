// 子进程执行的小工具：把"启动失败 / 非零退出 / 超时"统一收敛到返回值，调用方按 code 分支处理。
import { spawn, type ChildProcessByStdio } from 'node:child_process'
import path from 'node:path'
import type { Readable } from 'node:stream'

/** 未能启动时 code 为 Node 的错误码字符串（如 EACCES）；非零退出时 code 为数值退出码。 */
export interface ProcessError extends Error {
  code?: string | number
  signal?: string
  killed?: boolean
}

export interface ExecResult {
  /** 退出码；被信号终止或未能启动时为 null */
  code: number | null
  signal: string | null
  stdout: string
  stderr: string
  /** 非零退出或未能启动（如 EACCES / ENOENT）时的错误对象 */
  error?: ProcessError
}

export interface RunOptions {
  cwd?: string
  env?: NodeJS.ProcessEnv
  /** 超时毫秒数，0 表示不限制 */
  timeout?: number
}

const MAX_OUTPUT_BYTES = 16 << 20

/**
 * 运行命令并收集输出。
 *
 * 以进程"退出"为准而不是等输出管道关闭：Windows 上 pg_ctl start 会经 cmd.exe 拉起常驻的 postgres.exe，
 * 后者继承管道句柄，等管道关闭就永远不会结束。退出后立即断开管道，后代进程持有的是已断开的另一端，不受影响。
 */
export function run(file: string, args: string[], options: RunOptions = {}): Promise<ExecResult> {
  const { cwd, env, timeout = 120_000 } = options
  return new Promise((resolve) => {
    let child: ChildProcessByStdio<null, Readable, Readable>
    try {
      child = spawn(file, args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'], windowsHide: true })
    } catch (error) {
      resolve({ code: null, signal: null, stdout: '', stderr: '', error: error as ProcessError })
      return
    }

    const state = { stdout: '', stderr: '' }
    const collect = (name: 'stdout' | 'stderr') => (chunk: Buffer | string) => {
      if (state[name].length < MAX_OUTPUT_BYTES) state[name] += chunk.toString()
    }
    child.stdout.setEncoding('utf8')
    child.stderr.setEncoding('utf8')
    child.stdout.on('data', collect('stdout'))
    child.stderr.on('data', collect('stderr'))

    let timer: NodeJS.Timeout | undefined
    if (timeout > 0) {
      timer = setTimeout(() => child.kill('SIGKILL'), timeout)
    }

    let spawnError: ProcessError | undefined
    let settled = false
    const finish = (code: number | null, signal: string | null) => {
      if (settled) return
      settled = true
      if (timer) clearTimeout(timer)
      child.stdout.destroy()
      child.stderr.destroy()
      const result: ExecResult = { ...state, code, signal }
      if (spawnError) result.error = spawnError
      else if (code !== 0) result.error = Object.assign(new Error(`${path.basename(file)} ${describeExit({ ...result, error: undefined })}`), { code: code ?? undefined })
      resolve(result)
    }
    // 未能启动时只会触发 error，不一定有 exit
    child.once('error', (error) => {
      spawnError = error
      finish(null, null)
    })
    child.once('exit', finish)
  })
}

/** 退出码归一为无符号 32 位：Windows 的 NTSTATUS 失败码（如 0xC0000135）会以负数出现。 */
export function exitCodeOf(result: ExecResult): number | null {
  return result.code === null ? null : result.code < 0 ? result.code >>> 0 : result.code
}

export const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))

/** 进程结局的一句话描述：退出码、终止信号，或根本没能启动的原因。 */
export function describeExit(result: ExecResult): string {
  if (result.code !== null) return `退出码 ${result.code}`
  if (result.signal) return `信号 ${result.signal}`
  return result.error ? `无法执行（${result.error.message}）` : '无退出信息'
}

/** 取文本末尾若干行，用于把子进程报错拼进提示。 */
export function tail(text: string, lines = 8): string {
  const rows = text.trim().split('\n').filter(Boolean)
  return rows.slice(-lines).join('\n')
}
