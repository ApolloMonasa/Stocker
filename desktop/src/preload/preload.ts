// 预加载脚本：在隔离的渲染进程里暴露一组很小的桌面能力（沙箱模式，只能用 contextBridge 与 ipcRenderer）。
import { contextBridge, ipcRenderer, type IpcRendererEvent } from 'electron'

/** 启动进度。failed 时带用户可读的原因与处置建议。 */
export interface BootProgress {
  step: 'starting' | 'ready' | 'failed'
  message: string
  hint?: string
}

export type OpenTarget = 'logs' | 'data' | 'config'

export interface StockerBridge {
  readonly version: string
  readonly platform: NodeJS.Platform
  /** 同步取当前启动状态：启动页加载完成时补上此前已发出的进度 */
  bootState(): BootProgress
  onBootProgress(listener: (progress: BootProgress) => void): () => void
  retry(): Promise<void>
  quit(): void
  /** 用系统默认程序打开目录 / 文件，返回错误信息（空串表示成功） */
  open(target: OpenTarget): Promise<string>
}

// additionalArguments 会追加到 process.argv，借此把应用版本带进沙箱
const version = process.argv.find((arg) => arg.startsWith('--stocker-version='))?.slice('--stocker-version='.length) ?? ''

const bridge: StockerBridge = {
  version,
  platform: process.platform,
  bootState: () => ipcRenderer.sendSync('boot:state') as BootProgress,
  onBootProgress: (listener) => {
    const wrapped = (_event: IpcRendererEvent, progress: BootProgress) => listener(progress)
    ipcRenderer.on('boot:progress', wrapped)
    return () => ipcRenderer.removeListener('boot:progress', wrapped)
  },
  retry: () => ipcRenderer.invoke('boot:retry'),
  quit: () => {
    ipcRenderer.send('app:quit')
  },
  open: (target) => ipcRenderer.invoke('app:open', target),
}

contextBridge.exposeInMainWorld('stocker', bridge)
