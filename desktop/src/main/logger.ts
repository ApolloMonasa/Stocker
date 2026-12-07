// 主进程日志：JSON 行写入 <userData>/logs/desktop.log；开发态（非打包）同时打到终端。
import fs from 'node:fs'

export type Fields = Record<string, unknown>

export class Logger {
  private stream: fs.WriteStream | null = null

  constructor(private readonly echo = false) {}

  /** 打开日志文件；上一轮运行的日志改名为 .prev.log 保留（排查崩溃后的现场）。 */
  open(file: string) {
    rotate(file)
    this.stream = fs.createWriteStream(file, { flags: 'a' })
  }

  close() {
    this.stream?.end()
    this.stream = null
  }

  info(msg: string, fields?: Fields) {
    this.write('info', msg, fields)
  }

  warn(msg: string, fields?: Fields) {
    this.write('warn', msg, fields)
  }

  error(msg: string, fields?: Fields) {
    this.write('error', msg, fields)
  }

  private write(level: 'info' | 'warn' | 'error', msg: string, fields?: Fields) {
    const line = JSON.stringify({ time: new Date().toISOString(), level, msg, ...fields })
    this.stream?.write(line + '\n')
    if (this.echo) (level === 'info' ? console.log : console.error)(line)
  }
}

/** 日志轮转：只保留上一轮。失败不影响启动。 */
export function rotate(file: string) {
  try {
    if (fs.existsSync(file)) fs.renameSync(file, file.replace(/\.log$/, '') + '.prev.log')
  } catch {
    // 忽略：日志文件被占用等情况
  }
}
